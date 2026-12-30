"""Self-tests for examples/mcp/mcp_client.py.

Run from the repository root:

    python3 -m unittest discover -s examples/mcp/tests -v

The tests use only the Python standard library. They start a small fake MCP
endpoint on localhost that records requests and answers with either an SSE
stream or a JSON body, then check the stateless 2026-07-28 request shape,
header rules, response parsing, and error reporting.
"""

from __future__ import annotations

import base64
import json
import pathlib
import socket
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
sys.path.insert(0, str(EXAMPLES_DIR))

import mcp_client  # noqa: E402

CLIENT_INFO = {"name": "liveforge-mcp-client", "version": "1.0"}


def sse(payload):
    return f"event: message\ndata: {json.dumps(payload)}\n\n".encode("utf-8")


def sse_responder(payloads):
    def respond(handler, request):
        handler.send_response(200)
        handler.send_header("Content-Type", "text/event-stream")
        handler.send_header("Cache-Control", "no-cache")
        handler.send_header("Connection", "close")
        handler.end_headers()
        handler.close_connection = True
        for payload in payloads:
            handler.wfile.write(payload if isinstance(payload, bytes) else sse(payload))
        handler.wfile.flush()

    return respond


def json_responder(status, payload, headers=None):
    def respond(handler, request):
        handler.send_response(status)
        handler.send_header("Content-Type", "application/json")
        handler.send_header("Content-Length", str(len(payload)))
        for name, value in (headers or {}).items():
            handler.send_header(name, value)
        handler.end_headers()
        handler.wfile.write(payload)

    return respond


def result_responder(result, notifications=()):
    """Answer each request with optional notifications and one matching result."""

    def respond(handler, request):
        request_id = (request.get("json") or {}).get("id")
        payloads = list(notifications) + [
            {"jsonrpc": "2.0", "id": request_id, "result": result}
        ]
        sse_responder(payloads)(handler, request)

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
                request = {"path": self.path, "headers": dict(self.headers.items()), "body": body}
                try:
                    request["json"] = json.loads(body) if body else None
                except ValueError:
                    request["json"] = None
                outer.requests.append(request)
                outer.responder(self, request)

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


class RequestShapeTests(unittest.TestCase):
    def test_tools_list_request_headers_meta_and_sse_result(self):
        tools = [{"name": "liveforge_list_streams"}]
        with FakeEndpoint(result_responder({"tools": tools})) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, "viewer-token")
            self.assertEqual(client.list_tools(), tools)
        self.assertEqual(len(endpoint.requests), 1)
        request = endpoint.requests[0]
        self.assertEqual(request["path"], "/mcp")
        body = request["json"]
        self.assertEqual(body["jsonrpc"], "2.0")
        self.assertEqual(body["id"], 1)
        self.assertEqual(body["method"], "tools/list")
        self.assertEqual(
            body["params"],
            {
                "_meta": {
                    "io.modelcontextprotocol/protocolVersion": "2026-07-28",
                    "io.modelcontextprotocol/clientCapabilities": {},
                    "io.modelcontextprotocol/clientInfo": CLIENT_INFO,
                }
            },
        )
        headers = lowercase_headers(request)
        self.assertEqual(headers["content-type"], "application/json")
        self.assertIn("application/json", headers["accept"])
        self.assertIn("text/event-stream", headers["accept"])
        self.assertEqual(headers["mcp-protocol-version"], "2026-07-28")
        self.assertEqual(headers["mcp-method"], "tools/list")
        self.assertNotIn("mcp-name", headers)
        self.assertEqual(headers["authorization"], "Bearer viewer-token")

    def test_call_tool_sets_name_header_and_parses_result(self):
        structured = {"key": "live/demo", "state": "publishing"}
        result = {
            "content": [{"type": "text", "text": json.dumps(structured)}],
            "structuredContent": structured,
        }
        with FakeEndpoint(result_responder(result)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            tool_result = client.call_tool("liveforge_get_stream", {"key": "live/demo"})
        self.assertFalse(tool_result.is_error)
        self.assertFalse(tool_result.needs_confirmation)
        self.assertEqual(tool_result.structured, structured)
        self.assertEqual(tool_result.text, json.dumps(structured))
        request = endpoint.requests[0]
        body = request["json"]
        self.assertEqual(body["method"], "tools/call")
        self.assertEqual(body["params"]["name"], "liveforge_get_stream")
        self.assertEqual(body["params"]["arguments"], {"key": "live/demo"})
        self.assertIn("io.modelcontextprotocol/protocolVersion", body["params"]["_meta"])
        headers = lowercase_headers(request)
        self.assertEqual(headers["mcp-method"], "tools/call")
        self.assertEqual(headers["mcp-name"], "liveforge_get_stream")
        self.assertNotIn("authorization", headers)

    def test_call_tool_without_arguments_sends_empty_object(self):
        with FakeEndpoint(result_responder({"content": []})) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            client.call_tool("liveforge_server_info")
        body = endpoint.requests[0]["json"]
        self.assertEqual(body["params"]["arguments"], {})

    def test_resources_read_sets_uri_as_name_header(self):
        payload = {"total": 0, "streams": []}
        result = {
            "contents": [
                {
                    "uri": "liveforge://streams",
                    "mimeType": "application/json",
                    "text": json.dumps(payload),
                }
            ]
        }
        with FakeEndpoint(result_responder(result)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url, "viewer-token")
            self.assertEqual(client.read_json_resource("liveforge://streams"), payload)
        request = endpoint.requests[0]
        body = request["json"]
        self.assertEqual(body["method"], "resources/read")
        self.assertEqual(body["params"]["uri"], "liveforge://streams")
        headers = lowercase_headers(request)
        self.assertEqual(headers["mcp-method"], "resources/read")
        self.assertEqual(headers["mcp-name"], "liveforge://streams")

    def test_prompts_get_sets_name_header(self):
        result = {
            "description": "diagnose",
            "messages": [{"role": "user", "content": {"type": "text", "text": "diagnose live/demo"}}],
        }
        with FakeEndpoint(result_responder(result)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            prompt = client.get_prompt("liveforge_diagnose_stream", {"stream_key": "live/demo"})
        self.assertEqual(prompt, result)
        request = endpoint.requests[0]
        body = request["json"]
        self.assertEqual(body["method"], "prompts/get")
        self.assertEqual(body["params"]["name"], "liveforge_diagnose_stream")
        self.assertEqual(body["params"]["arguments"], {"stream_key": "live/demo"})
        headers = lowercase_headers(request)
        self.assertEqual(headers["mcp-name"], "liveforge_diagnose_stream")

    def test_server_discover_uses_method_header_without_name(self):
        result = {"supportedProtocolVersions": ["2026-07-28"], "serverInfo": {"name": "liveforge"}}
        with FakeEndpoint(result_responder(result)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            self.assertEqual(client.discover(), result)
        request = endpoint.requests[0]
        self.assertEqual(request["json"]["method"], "server/discover")
        headers = lowercase_headers(request)
        self.assertEqual(headers["mcp-method"], "server/discover")
        self.assertNotIn("mcp-name", headers)

    def test_non_ascii_name_is_base64_wrapped_in_header(self):
        uri = "liveforge://streams/直播"
        with FakeEndpoint(result_responder({"contents": []})) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            client.read_resource(uri)
        headers = lowercase_headers(endpoint.requests[0])
        encoded = base64.b64encode(uri.encode("utf-8")).decode("ascii")
        self.assertEqual(headers["mcp-name"], f"=?base64?{encoded}?=")

    def test_request_ids_increment_and_custom_client_info(self):
        with FakeEndpoint(result_responder({"tools": []})) as endpoint:
            client = mcp_client.MCPClient(
                endpoint.url, client_info={"name": "custom-agent", "version": "9"}
            )
            client.list_tools()
            client.list_tools()
        ids = [request["json"]["id"] for request in endpoint.requests]
        self.assertEqual(ids, [1, 2])
        info = endpoint.requests[0]["json"]["params"]["_meta"]["io.modelcontextprotocol/clientInfo"]
        self.assertEqual(info, {"name": "custom-agent", "version": "9"})

    def test_caller_meta_is_merged(self):
        with FakeEndpoint(result_responder({"tools": []})) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            client.request("tools/list", {"_meta": {"io.modelcontextprotocol/clientCapabilities": {"x": 1}}})
        meta = endpoint.requests[0]["json"]["params"]["_meta"]
        self.assertEqual(meta["io.modelcontextprotocol/clientCapabilities"], {"x": 1})
        self.assertEqual(meta["io.modelcontextprotocol/protocolVersion"], "2026-07-28")


class HeaderEncodingTests(unittest.TestCase):
    def test_plain_ascii_is_unchanged(self):
        self.assertEqual(mcp_client.encode_header_value("liveforge_get_stream"), "liveforge_get_stream")
        self.assertEqual(mcp_client.encode_header_value("liveforge://streams/live/demo"), "liveforge://streams/live/demo")
        self.assertEqual(mcp_client.encode_header_value(""), "")

    def test_values_requiring_base64_are_wrapped(self):
        cases = [" leading", "trailing ", "tab\tinside", "直播", "=?base64?abc?="]
        for value in cases:
            with self.subTest(value=value):
                encoded = mcp_client.encode_header_value(value)
                self.assertTrue(encoded.startswith("=?base64?"), encoded)
                self.assertTrue(encoded.endswith("?="), encoded)
                inner = encoded[len("=?base64?") : -len("?=")]
                self.assertEqual(base64.b64decode(inner).decode("utf-8"), value)


class ResponseParsingTests(unittest.TestCase):
    def test_plain_json_response_is_accepted(self):
        payload = json.dumps({"jsonrpc": "2.0", "id": 1, "result": {"tools": []}}).encode("utf-8")
        with FakeEndpoint(json_responder(200, payload)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            self.assertEqual(client.list_tools(), [])

    def test_sse_notifications_before_result_are_skipped(self):
        notifications = (
            {"jsonrpc": "2.0", "method": "notifications/message", "params": {"level": "info", "data": "hi"}},
            {"jsonrpc": "2.0", "method": "notifications/progress", "params": {"progress": 1}},
        )
        with FakeEndpoint(result_responder({"ok": True}, notifications)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            self.assertEqual(client.request("tools/list", {}), {"ok": True})

    def test_sse_comments_and_multiline_data_are_handled(self):
        def respond(handler, request):
            request_id = request["json"]["id"]
            payload = (
                b": keep-alive\n"
                b"event: message\n"
                b'data: {"jsonrpc":"2.0","id":' + str(request_id).encode() + b',\n'
                b'data: "result":{"value":42}}\n'
                b"\n"
            )
            sse_responder([payload])(handler, request)

        with FakeEndpoint(respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            self.assertEqual(client.request("tools/list", {}), {"value": 42})

    def test_empty_result_is_an_empty_dict(self):
        payload = json.dumps({"jsonrpc": "2.0", "id": 1, "result": {}}).encode("utf-8")
        with FakeEndpoint(json_responder(200, payload)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            self.assertEqual(client.request("tools/list", {}), {})

    def test_json_rpc_error_raises_with_code(self):
        payload = {
            "jsonrpc": "2.0",
            "id": 1,
            "error": {"code": -32602, "message": "invalid params"},
        }
        with FakeEndpoint(sse_responder([payload])) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            with self.assertRaises(mcp_client.MCPError) as ctx:
                client.request("tools/list", {})
        self.assertEqual(ctx.exception.code, -32602)
        self.assertIn("invalid params", str(ctx.exception))
        self.assertIn("tools/list", str(ctx.exception))

    def test_http_error_reports_status_challenge_and_body(self):
        challenge = (
            'Bearer resource_metadata="http://127.0.0.1/.well-known/oauth-protected-resource/mcp", '
            'error="invalid_token"'
        )
        with FakeEndpoint(
            json_responder(401, b'{"error":"invalid_token"}', {"WWW-Authenticate": challenge})
        ) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            with self.assertRaises(mcp_client.MCPError) as ctx:
                client.list_tools()
        self.assertEqual(ctx.exception.status, 401)
        message = str(ctx.exception)
        self.assertIn("401", message)
        self.assertIn("resource_metadata", message)
        self.assertIn("invalid_token", message)

    def test_unexpected_content_type_raises(self):
        def respond(handler, request):
            handler.send_response(200)
            handler.send_header("Content-Type", "text/plain")
            handler.send_header("Content-Length", "2")
            handler.end_headers()
            handler.wfile.write(b"ok")

        with FakeEndpoint(respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            with self.assertRaises(mcp_client.MCPError) as ctx:
                client.list_tools()
        self.assertIn("content type", str(ctx.exception))

    def test_stream_closed_without_matching_response_raises(self):
        notification = {"jsonrpc": "2.0", "method": "notifications/progress", "params": {}}
        with FakeEndpoint(sse_responder([notification])) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            with self.assertRaises(mcp_client.MCPError) as ctx:
                client.list_tools()
        self.assertIn("closed without a response", str(ctx.exception))

    def test_connection_error_raises_mcp_error(self):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        client = mcp_client.MCPClient(f"http://127.0.0.1:{port}/mcp", timeout=5)
        with self.assertRaises(mcp_client.MCPError) as ctx:
            client.list_tools()
        self.assertIn("cannot reach", str(ctx.exception))


class ToolResultTests(unittest.TestCase):
    def test_list_tools_follows_next_cursor(self):
        def respond(handler, request):
            body = request["json"]
            if body["params"].get("cursor") is None:
                result = {"tools": [{"name": "a"}], "nextCursor": "page-2"}
            else:
                result = {"tools": [{"name": "b"}]}
            result_responder(result)(handler, request)

        with FakeEndpoint(respond) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            self.assertEqual(client.list_tools(), [{"name": "a"}, {"name": "b"}])
        self.assertEqual(len(endpoint.requests), 2)
        self.assertNotIn("cursor", endpoint.requests[0]["json"]["params"])
        self.assertEqual(endpoint.requests[1]["json"]["params"]["cursor"], "page-2")

    def test_text_items_are_joined_and_error_flag_is_kept(self):
        result = {
            "content": [
                {"type": "text", "text": "first line"},
                {"type": "image", "data": "AAAA", "mimeType": "image/jpeg"},
                {"type": "text", "text": "second line"},
            ],
            "isError": True,
        }
        with FakeEndpoint(result_responder(result)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            tool_result = client.call_tool("liveforge_get_stream", {"key": "live/missing"})
        self.assertTrue(tool_result.is_error)
        self.assertFalse(tool_result.needs_confirmation)
        self.assertEqual(tool_result.text, "first line\nsecond line")
        self.assertIsNone(tool_result.structured)
        self.assertEqual(len(tool_result.content), 3)

    def test_input_required_result_is_detected(self):
        result = {
            "content": [{"type": "text", "text": "confirm"}],
            "inputRequests": {
                "confirm": {
                    "method": "elicitation/create",
                    "params": {"mode": "form", "message": "Disconnect publisher?"},
                }
            },
            "requestState": "state-1",
        }
        with FakeEndpoint(result_responder(result)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            tool_result = client.call_tool("liveforge_kick_publisher", {"key": "live/demo"})
        self.assertTrue(tool_result.needs_confirmation)
        self.assertEqual(tool_result.request_state, "state-1")
        self.assertIn("confirm", tool_result.input_requests)
        self.assertFalse(tool_result.is_error)
        self.assertEqual(len(endpoint.requests), 1)

    def test_read_json_resource_rejects_missing_or_invalid_text(self):
        with FakeEndpoint(result_responder({"contents": []})) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            with self.assertRaises(mcp_client.MCPError) as ctx:
                client.read_json_resource("liveforge://streams")
        self.assertIn("no JSON content", str(ctx.exception))

        invalid = {"contents": [{"uri": "liveforge://streams", "text": "not json"}]}
        with FakeEndpoint(result_responder(invalid)) as endpoint:
            client = mcp_client.MCPClient(endpoint.url)
            with self.assertRaises(mcp_client.MCPError) as ctx:
                client.read_json_resource("liveforge://streams")
        self.assertIn("invalid JSON", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
