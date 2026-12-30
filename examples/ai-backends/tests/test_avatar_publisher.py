"""Self-tests for examples/ai-backends/avatar/avatar_publisher.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests cover script parsing, WAV assembly, the TTS request contract
against a fake dub backend, the ffmpeg command builder for WHIP and RTMP
outputs, and the CLI against a fake ffmpeg executable.
"""

from __future__ import annotations

import io
import json
import os
import pathlib
import stat
import subprocess
import sys
import tempfile
import threading
import unittest
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
AVATAR_DIR = EXAMPLES_DIR / "avatar"
sys.path.insert(0, str(AVATAR_DIR))

import avatar_publisher  # noqa: E402

SCRIPT = AVATAR_DIR / "avatar_publisher.py"

FAKE_FFMPEG = """import json, os, sys
argv = sys.argv[1:]
inputs = {}
for index, arg in enumerate(argv):
    if arg == "-i" and index + 1 < len(argv):
        value = argv[index + 1]
        inputs[value] = os.path.exists(value)
log = os.environ.get("FAKE_FFMPEG_LOG")
if log:
    with open(log, "w", encoding="utf-8") as handle:
        json.dump({"argv": argv, "inputs": inputs}, handle)
message = os.environ.get("FAKE_FFMPEG_STDERR", "")
if message:
    sys.stderr.write(message + "\\n")
sys.exit(int(os.environ.get("FAKE_FFMPEG_EXIT", "0")))
"""


def make_wav(frames: bytes, sample_rate: int = 16000, channels: int = 1, width: int = 2) -> bytes:
    buf = io.BytesIO()
    with wave.open(buf, "wb") as handle:
        handle.setnchannels(channels)
        handle.setsampwidth(width)
        handle.setframerate(sample_rate)
        handle.writeframes(frames)
    return buf.getvalue()


def write_script(directory: str, name: str, body: str) -> str:
    path = os.path.join(directory, name)
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(f"#!{sys.executable}\n{body}\n")
    os.chmod(path, os.stat(path).st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    return path


class _FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeTtsServer:
    """Local dub-backend stand-in serving POST /dub."""

    def __init__(self, respond=None):
        self.requests = []
        self._respond = respond or (lambda body: (200, make_wav(b"\x01\x00" * 800)))
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, format, *args):  # noqa: A002 - stdlib signature
                pass

            def do_POST(self):  # noqa: N802 - stdlib naming
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                try:
                    body = json.loads(raw.decode("utf-8")) if raw else None
                except ValueError:
                    body = None
                outer.requests.append({
                    "path": self.path,
                    "content_type": self.headers.get("Content-Type"),
                    "body": body,
                })
                status, payload = outer._respond(body)
                if isinstance(payload, str):
                    payload = payload.encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "audio/wav")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        self.server = _FakeServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    @property
    def url(self) -> str:
        host, port = self.server.server_address[:2]
        return f"http://{host}:{port}"

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class ScriptTests(unittest.TestCase):
    def test_parse_plain_text(self):
        lines = avatar_publisher.parse_script(" Hello there \n\n  Second line\n", 500)
        self.assertEqual([line.text for line in lines], ["Hello there", "Second line"])
        self.assertEqual([line.pause_ms for line in lines], [500, 500])
        self.assertEqual([line.voice for line in lines], ["", ""])

    def test_parse_json_lines(self):
        document = json.dumps({
            "lines": [
                "Plain line",
                {"text": "Voice line", "voice": "narrator", "pause_ms": 250},
            ]
        })
        lines = avatar_publisher.parse_script(document, 500)
        self.assertEqual([line.text for line in lines], ["Plain line", "Voice line"])
        self.assertEqual([line.voice for line in lines], ["", "narrator"])
        self.assertEqual([line.pause_ms for line in lines], [500, 250])

    def test_rejects_invalid_documents(self):
        cases = [
            "{not json",
            "   ",
            json.dumps({}),
            json.dumps({"lines": []}),
            json.dumps({"lines": base64_lines(201)}),
            json.dumps({"lines": [{"text": "   "}]}),
            json.dumps({"lines": [{"text": "x" * (avatar_publisher.MAX_TEXT_BYTES + 1)}]}),
            json.dumps({"lines": [{"text": "ok", "pause_ms": -1}]}),
            json.dumps({"lines": [{"text": "ok", "pause_ms": avatar_publisher.MAX_PAUSE_MS + 1}]}),
            json.dumps({"lines": [{"text": "ok", "extra": 1}]}),
            json.dumps({"lines": [123]}),
            json.dumps({"lines": "nope"}),
        ]
        for document in cases:
            with self.subTest(document=document[:60]):
                with self.assertRaises(avatar_publisher.AvatarError):
                    avatar_publisher.parse_script(document, 500)


def base64_lines(count: int):
    return [{"text": f"line {index}"} for index in range(count)]


class WavTests(unittest.TestCase):
    def test_build_program_inserts_pauses(self):
        first = b"\x01\x00" * 400
        second = b"\x02\x00" * 800
        program, duration_ms = avatar_publisher.build_program(
            [make_wav(first, 16000), make_wav(second, 16000)], 500
        )
        with wave.open(io.BytesIO(program), "rb") as handle:
            self.assertEqual(handle.getnchannels(), 1)
            self.assertEqual(handle.getsampwidth(), 2)
            self.assertEqual(handle.getframerate(), 16000)
            frames = handle.readframes(handle.getnframes())
        pause = b"\x00\x00" * 8000  # 500 ms at 16 kHz mono 16-bit
        self.assertEqual(frames, first + pause + second)
        self.assertEqual(duration_ms, 25 + 500 + 50)

    def test_single_clip_has_no_trailing_pause(self):
        clip = make_wav(b"\x01\x00" * 1600, 16000)
        program, duration_ms = avatar_publisher.build_program([clip], 500)
        self.assertEqual(duration_ms, 100)
        with wave.open(io.BytesIO(program), "rb") as handle:
            self.assertEqual(handle.getnframes(), 1600)

    def test_rejects_incompatible_clips(self):
        good = make_wav(b"\x01\x00" * 160, 16000)
        cases = [
            [good, make_wav(b"\x01\x00" * 160, 24000)],
            [good, make_wav(b"\x01\x00" * 320, 16000, channels=2)],
            [make_wav(b"\x01" * 160, 16000, width=1)],
            [b"not a wav"],
            [],
        ]
        for clips in cases:
            with self.subTest(clips=len(clips)):
                with self.assertRaises(avatar_publisher.AvatarError):
                    avatar_publisher.build_program(clips, 500)


class TtsTests(unittest.TestCase):
    def setUp(self):
        self.tts = FakeTtsServer()
        self.addCleanup(self.tts.close)

    def test_request_tts_posts_contract(self):
        data = avatar_publisher.request_tts(self.tts.url, "Hello", "en", "narrator", 5.0)
        self.assertEqual(data, make_wav(b"\x01\x00" * 800))
        self.assertEqual(self.tts.requests[0]["path"], "/dub")
        self.assertEqual(
            self.tts.requests[0]["body"],
            {"text": "Hello", "language": "en", "voice": "narrator"},
        )

    def test_request_tts_omits_empty_options(self):
        avatar_publisher.request_tts(self.tts.url, "Hello", "", "", 5.0)
        self.assertEqual(self.tts.requests[0]["body"], {"text": "Hello"})

    def test_request_tts_maps_http_error(self):
        tts = FakeTtsServer(respond=lambda body: (503, b"busy"))
        self.addCleanup(tts.close)
        with self.assertRaises(avatar_publisher.AvatarError) as ctx:
            avatar_publisher.request_tts(tts.url, "Hello", "", "", 5.0)
        self.assertIn("503", str(ctx.exception))

    def test_request_tts_maps_connection_error(self):
        url = self.tts.url
        self.tts.close()
        with self.assertRaises(avatar_publisher.AvatarError):
            avatar_publisher.request_tts(url, "Hello", "", "", 1.0)


class CommandTests(unittest.TestCase):
    def cfg(self, **overrides):
        values = dict(
            stream_key="live/agent",
            protocol="whip",
            whip_url="https://127.0.0.1:8443/webrtc/whip",
            rtmp_url="",
            token="s3cret",
        )
        values.update(overrides)
        return avatar_publisher.Config(**values)

    def test_publish_url_whip(self):
        cfg = self.cfg()
        self.assertEqual(
            avatar_publisher.publish_url(cfg),
            "https://127.0.0.1:8443/webrtc/whip/live/agent?token=s3cret",
        )
        self.assertEqual(
            avatar_publisher.publish_url(self.cfg(token="", whip_url="https://h/webrtc/whip/")),
            "https://h/webrtc/whip/live/agent",
        )
        self.assertEqual(
            avatar_publisher.publish_url(self.cfg(token="a b/c")),
            "https://127.0.0.1:8443/webrtc/whip/live/agent?token=a%20b%2Fc",
        )

    def test_publish_url_rtmp(self):
        cfg = self.cfg(protocol="rtmp", rtmp_url="rtmp://127.0.0.1:1935", whip_url="")
        self.assertEqual(
            avatar_publisher.publish_url(cfg),
            "rtmp://127.0.0.1:1935/live/agent?token=s3cret",
        )

    def test_redact_url_hides_token(self):
        self.assertEqual(
            avatar_publisher.redact_url("https://h/webrtc/whip/live/agent?token=s3cret&x=1"),
            "https://h/webrtc/whip/live/agent?token=***&x=1",
        )
        self.assertEqual(avatar_publisher.redact_url("https://h/x"), "https://h/x")

    def test_build_command_whip(self):
        command = avatar_publisher.build_ffmpeg_command(
            self.cfg(), "/tmp/work/program.wav", "/tmp/avatar.png"
        )
        joined = " ".join(command)
        self.assertEqual(command[0], "ffmpeg")
        self.assertIn("-f whip", joined)
        self.assertIn("https://127.0.0.1:8443/webrtc/whip/live/agent?token=s3cret", command[-1])
        self.assertIn("libx264", command)
        self.assertIn("libopus", command)
        self.assertIn("-shortest", command)
        self.assertNotIn("-stream_loop", command)
        self.assertIn("-tune zerolatency", joined)
        self.assertIn("-pix_fmt yuv420p", joined)
        self.assertIn("-re -loop 1", joined)
        self.assertIn("/tmp/avatar.png", command)
        self.assertIn("/tmp/work/program.wav", command)
        self.assertEqual(command.count("-i"), 2)

    def test_build_command_rtmp_and_video_loop(self):
        cfg = self.cfg(
            protocol="rtmp",
            rtmp_url="rtmp://127.0.0.1:1935",
            whip_url="",
            video="/tmp/avatar.mp4",
            loop=True,
        )
        command = avatar_publisher.build_ffmpeg_command(cfg, "/tmp/work/program.wav", "")
        joined = " ".join(command)
        self.assertIn("-f flv", joined)
        self.assertEqual(command[-1], "rtmp://127.0.0.1:1935/live/agent?token=s3cret")
        self.assertIn("aac", command)
        self.assertNotIn("libopus", command)
        self.assertNotIn("-shortest", command)
        self.assertIn("-re -stream_loop -1 -i /tmp/avatar.mp4", joined)
        self.assertIn("-re -stream_loop -1 -i /tmp/work/program.wav", joined)

    def test_build_command_synthetic_color(self):
        command = avatar_publisher.build_ffmpeg_command(
            self.cfg(loop=True), "/tmp/work/program.wav", ""
        )
        joined = " ".join(command)
        self.assertIn("-re -f lavfi -i color=c=0x101820:s=1280x720:r=25", joined)
        self.assertIn("-re -stream_loop -1 -i /tmp/work/program.wav", joined)
        self.assertIn("-g 50", joined)


class CliTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.tts = FakeTtsServer()
        self.addCleanup(self.tts.close)
        self.ffmpeg = write_script(self.tmp.name, "ffmpeg", FAKE_FFMPEG)
        self.log = os.path.join(self.tmp.name, "ffmpeg.json")
        self.work = os.path.join(self.tmp.name, "work")
        self.script = os.path.join(self.tmp.name, "script.txt")
        with open(self.script, "w", encoding="utf-8") as handle:
            handle.write("First line\nSecond line\n")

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
            "--stream-key", "live/agent",
            "--script-file", self.script,
            "--tts-url", self.tts.url,
            "--whip-url", "http://127.0.0.1:8443/webrtc/whip",
            "--token", "topsecret",
            "--ffmpeg", self.ffmpeg,
            "--work-dir", self.work,
        ]

    def test_dry_run_prints_redacted_plan(self):
        result = self.run_cli(*self.base_args(), "--dry-run", "--pause-ms", "500")
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertTrue(plan["dry_run"])
        self.assertEqual(plan["protocol"], "whip")
        self.assertEqual(plan["lines"], 2)
        self.assertEqual(plan["output_url"], "http://127.0.0.1:8443/webrtc/whip/live/agent?token=***")
        self.assertIn("-f whip", " ".join(plan["command"]))
        self.assertNotIn("topsecret", result.stdout)
        self.assertFalse(os.path.exists(self.log))
        self.assertEqual(self.tts.requests, [])

    def test_run_publishes_with_tts_and_ffmpeg(self):
        result = self.run_cli(*self.base_args(), "--pause-ms", "500")
        self.assertEqual(result.returncode, 0, result.stderr)
        stats = json.loads(result.stdout)
        self.assertEqual(stats["duration_ms"], 600)
        self.assertEqual(stats["lines"], 2)
        self.assertNotIn("topsecret", result.stdout)
        self.assertEqual([req["body"]["text"] for req in self.tts.requests], ["First line", "Second line"])
        with open(self.log, encoding="utf-8") as handle:
            argv = json.load(handle)["argv"]
        self.assertIn("-f whip", " ".join(argv))
        self.assertEqual(argv[-1], "http://127.0.0.1:8443/webrtc/whip/live/agent?token=topsecret")
        audio = os.path.join(self.work, "program.wav")
        self.assertIn(audio, argv)
        with wave.open(audio, "rb") as handle:
            self.assertEqual(handle.getnframes(), 9600)

    def test_loop_and_rtmp_flags(self):
        args = [
            "--stream-key", "live/agent",
            "--text", "Only line",
            "--tts-url", self.tts.url,
            "--protocol", "rtmp",
            "--rtmp-url", "rtmp://127.0.0.1:1935",
            "--ffmpeg", self.ffmpeg,
            "--work-dir", self.work,
            "--loop",
        ]
        result = self.run_cli(*args)
        self.assertEqual(result.returncode, 0, result.stderr)
        with open(self.log, encoding="utf-8") as handle:
            argv = json.load(handle)["argv"]
        joined = " ".join(argv)
        self.assertIn("-f flv", joined)
        self.assertEqual(argv[-1], "rtmp://127.0.0.1:1935/live/agent")
        self.assertNotIn("-shortest", argv)
        self.assertEqual(joined.count("-stream_loop -1"), 1)

    def test_missing_options_exit_2(self):
        cases = [
            (["--stream-key", "live/agent", "--text", "hi", "--tts-url", self.tts.url,
              "--ffmpeg", self.ffmpeg], "whip-url"),
            (["--stream-key", "live/agent", "--text", "hi",
              "--whip-url", "http://127.0.0.1:8443/webrtc/whip",
              "--ffmpeg", self.ffmpeg], "tts-url"),
            (["--stream-key", "live/agent", "--script-file", self.script, "--text", "hi",
              "--tts-url", self.tts.url, "--whip-url", "http://h/webrtc/whip",
              "--ffmpeg", self.ffmpeg], "text"),
            (["--stream-key", "live/agent",
              "--tts-url", self.tts.url, "--whip-url", "http://h/webrtc/whip",
              "--ffmpeg", self.ffmpeg], "script-file"),
        ]
        for args, needle in cases:
            with self.subTest(needle=needle):
                result = self.run_cli(*args)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(needle, result.stderr)

    def test_invalid_script_exit_2(self):
        bad = os.path.join(self.tmp.name, "bad.json")
        with open(bad, "w", encoding="utf-8") as handle:
            handle.write('{"lines": []}')
        args = self.base_args()
        args[args.index(self.script)] = bad
        result = self.run_cli(*args)
        self.assertEqual(result.returncode, 2)
        self.assertIn("no lines", result.stderr)

    def test_tts_error_exit_1(self):
        tts = FakeTtsServer(respond=lambda body: (503, b"busy"))
        self.addCleanup(tts.close)
        args = self.base_args()
        args[args.index(self.tts.url)] = tts.url
        result = self.run_cli(*args)
        self.assertEqual(result.returncode, 1)
        self.assertIn("503", result.stderr)
        self.assertFalse(os.path.exists(self.log))

    def test_ffmpeg_failure_exit_1(self):
        result = self.run_cli(
            *self.base_args(),
            env={"FAKE_FFMPEG_EXIT": "1", "FAKE_FFMPEG_STDERR": "boom: no whip muxer"},
        )
        self.assertEqual(result.returncode, 1)
        self.assertIn("boom", result.stderr)
        self.assertIn("exit", result.stderr)


if __name__ == "__main__":
    unittest.main()
