#!/usr/bin/env python3
"""Reference realtime subtitle translator for LiveForge HLS subtitle tracks.

LiveForge does not run a translation model in-process. An analysis backend or
this tool posts timed cues to ``POST /api/v1/subtitles/{stream_key}`` and the
server turns each language into a WebVTT rendition advertised by the HLS
master playlist (see ``docs/recipes/hls-subtitles.md``).

This command line tool turns the rolling transcript of one stream into
translated subtitle tracks:

1. Poll ``GET /api/v1/transcripts/{stream_key}`` for new segments.
2. Translate each unseen segment into every target language through an
   OpenAI-compatible ``/chat/completions`` endpoint, in small batches.
3. Post the translated cues per language to ``POST /api/v1/subtitles/{stream_key}``
   so viewers can pick the translated track in the player.

Segments whose language already matches a target language are not translated
again. Segments with invalid timing, blank text, or a span longer than ten
minutes are skipped. Run with ``--once`` for a single pass or without it to
keep polling until interrupted.

Examples:

    translate_subtitles.py --stream-key live/demo --languages ja,en \\
        --model-url http://127.0.0.1:8000/v1 --model gpt-4o-mini
    translate_subtitles.py --stream-key live/demo --languages zh-Hans \\
        --model-url http://127.0.0.1:8000/v1 --once --dry-run

Environment variables (used as option defaults):

``LIVEFORGE_URL``    LiveForge API base URL (default http://127.0.0.1:8090)
``LIVEFORGE_TOKEN``  API bearer token (never logged)
``OPENAI_BASE_URL``  OpenAI-compatible API root for ``--model-url``
``OPENAI_API_KEY``   bearer token for the model endpoint (never logged)
``OPENAI_MODEL``     request model (default ``gpt-4o-mini``)
``TRANSLATE_LANGUAGES`` comma-separated target language list for ``--languages``
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from typing import Any, Dict, List, Optional, Sequence, Tuple

MAX_REPLY_BYTES = 1 << 20
MAX_ERROR_BYTES = 512
MAX_TEXT_BYTES = 2048
MAX_CUE_MS = 10 * 60 * 1000
MAX_CUES_PER_REQUEST = 32
MAX_BATCH_SEGMENTS = 8
MAX_TRANSCRIPT_LIMIT = 1000
DEFAULT_MODEL = "gpt-4o-mini"
DEFAULT_TIMEOUT = 30.0
DEFAULT_INTERVAL = 1.0
DEFAULT_MAX_TOKENS = 1200

SYSTEM_PROMPT = (
    "You translate live subtitle lines into the requested target language. "
    "The user message is a JSON object with target_language, source_language "
    "(or auto), and lines, an array of subtitle strings. Return only a JSON "
    'object of the form {"lines":["...", "..."]} with exactly one translated '
    "string per input line, in the same order. Keep translations short and "
    "natural for subtitles. Do not merge, split, explain, or add notes."
)


class TranslateError(RuntimeError):
    """Transcript fetch, model translation, or subtitle posting failed."""


def _is_ascii_alpha(value: str) -> bool:
    return bool(value) and all("a" <= c <= "z" or "A" <= c <= "Z" for c in value)


def _is_ascii_alnum(value: str) -> bool:
    return bool(value) and all(("a" <= c <= "z") or ("A" <= c <= "Z") or ("0" <= c <= "9") for c in value)


def canonical_language(raw: str) -> str:
    """Canonicalize a subtitle language tag the way the LiveForge API does."""
    trimmed = (raw or "").strip()
    if not trimmed:
        raise TranslateError("language tag must not be blank")
    if len(trimmed.encode("utf-8")) > 35:
        raise TranslateError(f"invalid language tag {raw!r}")
    parts = trimmed.split("-")
    if len(parts) == 0 or len(parts) > 8:
        raise TranslateError(f"invalid language tag {raw!r}")
    out: List[str] = []
    for index, part in enumerate(parts):
        if not part or len(part.encode("utf-8")) > 8 or not _is_ascii_alnum(part):
            raise TranslateError(f"invalid language tag {raw!r}")
        if index == 0:
            if len(part) < 2 or len(part) > 3 or not _is_ascii_alpha(part):
                raise TranslateError(f"invalid language tag {raw!r}")
            out.append(part.lower())
            continue
        if len(part) == 4 and _is_ascii_alpha(part):
            out.append(part[:1].upper() + part[1:].lower())
        elif len(part) == 2 and _is_ascii_alpha(part):
            out.append(part.upper())
        else:
            out.append(part.lower())
    return "-".join(out)


def truncate_utf8(text: str, limit: int) -> str:
    data = text.encode("utf-8")
    if len(data) <= limit:
        return text
    return data[:limit].decode("utf-8", errors="ignore")


def segment_key(segment: Dict[str, Any]) -> str:
    segment_id = segment.get("id")
    if isinstance(segment_id, str) and segment_id.strip():
        return segment_id.strip()
    start = segment.get("start_ms", 0)
    end = segment.get("end_ms", 0)
    text = segment.get("text", "")
    digest = hashlib.sha1(
        f"{start}|{end}|{text if isinstance(text, str) else ''}".encode("utf-8")
    ).hexdigest()[:16]
    return f"seg-{digest}"


def build_messages(lines: Sequence[str], source_language: str, target_language: str) -> List[Dict[str, str]]:
    payload = {
        "target_language": target_language,
        "source_language": source_language or "auto",
        "lines": list(lines),
    }
    return [
        {"role": "system", "content": SYSTEM_PROMPT},
        {"role": "user", "content": json.dumps(payload, ensure_ascii=False)},
    ]


def _strip_code_fence(content: str) -> str:
    text = content.strip()
    if text.startswith("```"):
        lines = text.split("\n")
        lines = lines[1:]
        if lines and lines[-1].strip().startswith("```"):
            lines = lines[:-1]
        text = "\n".join(lines).strip()
    return text


def parse_translation_reply(content: str, expected: int) -> List[str]:
    if not isinstance(content, str) or not content.strip():
        raise TranslateError("model reply is empty")
    text = _strip_code_fence(content)
    start = text.find("{")
    end = text.rfind("}")
    if start < 0 or end <= start:
        raise TranslateError("model reply must be a JSON object")
    try:
        parsed = json.loads(text[start : end + 1])
    except ValueError as exc:
        raise TranslateError(f"model reply is not valid JSON: {exc}") from exc
    if not isinstance(parsed, dict) or not isinstance(parsed.get("lines"), list):
        raise TranslateError("model reply must contain a lines array")
    lines = parsed["lines"]
    if len(lines) != expected:
        raise TranslateError(f"model reply returned {len(lines)} lines, expected {expected}")
    out: List[str] = []
    for item in lines:
        if not isinstance(item, str):
            raise TranslateError("model reply lines must be strings")
        out.append(item.strip())
    return out


def _as_int(value: Any) -> Optional[int]:
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value
    if isinstance(value, float) and value.is_integer():
        return int(value)
    if isinstance(value, str):
        try:
            return int(value.strip())
        except ValueError:
            return None
    return None


def _request_json(
    method: str,
    url: str,
    payload: Optional[Dict[str, Any]],
    headers: Dict[str, str],
    timeout: float,
    max_bytes: int,
) -> Any:
    data = None
    request_headers = dict(headers)
    if payload is not None:
        data = json.dumps(payload).encode("utf-8")
        request_headers.setdefault("Content-Type", "application/json")
    request = urllib.request.Request(url, data=data, method=method, headers=request_headers)
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            body = response.read(max_bytes + 1)
    except urllib.error.HTTPError as exc:
        detail = exc.read(MAX_ERROR_BYTES + 1)[:MAX_ERROR_BYTES].decode("utf-8", errors="replace").strip()
        raise TranslateError(f"{method} {url} returned HTTP {exc.code}: {detail}") from exc
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise TranslateError(f"{method} {url} failed: {exc}") from exc
    if len(body) > max_bytes:
        raise TranslateError(f"{method} {url} response exceeds {max_bytes} bytes")
    if not body.strip():
        return {}
    try:
        return json.loads(body.decode("utf-8"))
    except ValueError as exc:
        raise TranslateError(f"{method} {url} returned invalid JSON: {exc}") from exc


def stream_path(stream_key: str) -> str:
    return urllib.parse.quote(stream_key, safe="/")


def _auth_headers(token: str) -> Dict[str, str]:
    headers = {"Accept": "application/json"}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    return headers


def fetch_transcript(
    base_url: str,
    stream_key: str,
    token: str,
    since_ms: int,
    limit: int,
    timeout: float,
) -> Dict[str, Any]:
    query = {"limit": str(limit)}
    if since_ms > 0:
        query["since_ms"] = str(since_ms)
    url = f"{base_url}/api/v1/transcripts/{stream_path(stream_key)}?{urllib.parse.urlencode(query)}"
    data = _request_json("GET", url, None, _auth_headers(token), timeout, MAX_REPLY_BYTES)
    if not isinstance(data, dict):
        raise TranslateError("transcript response must be a JSON object")
    segments = data.get("segments")
    if segments is None:
        data["segments"] = []
    elif not isinstance(segments, list):
        raise TranslateError("transcript segments must be an array")
    return data


def translate_lines(
    model_url: str,
    api_key: str,
    model: str,
    lines: Sequence[str],
    source_language: str,
    target_language: str,
    max_tokens: int,
    timeout: float,
) -> List[str]:
    headers = {"Accept": "application/json"}
    if api_key:
        headers["Authorization"] = f"Bearer {api_key}"
    translated: List[str] = []
    for start in range(0, len(lines), MAX_BATCH_SEGMENTS):
        batch = list(lines[start : start + MAX_BATCH_SEGMENTS])
        payload = {
            "model": model,
            "messages": build_messages(batch, source_language, target_language),
            "temperature": 0.1,
            "max_tokens": max_tokens,
        }
        data = _request_json("POST", f"{model_url}/chat/completions", payload, headers, timeout, MAX_REPLY_BYTES)
        content = ""
        if isinstance(data, dict):
            choices = data.get("choices")
            if isinstance(choices, list) and choices:
                message = choices[0].get("message") if isinstance(choices[0], dict) else None
                if isinstance(message, dict):
                    content = message.get("content", "")
        if not isinstance(content, str):
            content = ""
        translated.extend(parse_translation_reply(content, len(batch)))
    return translated


def post_cues(
    base_url: str,
    stream_key: str,
    token: str,
    language: str,
    cues: Sequence[Dict[str, Any]],
    timeout: float,
) -> Dict[str, Any]:
    url = f"{base_url}/api/v1/subtitles/{stream_path(stream_key)}"
    headers = _auth_headers(token)
    payload = {"language": language, "cues": list(cues)}
    data = _request_json("POST", url, payload, headers, timeout, MAX_REPLY_BYTES)
    return data if isinstance(data, dict) else {}


@dataclass
class Config:
    stream_key: str = "live/demo"
    base_url: str = "http://127.0.0.1:8090"
    token: str = ""
    languages: Tuple[str, ...] = ()
    source_language: str = ""
    model_url: str = ""
    model: str = DEFAULT_MODEL
    model_api_key: str = ""
    timeout: float = DEFAULT_TIMEOUT
    interval: float = DEFAULT_INTERVAL
    since_ms: int = 0
    max_tokens: int = DEFAULT_MAX_TOKENS
    dry_run: bool = False


@dataclass
class Translator:
    cfg: Config
    seen: set = field(default_factory=set)
    since_ms: int = 0
    fetcher: Any = None

    def __post_init__(self) -> None:
        if self.cfg.since_ms > 0:
            self.since_ms = self.cfg.since_ms

    def _eligible(self, segment: Dict[str, Any], key: str) -> Optional[Dict[str, Any]]:
        if key in self.seen:
            return None
        start = _as_int(segment.get("start_ms"))
        end = _as_int(segment.get("end_ms"))
        text = segment.get("text")
        if (
            start is None
            or end is None
            or start < 0
            or end <= start
            or end - start > MAX_CUE_MS
            or not isinstance(text, str)
            or not text.strip()
        ):
            return None
        language = segment.get("language")
        return {
            "key": key,
            "start_ms": start,
            "end_ms": end,
            "text": truncate_utf8(text.strip(), MAX_TEXT_BYTES),
            "language": language.strip() if isinstance(language, str) else "",
        }

    def run_once(self) -> Dict[str, Any]:
        data = fetch_transcript(
            self.cfg.base_url,
            self.cfg.stream_key,
            self.cfg.token,
            self.since_ms,
            MAX_TRANSCRIPT_LIMIT,
            self.cfg.timeout,
        )
        segments = [seg for seg in data.get("segments", []) if isinstance(seg, dict)]
        new_segments: List[Dict[str, Any]] = []
        skipped = 0
        newest_end = self.since_ms
        for segment in segments:
            end = _as_int(segment.get("end_ms"))
            if end is not None and end > newest_end:
                newest_end = end
            key = segment_key(segment)
            if key in self.seen:
                continue
            eligible = self._eligible(segment, key)
            if eligible is None:
                skipped += 1
                continue
            new_segments.append(eligible)

        translated_counts: Dict[str, int] = {}
        dry_run_cues: List[Dict[str, Any]] = []
        for language in self.cfg.languages:
            items = []
            for segment in new_segments:
                source = segment["language"]
                if source:
                    try:
                        if canonical_language(source) == language:
                            continue
                    except TranslateError:
                        pass
                items.append(segment)
            if not items:
                continue
            lines = translate_lines(
                self.cfg.model_url,
                self.cfg.model_api_key,
                self.cfg.model,
                [item["text"] for item in items],
                self.cfg.source_language,
                language,
                self.cfg.max_tokens,
                self.cfg.timeout,
            )
            cues: List[Dict[str, Any]] = []
            for item, line in zip(items, lines):
                text = truncate_utf8(line.strip(), MAX_TEXT_BYTES)
                if not text:
                    continue
                cues.append({"start_ms": item["start_ms"], "end_ms": item["end_ms"], "text": text})
            if self.cfg.dry_run:
                if cues:
                    dry_run_cues.append({"language": language, "cues": cues})
                translated_counts[language] = len(cues)
                continue
            posted = 0
            for start in range(0, len(cues), MAX_CUES_PER_REQUEST):
                chunk = cues[start : start + MAX_CUES_PER_REQUEST]
                if not chunk:
                    continue
                post_cues(self.cfg.base_url, self.cfg.stream_key, self.cfg.token, language, chunk, self.cfg.timeout)
                posted += len(chunk)
            if posted > 0 or not cues:
                translated_counts[language] = posted

        for segment in new_segments:
            self.seen.add(segment["key"])
        self.since_ms = newest_end
        return {
            "stream_key": self.cfg.stream_key,
            "fetched": len(segments),
            "translated": translated_counts,
            "skipped": skipped,
            "cues": dry_run_cues,
        }


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Translate LiveForge transcript segments into HLS subtitle tracks.",
    )
    parser.add_argument("--stream-key", required=True, help="Source stream key, for example live/demo")
    parser.add_argument(
        "--base-url",
        default=os.environ.get("LIVEFORGE_URL", "").strip() or "http://127.0.0.1:8090",
        help="LiveForge API base URL (default: env LIVEFORGE_URL or http://127.0.0.1:8090)",
    )
    parser.add_argument(
        "--token",
        default=os.environ.get("LIVEFORGE_TOKEN", "").strip(),
        help="API bearer token (default: env LIVEFORGE_TOKEN)",
    )
    parser.add_argument(
        "--languages",
        default=os.environ.get("TRANSLATE_LANGUAGES", "").strip(),
        help="Comma-separated target language tags, for example ja,en (default: env TRANSLATE_LANGUAGES)",
    )
    parser.add_argument("--source-language", default="", help="Optional source language hint, for example en")
    parser.add_argument(
        "--model-url",
        default=os.environ.get("OPENAI_BASE_URL", "").strip(),
        help="OpenAI-compatible API root (default: env OPENAI_BASE_URL)",
    )
    parser.add_argument(
        "--model",
        default=os.environ.get("OPENAI_MODEL", "").strip() or DEFAULT_MODEL,
        help=f"Model name (default: env OPENAI_MODEL or {DEFAULT_MODEL})",
    )
    parser.add_argument(
        "--model-api-key",
        default=os.environ.get("OPENAI_API_KEY", "").strip(),
        help="Bearer token for the model endpoint (default: env OPENAI_API_KEY)",
    )
    parser.add_argument("--since-ms", type=int, default=0, help="Start transcript time in milliseconds")
    parser.add_argument("--interval", type=float, default=DEFAULT_INTERVAL, help="Poll interval in seconds")
    parser.add_argument("--timeout", type=float, default=DEFAULT_TIMEOUT, help="HTTP timeout in seconds")
    parser.add_argument("--max-tokens", type=int, default=DEFAULT_MAX_TOKENS, help="Model reply token limit")
    parser.add_argument("--once", action="store_true", help="Run one pass and exit")
    parser.add_argument("--dry-run", action="store_true", help="Translate but do not post subtitle cues")
    return parser


def config_from_args(args: argparse.Namespace) -> Config:
    raw_languages = [part.strip() for part in (args.languages or "").split(",") if part.strip()]
    if not raw_languages:
        raise TranslateError("--languages or TRANSLATE_LANGUAGES is required")
    languages: List[str] = []
    for raw in raw_languages:
        language = canonical_language(raw)
        if language not in languages:
            languages.append(language)
    model_url = (args.model_url or "").strip().rstrip("/")
    if not model_url:
        raise TranslateError("--model-url or OPENAI_BASE_URL is required")
    if args.interval <= 0:
        raise TranslateError("--interval must be positive")
    if args.timeout <= 0:
        raise TranslateError("--timeout must be positive")
    if args.max_tokens <= 0:
        raise TranslateError("--max-tokens must be positive")
    if args.since_ms < 0:
        raise TranslateError("--since-ms must not be negative")
    source = (args.source_language or "").strip()
    if source:
        source = canonical_language(source)
    if source and source in languages:
        raise TranslateError("--source-language must differ from every target language")
    return Config(
        stream_key=args.stream_key.strip(),
        base_url=args.base_url.strip().rstrip("/"),
        token=args.token.strip(),
        languages=tuple(languages),
        source_language=source,
        model_url=model_url,
        model=args.model.strip() or DEFAULT_MODEL,
        model_api_key=args.model_api_key.strip(),
        timeout=args.timeout,
        interval=args.interval,
        since_ms=args.since_ms,
        max_tokens=args.max_tokens,
        dry_run=args.dry_run,
    )


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        cfg = config_from_args(args)
    except TranslateError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    translator = Translator(cfg)
    if args.once:
        try:
            stats = translator.run_once()
        except TranslateError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1
        print(json.dumps(stats, ensure_ascii=False))
        return 0
    while True:
        try:
            stats = translator.run_once()
            print(json.dumps(stats, ensure_ascii=False), flush=True)
        except TranslateError as exc:
            print(f"error: {exc}", file=sys.stderr, flush=True)
        try:
            time.sleep(cfg.interval)
        except KeyboardInterrupt:
            return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
