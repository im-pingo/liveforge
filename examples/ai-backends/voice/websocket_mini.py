"""Minimal RFC 6455 WebSocket helpers using only the Python standard library.

This module exists so the reference voice backend and its self-tests can run
with a bare Python 3 interpreter. It implements just what the example needs:
the opening handshake, masked/unmasked frames, fragmentation, ping/pong, and
close. It is not a general-purpose WebSocket client.

Server usage::

    ws = await accept(reader, writer)
    opcode, payload = await ws.recv()
    await ws.send_text("hello")

Client usage (tests and diagnostics)::

    ws = await connect("127.0.0.1", 9100, "/voice")
"""

from __future__ import annotations

import asyncio
import base64
import hashlib
import os
import struct
from typing import Dict, Optional, Tuple

WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

OP_CONT = 0x0
OP_TEXT = 0x1
OP_BINARY = 0x2
OP_CLOSE = 0x8
OP_PING = 0x9
OP_PONG = 0xA

DEFAULT_MAX_MESSAGE_BYTES = 1 << 20


class WebSocketError(Exception):
    """The WebSocket handshake or framing failed."""


class WebSocketClosed(Exception):
    """The peer closed the connection."""


def accept_key(client_key: str) -> str:
    """Return the Sec-WebSocket-Accept value for a client key."""
    digest = hashlib.sha1((client_key.strip() + WS_GUID).encode("ascii")).digest()
    return base64.b64encode(digest).decode("ascii")


async def read_http_request(reader: asyncio.StreamReader) -> Tuple[str, str, Dict[str, str]]:
    """Read an HTTP/1.1 request line and headers."""
    request_line = await reader.readline()
    if not request_line:
        raise WebSocketError("connection closed before request line")
    parts = request_line.decode("latin-1").strip().split(" ")
    if len(parts) < 3:
        raise WebSocketError("malformed request line")
    method, target = parts[0], parts[1]
    headers: Dict[str, str] = {}
    while True:
        line = await reader.readline()
        if not line or line in (b"\r\n", b"\n"):
            break
        name, sep, value = line.decode("latin-1").partition(":")
        if not sep:
            continue
        headers[name.strip().lower()] = value.strip()
    return method, target, headers


class WebSocket:
    """One WebSocket connection over asyncio streams."""

    def __init__(
        self,
        reader: asyncio.StreamReader,
        writer: asyncio.StreamWriter,
        *,
        is_client: bool,
        max_message_bytes: int = DEFAULT_MAX_MESSAGE_BYTES,
    ):
        self._reader = reader
        self._writer = writer
        self._is_client = is_client
        self._max_message_bytes = max_message_bytes
        self._close_sent = False

    async def _read_exact(self, count: int) -> bytes:
        try:
            return await self._reader.readexactly(count)
        except asyncio.IncompleteReadError as exc:
            raise WebSocketClosed("connection closed mid-frame") from exc

    async def _read_frame(self) -> Tuple[bool, int, bytes]:
        header = await self._read_exact(2)
        first, second = header[0], header[1]
        fin = bool(first & 0x80)
        opcode = first & 0x0F
        masked = bool(second & 0x80)
        length = second & 0x7F
        if length == 126:
            length = struct.unpack("!H", await self._read_exact(2))[0]
        elif length == 127:
            length = struct.unpack("!Q", await self._read_exact(8))[0]
        if length > self._max_message_bytes:
            raise WebSocketError(f"frame exceeds {self._max_message_bytes} bytes")
        mask = await self._read_exact(4) if masked else None
        payload = await self._read_exact(length) if length else b""
        if mask is not None:
            payload = bytes(byte ^ mask[index % 4] for index, byte in enumerate(payload))
        return fin, opcode, payload

    async def _send_frame(self, opcode: int, payload: bytes = b"") -> None:
        first = 0x80 | opcode
        mask_bit = 0x80 if self._is_client else 0x00
        length = len(payload)
        if length < 126:
            header = bytes([first, mask_bit | length])
        elif length < 65536:
            header = bytes([first, mask_bit | 126]) + struct.pack("!H", length)
        else:
            header = bytes([first, mask_bit | 127]) + struct.pack("!Q", length)
        if self._is_client:
            mask = os.urandom(4)
            payload = bytes(byte ^ mask[index % 4] for index, byte in enumerate(payload))
            header += mask
        self._writer.write(header + payload)
        try:
            await self._writer.drain()
        except (ConnectionError, OSError) as exc:
            raise WebSocketClosed("connection closed while writing") from exc

    async def recv(self) -> Tuple[int, bytes]:
        """Return the next complete (opcode, payload) message.

        Ping frames are answered automatically; pong frames are skipped.
        Raises WebSocketClosed when the peer closes the connection.
        """
        fragments = []
        message_opcode: Optional[int] = None
        total = 0
        while True:
            fin, opcode, payload = await self._read_frame()
            if opcode == OP_PING:
                await self._send_frame(OP_PONG, payload)
                continue
            if opcode == OP_PONG:
                continue
            if opcode == OP_CLOSE:
                await self._echo_close(payload)
                raise WebSocketClosed("peer closed the connection")
            if opcode == OP_CONT:
                if message_opcode is None:
                    continue
                fragments.append(payload)
                total += len(payload)
            else:
                message_opcode = opcode
                fragments = [payload]
                total = len(payload)
            if total > self._max_message_bytes:
                raise WebSocketError(f"message exceeds {self._max_message_bytes} bytes")
            if fin and message_opcode is not None:
                return message_opcode, b"".join(fragments)

    async def _echo_close(self, payload: bytes) -> None:
        if self._close_sent:
            return
        self._close_sent = True
        try:
            await self._send_frame(OP_CLOSE, payload[:2])
        except (WebSocketClosed, OSError):
            pass

    async def send_text(self, text: str) -> None:
        await self._send_frame(OP_TEXT, text.encode("utf-8"))

    async def send_binary(self, data: bytes) -> None:
        await self._send_frame(OP_BINARY, data)

    async def ping(self, data: bytes = b"") -> None:
        await self._send_frame(OP_PING, data)

    async def close(self, code: int = 1000) -> None:
        """Send a close frame. Safe to call more than once."""
        if self._close_sent:
            return
        self._close_sent = True
        try:
            await self._send_frame(OP_CLOSE, struct.pack("!H", code))
        except (WebSocketClosed, OSError):
            pass

    async def close_transport(self) -> None:
        """Close the underlying socket."""
        self._writer.close()
        try:
            await self._writer.wait_closed()
        except (ConnectionError, OSError):
            pass


async def accept(
    reader: asyncio.StreamReader,
    writer: asyncio.StreamWriter,
    *,
    max_message_bytes: int = DEFAULT_MAX_MESSAGE_BYTES,
) -> WebSocket:
    """Perform the server side of the WebSocket opening handshake."""
    method, _, headers = await read_http_request(reader)
    upgrade = headers.get("upgrade", "").lower()
    key = headers.get("sec-websocket-key", "")
    if method != "GET" or upgrade != "websocket" or not key:
        writer.write(
            b"HTTP/1.1 400 Bad Request\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
        )
        await writer.drain()
        raise WebSocketError("not a WebSocket upgrade request")
    response = (
        "HTTP/1.1 101 Switching Protocols\r\n"
        "Upgrade: websocket\r\n"
        "Connection: Upgrade\r\n"
        f"Sec-WebSocket-Accept: {accept_key(key)}\r\n\r\n"
    )
    writer.write(response.encode("ascii"))
    await writer.drain()
    return WebSocket(reader, writer, is_client=False, max_message_bytes=max_message_bytes)


async def connect(
    host: str,
    port: int,
    path: str = "/",
    headers: Optional[Dict[str, str]] = None,
    *,
    max_message_bytes: int = DEFAULT_MAX_MESSAGE_BYTES,
) -> WebSocket:
    """Open a client WebSocket connection (used by the example self-tests)."""
    reader, writer = await asyncio.open_connection(host, port)
    key = base64.b64encode(os.urandom(16)).decode("ascii")
    lines = [
        f"GET {path} HTTP/1.1",
        f"Host: {host}:{port}",
        "Upgrade: websocket",
        "Connection: Upgrade",
        f"Sec-WebSocket-Key: {key}",
        "Sec-WebSocket-Version: 13",
    ]
    for name, value in (headers or {}).items():
        lines.append(f"{name}: {value}")
    writer.write(("\r\n".join(lines) + "\r\n\r\n").encode("latin-1"))
    await writer.drain()
    status = await reader.readline()
    if b" 101 " not in status:
        writer.close()
        try:
            await writer.wait_closed()
        except (ConnectionError, OSError):
            pass
        raise WebSocketError(f"handshake failed: {status.decode('latin-1').strip()}")
    response_headers: Dict[str, str] = {}
    while True:
        line = await reader.readline()
        if not line or line in (b"\r\n", b"\n"):
            break
        name, sep, value = line.decode("latin-1").partition(":")
        if sep:
            response_headers[name.strip().lower()] = value.strip()
    if response_headers.get("sec-websocket-accept") != accept_key(key):
        writer.close()
        try:
            await writer.wait_closed()
        except (ConnectionError, OSError):
            pass
        raise WebSocketError("handshake returned an invalid Sec-WebSocket-Accept")
    return WebSocket(reader, writer, is_client=True, max_message_bytes=max_message_bytes)
