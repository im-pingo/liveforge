"""Self-tests for examples/ai-backends/danmaku/danmaku_bridge.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests cover JSON Lines parsing and bounds, posting to the viewer chat
API against a fake LiveForge server (headers, body, error classification),
bounded deduplication, rate limiting, retries, and the CLI exit codes.
"""

from __future__ import annotations

import json
import os
import pathlib
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
DANMAKU_DIR = EXAMPLES_DIR / "danmaku"
sys.path.insert(0, str(DANMAKU_DIR))

import danmaku_bridge  # noqa: E402

SCRIPT = DANMAKU_DIR / "danmaku_bridge.py"


class _FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeChatServer:
    """Fake LiveForge chat management API recording every POST."""

    def __init__(self):
        outer = self
        self.requests = []
        self.responses = []

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format, *args):  # noqa: A002 - stdlib signature
                pass

            def do_POST(self):  # noqa: N802 - stdlib naming
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                outer.requests.append({
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "content_type": self.headers.get("Content-Type"),
                    "body": raw,
                })
                if outer.responses:
                    status, payload = outer.responses.pop(0)
                else:
                    status, payload = 201, {"id": "msg_test", "kind": "bot", "text": "ok"}
                data = json.dumps(payload).encode("utf-8")
                try:
                    self.send_response(status)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(data)))
                    self.send_header("Connection", "close")
                    self.end_headers()
                    self.wfile.write(data)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        self._server = _FakeServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(
            target=self._server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )
        self._thread.start()

    @property
    def base_url(self):
        host, port = self._server.server_address[:2]
        return f"http://{host}:{port}"

    def close(self):
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=2)

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()


class FakeClock:
    def __init__(self):
        self.value = 100.0
        self.sleeps = []

    def now(self):
        return self.value

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.value += seconds


class ParseTests(unittest.TestCase):
    def test_parse_minimal_line(self):
        message = danmaku_bridge.parse_line('{"text": "hello"}')
        self.assertEqual(message.text, "hello")
        self.assertEqual(message.name, "")
        self.assertEqual(message.kind, "bot")
        self.assertEqual(message.dedupe_id, "")

    def test_parse_full_line_and_default_kind(self):
        message = danmaku_bridge.parse_line(
            '{"id": "c-1", "name": " alice ", "text": "  hi there  ", "kind": "system"}'
        )
        self.assertEqual(
            (message.dedupe_id, message.name, message.text, message.kind),
            ("c-1", "alice", "hi there", "system"),
        )
        message = danmaku_bridge.parse_line('{"text": "x"}', default_kind="system")
        self.assertEqual(message.kind, "system")

    def test_name_truncated_to_64_bytes(self):
        message = danmaku_bridge.parse_line(json.dumps({"name": "n" * 100, "text": "x"}))
        self.assertEqual(len(message.name.encode("utf-8")), 64)
        message = danmaku_bridge.parse_line(json.dumps({"name": "汉" * 30, "text": "x"}))
        self.assertEqual(message.name, "汉" * 21)
        self.assertLessEqual(len(message.name.encode("utf-8")), 64)

    def test_text_limit_boundary(self):
        message = danmaku_bridge.parse_line(json.dumps({"text": "x" * 4096}))
        self.assertEqual(len(message.text), 4096)
        with self.assertRaises(danmaku_bridge.BridgeError):
            danmaku_bridge.parse_line(json.dumps({"text": "x" * 4097}))

    def test_line_size_bound(self):
        with self.assertRaises(danmaku_bridge.BridgeError):
            danmaku_bridge.parse_line('{"text": "' + "a" * 70000 + '"}')

    def test_rejects_invalid_lines(self):
        cases = [
            "not json",
            "[]",
            '"text"',
            '{"name": "a"}',
            '{"text": "   "}',
            '{"text": 5}',
            '{"text": "x", "ts": 1}',
            '{"text": "x", "kind": "chat"}',
            json.dumps({"id": "i" * 129, "text": "x"}),
            json.dumps({"text": "x", "name": 3}),
            json.dumps({"text": "x", "id": 3}),
        ]
        for raw in cases:
            with self.subTest(raw=raw[:40]):
                with self.assertRaises(danmaku_bridge.BridgeError):
                    danmaku_bridge.parse_line(raw)


class PostTests(unittest.TestCase):
    def setUp(self):
        self.server = FakeChatServer()
        self.addCleanup(self.server.close)

    def test_post_message(self):
        cfg = danmaku_bridge.Config(stream_key="live/demo", base_url=self.server.base_url, token="tok-1")
        message = danmaku_bridge.DanmakuMessage(text="hello", name="alice", kind="bot", dedupe_id="c1")
        result = danmaku_bridge.post_message(cfg, message)
        self.assertEqual(result["id"], "msg_test")
        request = self.server.requests[0]
        self.assertEqual(request["path"], "/api/v1/chat/streams/live/demo")
        self.assertEqual(request["authorization"], "Bearer tok-1")
        self.assertEqual(request["content_type"], "application/json")
        self.assertEqual(json.loads(request["body"]), {"text": "hello", "kind": "bot", "name": "alice"})

    def test_post_message_omits_empty_name_and_token(self):
        cfg = danmaku_bridge.Config(stream_key="live/demo", base_url=self.server.base_url + "/")
        danmaku_bridge.post_message(cfg, danmaku_bridge.DanmakuMessage(text="hi", kind="system"))
        request = self.server.requests[0]
        self.assertIsNone(request["authorization"])
        self.assertEqual(json.loads(request["body"]), {"text": "hi", "kind": "system"})

    def test_error_classification(self):
        cases = [
            (500, {"error": "hub closed"}, True, False),
            (429, {"error": "too many streams"}, True, False),
            (400, {"error": "kind must be bot or system"}, False, False),
            (403, {"error": "chat is not enabled for this stream"}, False, True),
            (401, {"error": "unauthorized"}, False, True),
        ]
        for status, payload, retryable, fatal in cases:
            with self.subTest(status=status):
                self.server.responses.append((status, payload))
                cfg = danmaku_bridge.Config(stream_key="live/demo", base_url=self.server.base_url)
                with self.assertRaises(danmaku_bridge.BridgeError) as ctx:
                    danmaku_bridge.post_message(cfg, danmaku_bridge.DanmakuMessage(text="hi"))
                self.assertEqual(ctx.exception.status, status)
                self.assertEqual(ctx.exception.retryable, retryable)
                self.assertEqual(ctx.exception.fatal, fatal)
                self.assertIn(str(status), str(ctx.exception))


class DedupeTests(unittest.TestCase):
    def test_bounded_dedupe(self):
        seen = danmaku_bridge.DedupeSet(2)
        self.assertTrue(seen.add("a"))
        self.assertTrue(seen.add("b"))
        self.assertFalse(seen.add("a"))
        self.assertTrue(seen.add("c"))
        self.assertTrue(seen.add("a"))

    def test_disabled_dedupe(self):
        seen = danmaku_bridge.DedupeSet(0)
        self.assertTrue(seen.add("a"))
        self.assertTrue(seen.add("a"))


class ProcessTests(unittest.TestCase):
    def setUp(self):
        self.server = FakeChatServer()
        self.addCleanup(self.server.close)

    def cfg(self, **overrides):
        values = dict(stream_key="live/demo", base_url=self.server.base_url, rate=0.0)
        values.update(overrides)
        return danmaku_bridge.Config(**values)

    def test_processes_valid_skips_invalid_and_duplicates(self):
        lines = [
            '{"id": "c1", "name": "alice", "text": "hello"}',
            "",
            "not json",
            '{"id": "c1", "name": "alice", "text": "hello"}',
            '{"text": "second", "kind": "system"}',
        ]
        warnings = []
        stats = danmaku_bridge.process_lines(lines, self.cfg(), warn=warnings.append)
        self.assertEqual(stats, {
            "stream_key": "live/demo", "read": 4, "posted": 2,
            "skipped": 1, "duplicates": 1, "failed": 0,
        })
        self.assertEqual(len(self.server.requests), 2)
        self.assertEqual(len(warnings), 1)
        self.assertIn("line 3", warnings[0])

    def test_dry_run_counts_without_posting(self):
        lines = [
            '{"text": "a"}', '{"text": "b"}',
            '{"id": "x", "text": "c"}', '{"id": "x", "text": "c"}', "bad",
        ]
        stats = danmaku_bridge.process_lines(lines, self.cfg(dry_run=True), warn=lambda message: None)
        self.assertTrue(stats["dry_run"])
        self.assertEqual(stats["planned"], 3)
        self.assertEqual(stats["posted"], 0)
        self.assertEqual(stats["duplicates"], 1)
        self.assertEqual(stats["skipped"], 1)
        self.assertEqual(self.server.requests, [])

    def test_rate_limit_sleeps_between_posts(self):
        clock = FakeClock()
        stats = danmaku_bridge.process_lines(
            ['{"text": "a"}', '{"text": "b"}', '{"text": "c"}'],
            self.cfg(rate=2.0), now=clock.now, sleep=clock.sleep,
        )
        self.assertEqual(stats["posted"], 3)
        self.assertEqual(clock.sleeps, [0.5, 0.5])

    def test_retry_then_success(self):
        self.server.responses.append((500, {"error": "hub closed"}))
        warnings = []
        stats = danmaku_bridge.process_lines(
            ['{"text": "a"}'], self.cfg(retries=1, retry_delay=0.0), warn=warnings.append
        )
        self.assertEqual((stats["posted"], stats["failed"]), (1, 0))
        self.assertEqual(len(self.server.requests), 2)
        self.assertEqual(warnings, [])

    def test_non_retryable_failure_counts_failed_and_continues(self):
        self.server.responses.append((400, {"error": "text must be non-empty UTF-8 text of at most 4096 bytes"}))
        warnings = []
        stats = danmaku_bridge.process_lines(
            ['{"text": "a"}', '{"text": "b"}'], self.cfg(), warn=warnings.append
        )
        self.assertEqual((stats["posted"], stats["failed"]), (1, 1))
        self.assertEqual(len(self.server.requests), 2)
        self.assertIn("400", warnings[0])

    def test_fatal_auth_error_aborts(self):
        self.server.responses.append((403, {"error": "chat is not enabled for this stream"}))
        with self.assertRaises(danmaku_bridge.BridgeError) as ctx:
            danmaku_bridge.process_lines(
                ['{"text": "a"}', '{"text": "b"}'], self.cfg(), warn=lambda message: None
            )
        self.assertTrue(ctx.exception.fatal)
        self.assertEqual(len(self.server.requests), 1)


class CliTests(unittest.TestCase):
    def setUp(self):
        self.server = FakeChatServer()
        self.addCleanup(self.server.close)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def run_cli(self, *args, stdin="", env=None):
        merged = os.environ.copy()
        merged.pop("LIVEFORGE_URL", None)
        merged.pop("LIVEFORGE_TOKEN", None)
        if env:
            merged.update(env)
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            input=stdin, capture_output=True, text=True, env=merged,
        )

    def base_args(self):
        return [
            "--stream-key", "live/demo", "--base-url", self.server.base_url,
            "--token", "tok-cli", "--rate", "0",
        ]

    def test_posts_stdin_feed(self):
        stdin = "\n".join([
            '{"id": "c1", "name": "alice", "text": "hello"}',
            "not json",
            '{"id": "c1", "name": "alice", "text": "hello"}',
            '{"text": "second", "kind": "system"}',
        ]) + "\n"
        result = self.run_cli(*self.base_args(), stdin=stdin)
        self.assertEqual(result.returncode, 0, result.stderr)
        stats = json.loads(result.stdout)
        self.assertEqual((stats["posted"], stats["skipped"], stats["duplicates"], stats["failed"]), (2, 1, 1, 0))
        self.assertIn("warning: line 2", result.stderr)
        bodies = [json.loads(request["body"]) for request in self.server.requests]
        self.assertEqual(bodies[0], {"text": "hello", "kind": "bot", "name": "alice"})
        self.assertEqual(bodies[1], {"text": "second", "kind": "system"})
        self.assertEqual(self.server.requests[0]["authorization"], "Bearer tok-cli")

    def test_file_input_and_dry_run(self):
        path = os.path.join(self.tmp.name, "feed.jsonl")
        with open(path, "w", encoding="utf-8") as handle:
            handle.write('{"text": "one"}\n{"text": "two"}\n')
        args = ["--stream-key", "live/demo", "--base-url", self.server.base_url, "--file", path, "--dry-run"]
        result = self.run_cli(*args)
        self.assertEqual(result.returncode, 0, result.stderr)
        stats = json.loads(result.stdout)
        self.assertTrue(stats["dry_run"])
        self.assertEqual(stats["planned"], 2)
        self.assertEqual(stats["posted"], 0)
        self.assertEqual(self.server.requests, [])

    def test_env_defaults(self):
        env = {"LIVEFORGE_URL": self.server.base_url, "LIVEFORGE_TOKEN": "tok-env"}
        result = self.run_cli("--stream-key", "live/demo", "--rate", "0", stdin='{"text": "hi"}\n', env=env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.server.requests[0]["authorization"], "Bearer tok-env")
        self.assertEqual(self.server.requests[0]["path"], "/api/v1/chat/streams/live/demo")

    def test_retry_and_error_exit_codes(self):
        self.server.responses.append((500, {"error": "hub closed"}))
        result = self.run_cli(*self.base_args(), "--retries", "1", "--retry-delay", "0", stdin='{"text": "a"}\n')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)["posted"], 1)

        self.server.responses.append((403, {"error": "chat is not enabled for this stream"}))
        result = self.run_cli(*self.base_args(), stdin='{"text": "a"}\n')
        self.assertEqual(result.returncode, 1)
        self.assertIn("403", result.stderr)
        self.assertIn("chat is not enabled for this stream", result.stderr)

    def test_invalid_options_exit_2(self):
        cases = [
            (["--stream-key", "live/demo", "--rate", "-1"], "--rate"),
            (["--stream-key", "live/demo", "--dedupe-size", "-1"], "--dedupe-size"),
            (["--stream-key", "live/demo", "--timeout", "0"], "--timeout"),
            (["--stream-key", "live/demo", "--retries", "11"], "--retries"),
            (["--stream-key", "bad key"], "stream key"),
            (["--stream-key", "live/demo", "--base-url", "ftp://h"], "--base-url"),
            (["--stream-key", "live/demo", "--file", os.path.join(self.tmp.name, "missing.jsonl")], "input file"),
        ]
        for args, needle in cases:
            with self.subTest(needle=needle):
                result = self.run_cli(*args, stdin="")
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(needle, result.stderr)
        self.assertEqual(self.server.requests, [])


if __name__ == "__main__":
    unittest.main()
