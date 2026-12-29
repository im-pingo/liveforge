"""Self-tests for examples/ai-backends/asr/asr_backend.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests use only the Python standard library: mock-mode logic, the Whisper
mode against a local fake OpenAI-compatible upstream, WAV framing, and
subprocess smoke tests for the CLI entrypoint.
"""

from __future__ import annotations

import base64
import contextlib
import http.client
import io
import json
import math
import os
import pathlib
import socket
import struct
import subprocess
import sys
import threading
import time
import unittest
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
ASR_DIR = EXAMPLES_DIR / "asr"
sys.path.insert(0, str(ASR_DIR))

import asr_backend  # noqa: E402


def b64(data: bytes) -> str:
    return base64.b64encode(data).decode("ascii")


def audio_frame(payload: bytes, dts_ms: int = 0, pts_ms: int = 0) -> dict:
    return {"type": "audio", "dts_ms": dts_ms, "pts_ms": pts_ms, "payload_b64": b64(payload)}


def video_frame(payload: bytes, dts_ms: int = 0, pts_ms: int = 0) -> dict:
    return {"type": "video", "dts_ms": dts_ms, "pts_ms": pts_ms, "payload_b64": b64(payload)}


def pcm16_const(value: int, samples: int) -> bytes:
    return struct.pack("<h", value) * samples


def make_job(
    *,
    audio_frames=None,
    video_frames=None,
    start_ms: int = 1000,
    end_ms: int = 3000,
    audio_codec: str = "PCM_S16LE",
    audio_format: str = "pcm16k",
    audio_rate: int = 16000,
    audio_channels: int = 1,
) -> dict:
    job = {
        "schema_version": 1,
        "job_id": "job-asr-1",
        "stream_key": "live/demo",
        "publisher_id": "pub-1",
        "stream_instance_id": 1,
        "publisher_generation": 1,
        "window": {"start_ms": start_ms, "end_ms": end_ms},
    }
    if video_frames is not None:
        job["video"] = {"codec": "H264", "sequence_header_b64": "", "frames": video_frames}
    if audio_frames is not None:
        job["audio"] = {
            "codec": audio_codec,
            "format": audio_format,
            "sample_rate": audio_rate,
            "channels": audio_channels,
            "frames": audio_frames,
        }
    return job


def whisper_reply(segments=None, *, text: str = "", language: str = "english") -> dict:
    payload = {"task": "transcribe", "language": language, "text": text}
    if segments is not None:
        payload["segments"] = segments
    return payload


def parse_multipart(content_type: str, body: bytes):
    """Parse a multipart/form-data body into a dict of field name -> bytes."""
    boundary = content_type.split("boundary=", 1)[1].encode("ascii")
    parts = body.split(b"--" + boundary)
    fields = {}
    for part in parts:
        if not part.startswith(b"\r\n"):
            continue
        part = part[2:]
        if part.startswith(b"--"):
            continue
        header, _, data = part.partition(b"\r\n\r\n")
        if data.endswith(b"\r\n"):
            data = data[:-2]
        disposition = header.decode("utf-8")
        name = disposition.split('name="', 1)[1].split('"', 1)[0]
        fields[name] = {"header": disposition, "data": data}
    return fields


class _FakeWhisperServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeWhisper:
    """Local OpenAI-compatible transcription upstream that records requests."""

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
                raw = self.rfile.read(length)
                content_type = self.headers.get("Content-Type") or ""
                record = {
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "content_type": content_type,
                    "fields": parse_multipart(content_type, raw) if "boundary=" in content_type else {},
                }
                outer.requests.append(record)
                status, payload = outer._respond(record)
                body = payload if isinstance(payload, bytes) else json.dumps(payload).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.send_header("Connection", "close")
                self.end_headers()
                try:
                    self.wfile.write(body)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        self._server = _FakeWhisperServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(
            target=self._server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )

    @property
    def port(self) -> int:
        return self._server.server_address[1]

    @property
    def base_url(self) -> str:
        return f"http://127.0.0.1:{self.port}/v1"

    def __enter__(self) -> "FakeWhisper":
        self._thread.start()
        return self

    def __exit__(self, *exc) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=2)


@contextlib.contextmanager
def running_asr_server(cfg: asr_backend.Config):
    server = asr_backend.make_server(cfg, "127.0.0.1", 0)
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
        return response.status, response.read()
    finally:
        conn.close()


def post_job(port: int, job, timeout: float = 5.0):
    raw = job if isinstance(job, bytes) else json.dumps(job).encode("utf-8")
    return http_request(
        port, "POST", "/analyze", body=raw, headers={"Content-Type": "application/json"}, timeout=timeout
    )


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


class ConfigTests(unittest.TestCase):
    def test_defaults(self):
        cfg = asr_backend.Config.from_env({})
        self.assertEqual(cfg.mode, "mock")
        self.assertEqual(cfg.bind, "0.0.0.0")
        self.assertEqual(cfg.port, 9200)
        self.assertEqual(cfg.whisper_base_url, "https://api.openai.com/v1")
        self.assertEqual(cfg.whisper_model, "whisper-1")
        self.assertEqual(cfg.whisper_language, "")
        self.assertEqual(cfg.whisper_timeout, 60.0)

    def test_overrides(self):
        cfg = asr_backend.Config.from_env(
            {
                "ASR_MODE": "Whisper",
                "ASR_BIND": "127.0.0.1",
                "ASR_PORT": "9999",
                "ASR_MAX_BODY_BYTES": "1024",
                "WHISPER_BASE_URL": "http://127.0.0.1:1234/v1/",
                "WHISPER_API_KEY": " sk-key ",
                "WHISPER_MODEL": "large-v3",
                "WHISPER_LANGUAGE": "ja",
                "WHISPER_PROMPT": "LiveForge demo",
                "WHISPER_TIMEOUT": "5",
            }
        )
        self.assertEqual(cfg.mode, "whisper")
        self.assertEqual(cfg.bind, "127.0.0.1")
        self.assertEqual(cfg.port, 9999)
        self.assertEqual(cfg.max_body_bytes, 1024)
        self.assertEqual(cfg.whisper_base_url, "http://127.0.0.1:1234/v1")
        self.assertEqual(cfg.whisper_api_key, "sk-key")
        self.assertEqual(cfg.whisper_model, "large-v3")
        self.assertEqual(cfg.whisper_language, "ja")
        self.assertEqual(cfg.whisper_prompt, "LiveForge demo")
        self.assertEqual(cfg.whisper_timeout, 5.0)

    def test_invalid_values(self):
        with self.assertRaises(ValueError):
            asr_backend.Config.from_env({"ASR_MODE": "bogus"})
        with self.assertRaises(ValueError):
            asr_backend.Config.from_env({"WHISPER_TIMEOUT": "0"})
        with self.assertRaises(ValueError):
            asr_backend.Config.from_env({"WHISPER_TIMEOUT": "soon"})
        with self.assertRaises(ValueError):
            asr_backend.Config.from_env({"ASR_PORT": "nope"})


class ValidateJobTests(unittest.TestCase):
    def test_accepts_pcm16k_audio_only(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(100, 160))])
        self.assertIs(asr_backend.validate_job(job), job)
        self.assertIs(asr_backend.validate_asr_job(job), job)

    def test_accepts_empty_video_track(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(100, 160))], video_frames=[])
        asr_backend.validate_asr_job(job)

    def test_rejects_video_frames(self):
        job = make_job(
            audio_frames=[audio_frame(pcm16_const(100, 160))],
            video_frames=[video_frame(b"\x00\x00\x00\x01")],
        )
        asr_backend.validate_job(job)
        with self.assertRaisesRegex(asr_backend.JobError, "audio-only"):
            asr_backend.validate_asr_job(job)

    def test_rejects_non_pcm_audio(self):
        raw = make_job(audio_frames=[audio_frame(b"\x01\x02")], audio_codec="AAC", audio_format="raw")
        with self.assertRaisesRegex(asr_backend.JobError, "audio_format: pcm16k"):
            asr_backend.validate_asr_job(raw)
        rate = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))], audio_rate=8000)
        with self.assertRaisesRegex(asr_backend.JobError, "sample_rate 16000"):
            asr_backend.validate_asr_job(rate)
        stereo = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))], audio_channels=2)
        with self.assertRaisesRegex(asr_backend.JobError, "mono"):
            asr_backend.validate_asr_job(stereo)

    def test_rejects_missing_audio(self):
        with self.assertRaisesRegex(asr_backend.JobError, "requires an audio track"):
            asr_backend.validate_asr_job(make_job())
        with self.assertRaisesRegex(asr_backend.JobError, "requires an audio track"):
            asr_backend.validate_asr_job(make_job(video_frames=[video_frame(b"\x00")]))

    def test_rejects_malformed(self):
        with self.assertRaises(asr_backend.JobError):
            asr_backend.validate_job([])
        bad_window = make_job(audio_frames=[])
        bad_window["window"] = {"start_ms": 3000, "end_ms": 1000}
        with self.assertRaisesRegex(asr_backend.JobError, "must not be before"):
            asr_backend.validate_job(bad_window)
        bad_window["window"] = {"start_ms": "1000", "end_ms": 2000}
        with self.assertRaises(asr_backend.JobError):
            asr_backend.validate_job(bad_window)
        bad_frame = make_job(audio_frames=[{"payload_b64": "!!!"}])
        with self.assertRaisesRegex(asr_backend.JobError, "not valid base64"):
            asr_backend.validate_job(bad_frame)
        missing_payload = make_job(audio_frames=[{"dts_ms": 0}])
        with self.assertRaisesRegex(asr_backend.JobError, "payload_b64 must be a string"):
            asr_backend.validate_job(missing_payload)
        with self.assertRaisesRegex(asr_backend.JobError, "video or audio track"):
            asr_backend.validate_job({"window": {"start_ms": 0, "end_ms": 1}})
        no_frames = make_job(audio_frames=[])
        del no_frames["audio"]["frames"]
        with self.assertRaisesRegex(asr_backend.JobError, "frames must be a list"):
            asr_backend.validate_job(no_frames)


class AudioHelperTests(unittest.TestCase):
    def test_collect_pcm_drops_odd_tail(self):
        job = make_job(audio_frames=[audio_frame(b"\x01\x02\x03"), audio_frame(b"\x04\x05")])
        self.assertEqual(asr_backend.collect_pcm(job), b"\x01\x02\x04\x05")

    def test_build_wav_header(self):
        pcm = pcm16_const(1234, 160)
        wav = asr_backend.build_wav(pcm)
        with wave.open(io.BytesIO(wav), "rb") as reader:
            self.assertEqual(reader.getnchannels(), 1)
            self.assertEqual(reader.getsampwidth(), 2)
            self.assertEqual(reader.getframerate(), 16000)
            self.assertEqual(reader.getnframes(), 160)
            self.assertEqual(reader.readframes(160), pcm)

    def test_build_multipart_roundtrip(self):
        body = asr_backend.build_multipart(
            [("model", "whisper-1"), ("response_format", "verbose_json")],
            "file",
            "audio.wav",
            "audio/wav",
            b"RIFFdata",
            "----boundary",
        )
        self.assertTrue(body.startswith(b"------boundary\r\n"))
        self.assertTrue(body.endswith(b"------boundary--\r\n"))
        fields = parse_multipart("multipart/form-data; boundary=----boundary", body)
        self.assertEqual(fields["model"]["data"], b"whisper-1")
        self.assertEqual(fields["file"]["data"], b"RIFFdata")
        self.assertIn('filename="audio.wav"', fields["file"]["header"])
        self.assertIn("Content-Type: audio/wav", fields["file"]["header"])


class MockEventTests(unittest.TestCase):
    def test_mock_events(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(500, 160))])
        cfg = asr_backend.Config(whisper_language="ja")
        events = asr_backend.mock_events(job, cfg)
        self.assertEqual(len(events), 1)
        event = events[0]
        self.assertEqual(event["type"], "transcript")
        self.assertEqual(event["start_ms"], 1000)
        self.assertEqual(event["end_ms"], 3000)
        self.assertEqual(event["confidence"], 0.9)
        self.assertIn("1 frames, 320 bytes", event["text"])
        self.assertEqual(event["data"], {"segment_id": "job-asr-1-seg-0", "final": True, "language": "ja"})

    def test_mock_empty_window(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))], start_ms=2000, end_ms=2000)
        self.assertEqual(asr_backend.mock_events(job, asr_backend.Config()), [])


class ExtractEventTests(unittest.TestCase):
    def test_segments_offset_and_confidence(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))], start_ms=10000, end_ms=12000)
        reply = whisper_reply(
            [
                {"start": 0.0, "end": 1.5, "text": " Hello world ", "avg_logprob": -0.2},
                {"start": 1.5, "end": 2.0, "text": "again"},
                {"start": 0.2, "end": 0.3, "text": "   "},
            ],
            language="english",
        )
        events = asr_backend.extract_events(reply, job, asr_backend.Config())
        self.assertEqual(len(events), 2)
        first, second = events
        self.assertEqual((first["start_ms"], first["end_ms"]), (10000, 11500))
        self.assertEqual(first["text"], "Hello world")
        self.assertEqual(first["confidence"], round(math.exp(-0.2), 4))
        self.assertEqual(first["data"], {"segment_id": "job-asr-1-seg-0", "final": True, "language": "english"})
        self.assertEqual(first["labels"], ["asr"])
        self.assertEqual((second["start_ms"], second["end_ms"]), (11500, 12000))
        self.assertNotIn("confidence", second)
        self.assertEqual(second["data"]["segment_id"], "job-asr-1-seg-1")

    def test_segments_clamped_to_window(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))], start_ms=1000, end_ms=2000)
        reply = whisper_reply(
            [
                {"start": 0.0, "end": 5.0, "text": "long"},
                {"start": 2.0, "end": 3.0, "text": "outside"},
                {"start": -1, "end": 0.5, "text": "negative start"},
            ]
        )
        events = asr_backend.extract_events(reply, job, asr_backend.Config())
        self.assertEqual(
            [(e["text"], e["start_ms"], e["end_ms"]) for e in events],
            [("long", 1000, 2000), ("negative start", 1000, 1500)],
        )

    def test_fallback_to_text_and_empty(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))], start_ms=1000, end_ms=3000)
        cfg = asr_backend.Config(whisper_language="en")
        events = asr_backend.extract_events(whisper_reply(text="plain text", language=""), job, cfg)
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["text"], "plain text")
        self.assertEqual((events[0]["start_ms"], events[0]["end_ms"]), (1000, 3000))
        self.assertEqual(events[0]["confidence"], 0.5)
        self.assertEqual(events[0]["data"]["language"], "en")
        self.assertEqual(asr_backend.extract_events({"text": "  "}, job, cfg), [])
        self.assertEqual(asr_backend.extract_events(whisper_reply(segments=[]), job, cfg), [])

    def test_language_preference_and_truncation(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))])
        reply = whisper_reply([{"start": 0, "end": 1, "text": "x" * 9000}], language="japanese")
        events = asr_backend.extract_events(reply, job, asr_backend.Config(whisper_language="en"))
        self.assertEqual(events[0]["data"]["language"], "japanese")
        self.assertEqual(len(events[0]["text"]), asr_backend.MAX_EVENT_TEXT)
        reply = whisper_reply([{"start": 0, "end": 1, "text": "ok"}], language="")
        events = asr_backend.extract_events(reply, job, asr_backend.Config(whisper_language="en"))
        self.assertEqual(events[0]["data"]["language"], "en")

    def test_confidence_clamped(self):
        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 10))])
        reply = whisper_reply(
            [
                {"start": 0, "end": 1, "text": "a", "avg_logprob": 0.5},
                {"start": 1, "end": 2, "text": "b", "avg_logprob": -50.0},
                {"start": 1.5, "end": 2, "text": "c", "avg_logprob": "bad"},
            ]
        )
        events = asr_backend.extract_events(reply, job, asr_backend.Config())
        self.assertEqual(events[0]["confidence"], 1.0)
        self.assertEqual(events[1]["confidence"], 0.0)
        self.assertNotIn("confidence", events[2])


class HttpMockTests(unittest.TestCase):
    def test_healthz_and_not_found(self):
        cfg = asr_backend.Config(mode="mock", bind="127.0.0.1")
        with running_asr_server(cfg) as port:
            status, body = http_request(port, "GET", "/healthz")
            self.assertEqual(status, 200)
            self.assertEqual(json.loads(body), {"status": "ok", "mode": "mock", "model": "whisper-1"})
            status, _ = http_request(port, "GET", "/missing")
            self.assertEqual(status, 404)
            status, _ = http_request(port, "POST", "/missing", body=b"{}")
            self.assertEqual(status, 404)

    def test_mock_analyze_roundtrip(self):
        cfg = asr_backend.Config(mode="mock", bind="127.0.0.1")
        job = make_job(audio_frames=[audio_frame(pcm16_const(1000, 1600))])
        with running_asr_server(cfg) as port:
            status, body = post_job(port, job)
        self.assertEqual(status, 200, body)
        payload = json.loads(body)
        self.assertEqual(len(payload["events"]), 1)
        event = payload["events"][0]
        self.assertEqual(event["type"], "transcript")
        self.assertEqual(event["start_ms"], 1000)
        self.assertEqual(event["end_ms"], 3000)
        self.assertEqual(event["data"]["final"], True)
        self.assertEqual(event["data"]["segment_id"], "job-asr-1-seg-0")

    def test_malformed_requests(self):
        cfg = asr_backend.Config(mode="mock", bind="127.0.0.1")
        with running_asr_server(cfg) as port:
            status, _ = post_job(port, b"not json")
            self.assertEqual(status, 400)
            status, _ = post_job(port, [])
            self.assertEqual(status, 400)
            status, body = post_job(port, make_job(audio_frames=[audio_frame(b"\x00\x01")], audio_codec="AAC"))
            self.assertEqual(status, 422)
            self.assertIn(b"pcm16k", body)
            status, body = post_job(
                port,
                make_job(
                    audio_frames=[audio_frame(b"\x00\x01")],
                    video_frames=[video_frame(b"\x00\x00\x00\x01")],
                ),
            )
            self.assertEqual(status, 422)
            self.assertIn(b"audio-only", body)
            status, body = post_job(port, make_job(video_frames=[video_frame(b"\x00\x00\x00\x01")]))
            self.assertEqual(status, 422)
            self.assertIn(b"requires an audio track", body)
            status, body = post_job(port, make_job())
            self.assertEqual(status, 400)
            self.assertIn(b"video or audio track", body)
            bad_frame = make_job(audio_frames=[{"payload_b64": "!!!"}])
            status, body = post_job(port, bad_frame)
            self.assertEqual(status, 400)
            self.assertIn(b"not valid base64", body)
            bad_window = make_job(audio_frames=[])
            bad_window["window"] = {"start_ms": 5, "end_ms": 1}
            status, body = post_job(port, bad_window)
            self.assertEqual(status, 400)
            self.assertIn("must not be before", json.loads(body)["error"])

    def test_missing_or_invalid_content_length(self):
        cfg = asr_backend.Config(mode="mock", bind="127.0.0.1")
        with running_asr_server(cfg) as port:
            with socket.create_connection(("127.0.0.1", port), timeout=2) as sock:
                sock.sendall(b"POST /analyze HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n")
                response = sock.recv(4096)
            self.assertIn(b" 411 ", response.split(b"\r\n", 1)[0])

            with socket.create_connection(("127.0.0.1", port), timeout=2) as sock:
                sock.sendall(
                    b"POST /analyze HTTP/1.1\r\nHost: test\r\nContent-Length: abc\r\n"
                    b"Connection: close\r\n\r\n"
                )
                response = sock.recv(4096)
            self.assertIn(b" 400 ", response.split(b"\r\n", 1)[0])

    def test_body_too_large(self):
        cfg = asr_backend.Config(mode="mock", bind="127.0.0.1", max_body_bytes=64)
        with running_asr_server(cfg) as port:
            status, _ = post_job(port, make_job(audio_frames=[audio_frame(pcm16_const(0, 160))]))
        self.assertEqual(status, 413)


class HttpWhisperTests(unittest.TestCase):
    def whisper_config(self, base_url: str, **overrides) -> asr_backend.Config:
        cfg = asr_backend.Config(
            mode="whisper",
            bind="127.0.0.1",
            whisper_base_url=base_url,
            whisper_api_key="sk-test-key",
            whisper_model="whisper-1",
            whisper_timeout=5.0,
        )
        for name, value in overrides.items():
            setattr(cfg, name, value)
        return cfg

    def test_whisper_roundtrip(self):
        def respond(record):
            return 200, whisper_reply(
                [
                    {"start": 0.0, "end": 0.5, "text": " hello", "avg_logprob": -0.1},
                    {"start": 0.5, "end": 1.0, "text": "world"},
                ],
                language="english",
            )

        job = make_job(audio_frames=[audio_frame(pcm16_const(2000, 16000))], start_ms=5000, end_ms=7000)
        cfg = self.whisper_config("placeholder", whisper_language="en", whisper_prompt="names: LiveForge")
        with FakeWhisper(respond) as upstream:
            cfg.whisper_base_url = upstream.base_url
            with running_asr_server(cfg) as port:
                status, body = post_job(port, job)
            self.assertEqual(status, 200, body)
            payload = json.loads(body)
            self.assertEqual(
                [(e["text"], e["start_ms"], e["end_ms"]) for e in payload["events"]],
                [("hello", 5000, 5500), ("world", 5500, 6000)],
            )
            self.assertEqual(payload["events"][0]["confidence"], round(math.exp(-0.1), 4))
            self.assertEqual(payload["events"][0]["data"]["language"], "english")
            self.assertEqual(len(upstream.requests), 1)
            request = upstream.requests[0]
            self.assertEqual(request["path"], "/v1/audio/transcriptions")
            self.assertEqual(request["authorization"], "Bearer sk-test-key")
            fields = request["fields"]
            self.assertEqual(fields["model"]["data"], b"whisper-1")
            self.assertEqual(fields["response_format"]["data"], b"verbose_json")
            self.assertEqual(fields["language"]["data"], b"en")
            self.assertEqual(fields["prompt"]["data"], b"names: LiveForge")
            self.assertIn('filename="audio.wav"', fields["file"]["header"])
            wav_bytes = fields["file"]["data"]
            self.assertEqual(wav_bytes[:4], b"RIFF")
            with wave.open(io.BytesIO(wav_bytes), "rb") as reader:
                self.assertEqual(reader.getframerate(), 16000)
                self.assertEqual(reader.getnframes(), 16000)

    def test_whisper_without_key_or_optional_fields(self):
        def respond(record):
            return 200, whisper_reply(text="single segment")

        job = make_job(audio_frames=[audio_frame(pcm16_const(100, 160))])
        cfg = self.whisper_config("placeholder")
        cfg.whisper_api_key = ""
        with FakeWhisper(respond) as upstream:
            cfg.whisper_base_url = upstream.base_url
            with running_asr_server(cfg) as port:
                status, body = post_job(port, job)
            self.assertEqual(status, 200, body)
            payload = json.loads(body)
            self.assertEqual(payload["events"][0]["text"], "single segment")
            self.assertEqual(payload["events"][0]["confidence"], 0.5)
            request = upstream.requests[0]
            self.assertIsNone(request["authorization"])
            self.assertNotIn("language", request["fields"])
            self.assertNotIn("prompt", request["fields"])

    def test_whisper_empty_audio_skips_upstream(self):
        def respond(record):  # pragma: no cover - must not be called
            return 200, whisper_reply(text="unexpected")

        job = make_job(audio_frames=[audio_frame(b"")])
        with FakeWhisper(respond) as upstream:
            cfg = self.whisper_config(upstream.base_url)
            with running_asr_server(cfg) as port:
                status, body = post_job(port, job)
            self.assertEqual(status, 200, body)
            self.assertEqual(json.loads(body)["events"], [])
            self.assertEqual(upstream.requests, [])

    def test_whisper_upstream_errors(self):
        def respond(record):
            return 500, {"error": "boom"}

        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 160))])
        with FakeWhisper(respond) as upstream:
            cfg = self.whisper_config(upstream.base_url)
            with running_asr_server(cfg) as port:
                status, body = post_job(port, job)
        self.assertEqual(status, 502)
        self.assertIn(b"HTTP 500", body)

    def test_whisper_invalid_json_and_non_object(self):
        for payload in (b"not json", b"[1, 2]"):
            def respond(record, payload=payload):
                return 200, payload

            job = make_job(audio_frames=[audio_frame(pcm16_const(0, 160))])
            with FakeWhisper(respond) as upstream:
                cfg = self.whisper_config(upstream.base_url)
                with running_asr_server(cfg) as port:
                    status, body = post_job(port, job)
            self.assertEqual(status, 502, body)

    def test_whisper_upstream_timeout(self):
        def respond(record):
            time.sleep(1.0)
            return 200, whisper_reply(text="late")

        job = make_job(audio_frames=[audio_frame(pcm16_const(0, 160))])
        with FakeWhisper(respond) as upstream:
            cfg = self.whisper_config(upstream.base_url, whisper_timeout=0.2)
            with running_asr_server(cfg) as port:
                status, body = post_job(port, job, timeout=5.0)
        self.assertEqual(status, 504, body)

    def test_call_whisper_unreachable_upstream(self):
        cfg = self.whisper_config(f"http://127.0.0.1:{free_port()}/v1", whisper_timeout=1.0)
        with self.assertRaises(asr_backend.BackendError) as ctx:
            asr_backend.call_whisper(asr_backend.build_wav(pcm16_const(0, 10)), cfg)
        self.assertEqual(ctx.exception.status, 502)


class SubprocessTests(unittest.TestCase):
    def test_cli_smoke_mock(self):
        port = free_port()
        env = {
            "PATH": os.environ.get("PATH", ""),
            "ASR_MODE": "mock",
            "ASR_BIND": "127.0.0.1",
            "ASR_PORT": str(port),
            "WHISPER_API_KEY": "sk-must-not-be-logged",
        }
        proc = subprocess.Popen(
            [sys.executable, str(ASR_DIR / "asr_backend.py")],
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
                    status, body = http_request(port, "GET", "/healthz", timeout=0.5)
                    if status == 200:
                        healthy = True
                        break
                except (ConnectionError, OSError):
                    time.sleep(0.05)
            self.assertTrue(healthy, "asr backend did not become healthy")
            status, body = post_job(port, make_job(audio_frames=[audio_frame(pcm16_const(0, 160))]))
            self.assertEqual(status, 200)
            self.assertEqual(json.loads(body)["events"][0]["type"], "transcript")
        finally:
            proc.terminate()
            try:
                stdout, stderr = proc.communicate(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                stdout, stderr = proc.communicate()
        self.assertEqual(proc.returncode, 0, stderr.decode("utf-8", "replace"))
        self.assertNotIn(b"sk-must-not-be-logged", stderr)
        self.assertIn(b"key=set", stderr)

    def test_cli_rejects_bad_config(self):
        env = {"PATH": os.environ.get("PATH", ""), "ASR_MODE": "bogus"}
        proc = subprocess.run(
            [sys.executable, str(ASR_DIR / "asr_backend.py")],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=10,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn(b"configuration error", proc.stderr)


if __name__ == "__main__":
    unittest.main()
