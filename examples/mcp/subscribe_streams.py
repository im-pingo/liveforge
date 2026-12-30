#!/usr/bin/env python3
"""Subscribe to LiveForge resource updates over MCP (protocol 2026-07-28).

The script sends one stateless Streamable HTTP POST to the LiveForge MCP
endpoint with the ``subscriptions/listen`` method, then prints every
``notifications/resources/updated`` received on the long-lived SSE response.
Use it to follow stream lifecycle events (create, publish, publish stop,
destroy) without polling:

    LIVEFORGE_MCP_URL=http://127.0.0.1:8090/mcp \
    LIVEFORGE_API_TOKEN=operator-token \
        python3 subscribe_streams.py liveforge://streams liveforge://streams/live/demo

Human-readable output (one line per event):

    acknowledged liveforge://streams liveforge://streams/live/demo
    update liveforge://streams
    update liveforge://streams/live/demo
    ended

Pass ``--json`` to print each JSON-RPC message as one JSON line instead.

Environment:
    LIVEFORGE_MCP_URL    MCP endpoint (default: http://127.0.0.1:8090/mcp)
    LIVEFORGE_API_TOKEN  bearer token accepted by api.auth (optional; the
                         sample config disables authentication)

Subscribable URIs mirror the server: ``liveforge://streams``,
``liveforge://captures``, and any non-empty path below ``liveforge://streams/``,
``liveforge://transcripts/``, or ``liveforge://captures/``.

Exit codes: 0 when the server ends the subscription with a result, 1 on a
request or connection error (including a stream that closes without a
result), 2 on invalid usage, 130 when interrupted.

Only the Python standard library is used. The script does not reconnect on
its own: the endpoint is stateless, so run it again (or wrap it in your own
reconnect loop) if the connection drops.
"""

from __future__ import annotations

import argparse
import http.client
import json
import os
import sys
import urllib.error
import urllib.request

PROG = "subscribe_streams"
DEFAULT_URL = "http://127.0.0.1:8090/mcp"
DEFAULT_URI = "liveforge://streams"
ENV_URL = "LIVEFORGE_MCP_URL"
ENV_TOKEN = "LIVEFORGE_API_TOKEN"

PROTOCOL_VERSION = "2026-07-28"
CLIENT_INFO = {"name": "liveforge-subscribe-streams", "version": "1.0"}
LISTEN_REQUEST_ID = 1
ACK_METHOD = "notifications/subscriptions/acknowledged"
UPDATE_METHOD = "notifications/resources/updated"

SUBSCRIBABLE_URIS = ("liveforge://streams", "liveforge://captures")
SUBSCRIBABLE_PREFIXES = (
    "liveforge://streams/",
    "liveforge://transcripts/",
    "liveforge://captures/",
)


class SubscriptionError(RuntimeError):
    """The MCP endpoint rejected the subscription or answered with an error."""


def is_subscribable_uri(uri):
    """Mirror the server's subscriptions/listen URI allowlist."""
    if uri in SUBSCRIBABLE_URIS:
        return True
    return any(uri.startswith(prefix) and len(uri) > len(prefix) for prefix in SUBSCRIBABLE_PREFIXES)


def build_listen_request(request_id, uris):
    """Return the stateless 2026-07-28 subscriptions/listen JSON-RPC request."""
    return {
        "jsonrpc": "2.0",
        "id": request_id,
        "method": "subscriptions/listen",
        "params": {
            "_meta": {
                "io.modelcontextprotocol/protocolVersion": PROTOCOL_VERSION,
                "io.modelcontextprotocol/clientCapabilities": {},
                "io.modelcontextprotocol/clientInfo": dict(CLIENT_INFO),
            },
            "notifications": {"resourceSubscriptions": list(uris)},
        },
    }


def build_headers(token):
    """Return the HTTP headers the 2026-07-28 stateless transport expects."""
    headers = {
        "Content-Type": "application/json",
        "Accept": "application/json, text/event-stream",
        "Mcp-Protocol-Version": PROTOCOL_VERSION,
        "Mcp-Method": "subscriptions/listen",
    }
    if token:
        headers["Authorization"] = f"Bearer {token}"
    return headers


def iter_sse_json(lines):
    """Yield JSON values decoded from the data fields of an SSE line stream."""
    data = []
    for raw in lines:
        line = raw.decode("utf-8", "replace") if isinstance(raw, (bytes, bytearray)) else raw
        line = line.rstrip("\r\n")
        if line == "":
            if data:
                payload = "\n".join(data)
                data = []
                try:
                    yield json.loads(payload)
                except ValueError:
                    continue
            continue
        if line.startswith(":"):
            continue
        field, sep, value = line.partition(":")
        if sep and value.startswith(" "):
            value = value[1:]
        if field == "data":
            data.append(value)
    if data:
        try:
            yield json.loads("\n".join(data))
        except ValueError:
            pass


def describe_message(message):
    """Return the one-line human description of a listen-stream message."""
    method = message.get("method")
    params = message.get("params") if isinstance(message.get("params"), dict) else {}
    if method == ACK_METHOD:
        notifications = params.get("notifications") if isinstance(params.get("notifications"), dict) else {}
        accepted = notifications.get("resourceSubscriptions") or []
        if accepted:
            return "acknowledged " + " ".join(str(uri) for uri in accepted)
        return "acknowledged"
    if method == UPDATE_METHOD:
        return "update " + str(params.get("uri", ""))
    if method:
        return "notification " + str(method)
    return None


def _http_error_message(exc):
    hint = ""
    if exc.code == 401:
        hint = "; set LIVEFORGE_API_TOKEN to a token accepted by api.auth"
    elif exc.code == 403:
        hint = "; the token is not allowed to subscribe to these resources"
    message = f"HTTP {exc.code} {exc.reason}{hint}"
    challenge = exc.headers.get("WWW-Authenticate") if exc.headers else None
    if challenge:
        message += f"; WWW-Authenticate: {challenge}"
    try:
        body = exc.read().decode("utf-8", "replace").strip()
    except OSError:
        body = ""
    if body:
        message += f"; body: {body[:200]}"
    return message


def _jsonrpc_error_message(error):
    if isinstance(error, dict):
        message = error.get("message") or "unknown error"
        code = error.get("code")
        if code is None:
            return f"subscription failed: {message}"
        return f"subscription failed: {message} (code {code})"
    return f"subscription failed: {error}"


def stream_messages(url, token, uris, timeout=None):
    """Yield each JSON-RPC message from one subscriptions/listen POST."""
    payload = json.dumps(build_listen_request(LISTEN_REQUEST_ID, uris)).encode("utf-8")
    request = urllib.request.Request(url, data=payload, headers=build_headers(token), method="POST")
    try:
        response = urllib.request.urlopen(request, timeout=timeout)
    except urllib.error.HTTPError as exc:
        raise SubscriptionError(_http_error_message(exc)) from exc
    with response:
        content_type = (response.headers.get("Content-Type") or "").split(";")[0].strip().lower()
        if content_type == "text/event-stream":
            yield from iter_sse_json(response)
        elif content_type == "application/json":
            body = response.read()
            if body.strip():
                try:
                    yield json.loads(body)
                except ValueError as exc:
                    raise SubscriptionError(f"invalid JSON response: {exc}") from exc
        else:
            raise SubscriptionError(f"unexpected response content type {content_type or 'missing'!r}")


def build_parser():
    parser = argparse.ArgumentParser(
        prog=PROG,
        description="Subscribe to LiveForge MCP resource updates (subscriptions/listen, protocol 2026-07-28).",
    )
    parser.add_argument(
        "uris",
        nargs="*",
        metavar="URI",
        help=f"resource URIs to subscribe to (default: {DEFAULT_URI})",
    )
    parser.add_argument(
        "--url",
        default=None,
        help=f"MCP endpoint URL (default: ${ENV_URL} or {DEFAULT_URL})",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="print each JSON-RPC message as one JSON line",
    )
    return parser


def main(argv=None, stream=None, error=None, env=None):
    stream = sys.stdout if stream is None else stream
    error = sys.stderr if error is None else error
    env = os.environ if env is None else env

    args = build_parser().parse_args(argv)
    url = args.url or env.get(ENV_URL) or DEFAULT_URL
    token = env.get(ENV_TOKEN) or None
    uris = list(args.uris) if args.uris else [DEFAULT_URI]

    for uri in uris:
        if not is_subscribable_uri(uri):
            print(f"{PROG}: {uri!r} is not a subscribable LiveForge resource URI", file=error, flush=True)
            return 2

    try:
        for message in stream_messages(url, token, uris):
            if not isinstance(message, dict):
                continue
            if args.json:
                print(json.dumps(message, separators=(",", ":")), file=stream, flush=True)
            if "error" in message and "result" not in message:
                raise SubscriptionError(_jsonrpc_error_message(message["error"]))
            if "result" in message and message.get("id") == LISTEN_REQUEST_ID:
                if not args.json:
                    print("ended", file=stream, flush=True)
                return 0
            if not args.json:
                line = describe_message(message)
                if line is not None:
                    print(line, file=stream, flush=True)
        print(f"{PROG}: subscription stream closed before the server ended it", file=error, flush=True)
        return 1
    except SubscriptionError as exc:
        print(f"{PROG}: {exc}", file=error, flush=True)
        return 1
    except KeyboardInterrupt:
        print(f"{PROG}: interrupted", file=error, flush=True)
        return 130
    except (urllib.error.URLError, OSError, http.client.HTTPException) as exc:
        print(f"{PROG}: cannot reach {url}: {exc}", file=error, flush=True)
        return 1


if __name__ == "__main__":
    sys.exit(main())
