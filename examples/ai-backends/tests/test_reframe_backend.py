"""Self-tests for examples/ai-backends/reframe/reframe_backend.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests cover the pure crop/filter math, the model reply parser, the
ffmpeg/ffprobe command lines against fake executable scripts, and the full
CLI against a fake OpenAI-compatible server.
"""

from __future__ import annotations

import json
import os
import pathlib
import stat
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
REFRAME_DIR = EXAMPLES_DIR / "reframe"
sys.path.insert(0, str(REFRAME_DIR))

import reframe_backend  # noqa: E402

SCRIPT = REFRAME_DIR / "reframe_backend.py"
FAKE_JPEG = b"\xff\xd8\xff\xe0\x00\x10JFIF-fake-jpeg"


def write_script(directory: str, name: str, body: str) -> str:
    path = os.path.join(directory, name)
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(f"#!{sys.executable}\n{body}\n")
    os.chmod(path, os.stat(path).st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    return path


class _FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeModelServer:
    """Local OpenAI-compatible /chat/completions server that records requests."""

    def __init__(self, respond):
        self.requests = []
        self._respond = respond
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, format, *args):  # noqa: A002 - stdlib signature
                pass

            def do_POST(self):  # noqa: N802 - stdlib naming
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                record = {
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "content_type": self.headers.get("Content-Type"),
                    "body": raw,
                }
                outer.requests.append(record)
                status, payload = outer._respond(record)
                if isinstance(payload, (dict, list)):
                    payload = json.dumps(payload).encode("utf-8")
                elif isinstance(payload, str):
                    payload = payload.encode("utf-8")
                try:
                    self.send_response(status)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(payload)))
                    self.send_header("Connection", "close")
                    self.end_headers()
                    self.wfile.write(payload)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        self._server = _FakeServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(
            target=self._server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )

    @property
    def base_url(self) -> str:
        return f"http://127.0.0.1:{self._server.server_address[1]}"

    def __enter__(self):
        self._thread.start()
        return self

    def __exit__(self, *exc):
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=2)


def chat_reply(content: str) -> dict:
    return {"choices": [{"message": {"role": "assistant", "content": content}}]}


class ParseTests(unittest.TestCase):
    def test_parse_aspect(self):
        self.assertEqual(reframe_backend.parse_aspect("9:16"), (9, 16))
        self.assertEqual(reframe_backend.parse_aspect(" 16 : 9 "), (16, 9))
        for bad in ("9", "9:16:1", "0:16", "a:b", "-9:16", "101:16", ""):
            with self.subTest(value=bad):
                with self.assertRaises(ValueError):
                    reframe_backend.parse_aspect(bad)

    def test_parse_scale(self):
        self.assertEqual(reframe_backend.parse_scale("1080x1920"), (1080, 1920))
        self.assertEqual(reframe_backend.parse_scale("720X1280"), (720, 1280))
        for bad in ("1080", "1080x", "1081x1920", "1080x1921", "0x0", "axb"):
            with self.subTest(value=bad):
                with self.assertRaises(ValueError):
                    reframe_backend.parse_scale(bad)

    def test_default_output_size(self):
        self.assertEqual(reframe_backend.default_output_size((9, 16)), (1080, 1920))
        self.assertEqual(reframe_backend.default_output_size((16, 9)), (1920, 1080))
        self.assertEqual(reframe_backend.default_output_size((1, 1)), (1080, 1080))
        self.assertEqual(reframe_backend.default_output_size((4, 5)), (1536, 1920))
        self.assertEqual(reframe_backend.default_output_size((3, 4)), (1440, 1920))
        width, height = reframe_backend.default_output_size((21, 9))
        self.assertEqual(width, 1920)
        self.assertEqual(height % 2, 0)
        self.assertEqual(height, 822)


class CropTests(unittest.TestCase):
    def test_landscape_to_vertical_centered(self):
        crop = reframe_backend.compute_crop(1920, 1080, (9, 16), 0.5, 0.5)
        self.assertEqual(crop.as_dict(), {"width": 608, "height": 1080, "x": 656, "y": 0})

    def test_focus_clamped_to_edges(self):
        left = reframe_backend.compute_crop(1920, 1080, (9, 16), 0.0, 0.5)
        self.assertEqual(left.as_dict(), {"width": 608, "height": 1080, "x": 0, "y": 0})
        right = reframe_backend.compute_crop(1920, 1080, (9, 16), 1.0, 0.5)
        self.assertEqual(right.as_dict(), {"width": 608, "height": 1080, "x": 1312, "y": 0})

    def test_focus_tracks_subject(self):
        crop = reframe_backend.compute_crop(1920, 1080, (9, 16), 0.25, 0.5)
        # 0.25 * 1920 = 480, minus half of 608 = 176.
        self.assertEqual(crop.x, 176)
        self.assertEqual(crop.width % 2, 0)

    def test_odd_crop_width_is_even(self):
        crop = reframe_backend.compute_crop(1280, 720, (9, 16), 0.5, 0.5)
        self.assertEqual(crop.width, 404)
        self.assertEqual(crop.height, 720)
        self.assertEqual(crop.x, 438)

    def test_square_from_landscape(self):
        crop = reframe_backend.compute_crop(1920, 1080, (1, 1), 0.5, 0.5)
        self.assertEqual(crop.as_dict(), {"width": 1080, "height": 1080, "x": 420, "y": 0})

    def test_vertical_to_landscape_crops_height(self):
        crop = reframe_backend.compute_crop(1080, 1920, (16, 9), 0.5, 0.5)
        self.assertEqual(crop.as_dict(), {"width": 1080, "height": 608, "x": 0, "y": 656})
        top = reframe_backend.compute_crop(1080, 1920, (16, 9), 0.5, 0.0)
        self.assertEqual(top.y, 0)
        bottom = reframe_backend.compute_crop(1080, 1920, (16, 9), 0.5, 1.0)
        self.assertEqual(bottom.y, 1312)

    def test_same_aspect_is_full_frame(self):
        crop = reframe_backend.compute_crop(1080, 1920, (9, 16), 0.2, 0.8)
        self.assertEqual(crop.as_dict(), {"width": 1080, "height": 1920, "x": 0, "y": 0})

    def test_invalid_inputs(self):
        with self.assertRaises(ValueError):
            reframe_backend.compute_crop(0, 1080, (9, 16))
        with self.assertRaises(ValueError):
            reframe_backend.compute_crop(1920, 1080, (0, 16))
        with self.assertRaises(ValueError):
            reframe_backend.compute_crop(1920, 1080, (9, 16), 1.5, 0.5)
        with self.assertRaises(ValueError):
            reframe_backend.compute_crop(1920, 1080, (9, 16), 0.5, -0.1)

    def test_build_filter(self):
        crop = reframe_backend.Crop(width=608, height=1080, x=656, y=0)
        self.assertEqual(
            reframe_backend.build_filter(crop, 1080, 1920),
            "crop=w=608:h=1080:x=656:y=0,scale=w=1080:h=1920:flags=lanczos,setsar=1",
        )


class ModelReplyTests(unittest.TestCase):
    def test_plain_and_fenced_json(self):
        self.assertEqual(reframe_backend.parse_focus_reply('{"focus_x":0.25,"focus_y":0.75,"confidence":0.8}'), (0.25, 0.75, 0.8))
        fenced = '```json\n{"focus_x": 0.2, "confidence": 0.5}\n```'
        self.assertEqual(reframe_backend.parse_focus_reply(fenced), (0.2, 0.5, 0.5))
        prose = 'Here is the result: {"focus_x": "0.4"} done'
        self.assertEqual(reframe_backend.parse_focus_reply(prose), (0.4, 0.5, 0.0))

    def test_clamps_and_defaults(self):
        self.assertEqual(reframe_backend.parse_focus_reply('{"focus_x":-1,"focus_y":2,"confidence":5}'), (0.0, 1.0, 1.0))
        self.assertEqual(reframe_backend.parse_focus_reply('{"focus_x":0.5,"confidence":null}'), (0.5, 0.5, 0.0))

    def test_rejects_invalid_replies(self):
        cases = [
            ("not json", "not a JSON object"),
            ("[1,2]", "must be a JSON object"),
            ('{"focus_y":0.5}', "missing focus_x"),
            ('{"focus_x":"left"}', "focus_x must be a number"),
            ('{"focus_x":true}', "focus_x must be a number"),
            ('{"focus_x":null}', "focus_x must be a number"),
            ('{"focus_x":0.5,"confidence":"high"}', "confidence must be a number"),
        ]
        for content, fragment in cases:
            with self.subTest(content=content):
                with self.assertRaisesRegex(ValueError, fragment):
                    reframe_backend.parse_focus_reply(content)

    def test_nan_rejected(self):
        with self.assertRaisesRegex(ValueError, "finite"):
            reframe_backend.parse_focus_reply('{"focus_x":NaN}')

    def test_sample_positions(self):
        self.assertEqual(reframe_backend.sample_positions(0, 3), [0.0])
        self.assertEqual(reframe_backend.sample_positions(9.0, 3), [1.5, 4.5, 7.5])
        with self.assertRaises(ValueError):
            reframe_backend.sample_positions(9.0, 0)

    def test_build_model_payload(self):
        payload = reframe_backend.build_model_payload("vision-1", "find the subject", [FAKE_JPEG, FAKE_JPEG])
        self.assertEqual(payload["model"], "vision-1")
        self.assertEqual(payload["temperature"], 0)
        self.assertEqual(payload["max_tokens"], reframe_backend.DEFAULT_MODEL_MAX_TOKENS)
        content = payload["messages"][0]["content"]
        self.assertEqual(content[0], {"type": "text", "text": "find the subject"})
        self.assertEqual(content[1]["type"], "image_url")
        self.assertTrue(content[1]["image_url"]["url"].startswith("data:image/jpeg;base64,"))
        self.assertEqual(len(content), 3)


class FakeToolTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def fake_ffprobe(self, payload, code=0, stderr="") -> str:
        body = (
            "import json, sys\n"
            f"sys.stderr.write({stderr!r})\n"
            f"print({json.dumps(payload)!r})\n"
            f"sys.exit({code})\n"
        )
        return write_script(self.tmp.name, "ffprobe", body)

    def test_probe_media(self):
        ffprobe = self.fake_ffprobe(
            {"streams": [{"width": 1920, "height": 1080}], "format": {"duration": "42.5"}}
        )
        info = reframe_backend.probe_media(ffprobe, "input.mp4")
        self.assertEqual((info.width, info.height, info.duration), (1920, 1080, 42.5))

    def test_probe_media_errors(self):
        bad_json = write_script(self.tmp.name, "ffprobe_bad", "print('not json')\n")
        with self.assertRaisesRegex(reframe_backend.ReframeError, "invalid JSON"):
            reframe_backend.probe_media(bad_json, "input.mp4")
        no_stream = self.fake_ffprobe({"streams": [], "format": {"duration": "1"}})
        with self.assertRaisesRegex(reframe_backend.ReframeError, "no video stream"):
            reframe_backend.probe_media(no_stream, "input.mp4")
        failing = self.fake_ffprobe({}, code=1, stderr="input.mp4: No such file\n")
        with self.assertRaisesRegex(reframe_backend.ReframeError, "ffprobe failed with code 1"):
            reframe_backend.probe_media(failing, "input.mp4")
        with self.assertRaisesRegex(reframe_backend.ReframeError, "failed to start"):
            reframe_backend.probe_media(os.path.join(self.tmp.name, "missing"), "input.mp4")

    def test_probe_media_missing_duration(self):
        ffprobe = self.fake_ffprobe({"streams": [{"width": 640, "height": 360}]})
        info = reframe_backend.probe_media(ffprobe, "input.mp4")
        self.assertEqual((info.width, info.height, info.duration), (640, 360, 0.0))

    def test_extract_frame(self):
        ffmpeg = write_script(
            self.tmp.name,
            "ffmpeg_frame",
            "import sys\n"
            "sys.stdout.buffer.write(bytes.fromhex('ffd8ffe000104a464946'))\n",
        )
        data = reframe_backend.extract_frame(ffmpeg, "input.mp4", 3.25)
        self.assertTrue(data.startswith(b"\xff\xd8"))
        command = reframe_backend.build_frame_command(ffmpeg, "input.mp4", 3.25)
        self.assertIn("-ss", command)
        self.assertEqual(command[command.index("-ss") + 1], "3.250")
        self.assertEqual(command[command.index("-frames:v") + 1], "1")
        self.assertEqual(command[-1], "pipe:1")

    def test_extract_frame_errors(self):
        empty = write_script(self.tmp.name, "ffmpeg_empty", "pass\n")
        with self.assertRaisesRegex(reframe_backend.ReframeError, "no data"):
            reframe_backend.extract_frame(empty, "input.mp4", 0.0)
        not_jpeg = write_script(self.tmp.name, "ffmpeg_png", "import sys\nsys.stdout.buffer.write(b'PNGDATA')\n")
        with self.assertRaisesRegex(reframe_backend.ReframeError, "JPEG"):
            reframe_backend.extract_frame(not_jpeg, "input.mp4", 0.0)
        failing = write_script(
            self.tmp.name, "ffmpeg_fail", "import sys\nsys.stderr.write('boom\\n')\nsys.exit(3)\n"
        )
        with self.assertRaisesRegex(reframe_backend.ReframeError, "code 3: boom"):
            reframe_backend.extract_frame(failing, "input.mp4", 0.0)
        slow = write_script(self.tmp.name, "ffmpeg_slow", "import time\ntime.sleep(2)\n")
        with self.assertRaisesRegex(reframe_backend.ReframeError, "timed out"):
            reframe_backend.extract_frame(slow, "input.mp4", 0.0, timeout=0.2)

    def test_build_ffmpeg_command(self):
        cfg = reframe_backend.Config(input_path="in.mp4", output_path="out.mp4", crf=20, preset="fast")
        command = reframe_backend.build_ffmpeg_command(cfg, "crop=w=608:h=1080:x=656:y=0,scale=w=1080:h=1920")
        self.assertEqual(command[0], "ffmpeg")
        self.assertEqual(command[command.index("-i") + 1], "in.mp4")
        self.assertEqual(command[command.index("-vf") + 1], "crop=w=608:h=1080:x=656:y=0,scale=w=1080:h=1920")
        self.assertEqual(command[command.index("-crf") + 1], "20")
        self.assertEqual(command[command.index("-preset") + 1], "fast")
        self.assertEqual(command[command.index("-pix_fmt") + 1], "yuv420p")
        self.assertIn("0:a?", command)
        self.assertEqual(command[-1], "out.mp4")


class ModelCallTests(unittest.TestCase):
    def make_config(self, url: str, **overrides) -> reframe_backend.Config:
        cfg = reframe_backend.Config(
            input_path="in.mp4",
            output_path="out.mp4",
            model_focus=True,
            model_url=url,
            model_api_key="sk-test",
            model="vision-1",
            model_timeout=2.0,
        )
        for name, value in overrides.items():
            setattr(cfg, name, value)
        return cfg

    def test_call_model_roundtrip(self):
        def respond(record):
            return 200, chat_reply('{"focus_x":0.3,"focus_y":0.6,"confidence":0.7}')

        with FakeModelServer(respond) as server:
            cfg = self.make_config(server.base_url + "/v1")
            result = reframe_backend.call_model(cfg, [FAKE_JPEG])
            self.assertEqual(result, (0.3, 0.6, 0.7))
            request = server.requests[0]
            self.assertEqual(request["path"], "/v1/chat/completions")
            self.assertEqual(request["authorization"], "Bearer sk-test")
            body = json.loads(request["body"])
            self.assertEqual(body["model"], "vision-1")
            self.assertEqual(body["messages"][0]["content"][1]["type"], "image_url")

    def test_call_model_errors(self):
        def server_error(record):
            return 500, {"error": "boom"}

        with FakeModelServer(server_error) as server:
            with self.assertRaisesRegex(reframe_backend.ReframeError, "HTTP 500"):
                reframe_backend.call_model(self.make_config(server.base_url), [FAKE_JPEG])

        def invalid_json(record):
            return 200, "not json"

        with FakeModelServer(invalid_json) as server:
            with self.assertRaisesRegex(reframe_backend.ReframeError, "invalid JSON"):
                reframe_backend.call_model(self.make_config(server.base_url), [FAKE_JPEG])

        def no_choices(record):
            return 200, {"choices": []}

        with FakeModelServer(no_choices) as server:
            with self.assertRaisesRegex(reframe_backend.ReframeError, "no choices"):
                reframe_backend.call_model(self.make_config(server.base_url), [FAKE_JPEG])

        def bad_content(record):
            return 200, chat_reply("I cannot help with that")

        with FakeModelServer(bad_content) as server:
            with self.assertRaisesRegex(reframe_backend.ReframeError, "invalid model reply"):
                reframe_backend.call_model(self.make_config(server.base_url), [FAKE_JPEG])

        def slow(record):
            time.sleep(1.0)
            return 200, chat_reply('{"focus_x":0.5}')

        with FakeModelServer(slow) as server:
            with self.assertRaisesRegex(reframe_backend.ReframeError, "timed out"):
                reframe_backend.call_model(self.make_config(server.base_url, model_timeout=0.2), [FAKE_JPEG])

        with self.assertRaisesRegex(reframe_backend.ReframeError, "request failed"):
            reframe_backend.call_model(self.make_config("http://127.0.0.1:1"), [FAKE_JPEG])


class CliTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def run_cli(self, *args, env=None):
        full_env = {"PATH": os.environ.get("PATH", "")}
        full_env.update(env or {})
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            env=full_env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=20,
        )

    def test_dry_run_with_fixed_focus(self):
        result = self.run_cli(
            "--input", "in.mp4", "--output", "out.mp4",
            "--width", "1920", "--height", "1080",
            "--focus-x", "0.25", "--dry-run",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertTrue(plan["dry_run"])
        self.assertEqual(plan["aspect"], "9:16")
        self.assertEqual(plan["crop"], {"width": 608, "height": 1080, "x": 176, "y": 0})
        self.assertEqual(plan["scale"], {"width": 1080, "height": 1920})
        self.assertEqual(plan["focus"], {"x": 0.25, "y": 0.5, "source": "fixed", "confidence": None})
        self.assertEqual(plan["frames_sampled"], [])
        self.assertEqual(plan["command"][-1], "out.mp4")
        self.assertIn("-vf", plan["command"])

    def test_dry_run_centered_without_focus(self):
        result = self.run_cli(
            "--input", "in.mp4", "--output", "out.mp4",
            "--width", "1920", "--height", "1080", "--dry-run",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertEqual(plan["focus"]["source"], "center")
        self.assertEqual(plan["crop"]["x"], 656)

    def test_dry_run_custom_aspect_and_scale(self):
        result = self.run_cli(
            "--input", "in.mp4", "--output", "out.mp4",
            "--width", "1080", "--height", "1920",
            "--aspect", "16:9", "--focus-y", "0.0", "--scale", "1280x720", "--dry-run",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertEqual(plan["aspect"], "16:9")
        self.assertEqual(plan["crop"], {"width": 1080, "height": 608, "x": 0, "y": 0})
        self.assertEqual(plan["scale"], {"width": 1280, "height": 720})
        self.assertIn("scale=w=1280:h=720", plan["filter"])

    def test_dry_run_probes_source(self):
        ffprobe = write_script(
            self.tmp.name,
            "ffprobe",
            "import json\nprint(json.dumps({'streams':[{'width':1280,'height':720}],'format':{'duration':'10'}}))\n",
        )
        result = self.run_cli(
            "--input", "in.mp4", "--output", "out.mp4",
            "--ffprobe", ffprobe, "--focus-x", "0.5", "--dry-run",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertEqual(plan["source"], {"width": 1280, "height": 720, "duration": 10.0})
        self.assertEqual(plan["crop"], {"width": 404, "height": 720, "x": 438, "y": 0})

    def test_model_focus_end_to_end(self):
        ffmpeg = write_script(
            self.tmp.name,
            "ffmpeg",
            "import os, sys\n"
            "args = sys.argv[1:]\n"
            "log = os.environ.get('FAKE_FFMPEG_LOG')\n"
            "if log:\n"
            "    with open(log, 'a') as handle:\n"
            "        handle.write(' '.join(args) + '\\n')\n"
            "if '-frames:v' in args:\n"
            "    sys.stdout.buffer.write(bytes.fromhex('ffd8ffe000104a464946'))\n"
            "else:\n"
            "    with open(args[-1], 'wb') as handle:\n"
            "        handle.write(b'encoded')\n",
        )
        ffprobe = write_script(
            self.tmp.name,
            "ffprobe",
            "import json\nprint(json.dumps({'streams':[{'width':1280,'height':720}],'format':{'duration':'9'}}))\n",
        )

        def respond(record):
            return 200, chat_reply('```json\n{"focus_x": 0.2, "confidence": 0.9}\n```')

        log = os.path.join(self.tmp.name, "ffmpeg.log")
        output = os.path.join(self.tmp.name, "vertical.mp4")
        with FakeModelServer(respond) as server:
            result = self.run_cli(
                "--input", "in.mp4", "--output", output,
                "--ffmpeg", ffmpeg, "--ffprobe", ffprobe,
                "--model-focus", "--model-url", server.base_url + "/v1",
                "--model", "vision-1", "--frames", "3",
                env={"FAKE_FFMPEG_LOG": log, "OPENAI_API_KEY": "sk-cli"},
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(len(server.requests), 1)
            request = server.requests[0]
            self.assertEqual(request["authorization"], "Bearer sk-cli")
            body = json.loads(request["body"])
            self.assertEqual(body["model"], "vision-1")
            content = body["messages"][0]["content"]
            self.assertEqual(content[0]["type"], "text")
            self.assertEqual(len(content), 4)  # prompt + 3 frames
        plan = json.loads(result.stdout)
        self.assertFalse(plan["dry_run"])
        self.assertEqual(plan["focus"]["source"], "model")
        self.assertEqual(plan["focus"]["x"], 0.2)
        self.assertEqual(plan["focus"]["confidence"], 0.9)
        self.assertEqual(plan["frames_sampled"], [1.5, 4.5, 7.5])
        # 0.2 * 1280 = 256, minus half of 404 = 54.
        self.assertEqual(plan["crop"], {"width": 404, "height": 720, "x": 54, "y": 0})
        with open(output, "rb") as handle:
            self.assertEqual(handle.read(), b"encoded")
        with open(log, encoding="utf-8") as handle:
            lines = handle.read().splitlines()
        self.assertEqual(len(lines), 4)  # 3 frame extractions + 1 encode
        self.assertIn("-ss 1.500", lines[0])
        self.assertIn("-ss 4.500", lines[1])
        self.assertIn("-ss 7.500", lines[2])
        self.assertIn("-vf crop=w=404:h=720:x=54:y=0,scale=w=1080:h=1920:flags=lanczos,setsar=1", lines[3])

    def test_encode_failure_reports_error(self):
        ffmpeg = write_script(
            self.tmp.name, "ffmpeg_fail", "import sys\nsys.stderr.write('encoder exploded\\n')\nsys.exit(1)\n"
        )
        result = self.run_cli(
            "--input", "in.mp4", "--output", "out.mp4",
            "--width", "1920", "--height", "1080", "--focus-x", "0.5",
            "--ffmpeg", ffmpeg,
        )
        self.assertEqual(result.returncode, 1)
        self.assertIn("ffmpeg failed with code 1: encoder exploded", result.stderr.decode("utf-8"))

    def test_model_focus_requires_url(self):
        result = self.run_cli(
            "--input", "in.mp4", "--output", "out.mp4",
            "--width", "1920", "--height", "1080", "--model-focus",
        )
        self.assertEqual(result.returncode, 1)
        self.assertIn("model focus requires", result.stderr.decode("utf-8"))

    def test_invalid_arguments(self):
        cases = [
            ("--input", "in.mp4", "--output", "out.mp4", "--aspect", "9"),
            ("--input", "in.mp4", "--output", "out.mp4", "--focus-x", "1.5"),
            ("--input", "in.mp4", "--output", "out.mp4", "--scale", "1080x1921"),
            ("--input", "in.mp4", "--output", "out.mp4", "--frames", "99"),
            ("--input", "in.mp4", "--output", "out.mp4", "--crf", "99"),
            ("--input", "in.mp4", "--output", "out.mp4", "--sample-at", "1,x"),
        ]
        for args in cases:
            with self.subTest(args=args):
                result = self.run_cli(*args, "--dry-run")
                self.assertEqual(result.returncode, 2)

    def test_sample_at_override(self):
        result = self.run_cli(
            "--input", "in.mp4", "--output", "out.mp4",
            "--width", "1920", "--height", "1080", "--focus-x", "0.5",
            "--sample-at", "1,2", "--dry-run",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertEqual(plan["frames_sampled"], [])


if __name__ == "__main__":
    unittest.main()
