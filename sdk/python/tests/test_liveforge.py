import hashlib
import hmac
import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

from liveforge import (
    VERSION,
    Client,
    LiveForgeError,
    embed_url,
    stream_key_path,
    verify_webhook,
    watch_url,
)


def ok(data):
    return (200, {"code": 0, "message": "ok", "data": data})


class FakeServer:
    """Small HTTP server that records requests and replies from a table."""

    def __init__(self, responses=None, default=None):
        self.responses = dict(responses or {})
        self.default = default or (404, {"code": 404, "message": "not found"})
        self.requests = []
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, fmt, *args):
                pass

            def do_GET(self):
                self._respond()

            def do_POST(self):
                self._respond()

            def do_DELETE(self):
                self._respond()

            def _respond(self):
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                parsed = urlsplit(self.path)
                body = json.loads(raw.decode("utf-8")) if raw else None
                outer.requests.append(
                    {
                        "method": self.command,
                        "target": self.path,
                        "path": parsed.path,
                        "query": parse_qs(parsed.query),
                        "headers": {k.lower(): v for k, v in self.headers.items()},
                        "body": body,
                    }
                )
                status, payload = outer.responses.get(
                    (self.command, parsed.path), outer.default
                )
                if callable(payload):
                    status, payload = payload(body)
                if isinstance(payload, (bytes, bytearray)):
                    data, content_type = bytes(payload), "text/plain"
                else:
                    data = json.dumps(payload).encode("utf-8")
                    content_type = "application/json"
                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    @property
    def url(self):
        host, port = self.httpd.server_address[:2]
        return f"http://{host}:{port}"

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        self.thread.join(timeout=5)


class ClientTest(unittest.TestCase):
    def test_version(self):
        self.assertEqual(VERSION, "1.0.0")

    def test_health_info_streams_and_auth_header(self):
        server = FakeServer(
            {
                ("GET", "/api/v1/server/health"): ok({"status": "healthy"}),
                ("GET", "/api/v1/server/info"): ok(
                    {
                        "version": "0.1.0",
                        "uptime_sec": 12,
                        "modules": ["api"],
                        "endpoints": {"http": ":8080"},
                        "capabilities": {"audio_transcoding": True},
                    }
                ),
                ("GET", "/api/v1/streams"): ok(
                    {
                        "streams": [
                            {
                                "key": "live/demo",
                                "state": "publishing",
                                "simulcast_layers": ["h", "m", "l"],
                            }
                        ]
                    }
                ),
                ("GET", "/api/v1/streams/live/a%20b"): ok(
                    {"key": "live/a b", "state": "publishing"}
                ),
            }
        )
        self.addCleanup(server.close)
        client = Client(server.url + "/", token="view-token")

        self.assertEqual(client.health(), "healthy")
        info = client.server_info()
        self.assertEqual(info["version"], "0.1.0")
        self.assertEqual(info["uptime_sec"], 12)
        self.assertTrue(info["capabilities"]["audio_transcoding"])
        streams = client.list_streams()
        self.assertEqual(streams[0]["key"], "live/demo")
        self.assertEqual(streams[0]["simulcast_layers"], ["h", "m", "l"])
        detail = client.get_stream("live/a b")
        self.assertEqual(detail["key"], "live/a b")
        self.assertEqual(server.requests[3]["target"], "/api/v1/streams/live/a%20b")
        with self.assertRaises(ValueError):
            client.get_stream("")
        for request in server.requests:
            self.assertEqual(request["headers"].get("authorization"), "Bearer view-token")

    def test_with_token_returns_copy(self):
        server = FakeServer({("GET", "/api/v1/server/health"): ok({"status": "healthy"})})
        self.addCleanup(server.close)
        client = Client(server.url)
        authed = client.with_token("abc")
        self.assertIsNone(client.token)
        self.assertEqual(authed.token, "abc")
        client.health()
        authed.health()
        self.assertNotIn("authorization", server.requests[0]["headers"])
        self.assertEqual(server.requests[1]["headers"].get("authorization"), "Bearer abc")

    def test_http_error_raises_liveforge_error(self):
        server = FakeServer(
            {
                ("GET", "/api/v1/streams"): (401, {"code": 401, "message": "unauthorized"}),
            }
        )
        self.addCleanup(server.close)
        with self.assertRaises(LiveForgeError) as ctx:
            Client(server.url).list_streams()
        self.assertEqual(ctx.exception.status_code, 401)
        self.assertEqual(str(ctx.exception), "unauthorized")

    def test_non_json_error_falls_back_to_status(self):
        server = FakeServer(
            {
                ("GET", "/api/v1/streams"): (500, b"internal error"),
            }
        )
        self.addCleanup(server.close)
        with self.assertRaises(LiveForgeError) as ctx:
            Client(server.url).list_streams()
        self.assertEqual(ctx.exception.status_code, 500)
        self.assertIn("500", str(ctx.exception))

    def test_envelope_error_code_raises(self):
        server = FakeServer(
            {
                ("GET", "/api/v1/streams"): (200, {"code": 409, "message": "viewer tokens disabled"}),
            }
        )
        self.addCleanup(server.close)
        with self.assertRaises(LiveForgeError) as ctx:
            Client(server.url).list_streams()
        self.assertEqual(str(ctx.exception), "viewer tokens disabled")
        self.assertEqual(ctx.exception.status_code, 200)

    def test_create_watch_token(self):
        token_response = {
            "token": "a.b.c",
            "stream_key": "live/demo",
            "action": "subscribe",
            "expires_at": "2026-12-29T15:00:00Z",
            "expires_in": 900,
        }
        server = FakeServer({("POST", "/api/v1/watch/tokens"): ok(token_response)})
        self.addCleanup(server.close)
        client = Client(server.url)

        token = client.create_watch_token("live/demo", ttl_seconds=900)
        self.assertEqual(token["token"], "a.b.c")
        self.assertEqual(token["expires_in"], 900)
        first = server.requests[0]
        self.assertEqual(first["headers"]["content-type"], "application/json")
        self.assertEqual(first["body"], {"stream_key": "live/demo", "ttl_seconds": 900})

        client.create_watch_token("live/demo")
        self.assertEqual(server.requests[1]["body"], {"stream_key": "live/demo"})

        with self.assertRaises(ValueError):
            client.create_watch_token("")
        self.assertEqual(len(server.requests), 2)

    def test_chat_helpers_decode_plain_json(self):
        server = FakeServer(
            {
                ("POST", "/api/v1/chat/tokens"): (
                    200,
                    {"token": "c.h.t", "stream_key": "live/demo", "action": "chat", "expires_in": 600},
                ),
                ("POST", "/api/v1/chat/streams/live/my%20show"): (
                    201,
                    {"id": "msg_0011223344556677", "kind": "system", "text": "hello"},
                ),
                ("POST", "/api/v1/chat/streams/other/demo"): (
                    403,
                    {"error": "chat is not enabled for this stream"},
                ),
            }
        )
        self.addCleanup(server.close)
        client = Client(server.url)

        token = client.create_chat_token("live/demo", ttl_seconds=600)
        self.assertEqual(token["action"], "chat")
        self.assertEqual(server.requests[0]["body"], {"stream_key": "live/demo", "ttl_seconds": 600})

        message = client.post_chat_message("live/my show", "hello", kind="system")
        self.assertEqual(message["id"], "msg_0011223344556677")
        self.assertEqual(server.requests[1]["body"], {"text": "hello", "kind": "system"})

        with self.assertRaises(LiveForgeError) as raised:
            client.post_chat_message("other/demo", "hi", name="Host bot")
        self.assertEqual(raised.exception.status_code, 403)
        self.assertEqual(str(raised.exception), "chat is not enabled for this stream")
        self.assertEqual(server.requests[2]["body"], {"text": "hi", "name": "Host bot"})
        with self.assertRaises(ValueError):
            client.create_chat_token("")

    def test_qoe_report_and_summary(self):
        server = FakeServer(
            {
                ("POST", "/api/v1/qoe"): ok({"accepted": True}),
                ("GET", "/api/v1/qoe/summary"): ok(
                    {
                        "total_reports": 3,
                        "streams": [
                            {
                                "stream_key": "live/demo",
                                "startup_ms_avg": 650,
                                "protocols": {"hls": 2},
                            }
                        ],
                    }
                ),
            }
        )
        self.addCleanup(server.close)
        client = Client(server.url)

        client.report_qoe(
            {
                "stream_key": "live/demo",
                "session_id": "s1",
                "protocol": "hls",
                "event": "first_frame",
                "startup_ms": 500,
            }
        )
        post = server.requests[0]
        self.assertEqual(post["body"]["event"], "first_frame")
        self.assertEqual(post["body"]["startup_ms"], 500)

        for incomplete in (
            {"session_id": "s1", "event": "start"},
            {"stream_key": "live/demo", "event": "start"},
            {"stream_key": "live/demo", "session_id": "s1"},
        ):
            with self.assertRaises(ValueError):
                client.report_qoe(incomplete)
        self.assertEqual(len(server.requests), 1)

        summary = client.qoe_summary("live/demo")
        self.assertEqual(summary["total_reports"], 3)
        self.assertEqual(server.requests[-1]["query"], {"stream_key": ["live/demo"]})
        client.qoe_summary()
        self.assertEqual(server.requests[-1]["query"], {})

    def test_watch_and_embed_urls(self):
        client = Client("http://localhost:8090/")
        self.assertEqual(
            client.watch_url("live/demo"), "http://localhost:8090/watch/live/demo"
        )
        self.assertEqual(
            client.embed_url("live/a b/c", token="t k", layer="h", protocol="hls"),
            "http://localhost:8090/embed/live/a%20b/c?layer=h&protocol=hls&token=t+k",
        )
        self.assertEqual(
            watch_url("http://localhost:8090", "live/demo", token="abc"),
            "http://localhost:8090/watch/live/demo?token=abc",
        )
        self.assertEqual(
            embed_url("http://localhost:8090", "live/demo"),
            "http://localhost:8090/embed/live/demo",
        )
        self.assertEqual(stream_key_path("live/a b/c?d"), "live/a%20b/c%3Fd")
        with self.assertRaises(ValueError):
            stream_key_path("")


class VerifyWebhookTest(unittest.TestCase):
    def setUp(self):
        self.body = b'{"event":"stream.publish","stream_key":"live/demo"}'
        self.signature = hmac.new(
            b"webhook-secret", self.body, hashlib.sha256
        ).hexdigest()

    def test_valid_signature(self):
        self.assertTrue(verify_webhook("webhook-secret", self.body, self.signature))
        self.assertTrue(
            verify_webhook("webhook-secret", self.body.decode("utf-8"), self.signature)
        )
        self.assertTrue(
            verify_webhook("webhook-secret", self.body, self.signature.upper())
        )

    def test_rejects_bad_signatures(self):
        self.assertFalse(verify_webhook("wrong-secret", self.body, self.signature))
        self.assertFalse(
            verify_webhook("webhook-secret", b'{"tampered":true}', self.signature)
        )
        self.assertFalse(verify_webhook("webhook-secret", self.body, "not-hex"))
        self.assertFalse(
            verify_webhook("webhook-secret", self.body, self.signature[:-2])
        )
        self.assertFalse(verify_webhook("", self.body, self.signature))
        self.assertFalse(verify_webhook("webhook-secret", self.body, ""))


if __name__ == "__main__":
    unittest.main()
