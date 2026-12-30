"""Self-tests for examples/ai-backends/translate/translate_subtitles.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests cover language canonicalization, prompt building, model reply
parsing, transcript deduplication, and the full CLI against a fake LiveForge
API and a fake OpenAI-compatible server.
"""

from __future__ import annotations

import json
import os
import pathlib
import subprocess
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
TRANSLATE_DIR = EXAMPLES_DIR / "translate"
sys.path.insert(0, str(TRANSLATE_DIR))

import translate_subtitles  # noqa: E402

SCRIPT = TRANSLATE_DIR / "translate_subtitles.py"


class _FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeServer:
    """Fake LiveForge API plus OpenAI-compatible chat endpoint."""

    def __init__(self):
        outer = self
        self.requests = []
        self.segments = []
        self.subtitle_status = (200, {})
        self.transcript_status = 200
        self.chat_status = 200

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format, *args):  # noqa: A002 - stdlib signature
                pass

            def _record(self):
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                record = {
                    "method": self.command,
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "body": raw,
                }
                outer.requests.append(record)
                return record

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
                record = self._record()
                if "/api/v1/transcripts/" in record["path"]:
                    self._send(outer.transcript_status, {
                        "stream_key": "live/demo",
                        "segments": outer.segments,
                        "total": len(outer.segments),
                        "truncated": False,
                    })
                    return
                self._send(404, {"error": "not found"})

            def do_POST(self):  # noqa: N802
                record = self._record()
                if record["path"].endswith("/chat/completions"):
                    if outer.chat_status != 200:
                        self._send(outer.chat_status, {"error": "upstream failed"})
                        return
                    body = json.loads(record["body"])
                    user = json.loads(body["messages"][-1]["content"])
                    lines = [f"[{user['target_language']}] {line}" for line in user["lines"]]
                    self._send(200, {"choices": [{"message": {"content": json.dumps({"lines": lines})}}]})
                    return
                if "/api/v1/subtitles/" in record["path"]:
                    status, payload = outer.subtitle_status
                    if status != 200:
                        self._send(status, payload)
                        return
                    body = json.loads(record["body"])
                    self._send(200, {
                        "language": body.get("language"),
                        "accepted": len(body.get("cues", [])),
                        "total": len(body.get("cues", [])),
                    })
                    return
                self._send(404, {"error": "not found"})

        self._server = _FakeServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(
            target=self._server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )

    @property
    def base_url(self) -> str:
        return f"http://127.0.0.1:{self._server.server_address[1]}"

    def subtitle_posts(self):
        return [r for r in self.requests if "/api/v1/subtitles/" in r["path"]]

    def chat_posts(self):
        return [r for r in self.requests if r["path"].endswith("/chat/completions")]

    def __enter__(self):
        self._thread.start()
        return self

    def __exit__(self, *exc):
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=2)


def run_cli(args, env=None):
    merged = os.environ.copy()
    merged.update(env or {})
    return subprocess.run(
        [sys.executable, str(SCRIPT), *args],
        capture_output=True,
        text=True,
        env=merged,
        timeout=30,
    )


class LanguageTests(unittest.TestCase):
    def test_canonical_language(self):
        self.assertEqual(translate_subtitles.canonical_language(" EN "), "en")
        self.assertEqual(translate_subtitles.canonical_language("zh-hans"), "zh-Hans")
        self.assertEqual(translate_subtitles.canonical_language("PT-br"), "pt-BR")
        self.assertEqual(translate_subtitles.canonical_language("es-419"), "es-419")

    def test_rejects_invalid_language(self):
        for raw in ("", "e", "en_US", "en-", "-en", "english-too-long", "en-*"):
            with self.assertRaises(translate_subtitles.TranslateError):
                translate_subtitles.canonical_language(raw)


class ParseTests(unittest.TestCase):
    def test_parse_plain_and_fenced(self):
        content = json.dumps({"lines": [" one ", "two"]})
        self.assertEqual(translate_subtitles.parse_translation_reply(content, 2), ["one", "two"])
        fenced = "```json\n" + json.dumps({"lines": ["a", "b"]}) + "\n```"
        self.assertEqual(translate_subtitles.parse_translation_reply(fenced, 2), ["a", "b"])

    def test_parse_mismatch_and_invalid(self):
        with self.assertRaises(translate_subtitles.TranslateError):
            translate_subtitles.parse_translation_reply(json.dumps({"lines": ["only"]}), 2)
        with self.assertRaises(translate_subtitles.TranslateError):
            translate_subtitles.parse_translation_reply("not json", 1)
        with self.assertRaises(translate_subtitles.TranslateError):
            translate_subtitles.parse_translation_reply(json.dumps({"lines": [1, 2]}), 2)

    def test_truncate_utf8_and_segment_key(self):
        self.assertEqual(translate_subtitles.truncate_utf8("hello", 10), "hello")
        clipped = translate_subtitles.truncate_utf8("日本語テキスト", 7)
        self.assertTrue(clipped.startswith("日"))
        self.assertLessEqual(len(clipped.encode("utf-8")), 7)
        keyed = translate_subtitles.segment_key({"id": "seg-1", "start_ms": 0, "end_ms": 10, "text": "x"})
        self.assertEqual(keyed, "seg-1")
        first = translate_subtitles.segment_key({"start_ms": 5, "end_ms": 10, "text": "hi"})
        second = translate_subtitles.segment_key({"start_ms": 5, "end_ms": 10, "text": "hi"})
        other = translate_subtitles.segment_key({"start_ms": 5, "end_ms": 10, "text": "bye"})
        self.assertEqual(first, second)
        self.assertNotEqual(first, other)

    def test_build_prompt_carries_languages_and_lines(self):
        messages = translate_subtitles.build_messages(["hello"], "en", "ja")
        self.assertEqual(messages[0]["role"], "system")
        user = json.loads(messages[-1]["content"])
        self.assertEqual(user["target_language"], "ja")
        self.assertEqual(user["source_language"], "en")
        self.assertEqual(user["lines"], ["hello"])


class TranslatorTests(unittest.TestCase):
    def test_run_once_translates_new_segments_only(self):
        with FakeServer() as server:
            server.segments = [
                {"id": "seg-1", "start_ms": 0, "end_ms": 1500, "text": "hello", "language": "en"},
            ]
            cfg = translate_subtitles.Config(
                stream_key="live/demo",
                base_url=server.base_url,
                languages=("en", "ja"),
                source_language="en",
                model_url=server.base_url + "/v1",
            )
            translator = translate_subtitles.Translator(cfg)
            stats = translator.run_once()
            self.assertEqual(stats["translated"], {"ja": 1})
            posts = server.subtitle_posts()
            self.assertEqual(len(posts), 1)
            body = json.loads(posts[0]["body"])
            self.assertEqual(body["language"], "ja")
            self.assertEqual(body["cues"], [{"start_ms": 0, "end_ms": 1500, "text": "[ja] hello"}])

            server.segments = server.segments + [
                {"id": "seg-2", "start_ms": 1500, "end_ms": 3000, "text": "world", "language": "en"},
            ]
            stats = translator.run_once()
            self.assertEqual(stats["translated"], {"ja": 1})
            posts = server.subtitle_posts()
            self.assertEqual(len(posts), 2)
            body = json.loads(posts[-1]["body"])
            self.assertEqual(body["cues"], [{"start_ms": 1500, "end_ms": 3000, "text": "[ja] world"}])

    def test_invalid_segments_are_skipped(self):
        with FakeServer() as server:
            server.segments = [
                {"id": "bad-time", "start_ms": 100, "end_ms": 100, "text": "zero"},
                {"id": "blank", "start_ms": 0, "end_ms": 1000, "text": "   "},
                {"id": "ok", "start_ms": 0, "end_ms": 1000, "text": "hi"},
            ]
            cfg = translate_subtitles.Config(
                stream_key="live/demo",
                base_url=server.base_url,
                languages=("ja",),
                model_url=server.base_url + "/v1",
            )
            stats = translate_subtitles.Translator(cfg).run_once()
            self.assertEqual(stats["translated"], {"ja": 1})
            self.assertGreaterEqual(stats["skipped"], 2)
            self.assertEqual(len(server.subtitle_posts()), 1)

    def test_batches_respect_server_limit(self):
        with FakeServer() as server:
            server.segments = [
                {"id": f"seg-{i}", "start_ms": i * 1000, "end_ms": i * 1000 + 900, "text": f"line {i}"}
                for i in range(40)
            ]
            cfg = translate_subtitles.Config(
                stream_key="live/demo",
                base_url=server.base_url,
                languages=("ja",),
                model_url=server.base_url + "/v1",
            )
            stats = translate_subtitles.Translator(cfg).run_once()
            self.assertEqual(stats["translated"], {"ja": 40})
            posts = server.subtitle_posts()
            self.assertEqual(len(posts), 2)
            for post in posts:
                body = json.loads(post["body"])
                self.assertLessEqual(len(body["cues"]), translate_subtitles.MAX_CUES_PER_REQUEST)

    def test_dry_run_does_not_post(self):
        with FakeServer() as server:
            server.segments = [{"id": "seg-1", "start_ms": 0, "end_ms": 1000, "text": "hello"}]
            cfg = translate_subtitles.Config(
                stream_key="live/demo",
                base_url=server.base_url,
                languages=("ja",),
                model_url=server.base_url + "/v1",
                dry_run=True,
            )
            stats = translate_subtitles.Translator(cfg).run_once()
            self.assertEqual(stats["translated"], {"ja": 1})
            self.assertEqual(server.subtitle_posts(), [])
            self.assertEqual(stats["cues"][0]["cues"][0]["text"], "[ja] hello")


class CliTests(unittest.TestCase):
    def test_cli_once_end_to_end(self):
        with FakeServer() as server:
            server.segments = [
                {"id": "seg-1", "start_ms": 0, "end_ms": 1200, "text": "welcome", "language": "en"},
            ]
            result = run_cli([
                "--stream-key", "live/demo",
                "--base-url", server.base_url,
                "--token", "tok",
                "--languages", "ja,zh-Hans",
                "--model-url", server.base_url + "/v1",
                "--model", "gpt-test",
                "--once",
            ])
            self.assertEqual(result.returncode, 0, result.stderr)
            stats = json.loads(result.stdout)
            self.assertEqual(stats["translated"], {"ja": 1, "zh-Hans": 1})
            posts = server.subtitle_posts()
            self.assertEqual(len(posts), 2)
            languages = sorted(json.loads(p["body"])["language"] for p in posts)
            self.assertEqual(languages, ["ja", "zh-Hans"])
            for post in posts:
                self.assertEqual(post["authorization"], "Bearer tok")
            chat = server.chat_posts()
            self.assertEqual(len(chat), 2)
            self.assertEqual(chat[0]["authorization"], None)

    def test_cli_requires_languages_and_model(self):
        with FakeServer() as server:
            missing_languages = run_cli([
                "--stream-key", "live/demo",
                "--base-url", server.base_url,
                "--model-url", server.base_url + "/v1",
                "--once",
            ])
            self.assertEqual(missing_languages.returncode, 2)
            missing_model = run_cli([
                "--stream-key", "live/demo",
                "--base-url", server.base_url,
                "--languages", "ja",
                "--once",
            ], env={"OPENAI_BASE_URL": ""})
            self.assertEqual(missing_model.returncode, 2)

    def test_cli_reports_subtitle_rejection(self):
        with FakeServer() as server:
            server.segments = [{"id": "seg-1", "start_ms": 0, "end_ms": 1000, "text": "hello"}]
            server.subtitle_status = (422, {"error": "stream supports at most 8 subtitle languages"})
            result = run_cli([
                "--stream-key", "live/demo",
                "--base-url", server.base_url,
                "--languages", "ja",
                "--model-url", server.base_url + "/v1",
                "--once",
            ])
            self.assertEqual(result.returncode, 1)
            self.assertIn("422", result.stderr)

    def test_cli_reports_model_failure(self):
        with FakeServer() as server:
            server.segments = [{"id": "seg-1", "start_ms": 0, "end_ms": 1000, "text": "hello"}]
            server.chat_status = 502
            result = run_cli([
                "--stream-key", "live/demo",
                "--base-url", server.base_url,
                "--languages", "ja",
                "--model-url", server.base_url + "/v1",
                "--once",
            ])
            self.assertEqual(result.returncode, 1)
            self.assertIn("502", result.stderr)


if __name__ == "__main__":
    unittest.main()
