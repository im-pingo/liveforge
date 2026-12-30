"""Self-tests for examples/mcp/subscribe_streams.py.

Run from the repository root:

    python3 -m unittest discover -s examples/mcp/tests -v

The tests use only the Python standard library. They start a small fake MCP
endpoint on localhost that speaks the stateless Streamable HTTP transport and
the 2026-07-28 subscriptions/listen response format, then drive the example
both in-process and as a subprocess.
"""

from __future__ import annotations

import io
import json
import os
import pathlib
import socket
import subprocess
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
SCRIPT = EXAMPLES_DIR / "subscribe_streams.py"
sys.path.insert(0, str(EXAMPLES_DIR))

import subscribe_streams  # noqa: E402

SUBSCRIPTION_META = {"io.modelcontextprotocol/subscriptionId": 1}
ACK = {
    "jsonrpc": "2.0",
    "method": "notifications/subscriptions/acknowledged",
    "params": {
        "notifications": {"resourceSubscriptions": ["liveforge://streams"]},
        "_meta": SUBSCRIPTION_META,
    },
}
UPDATE_ROOT = {
    "jsonrpc": "2.0",
    "method": "notifications/resources/updated",
    "params": {"uri": "liveforge://streams", "_meta": SUBSCRIPTION_META},
}
UPDATE_ONE = {
    "jsonrpc": "2.0",
    "method": "notifications/resources/updated",
    "params": {"uri": "liveforge://streams/live/demo", "_meta": SUBSCRIPTION_META},
}
RESULT = {"jsonrpc": "2.0", "id": 1, "result": {"_meta": SUBSCRIPTION_META}}


def sse(payload):
    return f"event: message\ndata: {json.dumps(payload)}\n\n".encode("utf-8")


def sse_responder(events):
    """Build a responder that streams events as SSE and closes the response."""

    def respond(handler, body):
        handler.send_response(200)
        handler.send_header("Content-Type", "text/event-stream")
        handler.send_header("Cache-Control", "no-cache")
        handler.send_header("Connection", "close")
        handler.end_headers()
        handler.close_connection = True
        for event in events:
            handler.wfile.write(event if isinstance(event, bytes) else sse(event))
        handler.wfile.flush()

    return respond


def json_responder(status, payload, headers=None):
    """Build a responder that sends one JSON body with a Content-Length."""

    def respond(handler, body):
        handler.send_response(status)
        handler.send_header("Content-Type", "application/json")
        handler.send_header("Content-Length", str(len(payload)))
        for name, value in (headers or {}).items():
            handler.send_header(name, value)
        handler.end_headers()
        handler.wfile.write(payload)

    return respond


class FakeEndpoint:
    """A throwaway HTTP server that records requests and runs a responder."""

    def __init__(self, responder):
        self.requests = []
        self.responder = responder
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_POST(self):
                length = int(self.headers.get("Content-Length", "0") or "0")
                body = self.rfile.read(length)
                outer.requests.append(
                    {"path": self.path, "headers": dict(self.headers.items()), "body": body}
                )
                outer.responder(self, body)

            def log_message(self, format, *args):
                pass

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.httpd.daemon_threads = True
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)

    @property
    def url(self):
        host, port = self.httpd.server_address[:2]
        return f"http://{host}:{port}/mcp"

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *exc):
        self.httpd.shutdown()
        self.httpd.server_close()
        self.thread.join(timeout=5)


def lowercase_headers(request):
    return {name.lower(): value for name, value in request["headers"].items()}


class ListenRequestTests(unittest.TestCase):
    def test_default_subscription_request_and_output(self):
        with FakeEndpoint(sse_responder([ACK, UPDATE_ROOT, UPDATE_ONE, RESULT])) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = subscribe_streams.main(["--url", endpoint.url], stream=out, error=err, env={})
        self.assertEqual(rc, 0)
        self.assertEqual(
            out.getvalue().splitlines(),
            [
                "acknowledged liveforge://streams",
                "update liveforge://streams",
                "update liveforge://streams/live/demo",
                "ended",
            ],
        )
        self.assertEqual(err.getvalue(), "")
        self.assertEqual(len(endpoint.requests), 1)
        request = endpoint.requests[0]
        self.assertEqual(request["path"], "/mcp")
        self.assertEqual(
            json.loads(request["body"]),
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "subscriptions/listen",
                "params": {
                    "_meta": {
                        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
                        "io.modelcontextprotocol/clientCapabilities": {},
                        "io.modelcontextprotocol/clientInfo": {
                            "name": "liveforge-subscribe-streams",
                            "version": "1.0",
                        },
                    },
                    "notifications": {"resourceSubscriptions": ["liveforge://streams"]},
                },
            },
        )
        headers = lowercase_headers(request)
        self.assertEqual(headers["content-type"], "application/json")
        self.assertIn("application/json", headers["accept"])
        self.assertIn("text/event-stream", headers["accept"])
        self.assertEqual(headers["mcp-protocol-version"], "2026-07-28")
        self.assertEqual(headers["mcp-method"], "subscriptions/listen")
        self.assertNotIn("authorization", headers)

    def test_environment_defaults_token_and_custom_uris(self):
        with FakeEndpoint(sse_responder([ACK, RESULT])) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            env = {"LIVEFORGE_MCP_URL": endpoint.url, "LIVEFORGE_API_TOKEN": "secret-token"}
            rc = subscribe_streams.main(
                ["liveforge://streams/live/demo", "liveforge://captures/cap_1"],
                stream=out,
                error=err,
                env=env,
            )
        self.assertEqual(rc, 0, err.getvalue())
        request = endpoint.requests[0]
        body = json.loads(request["body"])
        self.assertEqual(
            body["params"]["notifications"]["resourceSubscriptions"],
            ["liveforge://streams/live/demo", "liveforge://captures/cap_1"],
        )
        headers = lowercase_headers(request)
        self.assertEqual(headers["authorization"], "Bearer secret-token")

    def test_explicit_url_overrides_environment(self):
        with FakeEndpoint(sse_responder([ACK, RESULT])) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            env = {"LIVEFORGE_MCP_URL": "http://127.0.0.1:1/not-the-endpoint"}
            rc = subscribe_streams.main(
                ["--url", endpoint.url], stream=out, error=err, env=env
            )
        self.assertEqual(rc, 0, err.getvalue())
        self.assertEqual(len(endpoint.requests), 1)

    def test_json_mode_prints_each_message(self):
        messages = [ACK, UPDATE_ROOT, UPDATE_ONE, RESULT]
        with FakeEndpoint(sse_responder(messages)) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = subscribe_streams.main(
                ["--url", endpoint.url, "--json"], stream=out, error=err, env={}
            )
        self.assertEqual(rc, 0, err.getvalue())
        self.assertEqual([json.loads(line) for line in out.getvalue().splitlines()], messages)

    def test_rejects_unknown_uri_before_sending(self):
        with FakeEndpoint(sse_responder([ACK, RESULT])) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = subscribe_streams.main(
                ["--url", endpoint.url, "liveforge://other"], stream=out, error=err, env={}
            )
        self.assertEqual(rc, 2)
        self.assertEqual(out.getvalue(), "")
        self.assertIn("not a subscribable", err.getvalue())
        self.assertEqual(endpoint.requests, [])

    def test_unauthorized_reports_challenge(self):
        headers = {
            "WWW-Authenticate": (
                'Bearer resource_metadata="http://127.0.0.1/.well-known/oauth-protected-resource/mcp", '
                'error="invalid_token"'
            )
        }
        with FakeEndpoint(
            json_responder(401, b'{"error":"invalid_token"}', headers)
        ) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = subscribe_streams.main(["--url", endpoint.url], stream=out, error=err, env={})
        self.assertEqual(rc, 1)
        self.assertEqual(out.getvalue(), "")
        self.assertIn("401", err.getvalue())
        self.assertIn("LIVEFORGE_API_TOKEN", err.getvalue())
        self.assertIn("resource_metadata", err.getvalue())

    def test_json_rpc_error_response_exits_1(self):
        payload = json.dumps(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "error": {"code": -32602, "message": 'resource "liveforge://other" is not subscribable'},
            }
        ).encode("utf-8")
        with FakeEndpoint(json_responder(200, payload)) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = subscribe_streams.main(["--url", endpoint.url], stream=out, error=err, env={})
        self.assertEqual(rc, 1)
        self.assertEqual(out.getvalue(), "")
        self.assertIn("not subscribable", err.getvalue())

    def test_stream_closed_without_result_exits_1(self):
        with FakeEndpoint(sse_responder([ACK, UPDATE_ROOT])) as endpoint:
            out, err = io.StringIO(), io.StringIO()
            rc = subscribe_streams.main(["--url", endpoint.url], stream=out, error=err, env={})
        self.assertEqual(rc, 1)
        self.assertEqual(
            out.getvalue().splitlines(),
            ["acknowledged liveforge://streams", "update liveforge://streams"],
        )
        self.assertIn("closed", err.getvalue())

    def test_connection_error_exits_1(self):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        out, err = io.StringIO(), io.StringIO()
        rc = subscribe_streams.main(
            ["--url", f"http://127.0.0.1:{port}/mcp"], stream=out, error=err, env={}
        )
        self.assertEqual(rc, 1)
        self.assertEqual(out.getvalue(), "")
        self.assertIn("cannot reach", err.getvalue())


class SSEParserTests(unittest.TestCase):
    def test_multiline_data_comments_and_ids(self):
        lines = [
            b": keep-alive\n",
            b"event: message\n",
            b"id: 7\n",
            b'data: {"jsonrpc":"2.0",\n',
            b'data: "method":"notifications/resources/updated"}\n',
            b"\n",
            b'data: {"jsonrpc":"2.0","id":1,"result":{}}\n',
            b"\n",
        ]
        self.assertEqual(
            list(subscribe_streams.iter_sse_json(lines)),
            [
                {"jsonrpc": "2.0", "method": "notifications/resources/updated"},
                {"jsonrpc": "2.0", "id": 1, "result": {}},
            ],
        )

    def test_crlf_and_event_without_trailing_blank_line(self):
        lines = [b'data: {"a":1}\r\n', b"\r\n", b'data: {"b":2}']
        self.assertEqual(list(subscribe_streams.iter_sse_json(lines)), [{"a": 1}, {"b": 2}])

    def test_skips_malformed_json_and_keeps_going(self):
        lines = [b"data: not json\n", b"\n", b"data: 42\n", b"\n"]
        self.assertEqual(list(subscribe_streams.iter_sse_json(lines)), [42])


class SubscriptionURITests(unittest.TestCase):
    def test_matches_server_rules(self):
        cases = {
            "liveforge://streams": True,
            "liveforge://captures": True,
            "liveforge://streams/live/demo": True,
            "liveforge://transcripts/live/demo": True,
            "liveforge://captures/cap_1": True,
            "liveforge://streams/": False,
            "liveforge://transcripts/": False,
            "liveforge://captures/": False,
            "liveforge://other": False,
            "": False,
        }
        for uri, want in cases.items():
            with self.subTest(uri=uri):
                self.assertEqual(subscribe_streams.is_subscribable_uri(uri), want)


class SubprocessTests(unittest.TestCase):
    def test_script_runs_as_a_standalone_process(self):
        with FakeEndpoint(sse_responder([ACK, UPDATE_ROOT, RESULT])) as endpoint:
            env = dict(os.environ)
            env["LIVEFORGE_MCP_URL"] = endpoint.url
            env["LIVEFORGE_API_TOKEN"] = "secret-token"
            proc = subprocess.run(
                [sys.executable, str(SCRIPT)],
                capture_output=True,
                text=True,
                timeout=30,
                env=env,
            )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(
            proc.stdout.splitlines(),
            ["acknowledged liveforge://streams", "update liveforge://streams", "ended"],
        )
        self.assertEqual(proc.stderr, "")
        request = endpoint.requests[0]
        headers = lowercase_headers(request)
        self.assertEqual(headers["authorization"], "Bearer secret-token")
        self.assertEqual(headers["mcp-method"], "subscriptions/listen")


if __name__ == "__main__":
    unittest.main()
