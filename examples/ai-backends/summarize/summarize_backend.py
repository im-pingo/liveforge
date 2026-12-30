#!/usr/bin/env python3
"""Reference transcript summarizer for LiveForge.

LiveForge stores rolling transcripts and optional stream insights but never
calls a model itself. This command line tool closes the loop:

1. Read finalized segments from ``GET /api/v1/transcripts/{stream_key}`` (or
   from a saved JSON response with ``--transcript-file``).
2. Ask an OpenAI-compatible ``/chat/completions`` endpoint for a JSON summary
   and chapter outline anchored on the segment millisecond timestamps.
3. Validate, order, and bound the reply, then store it with
   ``PUT /api/v1/transcripts/insights/{stream_key}``. ``--dry-run`` prints the
   insight without storing it.

Examples:

    summarize_backend.py --stream-key live/meeting --model-url http://127.0.0.1:8000/v1
    summarize_backend.py --stream-key live/meeting --transcript-file transcript.json \\
        --model-url http://127.0.0.1:8000/v1 --model gpt-4o-mini --dry-run

Environment variables (used as option defaults):

``LIVEFORGE_URL``    LiveForge API root (default ``http://127.0.0.1:8090``)
``LIVEFORGE_TOKEN``  bearer token for the LiveForge API (never logged)
``OPENAI_BASE_URL``  OpenAI-compatible API root for ``--model-url``
``OPENAI_API_KEY``   bearer token for the model API (never logged)
``OPENAI_MODEL``     request model (default ``gpt-4o-mini``)
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, List, Optional, Sequence

MAX_TRANSCRIPT_SEGMENTS = 1000
MAX_TRANSCRIPT_CHARS = 60_000
MAX_SUMMARY_BYTES = 16 << 10
MAX_CHAPTER_TITLE_BYTES = 256
MAX_CHAPTER_SUMMARY_BYTES = 2048
MAX_CHAPTERS = 200
MAX_LANGUAGE_BYTES = 32
MAX_CHAPTER_SPAN_MS = 24 * 60 * 60 * 1000
MAX_REPLY_BYTES = 1 << 20
DEFAULT_MODEL = "gpt-4o-mini"
DEFAULT_TIMEOUT = 30.0
DEFAULT_MAX_TOKENS = 1500

SYSTEM_PROMPT = (
    "You summarize a live stream transcript. Reply with only one JSON object "
    'of the form {"language":"en","summary":"...","chapters":[{"start_ms":0,'
    '"end_ms":60000,"title":"...","summary":"..."}]}. '
    "summary is a concise overview of the whole transcript. chapters split the "
    "transcript into ordered, non-overlapping sections; each start_ms and "
    "end_ms must be an integer millisecond timestamp taken from the transcript "
    "lines, with end_ms greater than start_ms. Use the transcript language for "
    "the summary, titles, and chapter summaries. Return at most 20 chapters."
)


class SummarizeError(RuntimeError):
    """Fetching, model summarization, or insight storage failed."""


def normalize_text(text: str) -> str:
    text = text.replace("\r\n", "\n").replace("\r", "\n")
    kept = []
    for ch in text:
        if ch in "\n\t" or (ord(ch) >= 0x20 and ord(ch) != 0x7F):
            kept.append(ch)
    return "".join(kept).strip()


def truncate_utf8(text: str, limit: int) -> str:
    encoded = text.encode("utf-8")
    if len(encoded) <= limit:
        return text
    return encoded[:limit].decode("utf-8", errors="ignore")


def build_prompt(segments: Sequence[Dict[str, Any]], max_chars: int = MAX_TRANSCRIPT_CHARS) -> str:
    lines: List[str] = []
    used = 0
    truncated = False
    for segment in segments:
        try:
            start = int(segment.get("start_ms", 0))
            end = int(segment.get("end_ms", 0))
        except (TypeError, ValueError):
            continue
        text = normalize_text(str(segment.get("text", "")))
        if not text:
            continue
        line = f"[{start}-{end}] {text}"
        if used + len(line) + 1 > max_chars:
            truncated = True
            break
        lines.append(line)
        used += len(line) + 1
    if not lines:
        raise SummarizeError("transcript has no usable segments")
    prompt = "\n".join(lines)
    if truncated:
        prompt += "\n(transcript truncated)"
    return prompt


def _extract_json(content: str) -> Dict[str, Any]:
    text = content.strip()
    if text.startswith("```"):
        lines = text.splitlines()
        if lines and lines[0].startswith("```"):
            lines = lines[1:]
        if lines and lines[-1].strip().startswith("```"):
            lines = lines[:-1]
        text = "\n".join(lines).strip()
    start = text.find("{")
    end = text.rfind("}")
    if start < 0 or end <= start:
        raise SummarizeError("model reply does not contain a JSON object")
    try:
        parsed = json.loads(text[start : end + 1])
    except json.JSONDecodeError as exc:
        raise SummarizeError(f"model reply is not valid JSON: {exc}") from exc
    if not isinstance(parsed, dict):
        raise SummarizeError("model reply JSON must be an object")
    return parsed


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


def normalize_chapters(raw_chapters: Any) -> List[Dict[str, Any]]:
    if not isinstance(raw_chapters, list):
        return []
    parsed: List[Dict[str, Any]] = []
    for raw in raw_chapters:
        if not isinstance(raw, dict):
            continue
        start = _as_int(raw.get("start_ms"))
        end = _as_int(raw.get("end_ms"))
        title = truncate_utf8(normalize_text(str(raw.get("title", ""))), MAX_CHAPTER_TITLE_BYTES)
        if start is None or end is None or start < 0 or end <= start or not title:
            continue
        if end - start > MAX_CHAPTER_SPAN_MS:
            end = start + MAX_CHAPTER_SPAN_MS
        summary = truncate_utf8(normalize_text(str(raw.get("summary", ""))), MAX_CHAPTER_SUMMARY_BYTES)
        chapter: Dict[str, Any] = {"start_ms": start, "end_ms": end, "title": title}
        if summary:
            chapter["summary"] = summary
        parsed.append(chapter)
    parsed.sort(key=lambda item: (item["start_ms"], item["end_ms"]))
    chapters: List[Dict[str, Any]] = []
    for chapter in parsed:
        if len(chapters) >= MAX_CHAPTERS:
            break
        if chapters and chapter["start_ms"] < chapters[-1]["end_ms"]:
            continue
        chapters.append(chapter)
    return chapters


def parse_model_reply(content: str) -> Dict[str, Any]:
    parsed = _extract_json(content)
    summary = truncate_utf8(normalize_text(str(parsed.get("summary", ""))), MAX_SUMMARY_BYTES)
    language = truncate_utf8(normalize_text(str(parsed.get("language", ""))), MAX_LANGUAGE_BYTES)
    chapters = normalize_chapters(parsed.get("chapters"))
    if not summary and not chapters:
        raise SummarizeError("model reply has neither a summary nor usable chapters")
    insight: Dict[str, Any] = {"summary": summary, "chapters": chapters}
    if language:
        insight["language"] = language
    return insight


def _request_json(
    method: str,
    url: str,
    payload: Optional[Dict[str, Any]],
    headers: Dict[str, str],
    timeout: float,
    max_bytes: int = MAX_REPLY_BYTES,
) -> Any:
    data = None
    request_headers = {"Accept": "application/json"}
    request_headers.update(headers)
    if payload is not None:
        data = json.dumps(payload).encode("utf-8")
        request_headers["Content-Type"] = "application/json"
    request = urllib.request.Request(url, data=data, headers=request_headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            body = response.read(max_bytes + 1)
    except urllib.error.HTTPError as exc:
        detail = ""
        try:
            detail = exc.read(512).decode("utf-8", errors="replace").strip()
        except Exception:
            detail = ""
        raise SummarizeError(f"{method} {url} returned HTTP {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise SummarizeError(f"{method} {url} failed: {exc.reason}") from exc
    except TimeoutError as exc:
        raise SummarizeError(f"{method} {url} timed out") from exc
    if len(body) > max_bytes:
        raise SummarizeError(f"{method} {url} response exceeded {max_bytes} bytes")
    if not body.strip():
        return {}
    try:
        return json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise SummarizeError(f"{method} {url} returned invalid JSON") from exc


def stream_path(stream_key: str) -> str:
    return urllib.parse.quote(stream_key.strip(), safe="/")


def fetch_transcript(
    base_url: str,
    stream_key: str,
    token: str,
    since_ms: Optional[int],
    until_ms: Optional[int],
    timeout: float,
) -> List[Dict[str, Any]]:
    query: Dict[str, str] = {"limit": str(MAX_TRANSCRIPT_SEGMENTS)}
    if since_ms is not None:
        query["since_ms"] = str(since_ms)
    if until_ms is not None:
        query["until_ms"] = str(until_ms)
    url = f"{base_url.rstrip('/')}/api/v1/transcripts/{stream_path(stream_key)}?{urllib.parse.urlencode(query)}"
    headers: Dict[str, str] = {}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    response = _request_json("GET", url, None, headers, timeout)
    segments = response.get("segments") if isinstance(response, dict) else None
    if not isinstance(segments, list):
        raise SummarizeError("transcript response did not contain segments")
    return segments


def load_transcript_file(path: str) -> List[Dict[str, Any]]:
    try:
        with open(path, "r", encoding="utf-8") as handle:
            data = json.load(handle)
    except OSError as exc:
        raise SummarizeError(f"cannot read transcript file: {exc}") from exc
    except json.JSONDecodeError as exc:
        raise SummarizeError(f"transcript file is not valid JSON: {exc}") from exc
    if isinstance(data, dict):
        data = data.get("segments")
    if not isinstance(data, list):
        raise SummarizeError("transcript file must contain a segments list")
    return data


def summarize_with_model(
    model_url: str,
    api_key: str,
    model: str,
    prompt: str,
    max_tokens: int,
    timeout: float,
) -> str:
    url = f"{model_url.rstrip('/')}/chat/completions"
    headers: Dict[str, str] = {}
    if api_key:
        headers["Authorization"] = f"Bearer {api_key}"
    payload = {
        "model": model,
        "messages": [
            {"role": "system", "content": SYSTEM_PROMPT},
            {"role": "user", "content": prompt},
        ],
        "temperature": 0.2,
        "max_tokens": max_tokens,
    }
    response = _request_json("POST", url, payload, headers, timeout)
    try:
        content = response["choices"][0]["message"]["content"]
    except (TypeError, KeyError, IndexError) as exc:
        raise SummarizeError("model response did not contain a chat completion") from exc
    if not isinstance(content, str) or not content.strip():
        raise SummarizeError("model response content is empty")
    return content


def put_insight(
    base_url: str,
    stream_key: str,
    token: str,
    insight: Dict[str, Any],
    timeout: float,
) -> Any:
    url = f"{base_url.rstrip('/')}/api/v1/transcripts/insights/{stream_path(stream_key)}"
    headers: Dict[str, str] = {}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    return _request_json("PUT", url, insight, headers, timeout)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Summarize a LiveForge transcript into a stored insight.")
    parser.add_argument("--stream-key", required=True, help="LiveForge stream key, for example live/meeting")
    parser.add_argument("--base-url", default=os.environ.get("LIVEFORGE_URL", "http://127.0.0.1:8090"))
    parser.add_argument("--token", default=os.environ.get("LIVEFORGE_TOKEN", ""))
    parser.add_argument("--transcript-file", default="", help="Read a saved transcript JSON instead of fetching it")
    parser.add_argument("--since-ms", type=int, default=None)
    parser.add_argument("--until-ms", type=int, default=None)
    parser.add_argument("--model-url", default=os.environ.get("OPENAI_BASE_URL", ""))
    parser.add_argument("--model", default=os.environ.get("OPENAI_MODEL", DEFAULT_MODEL))
    parser.add_argument("--model-api-key", default=os.environ.get("OPENAI_API_KEY", ""))
    parser.add_argument("--max-tokens", type=int, default=DEFAULT_MAX_TOKENS)
    parser.add_argument("--max-transcript-chars", type=int, default=MAX_TRANSCRIPT_CHARS)
    parser.add_argument("--timeout", type=float, default=DEFAULT_TIMEOUT)
    parser.add_argument("--dry-run", action="store_true", help="Print the insight without storing it")
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    args = build_parser().parse_args(argv)
    if not args.model_url:
        print("error: --model-url or OPENAI_BASE_URL is required", file=sys.stderr)
        return 2
    try:
        if args.transcript_file:
            segments = load_transcript_file(args.transcript_file)
        else:
            segments = fetch_transcript(
                args.base_url, args.stream_key, args.token, args.since_ms, args.until_ms, args.timeout
            )
        prompt = build_prompt(segments, max(1000, args.max_transcript_chars))
        content = summarize_with_model(
            args.model_url, args.model_api_key, args.model, prompt, args.max_tokens, args.timeout
        )
        insight = parse_model_reply(content)
        if args.dry_run:
            print(json.dumps(insight, indent=2, ensure_ascii=False))
            return 0
        stored = put_insight(args.base_url, args.stream_key, args.token, insight, args.timeout)
        print(json.dumps(stored, indent=2, ensure_ascii=False))
        return 0
    except SummarizeError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
