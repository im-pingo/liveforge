"""Self-tests for examples/ai-backends/summarize/summarize_backend.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests cover prompt building, model reply parsing and bounds, and the full
CLI against a fake LiveForge API and a fake OpenAI-compatible server.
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
SUMMARIZE_DIR = EXAMPLES_DIR / "summarize"
sys.path.insert(0, str(SUMMARIZE_DIR))

import summarize_backend  # noqa: E402

SCRIPT = SUMMARIZE_DIR / "summarize_backend.py"


class _FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeServer:
    def __init__(self):
        outer = self
        self.requests = []
        self.get_response = (200, {"segments": []})
        self.put_response = (200, {"stream_key": "live/meeting"})
        self.chat_content = json.dumps({"summary": "short", "chapters": []})

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format, *args):  # noqa: A002 - stdlib signature
                pass

            def _record(self):
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                outer.requests.append({
                    "method": self.command,
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "body": raw,
                })

            def _send(self, status, payload):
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

            def do_GET(self):  # noqa: N802
                self._record()
                self._send(*outer.get_response)

            def do_PUT(self):  # noqa: N802
                self._record()
                self._send(*outer.put_response)

            def do_POST(self):  # noqa: N802
                self._record()
                if self.path.endswith("/chat/completions"):
                    self._send(200, {"choices": [{"message": {"role": "assistant", "content": outer.chat_content}}]})
                else:
                    self._send(404, {"error": "not found"})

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


class ParseTests(unittest.TestCase):
    def test_parse_plain_and_fenced(self):
        content = json.dumps({
            "summary": "  hello world ",
            "language": " en ",
            "chapters": [
                {"start_ms": 0, "end_ms": 1000, "title": " Intro ", "summary": " welcome "},
                {"start_ms": "1000", "end_ms": 2000.0, "title": "Demo"},
            ],
        })
        plain = summarize_backend.parse_model_reply(content)
        self.assertEqual(plain["summary"], "hello world")
        self.assertEqual(plain["language"], "en")
        self.assertEqual(plain["chapters"][0], {"start_ms": 0, "end_ms": 1000, "title": "Intro", "summary": "welcome"})
        self.assertEqual(plain["chapters"][1], {"start_ms": 1000, "end_ms": 2000, "title": "Demo"})
        fenced = summarize_backend.parse_model_reply("```json\n" + content + "\n```")
        self.assertEqual(fenced, plain)

    def test_sorts_drops_and_clamps_chapters(self):
        chapters = [
            {"start_ms": 2000, "end_ms": 3000, "title": "second"},
            {"start_ms": 0, "end_ms": 1000, "title": "first"},
            {"start_ms": 500, "end_ms": 1500, "title": "overlap"},
            {"start_ms": 1000, "end_ms": 1000, "title": "empty"},
            {"start_ms": -5, "end_ms": 1000, "title": "negative"},
            {"start_ms": 4000, "end_ms": 5000, "title": "  "},
            {"start_ms": 3000, "end_ms": 3000 + 10 * summarize_backend.MAX_CHAPTER_SPAN_MS, "title": "long"},
            {"start_ms": True, "end_ms": 5000, "title": "bool"},
            "not a chapter",
        ]
        got = summarize_backend.parse_model_reply(json.dumps({"summary": "", "chapters": chapters}))["chapters"]
        self.assertEqual([c["title"] for c in got], ["first", "second", "long"])
        self.assertEqual(got[0]["start_ms"], 0)
        self.assertEqual(got[1]["start_ms"], 2000)
        self.assertEqual(got[2]["end_ms"], 3000 + summarize_backend.MAX_CHAPTER_SPAN_MS)

    def test_caps_chapter_count(self):
        chapters = [
            {"start_ms": i * 1000, "end_ms": (i + 1) * 1000, "title": f"c{i}"}
            for i in range(250)
        ]
        got = summarize_backend.parse_model_reply(json.dumps({"summary": "many", "chapters": chapters}))["chapters"]
        self.assertEqual(len(got), summarize_backend.MAX_CHAPTERS)
        self.assertEqual(got[0]["title"], "c0")
        self.assertEqual(got[-1]["title"], "c199")

    def test_truncates_utf8_fields(self):
        reply = {
            "summary": "a" * (summarize_backend.MAX_SUMMARY_BYTES + 100),
            "language": "l" * 64,
            "chapters": [{
                "start_ms": 0,
                "end_ms": 1000,
                "title": "é" * 300,
                "summary": "s" * (summarize_backend.MAX_CHAPTER_SUMMARY_BYTES + 100),
            }],
        }
        got = summarize_backend.parse_model_reply(json.dumps(reply))
        self.assertEqual(len(got["summary"].encode("utf-8")), summarize_backend.MAX_SUMMARY_BYTES)
        self.assertEqual(len(got["language"].encode("utf-8")), summarize_backend.MAX_LANGUAGE_BYTES)
        title = got["chapters"][0]["title"].encode("utf-8")
        self.assertLessEqual(len(title), summarize_backend.MAX_CHAPTER_TITLE_BYTES)
        title.decode("utf-8")
        self.assertEqual(
            len(got["chapters"][0]["summary"].encode("utf-8")),
            summarize_backend.MAX_CHAPTER_SUMMARY_BYTES,
        )

    def test_rejects_invalid_replies(self):
        for content in ("not json", "[]", '{"other": 1}', '{"summary": "  ", "chapters": []}'):
            with self.subTest(content=content):
                with self.assertRaises(summarize_backend.SummarizeError):
                    summarize_backend.parse_model_reply(content)


class PromptTests(unittest.TestCase):
    def test_build_prompt_lines(self):
        prompt = summarize_backend.build_prompt([
            {"start_ms": 0, "end_ms": 1000, "text": " hello "},
            {"start_ms": 1000, "end_ms": 2000, "text": "   "},
            {"start_ms": 2000, "end_ms": 3000, "text": "world\r\nnext"},
        ])
        self.assertEqual(prompt, "[0-1000] hello\n[2000-3000] world\nnext")

    def test_build_prompt_truncation(self):
        prompt = summarize_backend.build_prompt([
            {"start_ms": 0, "end_ms": 1000, "text": "first"},
            {"start_ms": 1000, "end_ms": 2000, "text": "second"},
        ], max_chars=20)
        self.assertEqual(prompt, "[0-1000] first\n(transcript truncated)")

    def test_build_prompt_empty(self):
        with self.assertRaises(summarize_backend.SummarizeError):
            summarize_backend.build_prompt([{"start_ms": 0, "end_ms": 1000, "text": " "}])

    def test_stream_path_encoding(self):
        self.assertEqual(summarize_backend.stream_path("live/a b"), "live/a%20b")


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

    def test_cli_end_to_end(self):
        with FakeServer() as server:
            server.get_response = (200, {"segments": [
                {"start_ms": 0, "end_ms": 1000, "text": "hello"},
                {"start_ms": 1000, "end_ms": 2000, "text": "world"},
            ]})
            server.chat_content = "```json\n" + json.dumps({
                "language": "en",
                "summary": "A greeting",
                "chapters": [
                    {"start_ms": 0, "end_ms": 1000, "title": "Hello"},
                    {"start_ms": 1000, "end_ms": 2000, "title": "World", "summary": "second"},
                ],
            }) + "\n```"
            server.put_response = (200, {"stream_key": "live/meeting", "summary": "A greeting", "chapters": []})
            result = self.run_cli(
                "--stream-key", "live/meeting",
                "--base-url", server.base_url,
                "--token", "lf-token",
                "--model-url", server.base_url + "/v1",
                "--model-api-key", "sk-test",
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(json.loads(result.stdout), {"stream_key": "live/meeting", "summary": "A greeting", "chapters": []})
            methods = [(r["method"], r["path"]) for r in server.requests]
            self.assertEqual(methods, [
                ("GET", "/api/v1/transcripts/live/meeting?limit=1000"),
                ("POST", "/v1/chat/completions"),
                ("PUT", "/api/v1/transcripts/insights/live/meeting"),
            ])
            get_req, chat_req, put_req = server.requests
            self.assertEqual(get_req["authorization"], "Bearer lf-token")
            self.assertEqual(chat_req["authorization"], "Bearer sk-test")
            chat_body = json.loads(chat_req["body"])
            self.assertEqual(chat_body["model"], "gpt-4o-mini")
            self.assertEqual(chat_body["messages"][0]["role"], "system")
            self.assertIn("[0-1000] hello", chat_body["messages"][1]["content"])
            self.assertIn("[1000-2000] world", chat_body["messages"][1]["content"])
            self.assertEqual(put_req["authorization"], "Bearer lf-token")
            put_body = json.loads(put_req["body"])
            self.assertEqual(put_body, {
                "summary": "A greeting",
                "language": "en",
                "chapters": [
                    {"start_ms": 0, "end_ms": 1000, "title": "Hello"},
                    {"start_ms": 1000, "end_ms": 2000, "title": "World", "summary": "second"},
                ],
            })

    def test_cli_dry_run_with_transcript_file(self):
        transcript = os.path.join(self.tmp.name, "transcript.json")
        with open(transcript, "w", encoding="utf-8") as handle:
            json.dump({"segments": [{"start_ms": 0, "end_ms": 1000, "text": "only line"}]}, handle)
        with FakeServer() as server:
            server.chat_content = json.dumps({
                "summary": "File summary",
                "chapters": [{"start_ms": 0, "end_ms": 1000, "title": "Start"}],
            })
            result = self.run_cli(
                "--stream-key", "live/meeting",
                "--transcript-file", transcript,
                "--model-url", server.base_url + "/v1",
                "--dry-run",
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(json.loads(result.stdout), {
                "summary": "File summary",
                "chapters": [{"start_ms": 0, "end_ms": 1000, "title": "Start"}],
            })
            self.assertEqual([r["method"] for r in server.requests], ["POST"])

    def test_cli_put_failure_reports_error(self):
        with FakeServer() as server:
            server.get_response = (200, {"segments": [{"start_ms": 0, "end_ms": 1000, "text": "hello"}]})
            server.chat_content = json.dumps({"summary": "x", "chapters": []})
            server.put_response = (403, {"error": "consent denied"})
            result = self.run_cli(
                "--stream-key", "live/meeting",
                "--base-url", server.base_url,
                "--model-url", server.base_url + "/v1",
            )
            self.assertEqual(result.returncode, 1)
            self.assertIn("403", result.stderr.decode("utf-8"))
            self.assertIn("consent denied", result.stderr.decode("utf-8"))

    def test_cli_fetch_failure_reports_error(self):
        with FakeServer() as server:
            server.get_response = (503, {"error": "transcripts are disabled"})
            result = self.run_cli(
                "--stream-key", "live/meeting",
                "--base-url", server.base_url,
                "--model-url", server.base_url + "/v1",
            )
            self.assertEqual(result.returncode, 1)
            self.assertIn("503", result.stderr.decode("utf-8"))

    def test_cli_requires_model_url(self):
        result = self.run_cli("--stream-key", "live/meeting", "--transcript-file", "unused.json")
        self.assertEqual(result.returncode, 2)
        self.assertIn("--model-url", result.stderr.decode("utf-8"))


if __name__ == "__main__":
    unittest.main()
