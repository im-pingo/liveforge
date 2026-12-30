"""Self-tests for examples/ai-backends/dub/dub_backend.py and dub_publisher.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests use only the Python standard library: the mock tone mode, the
OpenAI-compatible speech mode against a local fake upstream, the WAV
decoder/resampler and clip scheduler, transcript polling and dub requests
against local fake servers, and the publisher loop against a fake ffmpeg
process.
"""

from __future__ import annotations

import array
import contextlib
import http.client
import io
import json
import os
import pathlib
import socket
import struct
import subprocess
import sys
import threading
import time
import unittest
import urllib.parse
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
DUB_DIR = EXAMPLES_DIR / "dub"
sys.path.insert(0, str(DUB_DIR))

import dub_backend  # noqa: E402
import dub_publisher  # noqa: E402


def make_wav(pcm: bytes, rate: int = 16000, channels: int = 1) -> bytes:
    return dub_backend.build_wav(pcm, rate, channels)


def tone_pcm(samples: int, value: int = 1000) -> bytes:
    return struct.pack("<h", value) * samples


def wav_pcm(data: bytes):
    with wave.open(io.BytesIO(data), "rb") as reader:
        return reader.getframerate(), reader.getnchannels(), reader.getnframes(), reader.readframes(reader.getnframes())


class _FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeHTTPUpstream:
    """Local HTTP upstream that records requests and replies with a callable."""

    def __init__(self, respond):
        self.requests = []
        self._respond = respond
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, format, *args):  # noqa: A002 - stdlib signature
                pass

            def _handle(self, method):
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                record = {
                    "method": method,
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "xi_api_key": self.headers.get("xi-api-key"),
                    "content_type": self.headers.get("Content-Type"),
                    "accept": self.headers.get("Accept"),
                    "body": raw,
                }
                outer.requests.append(record)
                status, payload, content_type = outer._respond(record)
                if isinstance(payload, dict):
                    payload = json.dumps(payload).encode("utf-8")
                elif isinstance(payload, str):
                    payload = payload.encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(payload)))
                self.send_header("Connection", "close")
                self.end_headers()
                try:
                    self.wfile.write(payload)
                except (BrokenPipeError, ConnectionResetError):
                    pass

            def do_GET(self):  # noqa: N802 - stdlib naming
                self._handle("GET")

            def do_POST(self):  # noqa: N802 - stdlib naming
                self._handle("POST")

        self._server = _FakeServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(
            target=self._server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )

    @property
    def port(self) -> int:
        return self._server.server_address[1]

    @property
    def base_url(self) -> str:
        return f"http://127.0.0.1:{self.port}"

    def __enter__(self) -> "FakeHTTPUpstream":
        self._thread.start()
        return self

    def __exit__(self, *exc) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=2)


@contextlib.contextmanager
def running_dub_server(cfg: dub_backend.Config):
    server = dub_backend.make_server(cfg, "127.0.0.1", 0)
    thread = threading.Thread(
        target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
    )
    thread.start()
    try:
        yield server.server_address[1]
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)


def http_request(port: int, method: str, path: str, body=None, headers=None, timeout: float = 5.0):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    try:
        hdrs = {"Connection": "close"}
        hdrs.update(headers or {})
        conn.request(method, path, body=body, headers=hdrs)
        response = conn.getresponse()
        return response.status, dict(response.getheaders()), response.read()
    finally:
        conn.close()


def post_dub(port: int, body, timeout: float = 5.0):
    raw = body if isinstance(body, bytes) else json.dumps(body).encode("utf-8")
    return http_request(
        port, "POST", "/dub", body=raw, headers={"Content-Type": "application/json"}, timeout=timeout
    )


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


class BackendConfigTests(unittest.TestCase):
    def test_defaults(self):
        cfg = dub_backend.Config.from_env({})
        self.assertEqual(cfg.mode, "mock")
        self.assertEqual(cfg.bind, "0.0.0.0")
        self.assertEqual(cfg.port, 9300)
        self.assertEqual(cfg.max_body_bytes, 65536)
        self.assertEqual(cfg.tts_base_url, "https://api.openai.com/v1")
        self.assertEqual(cfg.tts_model, "tts-1")
        self.assertEqual(cfg.tts_voice, "alloy")
        self.assertEqual(cfg.tts_timeout, 30.0)
        self.assertEqual(cfg.elevenlabs_base_url, "https://api.elevenlabs.io")
        self.assertEqual(cfg.elevenlabs_api_key, "")
        self.assertEqual(cfg.elevenlabs_model_id, "eleven_multilingual_v2")
        self.assertEqual(cfg.elevenlabs_voice_id, "21m00Tcm4TlvDq8ikWAM")
        self.assertEqual(cfg.elevenlabs_timeout, 30.0)

    def test_elevenlabs_overrides(self):
        cfg = dub_backend.Config.from_env(
            {
                "DUB_MODE": "ElevenLabs",
                "ELEVENLABS_BASE_URL": "http://127.0.0.1:5678/",
                "ELEVENLABS_API_KEY": " el-key ",
                "ELEVENLABS_MODEL_ID": "eleven_turbo_v2_5",
                "ELEVENLABS_VOICE_ID": "JBFqnCBsd6RMkjVDRZzb",
                "ELEVENLABS_TIMEOUT": "12",
            }
        )
        self.assertEqual(cfg.mode, "elevenlabs")
        self.assertEqual(cfg.elevenlabs_base_url, "http://127.0.0.1:5678")
        self.assertEqual(cfg.elevenlabs_api_key, "el-key")
        self.assertEqual(cfg.elevenlabs_model_id, "eleven_turbo_v2_5")
        self.assertEqual(cfg.elevenlabs_voice_id, "JBFqnCBsd6RMkjVDRZzb")
        self.assertEqual(cfg.elevenlabs_timeout, 12.0)

    def test_overrides(self):
        cfg = dub_backend.Config.from_env(
            {
                "DUB_MODE": "OpenAI",
                "DUB_BIND": "127.0.0.1",
                "DUB_PORT": "9999",
                "DUB_MAX_BODY_BYTES": "2048",
                "TTS_BASE_URL": "http://127.0.0.1:1234/v1/",
                "TTS_API_KEY": " sk-key ",
                "TTS_MODEL": "tts-1-hd",
                "TTS_VOICE": "nova",
                "TTS_TIMEOUT": "4",
            }
        )
        self.assertEqual(cfg.mode, "openai")
        self.assertEqual(cfg.bind, "127.0.0.1")
        self.assertEqual(cfg.port, 9999)
        self.assertEqual(cfg.max_body_bytes, 2048)
        self.assertEqual(cfg.tts_base_url, "http://127.0.0.1:1234/v1")
        self.assertEqual(cfg.tts_api_key, "sk-key")
        self.assertEqual(cfg.tts_model, "tts-1-hd")
        self.assertEqual(cfg.tts_voice, "nova")
        self.assertEqual(cfg.tts_timeout, 4.0)

    def test_invalid_values(self):
        with self.assertRaises(ValueError):
            dub_backend.Config.from_env({"DUB_MODE": "bogus"})
        with self.assertRaises(ValueError):
            dub_backend.Config.from_env({"TTS_TIMEOUT": "0"})
        with self.assertRaises(ValueError):
            dub_backend.Config.from_env({"ELEVENLABS_TIMEOUT": "0"})
        with self.assertRaises(ValueError):
            dub_backend.Config.from_env({"ELEVENLABS_TIMEOUT": "soon"})
        with self.assertRaises(ValueError):
            dub_backend.Config.from_env({"DUB_PORT": "nope"})


class ValidateRequestTests(unittest.TestCase):
    def test_valid_requests(self):
        full = dub_backend.validate_request(
            {"text": " hello ", "language": "ja", "voice": "nova", "start_ms": 1000, "end_ms": 2000}
        )
        self.assertEqual(
            full,
            {"text": "hello", "language": "ja", "voice": "nova", "start_ms": 1000, "end_ms": 2000},
        )
        minimal = dub_backend.validate_request({"text": "hello"})
        self.assertEqual(minimal, {"text": "hello", "language": "", "voice": "", "start_ms": None, "end_ms": None})

    def test_rejects_invalid_requests(self):
        cases = [
            ([], "JSON object"),
            ({}, "text must be a string"),
            ({"text": 5}, "text must be a string"),
            ({"text": "  "}, "blank"),
            ({"text": "x" * (dub_backend.MAX_TEXT_BYTES + 1)}, "must not exceed 4096 bytes"),
            ({"text": "ok", "language": 5}, "language must be a string"),
            ({"text": "ok", "language": "x" * 33}, "language must not exceed 32 bytes"),
            ({"text": "ok", "voice": "v" * 65}, "voice must not exceed 64 bytes"),
            ({"text": "ok", "start_ms": -1}, "must not be negative"),
            ({"text": "ok", "start_ms": True}, "start_ms must be an integer"),
            ({"text": "ok", "end_ms": "10"}, "end_ms must be an integer"),
            ({"text": "ok", "start_ms": 2000, "end_ms": 2000}, "end_ms must be greater than start_ms"),
        ]
        for body, fragment in cases:
            with self.subTest(body=body):
                with self.assertRaisesRegex(dub_backend.DubError, fragment):
                    dub_backend.validate_request(body)

    def test_multibyte_text_limit_is_bytes(self):
        # 2049 three-byte characters exceed 4096 bytes even though they are
        # fewer than 4096 characters.
        with self.assertRaisesRegex(dub_backend.DubError, "4096 bytes"):
            dub_backend.validate_request({"text": "あ" * 1366})


class MockWavTests(unittest.TestCase):
    def test_mock_wav_format_and_duration(self):
        wav = dub_backend.mock_wav("hello world")
        rate, channels, frames, pcm = wav_pcm(wav)
        self.assertEqual((rate, channels), (16000, 1))
        expected = int(round(16000 * dub_backend.mock_duration_seconds("hello world")))
        self.assertEqual(frames, expected)
        self.assertEqual(len(pcm), frames * 2)
        self.assertEqual(dub_backend.mock_wav("hello world"), wav)

    def test_mock_duration_bounds(self):
        self.assertEqual(dub_backend.mock_duration_seconds("a"), dub_backend.MIN_MOCK_SECONDS)
        self.assertEqual(dub_backend.mock_duration_seconds("x" * 1000), dub_backend.MAX_MOCK_SECONDS)
        self.assertAlmostEqual(dub_backend.mock_duration_seconds("abcdefghij"), 0.6)

    def test_mock_wav_is_audible(self):
        wav = dub_backend.mock_wav("tone")
        _, _, _, pcm = wav_pcm(wav)
        samples = array.array("h")
        samples.frombytes(pcm)
        self.assertGreater(max(abs(value) for value in samples), 1000)


class BackendHttpMockTests(unittest.TestCase):
    def test_healthz_and_not_found(self):
        cfg = dub_backend.Config(mode="mock", bind="127.0.0.1")
        with running_dub_server(cfg) as port:
            status, _, body = http_request(port, "GET", "/healthz")
            self.assertEqual(status, 200)
            self.assertEqual(
                json.loads(body), {"status": "ok", "mode": "mock", "model": "tts-1", "voice": "alloy"}
            )
            status, _, _ = http_request(port, "GET", "/missing")
            self.assertEqual(status, 404)
            status, _, _ = http_request(port, "POST", "/missing", body=b"{}")
            self.assertEqual(status, 404)

    def test_dub_roundtrip(self):
        cfg = dub_backend.Config(mode="mock", bind="127.0.0.1")
        with running_dub_server(cfg) as port:
            status, headers, body = post_dub(port, {"text": "hello", "language": "ja", "start_ms": 0, "end_ms": 500})
        self.assertEqual(status, 200)
        self.assertEqual(headers.get("Content-Type"), "audio/wav")
        self.assertEqual(headers.get("Cache-Control"), "no-store")
        rate, channels, frames, _ = wav_pcm(body)
        self.assertEqual((rate, channels), (16000, 1))
        self.assertGreater(frames, 0)

    def test_malformed_and_oversized(self):
        cfg = dub_backend.Config(mode="mock", bind="127.0.0.1", max_body_bytes=256)
        with running_dub_server(cfg) as port:
            status, _, _ = post_dub(port, b"not json")
            self.assertEqual(status, 400)
            status, _, _ = post_dub(port, [])
            self.assertEqual(status, 400)
            status, _, body = post_dub(port, {"text": "   "})
            self.assertEqual(status, 422)
            self.assertIn(b"blank", body)
            status, _, body = post_dub(port, {"text": "ok", "start_ms": 10, "end_ms": 5})
            self.assertEqual(status, 422)
            self.assertIn(b"end_ms", body)
            status, _, _ = post_dub(port, {"text": "x" * 1000})
            self.assertEqual(status, 413)
            with socket.create_connection(("127.0.0.1", port), timeout=2) as sock:
                sock.sendall(b"POST /dub HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n")
                response = sock.recv(4096)
            self.assertIn(b" 411 ", response.split(b"\r\n", 1)[0])
            with socket.create_connection(("127.0.0.1", port), timeout=2) as sock:
                sock.sendall(
                    b"POST /dub HTTP/1.1\r\nHost: test\r\nContent-Length: abc\r\nConnection: close\r\n\r\n"
                )
                response = sock.recv(4096)
            self.assertIn(b" 400 ", response.split(b"\r\n", 1)[0])


class BackendOpenAITests(unittest.TestCase):
    def openai_config(self, base_url: str, **overrides) -> dub_backend.Config:
        cfg = dub_backend.Config(
            mode="openai",
            bind="127.0.0.1",
            tts_base_url=base_url,
            tts_api_key="sk-test-key",
            tts_model="tts-1",
            tts_voice="alloy",
            tts_timeout=5.0,
        )
        for name, value in overrides.items():
            setattr(cfg, name, value)
        return cfg

    def test_openai_roundtrip(self):
        audio = make_wav(tone_pcm(1600))

        def respond(record):
            return 200, audio, "audio/wav"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.openai_config(upstream.base_url + "/v1")
            with running_dub_server(cfg) as port:
                status, headers, body = post_dub(
                    port, {"text": "hello", "language": "ja", "voice": "nova", "start_ms": 1000, "end_ms": 2000}
                )
            self.assertEqual(status, 200, body)
            self.assertEqual(headers.get("Content-Type"), "audio/wav")
            self.assertEqual(body, audio)
            self.assertEqual(len(upstream.requests), 1)
            request = upstream.requests[0]
            self.assertEqual(request["path"], "/v1/audio/speech")
            self.assertEqual(request["authorization"], "Bearer sk-test-key")
            self.assertEqual(request["content_type"], "application/json")
            self.assertEqual(request["accept"], "audio/wav")
            self.assertEqual(
                json.loads(request["body"]),
                {"model": "tts-1", "input": "hello", "voice": "nova", "response_format": "wav"},
            )

    def test_openai_default_voice_and_no_key(self):
        audio = make_wav(tone_pcm(160))

        def respond(record):
            return 200, audio, "audio/wav"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.openai_config(upstream.base_url, tts_api_key="", tts_voice="echo")
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hi"})
            self.assertEqual(status, 200, body)
            request = upstream.requests[0]
            self.assertIsNone(request["authorization"])
            self.assertEqual(json.loads(request["body"])["voice"], "echo")

    def test_openai_upstream_errors(self):
        def respond(record):
            return 500, {"error": "boom"}, "application/json"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.openai_config(upstream.base_url)
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hello"})
        self.assertEqual(status, 502)
        self.assertIn(b"HTTP 500", body)

    def test_openai_non_wav_response(self):
        for payload in (b"ID3notwav", b"RIFFxxxxAVI ", b""):
            def respond(record, payload=payload):
                return 200, payload, "audio/wav"

            with FakeHTTPUpstream(respond) as upstream:
                cfg = self.openai_config(upstream.base_url)
                with running_dub_server(cfg) as port:
                    status, _, body = post_dub(port, {"text": "hello"})
            self.assertEqual(status, 502, body)
            self.assertIn(b"WAV", body)

    def test_openai_timeout(self):
        audio = make_wav(tone_pcm(160))

        def respond(record):
            time.sleep(1.0)
            return 200, audio, "audio/wav"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.openai_config(upstream.base_url, tts_timeout=0.2)
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hello"})
        self.assertEqual(status, 504, body)

    def test_openai_unreachable(self):
        cfg = self.openai_config(f"http://127.0.0.1:{free_port()}", tts_timeout=1.0)
        with self.assertRaises(dub_backend.BackendError) as ctx:
            dub_backend.call_tts("hello", "", cfg)
        self.assertEqual(ctx.exception.status, 502)


class BackendElevenLabsTests(unittest.TestCase):
    def elevenlabs_config(self, base_url: str, **overrides) -> dub_backend.Config:
        cfg = dub_backend.Config(
            mode="elevenlabs",
            bind="127.0.0.1",
            elevenlabs_base_url=base_url,
            elevenlabs_api_key="el-test-key",
            elevenlabs_model_id="eleven_multilingual_v2",
            elevenlabs_voice_id="21m00Tcm4TlvDq8ikWAM",
            elevenlabs_timeout=5.0,
        )
        for name, value in overrides.items():
            setattr(cfg, name, value)
        return cfg

    def test_elevenlabs_roundtrip_raw_pcm(self):
        pcm = tone_pcm(1600)

        def respond(record):
            return 200, pcm, "audio/pcm"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url)
            with running_dub_server(cfg) as port:
                status, headers, body = post_dub(
                    port,
                    {"text": "hello", "language": "ja", "voice": "JBFqnCBsd6RMkjVDRZzb", "start_ms": 1000, "end_ms": 2000},
                )
            self.assertEqual(status, 200, body)
            self.assertEqual(headers.get("Content-Type"), "audio/wav")
            rate, channels, frames, wav_data = wav_pcm(body)
            self.assertEqual((rate, channels, frames), (16000, 1, 1600))
            self.assertEqual(wav_data, pcm)
            self.assertEqual(len(upstream.requests), 1)
            request = upstream.requests[0]
            parsed = urllib.parse.urlsplit(request["path"])
            self.assertEqual(parsed.path, "/v1/text-to-speech/JBFqnCBsd6RMkjVDRZzb")
            self.assertEqual(parsed.query, "output_format=pcm_16000")
            self.assertEqual(request["xi_api_key"], "el-test-key")
            self.assertIsNone(request["authorization"])
            self.assertEqual(request["content_type"], "application/json")
            self.assertEqual(request["accept"], "audio/pcm")
            self.assertEqual(
                json.loads(request["body"]),
                {"text": "hello", "model_id": "eleven_multilingual_v2"},
            )

    def test_elevenlabs_default_voice_odd_pcm_padding_and_no_key(self):
        def respond(record):
            return 200, b"\x01\x02\x03", "audio/pcm"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url, elevenlabs_api_key="")
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hi"})
                health_status, _, health_body = http_request(port, "GET", "/healthz")
            self.assertEqual(status, 200, body)
            request = upstream.requests[0]
            self.assertEqual(urllib.parse.urlsplit(request["path"]).path, "/v1/text-to-speech/21m00Tcm4TlvDq8ikWAM")
            self.assertIsNone(request["xi_api_key"])
            rate, channels, frames, wav_data = wav_pcm(body)
            self.assertEqual((rate, channels, frames), (16000, 1, 1))
            self.assertEqual(wav_data, b"\x01\x02")
            self.assertEqual(health_status, 200)
            self.assertEqual(
                json.loads(health_body),
                {"status": "ok", "mode": "elevenlabs", "model": "eleven_multilingual_v2", "voice": "21m00Tcm4TlvDq8ikWAM"},
            )

    def test_elevenlabs_accepts_wav_response(self):
        audio = make_wav(tone_pcm(160), rate=16000)

        def respond(record):
            return 200, audio, "audio/wav"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url)
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hello"})
            self.assertEqual(status, 200, body)
            self.assertEqual(body, audio)

    def test_elevenlabs_rejects_invalid_voice(self):
        def respond(record):
            return 200, tone_pcm(16), "audio/pcm"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url)
            with running_dub_server(cfg) as port:
                for voice in ("../bogus", "bad voice", "v" * 65):
                    with self.subTest(voice=voice):
                        status, _, body = post_dub(port, {"text": "hello", "voice": voice})
                        self.assertEqual(status, 422, body)
            self.assertEqual(upstream.requests, [])

    def test_elevenlabs_empty_response_is_502(self):
        def respond(record):
            return 200, b"", "audio/pcm"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url)
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hello"})
        self.assertEqual(status, 502, body)
        self.assertIn(b"empty", body.lower())

    def test_elevenlabs_oversized_response_is_502(self):
        def respond(record):
            return 200, b"\x00" * (dub_backend.MAX_AUDIO_BYTES + 1), "audio/pcm"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url)
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hello"})
        self.assertEqual(status, 502, body)
        self.assertIn(b"size limit", body)

    def test_elevenlabs_upstream_errors(self):
        def respond(record):
            return 401, {"detail": "invalid api key"}, "application/json"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url)
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hello"})
        self.assertEqual(status, 502)
        self.assertIn(b"HTTP 401", body)

    def test_elevenlabs_timeout(self):
        def respond(record):
            time.sleep(1.0)
            return 200, tone_pcm(16), "audio/pcm"

        with FakeHTTPUpstream(respond) as upstream:
            cfg = self.elevenlabs_config(upstream.base_url, elevenlabs_timeout=0.2)
            with running_dub_server(cfg) as port:
                status, _, body = post_dub(port, {"text": "hello"})
        self.assertEqual(status, 504, body)

    def test_elevenlabs_unreachable(self):
        cfg = self.elevenlabs_config(f"http://127.0.0.1:{free_port()}", elevenlabs_timeout=1.0)
        with self.assertRaises(dub_backend.BackendError) as ctx:
            dub_backend.call_elevenlabs("hello", "", cfg)
        self.assertEqual(ctx.exception.status, 502)


class BackendSubprocessTests(unittest.TestCase):
    def test_cli_smoke_mock(self):
        port = free_port()
        env = {
            "PATH": os.environ.get("PATH", ""),
            "DUB_MODE": "mock",
            "DUB_BIND": "127.0.0.1",
            "DUB_PORT": str(port),
            "TTS_API_KEY": "sk-must-not-be-logged",
        }
        proc = subprocess.Popen(
            [sys.executable, str(DUB_DIR / "dub_backend.py")],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        try:
            deadline = time.monotonic() + 8.0
            healthy = False
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    break
                try:
                    status, _, _ = http_request(port, "GET", "/healthz", timeout=0.5)
                    if status == 200:
                        healthy = True
                        break
                except (ConnectionError, OSError):
                    time.sleep(0.05)
            self.assertTrue(healthy, "dub backend did not become healthy")
            status, headers, body = post_dub(port, {"text": "hello"})
            self.assertEqual(status, 200)
            self.assertEqual(headers.get("Content-Type"), "audio/wav")
            self.assertEqual(wav_pcm(body)[0], 16000)
        finally:
            proc.terminate()
            try:
                _, stderr = proc.communicate(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                _, stderr = proc.communicate()
        self.assertEqual(proc.returncode, 0, stderr.decode("utf-8", "replace"))
        self.assertNotIn(b"sk-must-not-be-logged", stderr)
        self.assertIn(b"key=set", stderr)

    def test_cli_rejects_bad_config(self):
        env = {"PATH": os.environ.get("PATH", ""), "DUB_MODE": "bogus"}
        proc = subprocess.run(
            [sys.executable, str(DUB_DIR / "dub_backend.py")],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=10,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn(b"configuration error", proc.stderr)


class PublisherConfigTests(unittest.TestCase):
    def test_defaults(self):
        cfg = dub_publisher.Config.from_env({})
        self.assertEqual(cfg.source_key, "live/demo")
        self.assertEqual(cfg.language, "ja")
        self.assertEqual(cfg.api_base, "http://liveforge:8090")
        self.assertEqual(cfg.rtmp_base, "rtmp://liveforge:1935")
        self.assertEqual(cfg.suffix, "@dub-")
        self.assertEqual(cfg.backend_url, "http://dub-backend:9300")
        self.assertEqual(cfg.ffmpeg, "ffmpeg")
        self.assertEqual(cfg.poll_interval, 1.0)
        self.assertEqual(cfg.sample_rate, 16000)
        self.assertEqual(cfg.chunk_ms, 20)
        self.assertEqual(cfg.query_limit, 50)

    def test_overrides(self):
        cfg = dub_publisher.Config.from_env(
            {
                "DUB_SOURCE_KEY": "live/cam1",
                "DUB_LANGUAGE": "zh-cn",
                "DUB_API_BASE": "http://127.0.0.1:8090/",
                "DUB_API_TOKEN": " token ",
                "DUB_RTMP_BASE": "rtmp://127.0.0.1:1935/",
                "DUB_SUFFIX": "@dub-",
                "DUB_BACKEND_URL": "http://127.0.0.1:9300/",
                "DUB_VOICE": "nova",
                "DUB_FFMPEG": "/usr/bin/ffmpeg",
                "DUB_POLL_INTERVAL": "0.5",
                "DUB_SAMPLE_RATE": "24000",
                "DUB_CHUNK_MS": "40",
                "DUB_AAC_BITRATE": "96k",
                "DUB_QUERY_LIMIT": "10",
                "DUB_START_OFFSET_MS": "250",
                "DUB_RESET_TOLERANCE_MS": "5000",
            }
        )
        self.assertEqual(cfg.source_key, "live/cam1")
        self.assertEqual(cfg.language, "zh-CN")
        self.assertEqual(cfg.api_base, "http://127.0.0.1:8090")
        self.assertEqual(cfg.api_token, "token")
        self.assertEqual(cfg.rtmp_base, "rtmp://127.0.0.1:1935")
        self.assertEqual(cfg.backend_url, "http://127.0.0.1:9300")
        self.assertEqual(cfg.voice, "nova")
        self.assertEqual(cfg.ffmpeg, "/usr/bin/ffmpeg")
        self.assertEqual(cfg.poll_interval, 0.5)
        self.assertEqual(cfg.sample_rate, 24000)
        self.assertEqual(cfg.chunk_ms, 40)
        self.assertEqual(cfg.aac_bitrate, "96k")
        self.assertEqual(cfg.query_limit, 10)
        self.assertEqual(cfg.start_offset_ms, 250)
        self.assertEqual(cfg.reset_tolerance_ms, 5000)

    def test_invalid_values(self):
        cases = [
            {"DUB_LANGUAGE": "und"},
            {"DUB_LANGUAGE": "1a"},
            {"DUB_POLL_INTERVAL": "0"},
            {"DUB_SAMPLE_RATE": "100"},
            {"DUB_CHUNK_MS": "7"},
            {"DUB_QUERY_LIMIT": "0"},
            {"DUB_START_OFFSET_MS": "-1"},
            {"DUB_RESET_TOLERANCE_MS": "-1"},
        ]
        for env in cases:
            with self.subTest(env=env):
                with self.assertRaises(ValueError):
                    dub_publisher.Config.from_env(env)

    def test_canonical_language(self):
        self.assertEqual(dub_publisher.canonical_language("ja"), "ja")
        self.assertEqual(dub_publisher.canonical_language("EN"), "en")
        self.assertEqual(dub_publisher.canonical_language("zh-cn"), "zh-CN")
        self.assertEqual(dub_publisher.canonical_language("zh-hans"), "zh-Hans")
        self.assertEqual(dub_publisher.canonical_language("zh-hans-cn"), "zh-Hans-CN")
        self.assertEqual(dub_publisher.canonical_language("es-419"), "es-419")
        for bad in ("", "und", "a", "en-", "-en", "en-123456789", "en_us"):
            with self.subTest(tag=bad):
                with self.assertRaises(ValueError):
                    dub_publisher.canonical_language(bad)

    def test_companion_key_and_url(self):
        cfg = dub_publisher.Config(source_key="live/demo", language="ja", rtmp_base="rtmp://liveforge:1935")
        self.assertEqual(dub_publisher.companion_stream_key(cfg), "live/demo@dub-ja")
        self.assertEqual(dub_publisher.companion_url(cfg), "rtmp://liveforge:1935/live/demo@dub-ja")


class DubSchedulerTests(unittest.TestCase):
    def test_silence_until_clip(self):
        scheduler = dub_publisher.DubScheduler(1000, 16000, 20)
        chunk = scheduler.next_chunk()
        self.assertEqual(len(chunk), 640)
        self.assertEqual(chunk, bytes(640))
        self.assertEqual(scheduler.position_ms, 1020)

    def test_clip_plays_at_scheduled_position(self):
        scheduler = dub_publisher.DubScheduler(1000, 16000, 20)
        clip = tone_pcm(320, 500)  # 20 ms at 16 kHz
        scheduler.schedule(1040, clip)
        self.assertEqual(scheduler.pending, 1)
        self.assertEqual(scheduler.next_chunk(), bytes(640))  # 1000-1020 silence
        self.assertEqual(scheduler.next_chunk(), bytes(640))  # 1020-1040 silence
        self.assertEqual(scheduler.next_chunk(), clip)  # 1040-1060 clip
        self.assertEqual(scheduler.next_chunk(), bytes(640))  # back to silence
        self.assertEqual(scheduler.position_ms, 1080)

    def test_clip_padded_at_end(self):
        scheduler = dub_publisher.DubScheduler(0, 16000, 20)
        scheduler.schedule(0, tone_pcm(160, 700))  # 10 ms clip
        chunk = scheduler.next_chunk()
        self.assertEqual(chunk[:320], tone_pcm(160, 700))
        self.assertEqual(chunk[320:], bytes(320))

    def test_late_clip_plays_immediately(self):
        scheduler = dub_publisher.DubScheduler(1000, 16000, 20)
        scheduler.next_chunk()
        scheduler.next_chunk()
        self.assertEqual(scheduler.position_ms, 1040)
        scheduler.schedule(1000, tone_pcm(320, 900))
        self.assertEqual(scheduler.next_chunk(), tone_pcm(320, 900))

    def test_newer_clip_truncates_older(self):
        scheduler = dub_publisher.DubScheduler(0, 16000, 20)
        scheduler.schedule(0, tone_pcm(1600, 100))  # 100 ms
        scheduler.schedule(40, tone_pcm(320, 200))  # 20 ms at 40 ms
        self.assertEqual(scheduler.next_chunk(), tone_pcm(320, 100))
        self.assertEqual(scheduler.next_chunk(), tone_pcm(320, 100))
        self.assertEqual(scheduler.next_chunk(), tone_pcm(320, 200))
        self.assertEqual(scheduler.next_chunk(), bytes(640))  # older clip does not resume
        self.assertEqual(scheduler.pending, 0)

    def test_same_start_replaces_and_future_clips(self):
        scheduler = dub_publisher.DubScheduler(0, 16000, 20)
        scheduler.schedule(0, tone_pcm(320, 100))
        scheduler.schedule(0, tone_pcm(320, 200))
        scheduler.schedule(40, tone_pcm(320, 300))
        self.assertEqual(scheduler.next_chunk(), tone_pcm(320, 200))  # 0-20 ms
        self.assertEqual(scheduler.next_chunk(), bytes(640))  # 20-40 ms gap
        self.assertEqual(scheduler.next_chunk(), tone_pcm(320, 300))  # 40-60 ms
        self.assertEqual(scheduler.next_chunk(), bytes(640))

    def test_odd_bytes_and_empty_clip(self):
        scheduler = dub_publisher.DubScheduler(0, 16000, 20)
        scheduler.schedule(0, b"")
        self.assertEqual(scheduler.pending, 0)
        scheduler.schedule(0, b"\x01\x02\x03")
        self.assertEqual(scheduler.pending, 1)
        self.assertEqual(scheduler.next_chunk()[:2], b"\x01\x02")

    def test_invalid_geometry(self):
        with self.assertRaises(ValueError):
            dub_publisher.DubScheduler(0, 16000, 0)
        with self.assertRaises(ValueError):
            dub_publisher.DubScheduler(0, 11025, 20)  # 220.5 samples per chunk


class WavConversionTests(unittest.TestCase):
    def test_decode_and_resample_stereo_24k(self):
        # 24 kHz stereo: 240 frames of 10 ms; left 1000, right 3000 -> mono 2000.
        left = tone_pcm(240, 1000)
        right = tone_pcm(240, 3000)
        interleaved = bytearray()
        left_arr = array.array("h")
        left_arr.frombytes(left)
        right_arr = array.array("h")
        right_arr.frombytes(right)
        for l_val, r_val in zip(left_arr, right_arr):
            interleaved += struct.pack("<hh", l_val, r_val)
        wav = make_wav(bytes(interleaved), rate=24000, channels=2)
        pcm = dub_publisher.decode_dub_audio(wav, 16000)
        self.assertEqual(len(pcm), 160 * 2)  # 10 ms at 16 kHz
        samples = array.array("h")
        samples.frombytes(pcm)
        self.assertAlmostEqual(samples[0], 2000, delta=1)
        self.assertAlmostEqual(samples[-1], 2000, delta=1)

    def test_decode_16k_mono_identity(self):
        pcm = tone_pcm(320, 1234)
        wav = make_wav(pcm)
        self.assertEqual(dub_publisher.decode_dub_audio(wav, 16000), pcm)

    def test_resample_upsample(self):
        pcm = struct.pack("<hh", 0, 1000)
        up = dub_publisher.resample_pcm16(pcm, 8000, 16000)
        samples = array.array("h")
        samples.frombytes(up)
        self.assertEqual(len(samples), 4)
        self.assertEqual(samples[0], 0)
        self.assertEqual(samples[-1], 1000)
        self.assertEqual(dub_publisher.resample_pcm16(b"", 8000, 16000), b"")

    def test_decode_errors(self):
        with self.assertRaisesRegex(dub_publisher.PublisherError, "invalid WAV"):
            dub_publisher.decode_wav(b"not a wav")
        eight_bit = io.BytesIO()
        with wave.open(eight_bit, "wb") as writer:
            writer.setnchannels(1)
            writer.setsampwidth(1)
            writer.setframerate(16000)
            writer.writeframes(b"\x80" * 160)
        with self.assertRaisesRegex(dub_publisher.PublisherError, "16-bit"):
            dub_publisher.decode_wav(eight_bit.getvalue())
        with self.assertRaisesRegex(dub_publisher.PublisherError, "invalid WAV"):
            dub_publisher.decode_dub_audio(b"RIFF", 16000)


class BuildCommandTests(unittest.TestCase):
    def test_build_ffmpeg_command(self):
        cfg = dub_publisher.Config(
            source_key="live/demo",
            language="ja",
            rtmp_base="rtmp://liveforge:1935",
            suffix="@dub-",
            ffmpeg="/usr/bin/ffmpeg",
            sample_rate=16000,
            aac_bitrate="64k",
        )
        command = dub_publisher.build_ffmpeg_command(cfg, 12500)
        self.assertEqual(command[0], "/usr/bin/ffmpeg")
        self.assertIn("-nostdin", command)
        self.assertEqual(command[command.index("-f")], "-f")
        self.assertIn("s16le", command)
        self.assertEqual(command[command.index("-ar") + 1], "16000")
        self.assertEqual(command[command.index("-ac") + 1], "1")
        self.assertEqual(command[command.index("-i") + 1], "pipe:0")
        self.assertEqual(command[command.index("-c:a") + 1], "aac")
        self.assertEqual(command[command.index("-b:a") + 1], "64k")
        self.assertEqual(command[command.index("-output_ts_offset") + 1], "12.500")
        self.assertEqual(command[-1], "rtmp://liveforge:1935/live/demo@dub-ja")
        self.assertEqual(command[-2], "flv")

    def test_transcript_url(self):
        cfg = dub_publisher.Config(source_key="live/demo", api_base="http://127.0.0.1:8090", query_limit=25)
        self.assertEqual(
            dub_publisher.transcript_url(cfg, 500),
            "http://127.0.0.1:8090/api/v1/transcripts/live/demo?since_ms=500&limit=25",
        )
        nested = dub_publisher.Config(source_key="app/live/a b", query_limit=5)
        self.assertIn("/api/v1/transcripts/app/live/a%20b?since_ms=0&limit=5", dub_publisher.transcript_url(nested, -5))


class PollTranscriptTests(unittest.TestCase):
    def test_poll_filters_and_sorts(self):
        payload = {
            "stream_key": "live/demo",
            "segments": [
                {"id": "s3", "start_ms": 3000, "end_ms": 4000, "text": "third"},
                {"id": "s1", "start_ms": 1000, "end_ms": 2000, "text": "first"},
                {"id": "blank", "start_ms": 0, "end_ms": 500, "text": "   "},
                {"id": "badspan", "start_ms": 500, "end_ms": 500, "text": "zero"},
                {"id": "badtype", "start_ms": "500", "end_ms": 600, "text": "string start"},
                {"id": "s2", "start_ms": 2000, "end_ms": 3000, "text": "second"},
                "not a segment",
            ],
            "total": 3,
            "truncated": False,
        }

        def respond(record):
            return 200, json.dumps(payload), "application/json"

        cfg = dub_publisher.Config(
            api_base="http://placeholder", api_token="tok-1", source_key="live/demo", query_limit=10
        )
        with FakeHTTPUpstream(respond) as upstream:
            cfg.api_base = upstream.base_url
            segments = dub_publisher.poll_transcripts(cfg, 0)
            self.assertEqual([s["id"] for s in segments], ["s1", "s2", "s3"])
            request = upstream.requests[0]
            self.assertEqual(request["method"], "GET")
            self.assertEqual(request["path"], "/api/v1/transcripts/live/demo?since_ms=0&limit=10")
            self.assertEqual(request["authorization"], "Bearer tok-1")

    def test_poll_errors(self):
        def not_found(record):
            return 404, "{}", "application/json"

        with FakeHTTPUpstream(not_found) as upstream:
            cfg = dub_publisher.Config(api_base=upstream.base_url)
            self.assertEqual(dub_publisher.poll_transcripts(cfg, 0), [])

        def broken(record):
            return 500, "{}", "application/json"

        with FakeHTTPUpstream(broken) as upstream:
            cfg = dub_publisher.Config(api_base=upstream.base_url)
            with self.assertRaisesRegex(dub_publisher.PublisherError, "HTTP 500"):
                dub_publisher.poll_transcripts(cfg, 0)

        def invalid(record):
            return 200, "not json", "application/json"

        with FakeHTTPUpstream(invalid) as upstream:
            cfg = dub_publisher.Config(api_base=upstream.base_url)
            with self.assertRaisesRegex(dub_publisher.PublisherError, "invalid JSON"):
                dub_publisher.poll_transcripts(cfg, 0)

        cfg = dub_publisher.Config(api_base=f"http://127.0.0.1:{free_port()}")
        with self.assertRaisesRegex(dub_publisher.PublisherError, "transcript poll failed"):
            dub_publisher.poll_transcripts(cfg, 0)


class RequestDubTests(unittest.TestCase):
    def test_request_dub_body_and_response(self):
        audio = make_wav(tone_pcm(160))

        def respond(record):
            return 200, audio, "audio/wav"

        cfg = dub_publisher.Config(backend_url="http://placeholder", language="ja", voice="nova")
        with FakeHTTPUpstream(respond) as upstream:
            cfg.backend_url = upstream.base_url
            result = dub_publisher.request_dub(cfg, {"text": "hello", "start_ms": 1000, "end_ms": 2000})
            self.assertEqual(result, audio)
            request = upstream.requests[0]
            self.assertEqual(request["method"], "POST")
            self.assertEqual(request["path"], "/dub")
            self.assertEqual(request["content_type"], "application/json")
            self.assertEqual(request["accept"], "audio/wav")
            self.assertEqual(
                json.loads(request["body"]),
                {"text": "hello", "language": "ja", "voice": "nova", "start_ms": 1000, "end_ms": 2000},
            )

    def test_request_dub_without_voice(self):
        def respond(record):
            return 200, make_wav(tone_pcm(160)), "audio/wav"

        cfg = dub_publisher.Config(backend_url="http://placeholder")
        with FakeHTTPUpstream(respond) as upstream:
            cfg.backend_url = upstream.base_url
            dub_publisher.request_dub(cfg, {"text": "hi", "start_ms": 0, "end_ms": 100})
            self.assertNotIn("voice", json.loads(upstream.requests[0]["body"]))

    def test_request_dub_errors(self):
        def broken(record):
            return 503, "{}", "application/json"

        cfg = dub_publisher.Config(backend_url="http://placeholder")
        with FakeHTTPUpstream(broken) as upstream:
            cfg.backend_url = upstream.base_url
            with self.assertRaisesRegex(dub_publisher.PublisherError, "HTTP 503"):
                dub_publisher.request_dub(cfg, {"text": "hi", "start_ms": 0, "end_ms": 100})
        cfg = dub_publisher.Config(backend_url=f"http://127.0.0.1:{free_port()}")
        with self.assertRaisesRegex(dub_publisher.PublisherError, "dub request failed"):
            dub_publisher.request_dub(cfg, {"text": "hi", "start_ms": 0, "end_ms": 100})


class FakeStdin:
    def __init__(self, process):
        self.process = process
        self.writes = []
        self.closed = False

    def write(self, data):
        if self.closed:
            raise ValueError("write to closed file")
        if self.process.fail_write:
            raise BrokenPipeError("broken pipe")
        self.writes.append(bytes(data))
        return len(data)

    def flush(self):
        if self.closed:
            raise ValueError("flush of closed file")

    def close(self):
        self.closed = True


class FakeProcess:
    def __init__(self, command, **kwargs):
        self.command = list(command)
        self.kwargs = kwargs
        self.stdin = FakeStdin(self)
        self.stderr = io.BytesIO(b"")
        self.returncode = None
        self.terminated = False
        self.fail_write = False

    def poll(self):
        return self.returncode

    def terminate(self):
        self.terminated = True
        self.returncode = -15

    def wait(self, timeout=None):
        return self.returncode if self.returncode is not None else 0

    def kill(self):
        self.returncode = -9


class FakePopen:
    def __init__(self):
        self.processes = []

    def __call__(self, command, **kwargs):
        process = FakeProcess(command, **kwargs)
        self.processes.append(process)
        return process


def segment(seg_id: str, start_ms: int, end_ms: int, text: str = "hello") -> dict:
    return {"id": seg_id, "start_ms": start_ms, "end_ms": end_ms, "text": text}


def tone_for(text: str) -> int:
    return 100 + (sum(text.encode("utf-8")) % 400)


def advance(publisher, chunks: int) -> None:
    """Advance exactly one chunk per step without floating point drift."""
    for _ in range(chunks):
        publisher.step(publisher.next_chunk)


class PublisherTests(unittest.TestCase):
    def make_publisher(self, segments=None, dub=None, reset_tolerance_ms: int = 30000):
        cfg = dub_publisher.Config(
            source_key="live/demo",
            language="ja",
            sample_rate=16000,
            chunk_ms=20,
            poll_interval=1.0,
            reset_tolerance_ms=reset_tolerance_ms,
        )
        popen = FakePopen()
        dub_calls = []

        def fake_poll(_cfg, since_ms):
            return list(segments or [])

        def fake_dub(_cfg, seg):
            dub_calls.append(seg)
            if dub is not None:
                return dub(seg)
            return make_wav(tone_pcm(320, tone_for(seg["text"])))

        publisher = dub_publisher.Publisher(cfg, poll=fake_poll, dub=fake_dub, popen=popen)
        return publisher, popen, dub_calls

    def test_first_segment_starts_companion_at_its_start(self):
        publisher, popen, dub_calls = self.make_publisher([segment("s1", 5000, 6000, "hello")])
        publisher.step(0.0)
        self.assertEqual(len(popen.processes), 1)
        command = popen.processes[0].command
        self.assertEqual(command[command.index("-output_ts_offset") + 1], "5.000")
        self.assertEqual(command[-1], "rtmp://liveforge:1935/live/demo@dub-ja")
        self.assertEqual(len(dub_calls), 1)
        # The first chunk at 5000 ms is fed immediately and advances the timeline.
        self.assertEqual(len(popen.processes[0].stdin.writes), 1)
        self.assertEqual(popen.processes[0].stdin.writes[0], tone_pcm(320, tone_for("hello")))
        self.assertEqual(publisher.scheduler.position_ms, 5020)
        # Polling again returns the same segment; it is not dubbed twice.
        publisher.step(1.0)
        self.assertEqual(len(dub_calls), 1)
        self.assertEqual(len(popen.processes), 1)
        self.assertEqual(len(popen.processes[0].stdin.writes), 2)

    def test_second_segment_scheduled_on_timeline(self):
        segments = [segment("s1", 1000, 1200, "one")]
        publisher, popen, _ = self.make_publisher(segments)
        publisher.step(0.0)
        segments.append(segment("s2", 1100, 1400, "two"))
        publisher.step(1.0)
        self.assertEqual(len(popen.processes), 1)
        # About 1.0 s after the anchor the scheduler is past 2000 ms.
        self.assertGreaterEqual(publisher.scheduler.position_ms, 2000)
        self.assertLessEqual(publisher.scheduler.position_ms, 2040)
        # s2 arrived late and plays immediately from the current position.
        writes = b"".join(popen.processes[0].stdin.writes)
        self.assertIn(tone_pcm(320, tone_for("two")), writes)

    def test_dub_failure_is_skipped(self):
        def failing_dub(seg):
            raise dub_publisher.PublisherError("backend down")

        publisher, popen, dub_calls = self.make_publisher([segment("s1", 1000, 2000)], dub=failing_dub)
        publisher.step(0.0)
        self.assertEqual(len(dub_calls), 1)
        self.assertEqual(len(popen.processes), 1)
        self.assertEqual(publisher.scheduler.pending, 0)
        publisher.step(1.0)
        self.assertEqual(len(dub_calls), 1)

    def test_invalid_wav_skipped(self):
        publisher, _, dub_calls = self.make_publisher([segment("s1", 1000, 2000)], dub=lambda seg: b"garbage")
        publisher.step(0.0)
        self.assertEqual(len(dub_calls), 1)
        self.assertEqual(publisher.scheduler.pending, 0)

    def test_ffmpeg_exit_restarts_at_current_position(self):
        publisher, popen, _ = self.make_publisher([segment("s1", 1000, 2000)])
        publisher.step(0.0)
        popen.processes[0].returncode = 1
        publisher.step(0.02)
        self.assertEqual(len(popen.processes), 2)
        command = popen.processes[1].command
        self.assertEqual(command[command.index("-output_ts_offset") + 1], "1.020")
        self.assertTrue(popen.processes[0].terminated)

    def test_broken_pipe_restarts(self):
        publisher, popen, _ = self.make_publisher([segment("s1", 1000, 2000)])
        publisher.step(0.0)
        popen.processes[0].fail_write = True
        publisher.step(0.02)
        self.assertEqual(len(popen.processes), 2)
        # The chunk being written was consumed before the pipe broke, so the
        # restarted process resumes at the position after that chunk.
        command = popen.processes[1].command
        self.assertEqual(command[command.index("-output_ts_offset") + 1], "1.040")

    def test_catch_up_feeds_multiple_chunks(self):
        publisher, popen, _ = self.make_publisher([segment("s1", 1000, 2000)])
        publisher.step(0.0)
        publisher.step(0.1)
        writes = popen.processes[0].stdin.writes
        # 0.0 step wrote one chunk, the 0.1 s step caught up 5 chunks in one write.
        self.assertEqual(len(writes), 2)
        self.assertEqual(len(writes[0]), 640)
        self.assertEqual(len(writes[1]), 5 * 640)
        self.assertEqual(publisher.scheduler.position_ms, 1120)

    def test_poll_error_is_logged_and_retried(self):
        calls = {"n": 0}

        def flaky(_cfg, since_ms):
            calls["n"] += 1
            if calls["n"] == 1:
                raise dub_publisher.PublisherError("boom")
            return [segment("s1", 1000, 2000)]

        cfg = dub_publisher.Config(sample_rate=16000, chunk_ms=20, poll_interval=1.0)
        popen = FakePopen()
        publisher = dub_publisher.Publisher(
            cfg, poll=flaky, dub=lambda c, s: make_wav(tone_pcm(320)), popen=popen
        )
        publisher.step(0.0)
        self.assertIsNone(publisher.scheduler)
        self.assertEqual(publisher.next_poll, 1.0)
        publisher.step(1.0)
        self.assertIsNotNone(publisher.scheduler)
        self.assertEqual(len(popen.processes), 1)

    def test_timeline_reset_on_primary_restart(self):
        segments = [segment("s1", 1000, 2000, "old one"), segment("s2", 2000, 3000, "old two")]
        publisher, popen, dub_calls = self.make_publisher(segments, reset_tolerance_ms=5000)
        publisher.step(0.0)
        self.assertEqual(publisher.scheduler.position_ms, 1020)
        # Advance 5 s along the old timeline: 1020 + 250 * 20 ms = 6020 ms.
        advance(publisher, 250)
        self.assertEqual(publisher.scheduler.position_ms, 6020)
        self.assertEqual(len(popen.processes), 1)
        # The primary restarts: new segments start near zero again, and the
        # repeated segment n1 is a duplicate of s1 by every field except id.
        segments.extend([segment("n1", 1000, 2000, "old one"), segment("n2", 3000, 4000, "new")])
        publisher.step(6.0)
        self.assertEqual(len(popen.processes), 2)
        self.assertTrue(popen.processes[0].terminated)
        command = popen.processes[1].command
        self.assertEqual(command[command.index("-output_ts_offset") + 1], "1.000")
        # The companion restarts on the new timeline: the first chunk plays the
        # newest segment at 1000 ms (n1 replaced the old-timeline s1).
        self.assertEqual(popen.processes[1].stdin.writes[0][:640], tone_pcm(320, tone_for("old one")))
        self.assertGreaterEqual(publisher.scheduler.position_ms, 1020)
        self.assertLess(publisher.scheduler.position_ms, 3000)
        # Keys near the new timeline were forgotten, so segments in the reset
        # window are dubbed again for the new timeline.
        self.assertEqual(
            [s["text"] for s in dub_calls],
            ["old one", "old two", "old one", "old two", "old one", "new"],
        )

    def test_run_stops_and_terminates_process(self):
        segments = [segment("s1", 1000, 2000)]
        cfg = dub_publisher.Config(sample_rate=16000, chunk_ms=20, poll_interval=0.5)
        popen = FakePopen()
        state = {"now": 0.0, "sleeps": 0}

        def clock():
            return state["now"]

        def sleep(seconds):
            state["now"] += seconds
            state["sleeps"] += 1

        publisher = dub_publisher.Publisher(
            cfg,
            poll=lambda c, s: list(segments),
            dub=lambda c, s: make_wav(tone_pcm(320)),
            popen=popen,
            clock=clock,
            sleep=sleep,
        )
        publisher.run(lambda: state["sleeps"] >= 5)
        self.assertEqual(state["sleeps"], 5)
        self.assertEqual(len(popen.processes), 1)
        self.assertTrue(popen.processes[0].terminated)
        self.assertGreater(publisher.scheduler.position_ms, 1000)


if __name__ == "__main__":
    unittest.main()
