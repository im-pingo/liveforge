#!/usr/bin/env python3
"""Minimal standard-library MCP client for the LiveForge control plane.

LiveForge serves MCP at ``POST /mcp`` on the management listener using the
stateless Streamable HTTP transport of protocol ``2026-07-28``: there is no
session ID, every request is independent, and the server builds the tool list
from the bearer token's role. This module implements the small subset an agent
or automation script needs:

- ``server/discover``, ``tools/list`` (following ``nextCursor``),
  ``tools/call``, ``resources/read``, and ``prompts/get``;
- the ``Mcp-Protocol-Version``, ``Mcp-Method``, and ``Mcp-Name`` headers the
  server validates, with the ``=?base64?...?=`` wrapper for values that are
  not plain visible ASCII;
- ``_meta`` protocol version, client capabilities, and client info on every
  request;
- both response encodings the server may use: ``application/json`` and
  ``text/event-stream`` (notifications are skipped until the response with the
  matching request ID arrives).

Tool calls that return an input-required result (the multi-round-trip
confirmation used by destructive tools such as ``liveforge_kick_publisher``)
are surfaced on ``ToolResult.needs_confirmation``. This client never answers
the confirmation itself.

Only the Python standard library is used.
"""

from __future__ import annotations

import base64
import http.client
import json
import urllib.error
import urllib.request

PROTOCOL_VERSION = "2026-07-28"
CLIENT_NAME = "liveforge-mcp-client"
CLIENT_VERSION = "1.0"
MAX_TOOL_PAGES = 10

# Methods whose body carries a name the server also expects in Mcp-Name.
NAME_HEADER_METHODS = {
    "tools/call": "name",
    "resources/read": "uri",
    "prompts/get": "name",
}

BASE64_PREFIX = "=?base64?"
BASE64_SUFFIX = "?="


class MCPError(RuntimeError):
    """The MCP endpoint rejected a request or answered with an error."""

    def __init__(self, message, *, status=None, code=None):
        super().__init__(message)
        self.status = status
        self.code = code


class ToolResult:
    """Decoded ``tools/call`` result."""

    def __init__(self, content, structured, is_error, input_requests, request_state):
        self.content = content
        self.structured = structured
        self.is_error = is_error
        self.input_requests = input_requests
        self.request_state = request_state

    @property
    def needs_confirmation(self):
        """True when the tool returned an input-required (MRTR) result."""
        return bool(self.input_requests) or bool(self.request_state)

    @property
    def text(self):
        """Join the text content items with newlines."""
        parts = []
        for item in self.content:
            if isinstance(item, dict) and item.get("type") == "text" and isinstance(item.get("text"), str):
                parts.append(item["text"])
        return "\n".join(parts)


def requires_base64(value):
    """Mirror the server's rule for values that may not go in a header raw."""
    if not value:
        return False
    if value[0] in " \t" or value[-1] in " \t":
        return True
    if any(ord(char) < 0x20 or ord(char) > 0x7E for char in value):
        return True
    return value.startswith(BASE64_PREFIX) and value.endswith(BASE64_SUFFIX)


def encode_header_value(value):
    """Return the Mcp-Name header value for a tool name, URI, or prompt name."""
    if requires_base64(value):
        encoded = base64.b64encode(value.encode("utf-8")).decode("ascii")
        return f"{BASE64_PREFIX}{encoded}{BASE64_SUFFIX}"
    return value


class MCPClient:
    """Stateless MCP 2026-07-28 client bound to one endpoint and bearer token."""

    def __init__(self, url, token=None, *, client_info=None, timeout=30.0):
        if not url:
            raise ValueError("MCP endpoint URL is required")
        self.url = url
        self.token = token or None
        self.client_info = dict(client_info or {"name": CLIENT_NAME, "version": CLIENT_VERSION})
        self.timeout = timeout
        self._next_id = 0

    def _request_id(self):
        self._next_id += 1
        return self._next_id

    def _meta(self):
        return {
            "io.modelcontextprotocol/protocolVersion": PROTOCOL_VERSION,
            "io.modelcontextprotocol/clientCapabilities": {},
            "io.modelcontextprotocol/clientInfo": dict(self.client_info),
        }

    def _params(self, params):
        merged = dict(params or {})
        meta = self._meta()
        if isinstance(merged.get("_meta"), dict):
            meta.update(merged["_meta"])
        merged["_meta"] = meta
        return merged

    def build_request(self, method, params=None):
        """Return ``(request_id, body)`` for one JSON-RPC request."""
        request_id = self._request_id()
        body = {"jsonrpc": "2.0", "id": request_id, "method": method, "params": self._params(params)}
        return request_id, body

    def build_headers(self, method, params=None):
        """Return the HTTP headers for one stateless 2026-07-28 POST."""
        headers = {
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
            "Mcp-Protocol-Version": PROTOCOL_VERSION,
            "Mcp-Method": method,
        }
        key = NAME_HEADER_METHODS.get(method)
        if key is not None:
            value = (params or {}).get(key)
            headers["Mcp-Name"] = encode_header_value("" if value is None else str(value))
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        return headers

    def request(self, method, params=None):
        """Send one request and return its JSON-RPC ``result`` object."""
        request_id, body = self.build_request(method, params)
        payload = json.dumps(body).encode("utf-8")
        request = urllib.request.Request(
            self.url, data=payload, headers=self.build_headers(method, params), method="POST"
        )
        try:
            response = urllib.request.urlopen(request, timeout=self.timeout)
        except urllib.error.HTTPError as exc:
            raise self._http_error(method, exc) from exc
        except (urllib.error.URLError, OSError, http.client.HTTPException) as exc:
            reason = getattr(exc, "reason", None) or exc
            raise MCPError(f"{method}: cannot reach {self.url}: {reason}") from exc
        with response:
            content_type = (response.headers.get("Content-Type") or "").split(";")[0].strip().lower()
            if content_type == "application/json":
                message = self._read_json_response(response, request_id, method)
            elif content_type == "text/event-stream":
                message = self._read_sse_response(response, request_id, method)
            else:
                raise MCPError(f"{method}: unexpected response content type {content_type or 'missing'!r}")
        return self._result(message, method)

    def _http_error(self, method, exc):
        parts = [f"{method}: HTTP {exc.code} {exc.reason}"]
        challenge = exc.headers.get("WWW-Authenticate") if exc.headers else None
        if challenge:
            parts.append(f"WWW-Authenticate: {challenge}")
        try:
            body = exc.read().decode("utf-8", "replace").strip()
        except OSError:
            body = ""
        if body:
            parts.append(body[:300])
        return MCPError("; ".join(parts), status=exc.code)

    def _read_json_response(self, response, request_id, method):
        raw = response.read()
        try:
            message = json.loads(raw.decode("utf-8"))
        except ValueError as exc:
            raise MCPError(f"{method}: invalid JSON response: {exc}") from exc
        if isinstance(message, list):
            for item in message:
                if isinstance(item, dict) and item.get("id") == request_id:
                    return item
            raise MCPError(f"{method}: response contains no message for request {request_id}")
        return message

    def _read_sse_response(self, response, request_id, method):
        data = []
        for raw in response:
            line = raw.decode("utf-8", "replace") if isinstance(raw, (bytes, bytearray)) else raw
            line = line.rstrip("\r\n")
            if line == "":
                if data:
                    message = _decode_sse_data("\n".join(data))
                    data = []
                    if message is not None and message.get("id") == request_id:
                        return message
                continue
            if line.startswith(":"):
                continue
            field, sep, value = line.partition(":")
            if sep and value.startswith(" "):
                value = value[1:]
            if field == "data":
                data.append(value)
        if data:
            message = _decode_sse_data("\n".join(data))
            if message is not None and message.get("id") == request_id:
                return message
        raise MCPError(f"{method}: response stream closed without a response")

    def _result(self, message, method):
        if not isinstance(message, dict):
            raise MCPError(f"{method}: invalid JSON-RPC response")
        error = message.get("error")
        if error is not None:
            if isinstance(error, dict):
                text = error.get("message") or "unknown error"
                code = error.get("code")
                if code is None:
                    raise MCPError(f"{method}: {text}")
                raise MCPError(f"{method}: {text} (code {code})", code=code)
            raise MCPError(f"{method}: {error}")
        if "result" not in message:
            raise MCPError(f"{method}: response has no result")
        result = message["result"]
        if result is None:
            return {}
        if not isinstance(result, dict):
            raise MCPError(f"{method}: unexpected result type {type(result).__name__}")
        return result

    def discover(self):
        """Call ``server/discover`` (SEP-2575)."""
        return self.request("server/discover", {})

    def list_tools(self):
        """Return the tools advertised to this token, following ``nextCursor``."""
        tools = []
        cursor = None
        for _ in range(MAX_TOOL_PAGES):
            params = {"cursor": cursor} if cursor else {}
            result = self.request("tools/list", params)
            page = result.get("tools")
            if isinstance(page, list):
                tools.extend(tool for tool in page if isinstance(tool, dict))
            cursor = result.get("nextCursor")
            if not isinstance(cursor, str) or not cursor:
                break
        return tools

    def call_tool(self, name, arguments=None):
        """Call one tool and return a :class:`ToolResult`."""
        result = self.request("tools/call", {"name": name, "arguments": dict(arguments or {})})
        content = result.get("content")
        input_requests = result.get("inputRequests")
        request_state = result.get("requestState")
        return ToolResult(
            content=content if isinstance(content, list) else [],
            structured=result.get("structuredContent"),
            is_error=bool(result.get("isError")),
            input_requests=input_requests if isinstance(input_requests, dict) else {},
            request_state=request_state if isinstance(request_state, str) else "",
        )

    def read_resource(self, uri):
        """Read one resource and return the raw ``resources/read`` result."""
        return self.request("resources/read", {"uri": uri})

    def read_json_resource(self, uri):
        """Read one JSON resource and return its decoded payload."""
        result = self.read_resource(uri)
        contents = result.get("contents")
        if isinstance(contents, list):
            for item in contents:
                if isinstance(item, dict) and isinstance(item.get("text"), str):
                    try:
                        return json.loads(item["text"])
                    except ValueError as exc:
                        raise MCPError(f"resources/read {uri}: invalid JSON content: {exc}") from exc
        raise MCPError(f"resources/read {uri}: response has no JSON content")

    def get_prompt(self, name, arguments=None):
        """Fetch one prompt and return the raw ``prompts/get`` result."""
        return self.request("prompts/get", {"name": name, "arguments": dict(arguments or {})})


def _decode_sse_data(payload):
    try:
        value = json.loads(payload)
    except ValueError:
        return None
    return value if isinstance(value, dict) else None
