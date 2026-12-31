#!/usr/bin/env python3
"""Bridge external danmaku JSON Lines into LiveForge viewer chat.

Third-party live platforms use private or contract-bound danmaku and comment
APIs that LiveForge does not implement and this example does not speak. Run
your own authorized collector, have it write one neutral JSON object per line
to a file or pipe, and this CLI posts each message to the viewer chat
management API (``POST /api/v1/chat/streams/{stream_key}`` with a
``chat:write`` token).

Each non-blank input line is a JSON object with these fields:

* ``text`` (required): message text, 1 to 4096 UTF-8 bytes
* ``name`` (optional): display name, truncated to 64 UTF-8 bytes
* ``kind`` (optional): ``bot`` (default) or ``system``
* ``id`` (optional): collector-side dedupe key, at most 128 UTF-8 bytes

Unknown fields are rejected so collector mistakes surface immediately.
Standard library only. See docs/recipes/danmaku-bridge.md.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import OrderedDict
from dataclasses import dataclass
from typing import Any, Callable, Dict, Iterable, List, Optional, Sequence

MAX_LINE_BYTES = 64 << 10
MAX_TEXT_BYTES = 4096
MAX_NAME_BYTES = 64
MAX_ID_BYTES = 128
MAX_STREAM_KEY_BYTES = 256
MAX_ERROR_BYTES = 512
MAX_REPLY_BYTES = 1 << 20
MAX_RETRIES = 10
DEFAULT_BASE_URL = "http://127.0.0.1:8090"
DEFAULT_RATE = 10.0
DEFAULT_DEDUPE_SIZE = 10000
DEFAULT_TIMEOUT = 10.0
DEFAULT_RETRIES = 2
DEFAULT_RETRY_DELAY = 0.5

KINDS = ("bot", "system")
ALLOWED_FIELDS = ("id", "name", "text", "kind")

_BASE_URL_RE = re.compile(r"^https?://[^\s/]+")
_FATAL_STATUSES = (401, 403)


class BridgeError(RuntimeError):
    """Raised for invalid input, configuration, or chat API failures."""

    def __init__(
        self,
        message: str,
        *,
        status: int = 0,
        retryable: bool = False,
        fatal: bool = False,
    ):
        super().__init__(message)
        self.status = status
        self.retryable = retryable
        self.fatal = fatal


@dataclass(frozen=True)
class DanmakuMessage:
    text: str
    name: str = ""
    kind: str = "bot"
    dedupe_id: str = ""


@dataclass(frozen=True)
class Config:
    stream_key: str
    base_url: str = DEFAULT_BASE_URL
    token: str = ""
    default_kind: str = "bot"
    rate: float = DEFAULT_RATE
    dedupe_size: int = DEFAULT_DEDUPE_SIZE
    timeout: float = DEFAULT_TIMEOUT
    retries: int = DEFAULT_RETRIES
    retry_delay: float = DEFAULT_RETRY_DELAY
    dry_run: bool = False


class DedupeSet:
    """Bounded insertion-ordered set of collector-side message IDs."""

    def __init__(self, size: int):
        self.size = max(0, int(size))
        self._seen: "OrderedDict[str, None]" = OrderedDict()

    def add(self, key: str) -> bool:
        """Remember ``key``; return False when it was already present."""
        if self.size <= 0:
            return True
        if key in self._seen:
            return False
        self._seen[key] = None
        while len(self._seen) > self.size:
            self._seen.popitem(last=False)
        return True


def truncate_utf8(value: str, limit: int) -> str:
    encoded = value.encode("utf-8")
    if len(encoded) <= limit:
        return value
    return encoded[:limit].decode("utf-8", "ignore")


def validate_stream_key(stream_key: str) -> str:
    key = (stream_key or "").strip().strip("/")
    if not key:
        raise BridgeError("stream key is required")
    if len(key.encode("utf-8")) > MAX_STREAM_KEY_BYTES:
        raise BridgeError(f"stream key must be at most {MAX_STREAM_KEY_BYTES} bytes")
    if any(ch.isspace() for ch in key) or "?" in key or "#" in key:
        raise BridgeError("stream key must not contain whitespace, '?', or '#'")
    return key


def parse_line(raw: str, default_kind: str = "bot") -> DanmakuMessage:
    """Parse one JSON Lines record into a ``DanmakuMessage``."""
    text = raw.strip()
    if not text:
        raise BridgeError("empty line")
    if len(text.encode("utf-8")) > MAX_LINE_BYTES:
        raise BridgeError(f"line exceeds {MAX_LINE_BYTES} bytes")
    try:
        obj = json.loads(text)
    except ValueError as exc:
        raise BridgeError(f"invalid JSON: {exc}") from exc
    if not isinstance(obj, dict):
        raise BridgeError("message must be a JSON object")
    unknown = sorted(set(obj) - set(ALLOWED_FIELDS))
    if unknown:
        raise BridgeError(f"unknown field(s): {', '.join(unknown)}")
    raw_text = obj.get("text")
    if not isinstance(raw_text, str):
        raise BridgeError("text is required and must be a string")
    body = raw_text.strip()
    if not body:
        raise BridgeError("text must not be empty")
    if len(body.encode("utf-8")) > MAX_TEXT_BYTES:
        raise BridgeError(f"text must be at most {MAX_TEXT_BYTES} bytes")
    raw_kind = obj.get("kind")
    if raw_kind is None:
        kind = default_kind
    elif isinstance(raw_kind, str):
        kind = raw_kind.strip().lower()
    else:
        raise BridgeError("kind must be a string")
    if kind not in KINDS:
        raise BridgeError(f"kind must be one of {', '.join(KINDS)}")
    raw_name = obj.get("name", "")
    if raw_name is None:
        raw_name = ""
    if not isinstance(raw_name, str):
        raise BridgeError("name must be a string")
    name = truncate_utf8(raw_name.strip(), MAX_NAME_BYTES)
    raw_id = obj.get("id", "")
    if raw_id is None:
        raw_id = ""
    if not isinstance(raw_id, str):
        raise BridgeError("id must be a string")
    dedupe_id = raw_id.strip()
    if len(dedupe_id.encode("utf-8")) > MAX_ID_BYTES:
        raise BridgeError(f"id must be at most {MAX_ID_BYTES} bytes")
    return DanmakuMessage(text=body, name=name, kind=kind, dedupe_id=dedupe_id)


def chat_url(base_url: str, stream_key: str) -> str:
    base = (base_url or "").strip().rstrip("/")
    if not base:
        raise BridgeError("--base-url or LIVEFORGE_URL is required")
    if not _BASE_URL_RE.match(base):
        raise BridgeError("--base-url must start with http:// or https://")
    return base + "/api/v1/chat/streams/" + urllib.parse.quote(stream_key, safe="/")


def _error_detail(exc: urllib.error.HTTPError) -> str:
    try:
        payload = exc.read(MAX_ERROR_BYTES)
    except (OSError, ValueError, AttributeError):
        return ""
    text = payload.decode("utf-8", "replace").strip()
    try:
        decoded = json.loads(text)
    except ValueError:
        return text[:MAX_ERROR_BYTES]
    if isinstance(decoded, dict) and isinstance(decoded.get("error"), str):
        return decoded["error"][:MAX_ERROR_BYTES]
    return text[:MAX_ERROR_BYTES]


def post_message(cfg: Config, message: DanmakuMessage) -> Dict[str, Any]:
    """Post one message through the viewer chat management API."""
    url = chat_url(cfg.base_url, validate_stream_key(cfg.stream_key))
    payload: Dict[str, Any] = {"text": message.text, "kind": message.kind}
    if message.name:
        payload["name"] = message.name
    body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    headers = {"Content-Type": "application/json", "Accept": "application/json"}
    if cfg.token:
        headers["Authorization"] = f"Bearer {cfg.token}"
    request = urllib.request.Request(url, data=body, headers=headers, method="POST")
    try:
        with urllib.request.urlopen(request, timeout=cfg.timeout) as response:
            data = response.read(MAX_REPLY_BYTES)
    except urllib.error.HTTPError as exc:
        status = exc.code
        detail = _error_detail(exc)
        message_text = f"chat API returned HTTP {status}"
        if detail:
            message_text += f": {detail}"
        raise BridgeError(
            message_text,
            status=status,
            retryable=status == 429 or status >= 500,
            fatal=status in _FATAL_STATUSES,
        ) from exc
    except TimeoutError as exc:
        raise BridgeError("chat API request timed out", retryable=True) from exc
    except urllib.error.URLError as exc:
        reason = getattr(exc, "reason", exc)
        if isinstance(reason, TimeoutError):
            raise BridgeError("chat API request timed out", retryable=True) from exc
        raise BridgeError(f"chat API request failed: {reason}", retryable=True) from exc
    try:
        decoded = json.loads(data.decode("utf-8"))
    except (UnicodeDecodeError, ValueError):
        return {}
    return decoded if isinstance(decoded, dict) else {}


def _emit_warning(warn: Optional[Callable[[str], None]], message: str) -> None:
    if warn is not None:
        warn(message)


def process_lines(
    lines: Iterable[str],
    cfg: Config,
    *,
    now: Callable[[], float] = time.monotonic,
    sleep: Callable[[float], None] = time.sleep,
    warn: Optional[Callable[[str], None]] = None,
) -> Dict[str, Any]:
    """Read JSON Lines and post each valid, unseen message; return counts."""
    stream_key = validate_stream_key(cfg.stream_key)
    chat_url(cfg.base_url, stream_key)
    stats: Dict[str, Any] = {
        "stream_key": stream_key,
        "read": 0,
        "posted": 0,
        "skipped": 0,
        "duplicates": 0,
        "failed": 0,
    }
    if cfg.dry_run:
        stats["planned"] = 0
        stats["dry_run"] = True
    seen = DedupeSet(cfg.dedupe_size)
    next_allowed: Optional[float] = None
    for number, raw in enumerate(lines, start=1):
        if not raw.strip():
            continue
        stats["read"] += 1
        try:
            message = parse_line(raw, cfg.default_kind)
        except BridgeError as exc:
            stats["skipped"] += 1
            _emit_warning(warn, f"line {number}: {exc}")
            continue
        if message.dedupe_id and not seen.add(message.dedupe_id):
            stats["duplicates"] += 1
            continue
        if cfg.dry_run:
            stats["planned"] += 1
            continue
        if cfg.rate > 0:
            current = now()
            if next_allowed is not None and next_allowed > current:
                sleep(next_allowed - current)
                current = next_allowed
            next_allowed = current + 1.0 / cfg.rate
        error: Optional[BridgeError] = None
        for attempt in range(cfg.retries + 1):
            try:
                post_message(cfg, message)
                error = None
                break
            except BridgeError as exc:
                error = exc
                if exc.fatal:
                    raise
                if not exc.retryable or attempt >= cfg.retries:
                    break
                if cfg.retry_delay > 0:
                    sleep(cfg.retry_delay * (2 ** attempt))
        if error is None:
            stats["posted"] += 1
        else:
            stats["failed"] += 1
            _emit_warning(warn, f"line {number}: {error}")
    return stats


def warn_stderr(message: str) -> None:
    print(f"warning: {message}", file=sys.stderr)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Post neutral danmaku JSON Lines into LiveForge viewer chat.",
    )
    parser.add_argument("--stream-key", required=True, help="Target stream key, for example live/demo")
    parser.add_argument(
        "--file", default="-",
        help="JSON Lines input file (default: - for standard input; named pipes work)",
    )
    parser.add_argument(
        "--base-url",
        default=os.environ.get("LIVEFORGE_URL", "").strip() or DEFAULT_BASE_URL,
        help=f"LiveForge management API base URL (default: env LIVEFORGE_URL or {DEFAULT_BASE_URL})",
    )
    parser.add_argument(
        "--token",
        default=os.environ.get("LIVEFORGE_TOKEN", "").strip(),
        help="Bearer token with chat:write (default: env LIVEFORGE_TOKEN)",
    )
    parser.add_argument(
        "--kind", choices=KINDS, default="bot",
        help="Kind used for lines without a kind field (default: bot)",
    )
    parser.add_argument(
        "--rate", type=float, default=DEFAULT_RATE,
        help=f"Maximum posts per second, 0 disables pacing (default: {DEFAULT_RATE})",
    )
    parser.add_argument(
        "--dedupe-size", type=int, default=DEFAULT_DEDUPE_SIZE,
        help=f"Message IDs remembered for dedupe, 0 disables dedupe (default: {DEFAULT_DEDUPE_SIZE})",
    )
    parser.add_argument(
        "--timeout", type=float, default=DEFAULT_TIMEOUT,
        help=f"Chat API HTTP timeout in seconds (default: {DEFAULT_TIMEOUT})",
    )
    parser.add_argument(
        "--retries", type=int, default=DEFAULT_RETRIES,
        help=f"Retries for HTTP 429, 5xx, and network failures (default: {DEFAULT_RETRIES})",
    )
    parser.add_argument(
        "--retry-delay", type=float, default=DEFAULT_RETRY_DELAY,
        help=f"Base delay between retries in seconds (default: {DEFAULT_RETRY_DELAY})",
    )
    parser.add_argument(
        "--dry-run", action="store_true",
        help="Validate the feed and print counts without posting",
    )
    return parser


def config_from_args(args: argparse.Namespace) -> Config:
    stream_key = validate_stream_key(args.stream_key)
    base_url = (args.base_url or "").strip().rstrip("/")
    if not base_url:
        raise BridgeError("--base-url or LIVEFORGE_URL is required")
    if not _BASE_URL_RE.match(base_url):
        raise BridgeError("--base-url must start with http:// or https://")
    if args.rate < 0:
        raise BridgeError("--rate must not be negative")
    if args.dedupe_size < 0:
        raise BridgeError("--dedupe-size must not be negative")
    if args.timeout <= 0:
        raise BridgeError("--timeout must be positive")
    if args.retries < 0 or args.retries > MAX_RETRIES:
        raise BridgeError(f"--retries must be between 0 and {MAX_RETRIES}")
    if args.retry_delay < 0:
        raise BridgeError("--retry-delay must not be negative")
    input_file = (args.file or "").strip()
    if input_file and input_file != "-" and not os.path.exists(input_file):
        raise BridgeError(f"input file not found: {input_file}")
    if args.kind not in KINDS:
        raise BridgeError(f"--kind must be one of {', '.join(KINDS)}")
    return Config(
        stream_key=stream_key,
        base_url=base_url,
        token=(args.token or "").strip(),
        default_kind=args.kind,
        rate=args.rate,
        dedupe_size=args.dedupe_size,
        timeout=args.timeout,
        retries=args.retries,
        retry_delay=args.retry_delay,
        dry_run=bool(args.dry_run),
    )


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        cfg = config_from_args(args)
    except BridgeError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    input_file = (args.file or "").strip()
    try:
        if input_file and input_file != "-":
            with open(input_file, "r", encoding="utf-8", errors="replace") as handle:
                stats = process_lines(handle, cfg, warn=warn_stderr)
        else:
            stats = process_lines(sys.stdin, cfg, warn=warn_stderr)
    except OSError as exc:
        print(f"error: cannot read input: {exc}", file=sys.stderr)
        return 2
    except BridgeError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        return 130
    print(json.dumps(stats, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
