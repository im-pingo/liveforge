"""Self-tests for examples/ai-backends/chatbot/chat_bot.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests cover configuration parsing, webhook signature verification, the
mock and OpenAI reply and moderation modes, retry deduplication, and the HTTP
error mapping against fake LiveForge and OpenAI-compatible servers.
"""

from __future__ import annotations

import contextlib
import hashlib
import hmac
import json
import pathlib
import sys
import threading
import unittest
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
CHATBOT_DIR = EXAMPLES_DIR / "chatbot"
sys.path.insert(0, str(CHATBOT_DIR))

import chat_bot  # noqa: E402


def chat_reply(content: str, *, model: str = "test-model") -> dict:
    return {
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


class _FakeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeUpstream:
    """Local HTTP server that records JSON POST requests and replies."""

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
                try:
                    body = json.loads(raw.decode("utf-8"))
                except ValueError:
                    body = None
                record = {
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "content_type": self.headers.get("Content-Type"),
                    "body": body,
                }
                outer.requests.append(record)
                status, payload = outer._respond(record)
                data = json.dumps(payload).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.send_header("Connection", "close")
                self.end_headers()
                try:
                    self.wfile.write(data)
                except (BrokenPipeError, ConnectionResetError):
                    pass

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

    def __enter__(self) -> "FakeUpstream":
        self._thread.start()
        return self

    def __exit__(self, *exc) -> None:
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=2)


class FakeLiveForge(FakeUpstream):
    """Fake LiveForge management API that accepts bot chat messages."""

    def __init__(self, status: int = 201):
        self.status = status

        def respond(record):
            if self.status != 201:
                return self.status, {"error": "upstream failure"}
            body = record["body"] if isinstance(record["body"], dict) else {}
            return 201, {
                "id": f"msg_test{len(self.requests):04d}",
                "stream_key": "live/demo",
                "kind": body.get("kind", ""),
                "name": body.get("name", ""),
                "text": body.get("text", ""),
            }

        super().__init__(respond)


class FakeOpenAI(FakeUpstream):
    """Fake OpenAI-compatible /chat/completions upstream."""

    def __init__(self, content: str, status: int = 200):
        self.content = content
        self.status = status

        def respond(record):
            if self.status != 200:
                return self.status, {"error": "upstream failure"}
            return 200, chat_reply(self.content)

        super().__init__(respond)


@contextlib.contextmanager
def running_chat_bot(cfg: chat_bot.Config):
    server = chat_bot.make_server(cfg, "127.0.0.1", 0)
    thread = threading.Thread(
        target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
    )
    thread.start()
    try:
        yield server
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)


def http_post(url: str, raw: bytes, headers: dict | None = None) -> tuple[int, dict]:
    request = urllib.request.Request(
        url,
        data=raw,
        headers={"Content-Type": "application/json", **(headers or {})},
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=5) as response:
            return response.status, json.loads(response.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8")
        try:
            payload = json.loads(body)
        except ValueError:
            payload = {"raw": body}
        return exc.code, payload


def http_get(url: str) -> tuple[int, dict]:
    try:
        with urllib.request.urlopen(url, timeout=5) as response:
            return response.status, json.loads(response.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        return exc.code, json.loads(exc.read().decode("utf-8") or "{}")


def webhook_payload(
    stream_key: str = "live/demo",
    text: str = "hello everyone",
    name: str = "alice",
    kind: str = "chat",
    message_id: str = "msg_1",
    event: str = "on_chat_message",
) -> dict:
    return {
        "event": event,
        "stream_key": stream_key,
        "protocol": "chat",
        "timestamp": 1760000000,
        "extra": {
            "message_id": message_id,
            "kind": kind,
            "name": name,
            "text": text,
            "created_at": "2026-12-30T00:00:00Z",
        },
    }


def sign(secret: str, raw: bytes) -> str:
    return hmac.new(secret.encode("utf-8"), raw, hashlib.sha256).hexdigest()


def post_webhook(port: int, payload: dict | bytes, secret: str = "", headers: dict | None = None):
    raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode("utf-8")
    request_headers = dict(headers or {})
    if secret:
        request_headers["X-Signature"] = sign(secret, raw)
    return http_post(f"http://127.0.0.1:{port}/webhook", raw, request_headers)


class ConfigTests(unittest.TestCase):
    def test_defaults(self):
        cfg = chat_bot.Config.from_env({})
        self.assertEqual(cfg.mode, "mock")
        self.assertEqual(cfg.bind, "0.0.0.0")
        self.assertEqual(cfg.port, 9400)
        self.assertEqual(cfg.api_base, "http://127.0.0.1:8090")
        self.assertEqual(cfg.api_token, "")
        self.assertEqual(cfg.webhook_secret, "")
        self.assertEqual(cfg.bot_name, "LiveForge Bot")
        self.assertEqual(cfg.reply_prefix, "")
        self.assertEqual(cfg.block_words, ("spam", "scam"))
        self.assertGreater(cfg.max_reply_bytes, 0)
        self.assertEqual(cfg.dedupe_size, 1024)
        self.assertEqual(cfg.openai_base_url, "https://api.openai.com/v1")
        self.assertEqual(cfg.openai_model, "gpt-4o-mini")
        self.assertTrue(cfg.system_prompt.strip())

    def test_invalid_values(self):
        cases = [
            {"CHATBOT_MODE": "chatty"},
            {"CHATBOT_PORT": "0"},
            {"CHATBOT_PORT": "70000"},
            {"CHATBOT_MAX_BODY_BYTES": "0"},
            {"CHATBOT_API_TIMEOUT": "0"},
            {"CHATBOT_MAX_REPLY_BYTES": "0"},
            {"CHATBOT_DEDUPE_SIZE": "-1"},
            {"OPENAI_TIMEOUT": "-1"},
            {"OPENAI_MAX_TOKENS": "0"},
        ]
        for env in cases:
            with self.subTest(env=env):
                with self.assertRaises(ValueError):
                    chat_bot.Config.from_env(env)

    def test_aliases_and_lists(self):
        cfg = chat_bot.Config.from_env(
            {
                "CHATBOT_MODE": "OpenAI",
                "LIVEFORGE_BASE_URL": "http://liveforge:8090/",
                "LIVEFORGE_TOKEN": "legacy-token",
                "CHATBOT_BLOCK_WORDS": " spam , casino ,, ",
                "CHATBOT_BOT_NAME": "Stage Bot",
                "CHATBOT_REPLY_PREFIX": "[bot] ",
            }
        )
        self.assertEqual(cfg.mode, "openai")
        self.assertEqual(cfg.api_base, "http://liveforge:8090")
        self.assertEqual(cfg.api_token, "legacy-token")
        self.assertEqual(cfg.block_words, ("spam", "casino"))
        self.assertEqual(cfg.bot_name, "Stage Bot")
        self.assertEqual(cfg.reply_prefix, "[bot] ")

        cfg = chat_bot.Config.from_env(
            {
                "CHATBOT_API_BASE": "http://api.internal:8090",
                "LIVEFORGE_BASE_URL": "http://ignored:8090",
                "CHATBOT_TOKEN": "primary-token",
                "LIVEFORGE_TOKEN": "legacy-token",
            }
        )
        self.assertEqual(cfg.api_base, "http://api.internal:8090")
        self.assertEqual(cfg.api_token, "primary-token")


class ReplyTests(unittest.TestCase):
    def test_webhook_posts_bot_reply(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(
                api_base=liveforge.base_url,
                api_token="secret-token",
                webhook_secret="s3cret",
                reply_prefix="[bot] ",
            )
            with running_chat_bot(cfg) as server:
                status, payload = post_webhook(
                    server.server_address[1],
                    webhook_payload(text="hello everyone", name="alice"),
                    secret="s3cret",
                )
            self.assertEqual(status, 200, payload)
            self.assertEqual(payload["status"], "replied")
            self.assertEqual(payload["message_id"], "msg_test0001")
            self.assertTrue(payload["reply"].startswith("[bot] "))
            self.assertIn("Hello alice!", payload["reply"])
            self.assertEqual(len(liveforge.requests), 1)
            request = liveforge.requests[0]
            self.assertEqual(request["path"], "/api/v1/chat/streams/live/demo")
            self.assertEqual(request["authorization"], "Bearer secret-token")
            self.assertEqual(request["content_type"], "application/json")
            self.assertEqual(
                request["body"],
                {"kind": "bot", "name": "LiveForge Bot", "text": payload["reply"]},
            )

    def test_webhook_rejects_bad_signature(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url, webhook_secret="s3cret")
            raw = json.dumps(webhook_payload()).encode("utf-8")
            with running_chat_bot(cfg) as server:
                port = server.server_address[1]
                status, _ = post_webhook(port, raw)
                self.assertEqual(status, 401)
                status, _ = post_webhook(port, raw, headers={"X-Signature": "deadbeef"})
                self.assertEqual(status, 401)
                status, _ = post_webhook(port, raw, secret="wrong-secret")
                self.assertEqual(status, 401)
                status, payload = post_webhook(
                    port, raw, headers={"X-Signature": sign("s3cret", raw).upper()}
                )
                self.assertEqual(status, 200, payload)
                self.assertEqual(payload["status"], "replied")
            self.assertEqual(len(liveforge.requests), 1)

    def test_webhook_accepts_unsigned_without_secret(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url)
            with running_chat_bot(cfg) as server:
                status, payload = post_webhook(server.server_address[1], webhook_payload())
            self.assertEqual(status, 200, payload)
            self.assertEqual(payload["status"], "replied")
            self.assertIsNone(liveforge.requests[0]["authorization"])
            self.assertEqual(len(liveforge.requests), 1)

    def test_webhook_ignores_non_chat_events_and_kinds(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url)
            with running_chat_bot(cfg) as server:
                port = server.server_address[1]
                cases = [
                    ("other event", webhook_payload(event="on_stream_publish")),
                    ("bot kind", webhook_payload(kind="bot")),
                    ("system kind", webhook_payload(kind="system")),
                    ("blank text", webhook_payload(text="   ")),
                    ("missing extra", {"event": "on_chat_message", "stream_key": "live/demo"}),
                ]
                for label, body in cases:
                    with self.subTest(label=label):
                        status, payload = post_webhook(port, body)
                        self.assertEqual(status, 200, payload)
                        self.assertEqual(payload["status"], "ignored")
            self.assertEqual(liveforge.requests, [])

    def test_webhook_deduplicates_message_ids(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url, dedupe_size=8)
            with running_chat_bot(cfg) as server:
                port = server.server_address[1]
                status, first = post_webhook(port, webhook_payload(message_id="msg_dup"))
                self.assertEqual(status, 200)
                self.assertEqual(first["status"], "replied")
                status, second = post_webhook(port, webhook_payload(message_id="msg_dup"))
                self.assertEqual(status, 200)
                self.assertEqual(second["status"], "duplicate")
                self.assertEqual(len(liveforge.requests), 1)
                status, third = post_webhook(port, webhook_payload(message_id="msg_other"))
                self.assertEqual(status, 200)
                self.assertEqual(third["status"], "replied")
                self.assertEqual(len(liveforge.requests), 2)

    def test_webhook_without_message_id_is_not_deduplicated(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url)
            with running_chat_bot(cfg) as server:
                port = server.server_address[1]
                for _ in range(2):
                    status, payload = post_webhook(port, webhook_payload(message_id=""))
                    self.assertEqual(status, 200)
                    self.assertEqual(payload["status"], "replied")
            self.assertEqual(len(liveforge.requests), 2)

    def test_webhook_retries_after_upstream_failure(self):
        with FakeLiveForge(status=500) as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url)
            with running_chat_bot(cfg) as server:
                port = server.server_address[1]
                status, payload = post_webhook(port, webhook_payload(message_id="msg_retry"))
                self.assertEqual(status, 502)
                self.assertEqual(payload["error"], "liveforge returned HTTP 500")
                liveforge.status = 201
                status, payload = post_webhook(port, webhook_payload(message_id="msg_retry"))
                self.assertEqual(status, 200, payload)
                self.assertEqual(payload["status"], "replied")
            self.assertEqual(len(liveforge.requests), 2)

    def test_webhook_escapes_stream_key_path(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url)
            with running_chat_bot(cfg) as server:
                status, payload = post_webhook(
                    server.server_address[1], webhook_payload(stream_key="live/demo@hd")
                )
            self.assertEqual(status, 200, payload)
            self.assertEqual(liveforge.requests[0]["path"], "/api/v1/chat/streams/live/demo%40hd")

    def test_bot_name_prefix_and_reply_bound(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(
                api_base=liveforge.base_url,
                bot_name="Stage Bot",
                reply_prefix="[bot] ",
                max_reply_bytes=12,
            )
            with running_chat_bot(cfg) as server:
                status, payload = post_webhook(
                    server.server_address[1], webhook_payload(text="hello there", name="alice")
                )
            self.assertEqual(status, 200, payload)
            self.assertLessEqual(len(payload["reply"].encode("utf-8")), 12)
            self.assertEqual(liveforge.requests[0]["body"]["name"], "Stage Bot")

    def test_webhook_validation_errors(self):
        with FakeLiveForge() as liveforge:
            cfg = chat_bot.Config(api_base=liveforge.base_url, max_body_bytes=128)
            with running_chat_bot(cfg) as server:
                port = server.server_address[1]
                status, _ = post_webhook(port, b"{not json")
                self.assertEqual(status, 400)
                status, _ = post_webhook(port, b"[]")
                self.assertEqual(status, 400)
                status, _ = post_webhook(port, {"event": "on_chat_message"})
                self.assertEqual(status, 400)
                big = json.dumps(webhook_payload(text="x" * 512)).encode("utf-8")
                status, payload = post_webhook(port, big)
                self.assertEqual(status, 413)
                self.assertEqual(payload["error"], "request body too large")
            self.assertEqual(liveforge.requests, [])

    def test_webhook_requires_content_length(self):
        cfg = chat_bot.Config()
        with running_chat_bot(cfg) as server:
            import http.client

            conn = http.client.HTTPConnection("127.0.0.1", server.server_address[1], timeout=5)
            try:
                conn.putrequest("POST", "/webhook")
                conn.endheaders()
                response = conn.getresponse()
                self.assertEqual(response.status, 411)
                response.read()
            finally:
                conn.close()

    def test_healthz_and_not_found(self):
        cfg = chat_bot.Config()
        with running_chat_bot(cfg) as server:
            port = server.server_address[1]
            status, payload = http_get(f"http://127.0.0.1:{port}/healthz")
            self.assertEqual(status, 200)
            self.assertEqual(payload, {"status": "ok", "mode": "mock", "model": "gpt-4o-mini"})
            status, _ = http_get(f"http://127.0.0.1:{port}/nope")
            self.assertEqual(status, 404)
            status, _ = http_get(f"http://127.0.0.1:{port}/webhook")
            self.assertEqual(status, 404)
            status, _ = http_post(f"http://127.0.0.1:{port}/nope", b"{}")
            self.assertEqual(status, 404)

    def test_mock_reply_variants(self):
        self.assertTrue(chat_bot.mock_reply("alice", "hello there").startswith("Hello alice!"))
        self.assertIn("product card", chat_bot.mock_reply("alice", "what is the price?"))
        self.assertIn("product card", chat_bot.mock_reply("alice", "help"))
        self.assertEqual(
            chat_bot.mock_reply("alice", "random words"), "Thanks for your message, alice!"
        )


class OpenAITests(unittest.TestCase):
    def test_openai_reply(self):
        with FakeLiveForge() as liveforge, FakeOpenAI("Welcome aboard!") as openai:
            cfg = chat_bot.Config(
                mode="openai",
                api_base=liveforge.base_url,
                openai_base_url=openai.base_url + "/v1",
                openai_api_key="sk-test",
                openai_model="test-model",
            )
            with running_chat_bot(cfg) as server:
                status, payload = post_webhook(server.server_address[1], webhook_payload())
            self.assertEqual(status, 200, payload)
            self.assertEqual(payload["reply"], "Welcome aboard!")
            self.assertEqual(len(openai.requests), 1)
            request = openai.requests[0]
            self.assertEqual(request["path"], "/v1/chat/completions")
            self.assertEqual(request["authorization"], "Bearer sk-test")
            self.assertEqual(request["body"]["model"], "test-model")
            self.assertEqual(request["body"]["messages"][0]["role"], "system")
            self.assertEqual(request["body"]["messages"][1]["content"], "alice: hello everyone")
            self.assertEqual(liveforge.requests[0]["body"]["text"], "Welcome aboard!")

    def test_openai_reply_failure_returns_502(self):
        with FakeLiveForge() as liveforge, FakeOpenAI("unused", status=500) as openai:
            cfg = chat_bot.Config(mode="openai", api_base=liveforge.base_url, openai_base_url=openai.base_url)
            with running_chat_bot(cfg) as server:
                status, payload = post_webhook(server.server_address[1], webhook_payload())
            self.assertEqual(status, 502)
            self.assertEqual(payload["error"], "upstream returned HTTP 500")
            self.assertEqual(liveforge.requests, [])

    def test_openai_moderation_verdicts(self):
        with FakeOpenAI("") as openai:
            cfg = chat_bot.Config(mode="openai", openai_base_url=openai.base_url)
            with running_chat_bot(cfg) as server:
                url = f"http://127.0.0.1:{server.server_address[1]}/moderate"
                body = {"stream_key": "live/demo", "name": "alice", "text": "buy followers now"}

                openai.content = json.dumps({"action": "block", "text": "", "reason": "spam"})
                status, payload = http_post(url, json.dumps(body).encode("utf-8"))
                self.assertEqual(status, 200, payload)
                self.assertEqual(payload, {"action": "block", "text": "", "reason": "spam"})

                openai.content = "```json\n" + json.dumps(
                    {"action": "redact", "text": "contact me at [redacted]", "reason": "email"}
                ) + "\n```"
                status, payload = http_post(url, json.dumps(body).encode("utf-8"))
                self.assertEqual(status, 200, payload)
                self.assertEqual(payload["action"], "redact")
                self.assertEqual(payload["text"], "contact me at [redacted]")

                openai.content = json.dumps({"action": "allow", "text": "", "reason": ""})
                status, payload = http_post(url, json.dumps(body).encode("utf-8"))
                self.assertEqual(status, 200, payload)
                self.assertEqual(payload, {"action": "allow", "text": "buy followers now", "reason": ""})

            moderation_request = openai.requests[0]["body"]["messages"]
            self.assertEqual(moderation_request[0]["role"], "system")
            self.assertEqual(
                json.loads(moderation_request[1]["content"]),
                {"stream_key": "live/demo", "name": "alice", "text": "buy followers now"},
            )

    def test_openai_moderation_invalid_response(self):
        with FakeOpenAI("") as openai:
            cfg = chat_bot.Config(mode="openai", openai_base_url=openai.base_url)
            with running_chat_bot(cfg) as server:
                url = f"http://127.0.0.1:{server.server_address[1]}/moderate"
                body = json.dumps({"stream_key": "live/demo", "name": "alice", "text": "hi"})
                for content in [
                    "not json",
                    json.dumps({"action": "delete", "text": "", "reason": ""}),
                    json.dumps({"action": "redact", "text": "  ", "reason": ""}),
                    json.dumps(["allow"]),
                ]:
                    with self.subTest(content=content):
                        openai.content = content
                        status, payload = http_post(url, body.encode("utf-8"))
                        self.assertEqual(status, 502, payload)


class MockModerationTests(unittest.TestCase):
    def test_mock_moderation_rules(self):
        cfg = chat_bot.Config()
        self.assertEqual(
            chat_bot.classify_mock("great stream tonight", cfg.block_words),
            {"action": "allow", "text": "great stream tonight", "reason": ""},
        )
        blocked = chat_bot.classify_mock("free scam link inside", cfg.block_words)
        self.assertEqual(blocked["action"], "block")
        self.assertEqual(blocked["text"], "")

        redacted = chat_bot.classify_mock("email me at alice@example.com please", cfg.block_words)
        self.assertEqual(redacted["action"], "redact")
        self.assertIn("[redacted]", redacted["text"])
        self.assertNotIn("alice@example.com", redacted["text"])

        phone = chat_bot.classify_mock("call 4111 1111 1111 1111 now", cfg.block_words)
        self.assertEqual(phone["action"], "redact")
        self.assertIn("[redacted]", phone["text"])
        self.assertNotIn("1111", phone["text"])

        custom = chat_bot.classify_mock("online casino bonus", ("casino",))
        self.assertEqual(custom["action"], "block")

    def test_moderate_endpoint_mock_mode(self):
        cfg = chat_bot.Config()
        with running_chat_bot(cfg) as server:
            url = f"http://127.0.0.1:{server.server_address[1]}/moderate"
            body = json.dumps({"stream_key": "live/demo", "name": "alice", "text": "hello chat"})
            status, payload = http_post(url, body.encode("utf-8"))
            self.assertEqual(status, 200)
            self.assertEqual(payload, {"action": "allow", "text": "hello chat", "reason": ""})

            status, payload = http_post(url, json.dumps({"text": "free scam"}).encode("utf-8"))
            self.assertEqual(status, 200)
            self.assertEqual(payload["action"], "block")

    def test_moderate_validation(self):
        cfg = chat_bot.Config()
        with running_chat_bot(cfg) as server:
            url = f"http://127.0.0.1:{server.server_address[1]}/moderate"
            for raw in [b"{not json", b"[]", json.dumps({"name": "alice"}).encode("utf-8"),
                        json.dumps({"text": "   "}).encode("utf-8"), json.dumps({"text": 5}).encode("utf-8")]:
                with self.subTest(raw=raw):
                    status, _ = http_post(url, raw)
                    self.assertEqual(status, 400)


if __name__ == "__main__":
    unittest.main()
