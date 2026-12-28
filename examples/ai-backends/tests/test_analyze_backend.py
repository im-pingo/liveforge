"""Self-tests for examples/ai-backends/analyze/analyze_backend.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests use only the Python standard library: mock-mode logic, the VLM mode
against a local fake OpenAI-compatible upstream, and subprocess smoke tests
for the CLI entrypoint.
"""

from __future__ import annotations

import base64
import contextlib
import http.client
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
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
ANALYZE_DIR = EXAMPLES_DIR / "analyze"
sys.path.insert(0, str(ANALYZE_DIR))

import analyze_backend  # noqa: E402


def b64(data: bytes) -> str:
    return base64.b64encode(data).decode("ascii")


def video_frame(payload: bytes, frame_type: str = "video", dts_ms: int = 0, pts_ms: int = 0) -> dict:
    return {"type": frame_type, "dts_ms": dts_ms, "pts_ms": pts_ms, "payload_b64": b64(payload)}


def audio_frame(payload: bytes, dts_ms: int = 0, pts_ms: int = 0) -> dict:
    return {"type": "audio", "dts_ms": dts_ms, "pts_ms": pts_ms, "payload_b64": b64(payload)}


def jpeg_bytes(tag: bytes = b"1") -> bytes:
    return b"\xff\xd8\xff\xe0" + tag + b"\xff\xd9"


def pcm16_const(value: int, samples: int) -> bytes:
    return struct.pack("<h", value) * samples


def pcm16_sine(amplitude: float, freq_hz: float, samples: int, rate: int = 8000) -> bytes:
    import math

    out = bytearray()
    for index in range(samples):
        sample = int(32767 * amplitude * math.sin(2 * math.pi * freq_hz * index / rate))
        out += struct.pack("<h", sample)
    return bytes(out)


def make_job(
    *,
    video_frames=None,
    audio_frames=None,
    start_ms: int = 1000,
    end_ms: int = 3000,
    video_codec: str = "H264",
    audio_codec: str = "AAC",
    audio_rate: int = 48000,
) -> dict:
    job = {
        "schema_version": 1,
        "job_id": "job-1",
        "stream_key": "live/test",
        "publisher_id": "pub-1",
        "stream_instance_id": "inst-1",
        "publisher_generation": 1,
        "window": {"start_ms": start_ms, "end_ms": end_ms},
    }
    if video_frames is not None:
        job["video"] = {
            "codec": video_codec,
            "sequence_header_b64": "",
            "frames": video_frames,
        }
    if audio_frames is not None:
        job["audio"] = {
            "codec": audio_codec,
            "sequence_header_b64": "",
            "sample_rate": audio_rate,
            "channels": 1,
            "frames": audio_frames,
        }
    return job


def chat_reply(content, *, model: str = "test-model", usage=None) -> dict:
    payload = {
        "id": "chatcmpl-test",
        "object": "chat.completion",
        "model": model,
        "choices": [
            {
                "index": 0,
                "message": {"role": "assistant", "content": content},
                "finish_reason": "stop",
            }
        ],
    }
    if usage is not None:
        payload["usage"] = usage
    return payload


class _FakeOpenAIServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeOpenAI:
    """Local OpenAI-compatible upstream that records requests and replies."""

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
                record = {
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "content_type": self.headers.get("Content-Type"),
                    "body": json.loads(raw.decode("utf-8")),
                }
                outer.requests.append(record)
                status, payload = outer._respond(record)
                if isinstance(payload, dict):
                    body = json.dumps(payload).encode("utf-8")
                    content_type = "application/json"
                else:
                    body = payload
                    content_type = "text/plain"
                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(body)))
                self.send_header("Connection", "close")
                self.end_headers()
                try:
                    self.wfile.write(body)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        self._server = _FakeOpenAIServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(
            target=self._server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )

    @property
    def port(self) -> int:
        return self._server.server_address[1]

    @property
    def base_url(self) -> str:
        return f"http://127.0.0.1:{self.port}/v1"

    def __enter__(self) -> "FakeOpenAI":
        self._thread.start()
        return self

    def __exit__(self, *exc) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=2)


@contextlib.contextmanager
def running_analyze_server(cfg: analyze_backend.Config):
    server = analyze_backend.make_server(cfg, "127.0.0.1", 0)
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
        cfg = analyze_backend.Config.from_env({})
        self.assertEqual(cfg.mode, "mock")
        self.assertEqual(cfg.bind, "0.0.0.0")
        self.assertEqual(cfg.port, 9000)
        self.assertEqual(cfg.max_body_bytes, 16 << 20)
        self.assertEqual(cfg.openai_base_url, "https://api.openai.com/v1")
        self.assertEqual(cfg.openai_api_key, "")
        self.assertEqual(cfg.openai_model, "gpt-4o-mini")
        self.assertEqual(cfg.openai_timeout, 20.0)
        self.assertEqual(cfg.openai_max_images, 4)
        self.assertEqual(cfg.openai_max_tokens, 256)
        self.assertEqual(cfg.prompt, analyze_backend.DEFAULT_PROMPT)

    def test_overrides(self):
        cfg = analyze_backend.Config.from_env(
            {
                "ANALYZE_MODE": "VLM",
                "ANALYZE_BIND": "127.0.0.1",
                "ANALYZE_PORT": "9100",
                "ANALYZE_MAX_BODY_BYTES": "1024",
                "OPENAI_BASE_URL": "http://localhost:8000/v1/",
                "OPENAI_API_KEY": "  sk-secret  ",
                "OPENAI_MODEL": "qwen-vl",
                "OPENAI_TIMEOUT": "2.5",
                "OPENAI_MAX_IMAGES": "2",
                "OPENAI_MAX_TOKENS": "64",
                "ANALYZE_PROMPT": "custom prompt",
            }
        )
        self.assertEqual(cfg.mode, "vlm")
        self.assertEqual(cfg.bind, "127.0.0.1")
        self.assertEqual(cfg.port, 9100)
        self.assertEqual(cfg.max_body_bytes, 1024)
        self.assertEqual(cfg.openai_base_url, "http://localhost:8000/v1")
        self.assertEqual(cfg.openai_api_key, "sk-secret")
        self.assertEqual(cfg.openai_model, "qwen-vl")
        self.assertEqual(cfg.openai_timeout, 2.5)
        self.assertEqual(cfg.openai_max_images, 2)
        self.assertEqual(cfg.openai_max_tokens, 64)
        self.assertEqual(cfg.prompt, "custom prompt")

    def test_invalid_values(self):
        with self.assertRaises(ValueError):
            analyze_backend.Config.from_env({"ANALYZE_MODE": "vision"})
        with self.assertRaises(ValueError):
            analyze_backend.Config.from_env({"ANALYZE_PORT": "abc"})
        with self.assertRaises(ValueError):
            analyze_backend.Config.from_env({"OPENAI_MAX_IMAGES": "0"})
        with self.assertRaises(ValueError):
            analyze_backend.Config.from_env({"OPENAI_MAX_TOKENS": "0"})
        with self.assertRaises(ValueError):
            analyze_backend.Config.from_env({"OPENAI_TIMEOUT": "0"})


class ValidateJobTests(unittest.TestCase):
    def test_accepts_video_audio_and_either(self):
        analyze_backend.validate_job(make_job(video_frames=[video_frame(b"abc")]))
        analyze_backend.validate_job(make_job(audio_frames=[audio_frame(b"abc")]))
        analyze_backend.validate_job(
            make_job(video_frames=[video_frame(jpeg_bytes(), "image")], audio_frames=[audio_frame(b"x")])
        )

    def test_rejects_malformed_jobs(self):
        bad_jobs = [
            [],
            "job",
            {"window": {"start_ms": 0, "end_ms": 0}},
            {"window": {"start_ms": 10, "end_ms": 5}, "video": {"frames": []}},
            {"window": {"start_ms": 0, "end_ms": 0}, "video": {"frames": [video_frame(b"x")]}, "audio": {}},
            make_job(),
            make_job(video_frames="not-a-list"),
            make_job(video_frames=["not-a-frame"]),
            make_job(video_frames=[{"type": "video"}]),
            make_job(video_frames=[{"type": "video", "payload_b64": 12}]),
            make_job(video_frames=[{"type": "video", "payload_b64": "***not-base64***"}]),
            {"window": {"start_ms": True, "end_ms": 5}, "video": {"frames": []}},
            {"window": {"start_ms": 0, "end_ms": "5"}, "video": {"frames": []}},
            make_job(audio_frames=[audio_frame(b"x")]) | {"video": "nope"},
        ]
        for job in bad_jobs:
            with self.subTest(job=job):
                with self.assertRaises(analyze_backend.JobError):
                    analyze_backend.validate_job(job)


class MockEventTests(unittest.TestCase):
    def test_raw_video_event(self):
        payload = b"\x00\x00\x00\x01keyframe"
        job = make_job(video_frames=[video_frame(payload), video_frame(b"pframe")], end_ms=4000)
        events = analyze_backend.mock_events(job)
        self.assertEqual(len(events), 1)
        event = events[0]
        self.assertEqual(event["type"], "object")
        self.assertEqual(event["text"], "person")
        self.assertEqual(event["start_ms"], 1000)
        self.assertEqual(event["end_ms"], 4000)
        self.assertEqual(event["confidence"], 0.88)
        self.assertEqual(event["labels"], ["mock", "video"])
        self.assertEqual(event["data"], {"codec": "H264", "frames": 2, "bytes": len(payload) + 6})

    def test_jpeg_video_event(self):
        payload = jpeg_bytes()
        job = make_job(video_frames=[video_frame(payload, "image")], video_codec="JPEG")
        events = analyze_backend.mock_events(job)
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["type"], "label")
        self.assertEqual(events[0]["text"], "image window")
        self.assertEqual(events[0]["labels"], ["mock", "jpeg"])
        self.assertEqual(events[0]["data"]["codec"], "JPEG")

    def test_jpeg_detected_by_magic_bytes(self):
        self.assertTrue(analyze_backend.is_jpeg_frame({"type": "video"}, jpeg_bytes()))
        self.assertTrue(analyze_backend.is_jpeg_frame({"type": "image"}, b"anything"))
        self.assertFalse(analyze_backend.is_jpeg_frame({"type": "video"}, b"\x00\x00\x00\x01"))

    def test_audio_event_pcm_rms(self):
        payload = pcm16_const(16384, 100)
        job = make_job(audio_frames=[audio_frame(payload)], audio_codec="PCM_S16LE", audio_rate=16000)
        events = analyze_backend.mock_events(job)
        self.assertEqual(len(events), 1)
        event = events[0]
        self.assertEqual(event["type"], "transcript")
        self.assertEqual(event["text"], "mock audio window (1 frames, PCM_S16LE)")
        self.assertEqual(event["labels"], ["mock", "audio"])
        self.assertAlmostEqual(event["data"]["rms_dbfs"], -6.02, places=2)
        self.assertEqual(event["data"]["bytes"], len(payload))

    def test_audio_event_encoded_codec_has_no_rms(self):
        job = make_job(audio_frames=[audio_frame(b"\x21\x22"), audio_frame(b"\x23")], audio_codec="AAC")
        events = analyze_backend.mock_events(job)
        self.assertEqual(events[0]["text"], "mock audio window (2 frames, AAC)")
        self.assertNotIn("rms_dbfs", events[0]["data"])
        self.assertEqual(events[0]["data"]["frames"], 2)

    def test_video_and_audio_events(self):
        job = make_job(
            video_frames=[video_frame(b"\x00\x00\x00\x01")],
            audio_frames=[audio_frame(b"\x01\x02")],
            audio_codec="AAC",
        )
        events = analyze_backend.mock_events(job)
        self.assertEqual([event["type"] for event in events], ["object", "transcript"])

    def test_pcm16_rms_dbfs(self):
        self.assertIsNone(analyze_backend.pcm16_rms_dbfs(b"\x00"))
        self.assertEqual(analyze_backend.pcm16_rms_dbfs(b"\x00" * 20), -120.0)
        self.assertAlmostEqual(
            analyze_backend.pcm16_rms_dbfs(pcm16_sine(0.5, 440, 1600)), -9.03, places=2
        )
        # Odd trailing byte is ignored instead of raising.
        self.assertAlmostEqual(
            analyze_backend.pcm16_rms_dbfs(pcm16_const(16384, 10) + b"\xff"), -6.02, places=2
        )


class ExtractEventTests(unittest.TestCase):
    def setUp(self):
        self.job = make_job(start_ms=100, end_ms=200)

    def test_events_object(self):
        content = json.dumps(
            {
                "events": [
                    {
                        "type": "moderation",
                        "text": "unsafe scene",
                        "confidence": 0.87,
                        "labels": ["nsfw"],
                        "data": {"rule": "x"},
                    }
                ]
            }
        )
        events = analyze_backend.extract_events(content, self.job)
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["type"], "moderation")
        self.assertEqual(events[0]["text"], "unsafe scene")
        self.assertEqual(events[0]["confidence"], 0.87)
        self.assertEqual(events[0]["labels"], ["nsfw"])
        self.assertEqual(events[0]["data"], {"rule": "x"})
        self.assertEqual(events[0]["start_ms"], 100)
        self.assertEqual(events[0]["end_ms"], 200)

    def test_fenced_json(self):
        content = '```json\n{"events":[{"type":"label","text":"person"}]}\n```'
        events = analyze_backend.extract_events(content, self.job)
        self.assertEqual(events[0]["type"], "label")
        self.assertEqual(events[0]["text"], "person")

    def test_list_and_single_object(self):
        events = analyze_backend.extract_events('[{"text":"a"},{"text":"b"}]', self.job)
        self.assertEqual([event["text"] for event in events], ["a", "b"])
        self.assertEqual([event["type"] for event in events], ["label", "label"])

        events = analyze_backend.extract_events('{"type":"object","text":"car"}', self.job)
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["type"], "object")

    def test_plain_text_fallback(self):
        events = analyze_backend.extract_events("a person is standing", self.job)
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["type"], "label")
        self.assertEqual(events[0]["text"], "a person is standing")
        self.assertEqual(events[0]["labels"], ["vlm"])

    def test_empty_text_fallback(self):
        events = analyze_backend.extract_events("   ", self.job)
        self.assertEqual(events[0]["text"], "empty model response")

    def test_bounds_and_normalization(self):
        long_text = "x" * (analyze_backend.MAX_EVENT_TEXT + 100)
        many_labels = [f"l{i}" for i in range(analyze_backend.MAX_EVENT_LABELS + 10)]
        events = analyze_backend.extract_events(
            json.dumps(
                {
                    "events": [
                        {
                            "text": long_text,
                            "confidence": 2.5,
                            "labels": many_labels,
                            "start_ms": -5,
                            "end_ms": 150.9,
                        },
                        {"text": "low", "confidence": -1},
                        {"text": "bad conf", "confidence": "high"},
                        {"text": "huge data", "data": {"blob": "y" * (analyze_backend.MAX_EVENT_DATA_BYTES + 1)}},
                        "plain string event",
                        123,
                        None,
                    ]
                }
            ),
            self.job,
        )
        self.assertEqual(len(events), 5)
        first = events[0]
        self.assertEqual(len(first["text"]), analyze_backend.MAX_EVENT_TEXT)
        self.assertEqual(first["confidence"], 1.0)
        self.assertEqual(len(first["labels"]), analyze_backend.MAX_EVENT_LABELS)
        self.assertEqual(first["start_ms"], 100)
        self.assertEqual(first["end_ms"], 150)
        self.assertEqual(events[1]["confidence"], 0.0)
        self.assertNotIn("confidence", events[2])
        self.assertNotIn("data", events[3])
        self.assertEqual(events[4]["text"], "plain string event")

    def test_event_count_bounded(self):
        content = json.dumps({"events": [{"text": str(i)} for i in range(analyze_backend.MAX_EVENTS + 20)]})
        events = analyze_backend.extract_events(content, self.job)
        self.assertEqual(len(events), analyze_backend.MAX_EVENTS)


class VlmMessageTests(unittest.TestCase):
    def cfg(self, max_images: int = 4) -> analyze_backend.Config:
        return analyze_backend.Config(mode="vlm", openai_max_images=max_images)

    def test_image_sampling_even(self):
        frames = [video_frame(jpeg_bytes(bytes(str(i), "ascii")), dts_ms=i) for i in range(5)]
        job = make_job(video_frames=frames)
        images = analyze_backend._image_frames(job, 3)
        self.assertEqual([frame["dts_ms"] for frame, _ in images], [0, 2, 4])

    def test_image_sampling_keeps_all_when_under_limit(self):
        frames = [video_frame(jpeg_bytes(b"1")), video_frame(jpeg_bytes(b"2"))]
        images = analyze_backend._image_frames(make_job(video_frames=frames), 4)
        self.assertEqual(len(images), 2)

    def test_messages_include_audio_note(self):
        job = make_job(
            video_frames=[video_frame(jpeg_bytes(), "image")],
            audio_frames=[audio_frame(b"\x01\x02"), audio_frame(b"\x03\x04")],
            audio_codec="AAC",
            start_ms=500,
            end_ms=2500,
        )
        messages, count = analyze_backend.build_vlm_messages(job, self.cfg())
        self.assertEqual(count, 1)
        self.assertEqual(messages[0]["role"], "system")
        user = messages[1]["content"]
        self.assertEqual(user[0]["type"], "text")
        self.assertIn("Stream: live/test", user[0]["text"])
        self.assertIn("Window: 500 ms to 2500 ms", user[0]["text"])
        self.assertIn("Audio track: AAC, 2 frames (audio content is not included)", user[0]["text"])
        self.assertEqual(user[1]["type"], "image_url")
        self.assertTrue(user[1]["image_url"]["url"].startswith("data:image/jpeg;base64,"))
        decoded = base64.b64decode(user[1]["image_url"]["url"].split(",", 1)[1])
        self.assertEqual(decoded, jpeg_bytes())

    def test_vlm_requires_jpeg_frames(self):
        job = make_job(video_frames=[video_frame(b"\x00\x00\x00\x01")])
        with self.assertRaises(analyze_backend.JobError):
            analyze_backend.build_vlm_messages(job, self.cfg())
        with self.assertRaises(analyze_backend.JobError):
            analyze_backend.build_vlm_messages(make_job(audio_frames=[audio_frame(b"\x00\x00")]), self.cfg())


class HttpMockTests(unittest.TestCase):
    def test_healthz_and_not_found(self):
        with running_analyze_server(analyze_backend.Config(mode="mock", bind="127.0.0.1")) as port:
            status, body = http_request(port, "GET", "/healthz")
            self.assertEqual(status, 200)
            self.assertEqual(
                json.loads(body), {"status": "ok", "mode": "mock", "model": "gpt-4o-mini"}
            )
            status, body = http_request(port, "GET", "/missing")
            self.assertEqual(status, 404)
            status, _ = http_request(port, "POST", "/missing", body=b"{}")
            self.assertEqual(status, 404)

    def test_mock_analyze_roundtrip(self):
        cfg = analyze_backend.Config(mode="mock", bind="127.0.0.1")
        job = make_job(
            video_frames=[video_frame(b"\x00\x00\x00\x01")],
            audio_frames=[audio_frame(pcm16_const(16384, 50))],
            audio_codec="PCM_S16LE",
            audio_rate=16000,
        )
        with running_analyze_server(cfg) as port:
            status, body = post_job(port, job)
            self.assertEqual(status, 200)
            payload = json.loads(body)
            self.assertEqual([event["type"] for event in payload["events"]], ["object", "transcript"])
            self.assertNotIn("gen_ai", payload)

    def test_malformed_requests(self):
        cfg = analyze_backend.Config(mode="mock", bind="127.0.0.1", max_body_bytes=256)
        with running_analyze_server(cfg) as port:
            status, body = post_job(port, b"{not json")
            self.assertEqual(status, 400)
            self.assertIn("error", json.loads(body))

            status, body = post_job(port, {"window": {"start_ms": 5, "end_ms": 1}})
            self.assertEqual(status, 400)
            self.assertIn("must not be before", json.loads(body)["error"])

            # Valid job JSON that the VLM contract would reject is fine for mock;
            # an oversized body is rejected before parsing.
            status, body = post_job(port, b'{"x":"' + b"a" * 300 + b'"}')
            self.assertEqual(status, 413)

            status, body = post_job(port, b"\xff\xfe")
            self.assertEqual(status, 400)

    def test_missing_or_invalid_content_length(self):
        with running_analyze_server(analyze_backend.Config(mode="mock", bind="127.0.0.1")) as port:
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


class HttpVlmTests(unittest.TestCase):
    def vlm_config(self, base_url: str, *, max_images: int = 2, timeout: float = 5.0) -> analyze_backend.Config:
        return analyze_backend.Config(
            mode="vlm",
            bind="127.0.0.1",
            openai_base_url=base_url,
            openai_api_key="sk-test-key",
            openai_model="test-model",
            openai_timeout=timeout,
            openai_max_images=max_images,
            openai_max_tokens=128,
            prompt="describe the frames",
        )

    def test_vlm_roundtrip_with_usage(self):
        content = json.dumps(
            {
                "events": [
                    {
                        "type": "moderation",
                        "text": "unsafe scene",
                        "confidence": 0.87,
                        "labels": ["nsfw"],
                    },
                    {"type": "label", "text": "person"},
                ]
            }
        )

        def respond(record):
            return 200, chat_reply(
                content,
                model="test-model-2026",
                usage={"prompt_tokens": 120, "completion_tokens": 30, "total_tokens": 150},
            )

        frames = [video_frame(jpeg_bytes(bytes(str(i), "ascii")), dts_ms=i * 100) for i in range(5)]
        job = make_job(video_frames=frames, video_codec="JPEG")

        with FakeOpenAI(respond) as upstream, running_analyze_server(self.vlm_config(upstream.base_url)) as port:
            status, body = post_job(port, job)
            self.assertEqual(status, 200, body)
            payload = json.loads(body)
            self.assertEqual(
                [(event["type"], event["text"]) for event in payload["events"]],
                [("moderation", "unsafe scene"), ("label", "person")],
            )
            self.assertEqual(
                payload["gen_ai"],
                {
                    "operation": "chat",
                    "provider": "openai",
                    "request_model": "test-model",
                    "response_model": "test-model-2026",
                    "input_tokens": 120,
                    "output_tokens": 30,
                },
            )
            self.assertEqual(len(upstream.requests), 1)
            request = upstream.requests[0]
            self.assertEqual(request["path"], "/v1/chat/completions")
            self.assertEqual(request["authorization"], "Bearer sk-test-key")
            self.assertEqual(request["content_type"], "application/json")
            body_json = request["body"]
            self.assertEqual(body_json["model"], "test-model")
            self.assertEqual(body_json["temperature"], 0)
            self.assertEqual(body_json["max_tokens"], 128)
            self.assertEqual(body_json["messages"][0]["role"], "system")
            user_content = body_json["messages"][1]["content"]
            self.assertIn("describe the frames", user_content[0]["text"])
            images = [part for part in user_content if part["type"] == "image_url"]
            self.assertEqual(len(images), 2)
            decoded = [base64.b64decode(part["image_url"]["url"].split(",", 1)[1]) for part in images]
            self.assertEqual(decoded, [jpeg_bytes(b"0"), jpeg_bytes(b"4")])

    def test_vlm_plain_text_fallback_and_no_key(self):
        def respond(record):
            return 200, chat_reply("a car drives past", model="fallback-model")

        with FakeOpenAI(respond) as upstream:
            cfg = self.vlm_config(upstream.base_url)
            cfg.openai_api_key = ""
            with running_analyze_server(cfg) as port:
                job = make_job(video_frames=[video_frame(jpeg_bytes(), "image")], video_codec="JPEG")
                status, body = post_job(port, job)
                self.assertEqual(status, 200, body)
                payload = json.loads(body)
                self.assertEqual(payload["events"][0]["type"], "label")
                self.assertEqual(payload["events"][0]["text"], "a car drives past")
                self.assertEqual(payload["gen_ai"]["response_model"], "fallback-model")
                self.assertNotIn("input_tokens", payload["gen_ai"])
                self.assertIsNone(upstream.requests[0]["authorization"])

    def test_vlm_list_content_and_empty_events(self):
        def respond(record):
            return 200, chat_reply([{"type": "text", "text": '{"events": []}'}])

        with FakeOpenAI(respond) as upstream, running_analyze_server(self.vlm_config(upstream.base_url)) as port:
            job = make_job(video_frames=[video_frame(jpeg_bytes(), "image")], video_codec="JPEG")
            status, body = post_job(port, job)
            self.assertEqual(status, 200, body)
            self.assertEqual(json.loads(body)["events"], [])

    def test_vlm_requires_jpeg_frames(self):
        def respond(record):  # pragma: no cover - must not be called
            return 200, chat_reply("{}")

        with FakeOpenAI(respond) as upstream, running_analyze_server(self.vlm_config(upstream.base_url)) as port:
            job = make_job(video_frames=[video_frame(b"\x00\x00\x00\x01")])
            status, body = post_job(port, job)
            self.assertEqual(status, 422)
            self.assertIn("JPEG", json.loads(body)["error"])
            self.assertEqual(upstream.requests, [])

    def test_vlm_upstream_errors(self):
        cases = [
            ("http_500", lambda record: (500, {"error": "boom"}), 502, "HTTP 500"),
            ("no_choices", lambda record: (200, {"choices": []}), 502, "no choices"),
            ("no_choice_message", lambda record: (200, {"choices": [{}]}), 502, "no message"),
            ("invalid_json", lambda record: (200, b"<html>oops</html>"), 502, "invalid JSON"),
            ("bad_payload", lambda record: (200, {"choices": "nope"}), 502, "no choices"),
            ("bad_message", lambda record: (200, {"choices": [{"message": "nope"}]}), 502, "no message"),
        ]
        job = make_job(video_frames=[video_frame(jpeg_bytes(), "image")], video_codec="JPEG")
        for name, respond, want_status, want_text in cases:
            with self.subTest(case=name):
                with FakeOpenAI(respond) as upstream, running_analyze_server(
                    self.vlm_config(upstream.base_url)
                ) as port:
                    status, body = post_job(port, job)
                    self.assertEqual(status, want_status, body)
                    self.assertIn(want_text, json.loads(body)["error"])

    def test_vlm_upstream_timeout(self):
        def respond(record):
            time.sleep(1.0)
            return 200, chat_reply("late")

        job = make_job(video_frames=[video_frame(jpeg_bytes(), "image")], video_codec="JPEG")
        with FakeOpenAI(respond) as upstream, running_analyze_server(
            self.vlm_config(upstream.base_url, timeout=0.2)
        ) as port:
            status, body = post_job(port, job)
            self.assertEqual(status, 504, body)
            self.assertIn("timed out", json.loads(body)["error"])

    def test_vlm_usage_negative_tokens_ignored(self):
        def respond(record):
            return 200, chat_reply(
                '{"events":[]}',
                usage={"prompt_tokens": -1, "completion_tokens": True},
            )

        with FakeOpenAI(respond) as upstream, running_analyze_server(self.vlm_config(upstream.base_url)) as port:
            job = make_job(video_frames=[video_frame(jpeg_bytes(), "image")], video_codec="JPEG")
            status, body = post_job(port, job)
            self.assertEqual(status, 200, body)
            gen_ai = json.loads(body)["gen_ai"]
            self.assertNotIn("input_tokens", gen_ai)
            self.assertNotIn("output_tokens", gen_ai)

    def test_call_openai_unreachable_upstream(self):
        port = free_port()
        cfg = analyze_backend.Config(
            mode="vlm", openai_base_url=f"http://127.0.0.1:{port}/v1", openai_timeout=0.5
        )
        job = make_job(video_frames=[video_frame(jpeg_bytes(), "image")], video_codec="JPEG")
        with self.assertRaises(analyze_backend.BackendError) as ctx:
            analyze_backend.analyze_job(job, cfg)
        self.assertEqual(ctx.exception.status, 502)


class SubprocessTests(unittest.TestCase):
    def test_cli_smoke_mock(self):
        port = free_port()
        env = {
            "PATH": os.environ.get("PATH", ""),
            "ANALYZE_MODE": "mock",
            "ANALYZE_BIND": "127.0.0.1",
            "ANALYZE_PORT": str(port),
            "OPENAI_API_KEY": "sk-must-not-be-logged",
        }
        proc = subprocess.Popen(
            [sys.executable, str(ANALYZE_DIR / "analyze_backend.py")],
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
            self.assertTrue(healthy, "analyze backend did not become healthy")
            status, body = post_job(port, make_job(video_frames=[video_frame(b"\x00\x00\x00\x01")]))
            self.assertEqual(status, 200)
            self.assertEqual(json.loads(body)["events"][0]["text"], "person")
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
        env = {"PATH": os.environ.get("PATH", ""), "ANALYZE_MODE": "bogus"}
        proc = subprocess.run(
            [sys.executable, str(ANALYZE_DIR / "analyze_backend.py")],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=10,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn(b"configuration error", proc.stderr)


if __name__ == "__main__":
    unittest.main()
