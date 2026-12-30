"""Self-tests for examples/ai-backends/layout/layout_compositor.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests cover size and schedule parsing, the ffmpeg filtergraphs for grid,
hstack, vstack, picture-in-picture, and timed switching layouts, the command
builder, and the CLI against a fake ffmpeg executable.
"""

from __future__ import annotations

import json
import os
import pathlib
import stat
import subprocess
import sys
import tempfile
import unittest

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
LAYOUT_DIR = EXAMPLES_DIR / "layout"
sys.path.insert(0, str(LAYOUT_DIR))

import layout_compositor  # noqa: E402

SCRIPT = LAYOUT_DIR / "layout_compositor.py"

FAKE_FFMPEG = """import json, os, sys
argv = sys.argv[1:]
log = os.environ.get("FAKE_FFMPEG_LOG")
if log:
    with open(log, "w", encoding="utf-8") as handle:
        json.dump({"argv": argv}, handle)
message = os.environ.get("FAKE_FFMPEG_STDERR", "")
if message:
    sys.stderr.write(message + "\\n")
sys.exit(int(os.environ.get("FAKE_FFMPEG_EXIT", "0")))
"""


def write_script(directory: str, name: str, body: str) -> str:
    path = os.path.join(directory, name)
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(f"#!{sys.executable}\n{body}\n")
    os.chmod(path, os.stat(path).st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    return path


class ParseTests(unittest.TestCase):
    def test_parse_size(self):
        self.assertEqual(layout_compositor.parse_size("1280x720"), (1280, 720))
        for value in ("1280", "0x720", "1281x720", "1280x721", "64x64", "abcx720", "99999x720"):
            with self.subTest(value=value):
                with self.assertRaises(layout_compositor.LayoutError):
                    layout_compositor.parse_size(value)

    def test_parse_switch(self):
        entries = layout_compositor.parse_switches(["2:5000-9000", "1:0-5000"], 3)
        self.assertEqual(
            [(entry.input_index, entry.start_ms, entry.end_ms) for entry in entries],
            [(1, 0, 5000), (2, 5000, 9000)],
        )

    def test_parse_switch_rejects_invalid(self):
        cases = [
            ([], 3),
            (["1:0-1000"], 1),
            (["0:0-1000"], 3),
            (["3:0-1000"], 3),
            (["1:5000-5000"], 3),
            (["1:5000-1000"], 3),
            (["x:0-1000"], 3),
            (["1:0"], 3),
            (["1:0-5000", "1:6000-7000"], 3),
            (["1:0-6000", "2:5000-9000"], 3),
        ]
        for raw, inputs in cases:
            with self.subTest(raw=raw):
                with self.assertRaises(layout_compositor.LayoutError):
                    layout_compositor.parse_switches(raw, inputs)


class FilterTests(unittest.TestCase):
    def test_grid_two_inputs(self):
        graph = layout_compositor.build_filtergraph(
            layout_compositor.LayoutSpec(kind="grid", width=1280, height=720, fps=30), 2, []
        )
        self.assertIn(
            "[0:v]fps=30,scale=640:720:force_original_aspect_ratio=decrease,"
            "pad=640:720:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1[s0]",
            graph,
        )
        self.assertIn(
            "[1:v]fps=30,scale=640:720:force_original_aspect_ratio=decrease,"
            "pad=640:720:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1[s1]",
            graph,
        )
        self.assertIn("[s0][s1]xstack=inputs=2:layout=0_0|640_0:fill=black:shortest=1[grid]", graph)
        self.assertIn("[grid]pad=1280:720:(ow-iw)/2:(oh-ih)/2:color=black[v]", graph)
        self.assertTrue(graph.endswith("[v]"))

    def test_grid_three_and_five_inputs(self):
        spec = layout_compositor.LayoutSpec(kind="grid", width=1280, height=720, fps=30)
        graph3 = layout_compositor.build_filtergraph(spec, 3, [])
        self.assertIn("xstack=inputs=3:layout=0_0|640_0|0_360", graph3)
        graph5 = layout_compositor.build_filtergraph(spec, 5, [])
        self.assertIn("xstack=inputs=5:layout=0_0|426_0|852_0|0_360|426_360", graph5)
        self.assertIn("[grid]pad=1280:720:(ow-iw)/2:(oh-ih)/2:color=black[v]", graph5)

    def test_hstack_and_vstack(self):
        spec = layout_compositor.LayoutSpec(kind="hstack", width=1280, height=720, fps=30)
        graph = layout_compositor.build_filtergraph(spec, 3, [])
        self.assertIn("scale=426:720", graph)
        self.assertIn("xstack=inputs=3:layout=0_0|426_0|852_0", graph)
        spec = layout_compositor.LayoutSpec(kind="vstack", width=1280, height=720, fps=30)
        graph = layout_compositor.build_filtergraph(spec, 2, [])
        self.assertIn("scale=1280:360", graph)
        self.assertIn("xstack=inputs=2:layout=0_0|0_360", graph)

    def test_pip(self):
        spec = layout_compositor.LayoutSpec(
            kind="pip", width=1280, height=720, fps=30, pip_width=0.25,
            pip_position="bottom-right", margin=16,
        )
        graph = layout_compositor.build_filtergraph(spec, 2, [])
        self.assertIn("[0:v]fps=30,scale=1280:720:force_original_aspect_ratio=decrease,"
                      "pad=1280:720:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1[base]", graph)
        self.assertIn("[1:v]fps=30,scale=320:180:force_original_aspect_ratio=decrease,"
                      "pad=320:180:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1[pip]", graph)
        self.assertIn("[base][pip]overlay=944:524[v]", graph)
        top_left = layout_compositor.LayoutSpec(
            kind="pip", width=1280, height=720, fps=30, pip_width=0.25,
            pip_position="top-left", margin=16,
        )
        self.assertIn("[base][pip]overlay=16:16[v]",
                      layout_compositor.build_filtergraph(top_left, 2, []))

    def test_pip_validation(self):
        cases = [
            ("pip", 3, "top-left", 0.25, 16),
            ("pip", 1, "top-left", 0.25, 16),
            ("pip", 2, "middle", 0.25, 16),
            ("pip", 2, "top-left", 0.05, 16),
            ("pip", 2, "top-left", 0.95, 16),
            ("pip", 2, "top-left", 0.25, -1),
            ("pip", 2, "top-left", 0.25, 2000),
        ]
        for kind, inputs, position, width, margin in cases:
            with self.subTest(position=position, width=width, margin=margin, inputs=inputs):
                spec = layout_compositor.LayoutSpec(
                    kind=kind, width=1280, height=720, fps=30,
                    pip_position=position, pip_width=width, margin=margin,
                )
                with self.assertRaises(layout_compositor.LayoutError):
                    layout_compositor.build_filtergraph(spec, inputs, [])

    def test_switch_schedule_overlays_in_time_order(self):
        spec = layout_compositor.LayoutSpec(kind="switch", width=1280, height=720, fps=30)
        entries = layout_compositor.parse_switches(["2:5000-9000", "1:0-5000"], 3)
        graph = layout_compositor.build_filtergraph(spec, 3, entries)
        self.assertIn("[0:v]fps=30,scale=1280:720", graph)
        self.assertIn("[base]", graph)
        self.assertIn("[1:v]fps=30,scale=1280:720:force_original_aspect_ratio=decrease,"
                      "pad=1280:720:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1[sw1]", graph)
        self.assertIn("[2:v]fps=30,scale=1280:720", graph)
        self.assertIn("[base][sw1]overlay=0:0:enable='between(t,0,5)'[o1]", graph)
        self.assertIn("[o1][sw2]overlay=0:0:enable='between(t,5,9)'[v]", graph)
        self.assertIn("between(t,0,0.5)", layout_compositor.build_filtergraph(
            spec, 2, layout_compositor.parse_switches(["1:0-500"], 2)
        ))

    def test_input_count_and_kind_validation(self):
        spec = layout_compositor.LayoutSpec(kind="grid", width=1280, height=720, fps=30)
        for inputs in (1, 10):
            with self.subTest(inputs=inputs):
                with self.assertRaises(layout_compositor.LayoutError):
                    layout_compositor.build_filtergraph(spec, inputs, [])

    def test_odd_cell_sizes_round_even(self):
        spec = layout_compositor.LayoutSpec(kind="grid", width=1000, height=562, fps=30)
        graph = layout_compositor.build_filtergraph(spec, 3, [])
        self.assertIn("scale=500:280", graph)
        self.assertIn("xstack=inputs=3:layout=0_0|500_0|0_280", graph)
        self.assertIn("[grid]pad=1000:562:(ow-iw)/2:(oh-ih)/2:color=black[v]", graph)


class CommandTests(unittest.TestCase):
    def cfg(self, **overrides):
        values = dict(
            stream_key="live/mix",
            inputs=["rtmp://a/live/one", "srt://b:6000"],
            layout="grid",
        )
        values.update(overrides)
        return layout_compositor.Config(**values)

    def test_command_rtmp_grid(self):
        cfg = self.cfg(protocol="rtmp", rtmp_url="rtmp://127.0.0.1:1935", token="s3cret")
        command = layout_compositor.build_ffmpeg_command(cfg)
        joined = " ".join(command)
        self.assertEqual(command[0], "ffmpeg")
        self.assertIn("-i rtmp://a/live/one -i srt://b:6000", joined)
        self.assertIn("-filter_complex", command)
        self.assertEqual(command[command.index("-filter_complex") + 1],
                         layout_compositor.build_filtergraph(cfg.layout_spec(), 2, []))
        self.assertIn("[v]", command)
        self.assertIn("0:a:0?", command)
        self.assertIn("libx264", command)
        self.assertIn("aac", command)
        self.assertNotIn("libopus", command)
        self.assertEqual(
            command[-3:], ["-f", "flv", "rtmp://127.0.0.1:1935/live/mix?token=s3cret"]
        )
        self.assertIn("-g 60", joined)

    def test_command_whip_and_audio_input(self):
        cfg = self.cfg(
            protocol="whip", whip_url="https://h:8443/webrtc/whip", token="",
            inputs=["a", "b"], fps=25, audio_input=1,
        )
        command = layout_compositor.build_ffmpeg_command(cfg)
        self.assertIn("libopus", command)
        self.assertIn("fps=25", command[command.index("-filter_complex") + 1])
        self.assertIn("-g 50", " ".join(command))
        self.assertIn("1:a:0?", command)
        self.assertEqual(
            command[-3:], ["-f", "whip", "https://h:8443/webrtc/whip/live/mix"]
        )

    def test_audio_input_validation(self):
        with self.assertRaises(layout_compositor.LayoutError):
            layout_compositor.build_ffmpeg_command(self.cfg(audio_input=2))


class CliTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.ffmpeg = write_script(self.tmp.name, "ffmpeg", FAKE_FFMPEG)
        self.log = os.path.join(self.tmp.name, "ffmpeg.json")

    def run_cli(self, *args, env=None):
        merged = os.environ.copy()
        merged["FAKE_FFMPEG_LOG"] = self.log
        if env:
            merged.update(env)
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            capture_output=True,
            text=True,
            env=merged,
        )

    def base_args(self):
        return [
            "--stream-key", "live/mix",
            "--input", "rtmp://a/live/one",
            "--input", "srt://b:6000",
            "--whip-url", "http://127.0.0.1:8443/webrtc/whip",
            "--token", "topsecret",
            "--ffmpeg", self.ffmpeg,
        ]

    def test_dry_run(self):
        result = self.run_cli(*self.base_args(), "--dry-run", "--layout", "pip")
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertTrue(plan["dry_run"])
        self.assertEqual(plan["layout"], "pip")
        self.assertEqual(plan["inputs"], 2)
        self.assertEqual(plan["output_url"], "http://127.0.0.1:8443/webrtc/whip/live/mix?token=***")
        self.assertIn("[base][pip]overlay", " ".join(plan["command"]))
        self.assertNotIn("topsecret", result.stdout)
        self.assertFalse(os.path.exists(self.log))

    def test_run_switch(self):
        result = self.run_cli(
            *self.base_args(),
            "--layout", "switch", "--switch", "1:0-2000",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        stats = json.loads(result.stdout)
        self.assertEqual(stats["layout"], "switch")
        self.assertNotIn("topsecret", result.stdout)
        with open(self.log, encoding="utf-8") as handle:
            argv = json.load(handle)["argv"]
        graph = argv[argv.index("-filter_complex") + 1]
        self.assertIn("between(t,0,2)", graph)
        self.assertEqual(argv[-1], "http://127.0.0.1:8443/webrtc/whip/live/mix?token=topsecret")

    def test_invalid_options_exit_2(self):
        cases = [
            (["--stream-key", "live/mix", "--input", "a", "--input", "b",
              "--whip-url", "http://h/webrtc/whip", "--layout", "switch"], "switch"),
            (["--stream-key", "live/mix", "--input", "a",
              "--whip-url", "http://h/webrtc/whip"], "at least 2"),
            (["--stream-key", "live/mix", "--input", "a", "--input", "b",
              "--whip-url", "http://h/webrtc/whip", "--layout", "pip",
              "--pip-position", "center"], "pip-position"),
            (["--stream-key", "live/mix", "--input", "a", "--input", "b",
              "--rtmp-url", "rtmp://h"], "whip-url"),
            (["--stream-key", "live/mix", "--input", "a", "--input", "b",
              "--whip-url", "http://h/webrtc/whip", "--size", "1281x720"], "size"),
        ]
        for args, needle in cases:
            with self.subTest(needle=needle):
                result = self.run_cli(*args, "--ffmpeg", self.ffmpeg)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(needle, result.stderr)
                self.assertFalse(os.path.exists(self.log))

    def test_ffmpeg_failure_exit_1(self):
        result = self.run_cli(
            *self.base_args(),
            env={"FAKE_FFMPEG_EXIT": "1", "FAKE_FFMPEG_STDERR": "boom: bad input"},
        )
        self.assertEqual(result.returncode, 1)
        self.assertIn("boom", result.stderr)


if __name__ == "__main__":
    unittest.main()
