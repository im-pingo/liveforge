"""Official Python client for the LiveForge management API.

The module uses only the Python standard library and mirrors the Go and
JavaScript clients: management API calls, viewer subscribe tokens, QoE
reporting, watch/embed URLs, and webhook signature verification.

    from liveforge import Client

    client = Client("http://localhost:8090", token="admin-token")
    token = client.create_watch_token("live/demo", ttl_seconds=900)
    print(client.watch_url("live/demo", token=token["token"]))
"""

from __future__ import annotations

import hashlib
import hmac
import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Mapping, Optional

__all__ = [
    "VERSION",
    "LiveForgeError",
    "Client",
    "stream_key_path",
    "watch_url",
    "embed_url",
    "verify_webhook",
]

VERSION = "1.0.0"

_DEFAULT_TIMEOUT = 15.0
_MAX_RESPONSE_BYTES = 4 << 20
_HEX_DIGITS = frozenset("0123456789abcdef")


class LiveForgeError(Exception):
    """Raised when a LiveForge request fails or the API returns an error."""

    def __init__(self, message: str, status_code: int = 0, body: Any = None) -> None:
        super().__init__(message)
        self.message = message
        self.status_code = status_code
        self.body = body


def stream_key_path(stream_key: str) -> str:
    """Escape each path segment of a stream key, keeping slashes as separators."""
    if not stream_key:
        raise ValueError("stream key is required")
    return "/".join(urllib.parse.quote(segment, safe="") for segment in stream_key.split("/"))


def _playback_query(token: Optional[str], layer: Optional[str], protocol: Optional[str]) -> str:
    params: dict[str, str] = {}
    if token:
        params["token"] = token
    if layer:
        params["layer"] = layer
    if protocol:
        params["protocol"] = protocol
    if not params:
        return ""
    return "?" + urllib.parse.urlencode(sorted(params.items()))


def watch_url(
    base_url: str,
    stream_key: str,
    *,
    token: Optional[str] = None,
    layer: Optional[str] = None,
    protocol: Optional[str] = None,
) -> str:
    """Build the /watch page URL for a stream on a LiveForge server."""
    return (
        base_url.rstrip("/")
        + "/watch/"
        + stream_key_path(stream_key)
        + _playback_query(token, layer, protocol)
    )


def embed_url(
    base_url: str,
    stream_key: str,
    *,
    token: Optional[str] = None,
    layer: Optional[str] = None,
    protocol: Optional[str] = None,
) -> str:
    """Build the /embed page URL for an iframe on a LiveForge server."""
    return (
        base_url.rstrip("/")
        + "/embed/"
        + stream_key_path(stream_key)
        + _playback_query(token, layer, protocol)
    )


def verify_webhook(secret: str, body: Any, signature: str) -> bool:
    """Check the X-Signature header value (hex HMAC-SHA256 of the raw body)."""
    if not secret or not signature:
        return False
    cleaned = signature.strip().lower()
    if len(cleaned) % 2 != 0 or any(ch not in _HEX_DIGITS for ch in cleaned):
        return False
    provided = bytes.fromhex(cleaned)
    if not provided:
        return False
    if isinstance(body, str):
        payload = body.encode("utf-8")
    elif isinstance(body, (bytes, bytearray, memoryview)):
        payload = bytes(body)
    else:
        payload = str(body).encode("utf-8")
    digest = hmac.new(secret.encode("utf-8"), payload, hashlib.sha256).digest()
    return hmac.compare_digest(digest, provided)


def _parse_json(raw: bytes) -> Any:
    if not raw:
        return None
    try:
        return json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, ValueError):
        return None


class Client:
    """Synchronous client for one LiveForge server."""

    def __init__(
        self,
        base_url: str,
        token: Optional[str] = None,
        timeout: float = _DEFAULT_TIMEOUT,
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.timeout = timeout

    def with_token(self, token: Optional[str]) -> "Client":
        """Return a copy of this client that sends the given bearer token."""
        return Client(self.base_url, token=token, timeout=self.timeout)

    def _request(
        self,
        method: str,
        path: str,
        query: Optional[Mapping[str, Any]] = None,
        body: Any = None,
    ) -> Any:
        url = self.base_url + path
        if query:
            url += "?" + urllib.parse.urlencode(query)
        data = None
        headers = {"Accept": "application/json"}
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        request = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(request, timeout=self.timeout) as response:
                status = response.status
                raw = response.read(_MAX_RESPONSE_BYTES)
        except urllib.error.HTTPError as exc:
            raw = exc.read(_MAX_RESPONSE_BYTES)
            parsed = _parse_json(raw)
            message = f"{exc.code} {exc.reason}" if exc.reason else str(exc.code)
            if isinstance(parsed, dict) and parsed.get("message"):
                message = str(parsed["message"])
            elif isinstance(parsed, dict) and parsed.get("error"):
                message = str(parsed["error"])
            raise LiveForgeError(
                message, exc.code, parsed if parsed is not None else raw
            ) from None
        except urllib.error.URLError as exc:
            raise LiveForgeError(f"liveforge: request failed: {exc.reason}") from exc
        return self._decode(status, raw)

    @staticmethod
    def _decode(status: int, raw: bytes) -> Any:
        parsed = _parse_json(raw)
        if not isinstance(parsed, dict):
            if not raw:
                return None
            raise LiveForgeError("liveforge: decode response: unexpected body", status, raw)
        if "code" not in parsed or "message" not in parsed:
            # Module endpoints such as chat return plain JSON objects.
            return parsed
        if parsed.get("code", 0) != 0:
            raise LiveForgeError(
                str(parsed.get("message") or "request failed"), status, parsed
            )
        return parsed.get("data")

    def health(self) -> str:
        """Return the status string from GET /api/v1/server/health."""
        data = self._request("GET", "/api/v1/server/health")
        return str((data or {}).get("status", ""))

    def server_info(self) -> dict:
        """Return GET /api/v1/server/info."""
        return self._request("GET", "/api/v1/server/info")

    def list_streams(self) -> list:
        """Return the streams from GET /api/v1/streams."""
        data = self._request("GET", "/api/v1/streams")
        return list((data or {}).get("streams") or [])

    def get_stream(self, stream_key: str) -> dict:
        """Return GET /api/v1/streams/{stream_key}."""
        return self._request("GET", "/api/v1/streams/" + stream_key_path(stream_key))

    def create_watch_token(self, stream_key: str, ttl_seconds: int = 0) -> dict:
        """Mint a viewer subscribe token with POST /api/v1/watch/tokens.

        A ttl_seconds of 0 uses the server default of one hour; the server
        accepts 30 to 86400 seconds.
        """
        body: dict[str, Any] = {"stream_key": stream_key}
        if not stream_key:
            raise ValueError("stream key is required")
        if ttl_seconds:
            body["ttl_seconds"] = int(ttl_seconds)
        return self._request("POST", "/api/v1/watch/tokens", body=body)

    def create_chat_token(self, stream_key: str, ttl_seconds: int = 0) -> dict:
        """Mint a viewer chat token with POST /api/v1/chat/tokens.

        Chat tokens are needed when chat.access is "signed". A ttl_seconds of 0
        uses the server default of one hour; the server accepts 30 to 86400.
        """
        if not stream_key:
            raise ValueError("stream key is required")
        body: dict[str, Any] = {"stream_key": stream_key}
        if ttl_seconds:
            body["ttl_seconds"] = int(ttl_seconds)
        return self._request("POST", "/api/v1/chat/tokens", body=body)

    def post_chat_message(
        self,
        stream_key: str,
        text: str,
        name: Optional[str] = None,
        kind: Optional[str] = None,
    ) -> dict:
        """Broadcast a bot or system message with POST /api/v1/chat/streams/{key}.

        kind is "bot" (the server default) or "system"; requires chat:write.
        """
        body: dict[str, Any] = {"text": text}
        if name:
            body["name"] = name
        if kind:
            body["kind"] = kind
        return self._request("POST", "/api/v1/chat/streams/" + stream_key_path(stream_key), body=body)

    def qoe_summary(self, stream_key: Optional[str] = None) -> dict:
        """Return GET /api/v1/qoe/summary, optionally filtered to one stream."""
        query = {"stream_key": stream_key} if stream_key else None
        return self._request("GET", "/api/v1/qoe/summary", query=query)

    def report_qoe(self, report: Mapping[str, Any]) -> None:
        """Send one viewer quality beacon to the public POST /api/v1/qoe."""
        if not isinstance(report, Mapping):
            raise TypeError("report must be a mapping")
        for field in ("stream_key", "session_id", "event"):
            if not report.get(field):
                raise ValueError(
                    "liveforge: report requires stream_key, session_id, and event"
                )
        self._request("POST", "/api/v1/qoe", body=dict(report))

    def watch_url(
        self,
        stream_key: str,
        *,
        token: Optional[str] = None,
        layer: Optional[str] = None,
        protocol: Optional[str] = None,
    ) -> str:
        return watch_url(
            self.base_url, stream_key, token=token, layer=layer, protocol=protocol
        )

    def embed_url(
        self,
        stream_key: str,
        *,
        token: Optional[str] = None,
        layer: Optional[str] = None,
        protocol: Optional[str] = None,
    ) -> str:
        return embed_url(
            self.base_url, stream_key, token=token, layer=layer, protocol=protocol
        )
