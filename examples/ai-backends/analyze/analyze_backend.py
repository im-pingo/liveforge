#!/usr/bin/env python3
"""Reference out-of-process analysis backend for LiveForge.

LiveForge posts bounded analysis jobs to ``POST /analyze`` and expects bounded
events back. This example implements the job contract with only the Python
standard library and two modes:

``mock``
    Deterministic events derived from the job metadata. No model, no network.
``vlm``
    Sends JPEG video frames to an OpenAI-compatible ``/chat/completions``
    endpoint as ``image_url`` data URLs and turns the model reply into events.

Environment variables:

``ANALYZE_MODE``          ``mock`` (default) or ``vlm``
``ANALYZE_BIND``          listen address (default ``0.0.0.0``)
``ANALYZE_PORT``          listen port (default ``9000``)
``ANALYZE_MAX_BODY_BYTES`` request body bound in bytes (default 16777216)
``OPENAI_BASE_URL``       OpenAI-compatible API root (default https://api.openai.com/v1)
``OPENAI_API_KEY``        bearer token for the upstream API (never logged)
``OPENAI_MODEL``          request model (default ``gpt-4o-mini``)
``OPENAI_TIMEOUT``        upstream timeout in seconds (default 20)
``OPENAI_MAX_IMAGES``     maximum JPEG frames sent per job (default 4)
``OPENAI_MAX_TOKENS``     ``max_tokens`` sent upstream (default 256)

Endpoints:

``GET /healthz``          liveness probe, reports the mode and model name
``POST /analyze``         LiveForge analysis job -> ``{"events": [...]}``
"""

from __future__ import annotations

import base64
import binascii
import json
import logging
import math
import os
import signal
import struct
import sys
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Dict, List, Optional, Tuple

MAX_EVENTS = 256
MAX_EVENT_TEXT = 8192
MAX_EVENT_LABELS = 32
MAX_EVENT_LABEL = 256
MAX_EVENT_DATA_BYTES = 8192
DEFAULT_MAX_BODY_BYTES = 16 << 20

DEFAULT_PROMPT = (
    "You are the analysis backend for a live video stream. "
    "Look at the sampled frames and return only a JSON object of the form "
    '{"events":[{"type":"label","text":"short description","confidence":0.0,'
    '"labels":["..."],"data":{}}]}. '
    "Use event type moderation with label nsfw when the frames contain adult "
    "content, violence, or other unsafe material. Use label or object for "
    "other visible content. Keep text under 200 characters and omit events "
    "when nothing notable is visible."
)


@dataclass
class Config:
    mode: str = "mock"
    bind: str = "0.0.0.0"
    port: int = 9000
    max_body_bytes: int = DEFAULT_MAX_BODY_BYTES
    openai_base_url: str = "https://api.openai.com/v1"
    openai_api_key: str = ""
    openai_model: str = "gpt-4o-mini"
    openai_timeout: float = 20.0
    openai_max_images: int = 4
    openai_max_tokens: int = 256
    prompt: str = DEFAULT_PROMPT

    @classmethod
    def from_env(cls, env: Optional[Dict[str, str]] = None) -> "Config":
        env = os.environ if env is None else env

        def text(name: str, default: str) -> str:
            value = env.get(name, "")
            return value.strip() if value.strip() else default

        def number(name: str, default, cast):
            raw = env.get(name, "").strip()
            if not raw:
                return default
            try:
                return cast(raw)
            except ValueError as exc:
                raise ValueError(f"{name} must be a number, got {raw!r}") from exc

        mode = text("ANALYZE_MODE", "mock").lower()
        if mode not in ("mock", "vlm"):
            raise ValueError(f"ANALYZE_MODE must be mock or vlm, got {mode!r}")
        max_images = number("OPENAI_MAX_IMAGES", 4, int)
        max_tokens = number("OPENAI_MAX_TOKENS", 256, int)
        timeout = number("OPENAI_TIMEOUT", 20.0, float)
        if max_images < 1:
            raise ValueError("OPENAI_MAX_IMAGES must be at least 1")
        if max_tokens < 1:
            raise ValueError("OPENAI_MAX_TOKENS must be at least 1")
        if timeout <= 0:
            raise ValueError("OPENAI_TIMEOUT must be positive")
        return cls(
            mode=mode,
            bind=text("ANALYZE_BIND", "0.0.0.0"),
            port=number("ANALYZE_PORT", 9000, int),
            max_body_bytes=number("ANALYZE_MAX_BODY_BYTES", DEFAULT_MAX_BODY_BYTES, int),
            openai_base_url=text("OPENAI_BASE_URL", "https://api.openai.com/v1").rstrip("/"),
            openai_api_key=env.get("OPENAI_API_KEY", "").strip(),
            openai_model=text("OPENAI_MODEL", "gpt-4o-mini"),
            openai_timeout=timeout,
            openai_max_images=max_images,
            openai_max_tokens=max_tokens,
            prompt=text("ANALYZE_PROMPT", DEFAULT_PROMPT),
        )


class JobError(ValueError):
    """The job document is malformed and cannot be analyzed."""


class BackendError(RuntimeError):
    """The upstream model call failed."""

    def __init__(self, message: str, status: int = 502):
        super().__init__(message)
        self.status = status


def _require_int(value: Any, name: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int):
        raise JobError(f"{name} must be an integer")
    return value


def validate_job(job: Any) -> Dict[str, Any]:
    """Check the bounded job contract before any backend work."""
    if not isinstance(job, dict):
        raise JobError("job must be a JSON object")
    window = job.get("window")
    if not isinstance(window, dict):
        raise JobError("window must be an object")
    start_ms = _require_int(window.get("start_ms"), "window.start_ms")
    end_ms = _require_int(window.get("end_ms"), "window.end_ms")
    if end_ms < start_ms:
        raise JobError("window.end_ms must not be before window.start_ms")
    tracks = 0
    for name in ("video", "audio"):
        track = job.get(name)
        if track is None:
            continue
        if not isinstance(track, dict):
            raise JobError(f"{name} must be an object")
        frames = track.get("frames")
        if not isinstance(frames, list):
            raise JobError(f"{name}.frames must be a list")
        for index, frame in enumerate(frames):
            if not isinstance(frame, dict):
                raise JobError(f"{name}.frames[{index}] must be an object")
            payload = frame.get("payload_b64")
            if not isinstance(payload, str):
                raise JobError(f"{name}.frames[{index}].payload_b64 must be a string")
            try:
                base64.b64decode(payload, validate=True)
            except (binascii.Error, ValueError) as exc:
                raise JobError(f"{name}.frames[{index}].payload_b64 is not valid base64") from exc
        tracks += 1
    if tracks == 0:
        raise JobError("job must include a video or audio track")
    return job


def decode_payload(frame: Dict[str, Any], name: str) -> bytes:
    raw = frame.get("payload_b64", "")
    try:
        return base64.b64decode(raw, validate=True)
    except (binascii.Error, ValueError) as exc:
        raise JobError(f"{name}.payload_b64 is not valid base64") from exc


def is_jpeg_frame(frame: Dict[str, Any], payload: bytes) -> bool:
    if frame.get("type") == "image":
        return True
    return payload[:2] == b"\xff\xd8"


def pcm16_rms_dbfs(pcm: bytes) -> Optional[float]:
    if len(pcm) < 2:
        return None
    usable = len(pcm) - (len(pcm) % 2)
    total = 0
    count = 0
    for (sample,) in struct.iter_unpack("<h", pcm[:usable]):
        total += sample * sample
        count += 1
    if count == 0:
        return None
    rms = math.sqrt(total / count)
    if rms <= 0:
        return -120.0
    return round(20.0 * math.log10(rms / 32768.0), 2)


def mock_events(job: Dict[str, Any]) -> List[Dict[str, Any]]:
    """Build deterministic events from the job metadata and payload sizes."""
    window = job["window"]
    start_ms = window["start_ms"]
    end_ms = window["end_ms"]
    events: List[Dict[str, Any]] = []
    video = job.get("video")
    if isinstance(video, dict) and video.get("frames"):
        frames = video["frames"]
        payloads = [decode_payload(frame, "video") for frame in frames]
        total = sum(len(payload) for payload in payloads)
        codec = str(video.get("codec") or "unknown")
        if any(is_jpeg_frame(frame, payload) for frame, payload in zip(frames, payloads)):
            events.append(
                {
                    "type": "label",
                    "text": "image window",
                    "start_ms": start_ms,
                    "end_ms": end_ms,
                    "confidence": 0.9,
                    "labels": ["mock", "jpeg"],
                    "data": {"codec": codec, "frames": len(frames), "bytes": total},
                }
            )
        else:
            events.append(
                {
                    "type": "object",
                    "text": "person",
                    "start_ms": start_ms,
                    "end_ms": end_ms,
                    "confidence": 0.88,
                    "labels": ["mock", "video"],
                    "data": {"codec": codec, "frames": len(frames), "bytes": total},
                }
            )
    audio = job.get("audio")
    if isinstance(audio, dict) and audio.get("frames"):
        frames = audio["frames"]
        payloads = [decode_payload(frame, "audio") for frame in frames]
        total = sum(len(payload) for payload in payloads)
        codec = str(audio.get("codec") or "unknown")
        data: Dict[str, Any] = {"codec": codec, "frames": len(frames), "bytes": total}
        if codec.upper() == "PCM_S16LE":
            rms = pcm16_rms_dbfs(b"".join(payloads))
            if rms is not None:
                data["rms_dbfs"] = rms
        events.append(
            {
                "type": "transcript",
                "text": f"mock audio window ({len(frames)} frames, {codec})",
                "start_ms": start_ms,
                "end_ms": end_ms,
                "confidence": 0.9,
                "labels": ["mock", "audio"],
                "data": data,
            }
        )
    return events


def _image_frames(job: Dict[str, Any], max_images: int) -> List[Tuple[Dict[str, Any], bytes]]:
    video = job.get("video")
    if not isinstance(video, dict):
        return []
    frames = video.get("frames") or []
    images: List[Tuple[Dict[str, Any], bytes]] = []
    for frame in frames:
        if not isinstance(frame, dict):
            continue
        try:
            payload = decode_payload(frame, "video")
        except JobError:
            continue
        if is_jpeg_frame(frame, payload):
            images.append((frame, payload))
    if len(images) <= max_images:
        return images
    # Sample evenly across the window so the model sees the start and end.
    step = (len(images) - 1) / max(1, max_images - 1)
    picked = [images[round(i * step)] for i in range(max_images)]
    return picked


def build_vlm_messages(job: Dict[str, Any], cfg: Config) -> Tuple[List[Dict[str, Any]], int]:
    images = _image_frames(job, cfg.openai_max_images)
    if not images:
        raise JobError(
            "vlm mode requires JPEG video frames; configure analyze format: jpeg "
            "(and sampling: keyframes or fps:N) for this backend"
        )
    window = job["window"]
    lines = [
        f"Stream: {job.get('stream_key', 'unknown')}",
        f"Window: {window['start_ms']} ms to {window['end_ms']} ms",
    ]
    audio = job.get("audio")
    if isinstance(audio, dict) and audio.get("frames"):
        lines.append(
            f"Audio track: {audio.get('codec', 'unknown')}, {len(audio['frames'])} frames "
            "(audio content is not included)"
        )
    content: List[Dict[str, Any]] = [
        {"type": "text", "text": "\n".join(lines) + "\n" + cfg.prompt}
    ]
    for _, payload in images:
        encoded = base64.b64encode(payload).decode("ascii")
        content.append(
            {"type": "image_url", "image_url": {"url": f"data:image/jpeg;base64,{encoded}"}}
        )
    messages = [
        {
            "role": "system",
            "content": "You analyze sampled live video frames and answer with JSON only.",
        },
        {"role": "user", "content": content},
    ]
    return messages, len(images)


def _content_text(content: Any) -> str:
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        parts: List[str] = []
        for part in content:
            if isinstance(part, dict):
                text = part.get("text")
                if isinstance(text, str):
                    parts.append(text)
            elif isinstance(part, str):
                parts.append(part)
        return "\n".join(parts)
    return ""


def _strip_code_fence(text: str) -> str:
    stripped = text.strip()
    if not stripped.startswith("```"):
        return stripped
    lines = stripped.splitlines()
    if lines and lines[0].startswith("```"):
        lines = lines[1:]
    if lines and lines[-1].strip() == "```":
        lines = lines[:-1]
    return "\n".join(lines).strip()


def _clamp_confidence(value: Any) -> Optional[float]:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    if math.isnan(number) or math.isinf(number):
        return None
    return round(min(1.0, max(0.0, number)), 4)


def _truncate(text: str, limit: int) -> str:
    return text if len(text) <= limit else text[:limit]


def normalize_event(event: Any, start_ms: int, end_ms: int, default_type: str) -> Optional[Dict[str, Any]]:
    """Coerce a model-provided event into the bounded LiveForge event shape."""
    if isinstance(event, str):
        event = {"text": event}
    if not isinstance(event, dict):
        return None
    event_type = _truncate(str(event.get("type") or default_type).strip(), 64)
    if not event_type:
        return None
    text = _truncate(str(event.get("text") or "").strip(), MAX_EVENT_TEXT)
    out: Dict[str, Any] = {
        "type": event_type,
        "text": text,
        "start_ms": _coerce_ms(event.get("start_ms"), start_ms),
        "end_ms": _coerce_ms(event.get("end_ms"), end_ms),
    }
    confidence = _clamp_confidence(event.get("confidence"))
    if confidence is not None:
        out["confidence"] = confidence
    labels = event.get("labels")
    if isinstance(labels, list):
        cleaned = [
            _truncate(str(label).strip(), MAX_EVENT_LABEL)
            for label in labels[:MAX_EVENT_LABELS]
            if str(label).strip()
        ]
        if cleaned:
            out["labels"] = cleaned
    data = event.get("data")
    if isinstance(data, dict):
        try:
            encoded = json.dumps(data, separators=(",", ":"))
        except (TypeError, ValueError):
            encoded = ""
        if encoded and len(encoded.encode("utf-8")) <= MAX_EVENT_DATA_BYTES:
            out["data"] = data
    return out


def _coerce_ms(value: Any, default: int) -> int:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return default
    number = int(value)
    return number if number >= 0 else default


def extract_events(content: str, job: Dict[str, Any]) -> List[Dict[str, Any]]:
    """Parse a model reply into events, falling back to a single label event."""
    window = job["window"]
    start_ms = window["start_ms"]
    end_ms = window["end_ms"]
    text = _strip_code_fence(content)
    parsed: Any = None
    try:
        parsed = json.loads(text)
    except ValueError:
        parsed = None
    candidates: List[Any]
    if isinstance(parsed, dict) and isinstance(parsed.get("events"), list):
        candidates = parsed["events"]
    elif isinstance(parsed, list):
        candidates = parsed
    elif isinstance(parsed, dict):
        candidates = [parsed]
    else:
        candidates = [{"type": "label", "text": text or "empty model response", "confidence": 0.5, "labels": ["vlm"]}]
    events: List[Dict[str, Any]] = []
    for candidate in candidates[:MAX_EVENTS]:
        event = normalize_event(candidate, start_ms, end_ms, default_type="label")
        if event is not None:
            events.append(event)
    return events


def call_openai(messages: List[Dict[str, Any]], cfg: Config) -> Tuple[str, Dict[str, Any], str]:
    """POST to an OpenAI-compatible chat completions endpoint."""
    body = json.dumps(
        {
            "model": cfg.openai_model,
            "messages": messages,
            "temperature": 0,
            "max_tokens": cfg.openai_max_tokens,
        }
    ).encode("utf-8")
    headers = {"Content-Type": "application/json", "Accept": "application/json"}
    if cfg.openai_api_key:
        headers["Authorization"] = f"Bearer {cfg.openai_api_key}"
    request = urllib.request.Request(
        cfg.openai_base_url + "/chat/completions", data=body, headers=headers, method="POST"
    )
    try:
        with urllib.request.urlopen(request, timeout=cfg.openai_timeout) as response:
            payload = response.read(4 << 20)
    except urllib.error.HTTPError as exc:
        raise BackendError(f"upstream returned HTTP {exc.code}", status=502) from exc
    except TimeoutError as exc:
        raise BackendError("upstream request timed out", status=504) from exc
    except urllib.error.URLError as exc:
        reason = getattr(exc, "reason", exc)
        if isinstance(reason, TimeoutError):
            raise BackendError("upstream request timed out", status=504) from exc
        raise BackendError("upstream request failed", status=502) from exc
    try:
        decoded = json.loads(payload.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as exc:
        raise BackendError("upstream returned invalid JSON", status=502) from exc
    choices = decoded.get("choices") if isinstance(decoded, dict) else None
    if not isinstance(choices, list) or not choices:
        raise BackendError("upstream response has no choices", status=502)
    message = choices[0].get("message") if isinstance(choices[0], dict) else None
    if not isinstance(message, dict):
        raise BackendError("upstream response has no message", status=502)
    content = _content_text(message.get("content"))
    usage = decoded.get("usage") if isinstance(decoded.get("usage"), dict) else {}
    gen_ai: Dict[str, Any] = {
        "operation": "chat",
        "provider": "openai",
        "request_model": cfg.openai_model,
        "response_model": str(decoded.get("model") or cfg.openai_model),
    }
    input_tokens = usage.get("prompt_tokens")
    output_tokens = usage.get("completion_tokens")
    if isinstance(input_tokens, int) and not isinstance(input_tokens, bool) and input_tokens >= 0:
        gen_ai["input_tokens"] = input_tokens
    if isinstance(output_tokens, int) and not isinstance(output_tokens, bool) and output_tokens >= 0:
        gen_ai["output_tokens"] = output_tokens
    return content, gen_ai, str(decoded.get("model") or cfg.openai_model)


def analyze_job(job: Dict[str, Any], cfg: Config) -> Dict[str, Any]:
    """Run the configured mode and return the response document."""
    if cfg.mode == "vlm":
        messages, image_count = build_vlm_messages(job, cfg)
        content, gen_ai, _ = call_openai(messages, cfg)
        events = extract_events(content, job)
        logging.info(
            "vlm job=%s stream=%s images=%d events=%d",
            job.get("job_id", "?"),
            job.get("stream_key", "?"),
            image_count,
            len(events),
        )
        return {"events": events, "gen_ai": gen_ai}
    events = mock_events(job)
    logging.info(
        "mock job=%s stream=%s events=%d",
        job.get("job_id", "?"),
        job.get("stream_key", "?"),
        len(events),
    )
    return {"events": events}


class AnalyzeHandler(BaseHTTPRequestHandler):
    server_version = "liveforge-analyze-example/1.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, format: str, *args: Any) -> None:  # noqa: A002 - stdlib signature
        logging.debug("%s - %s", self.address_string(), format % args)

    @property
    def config(self) -> Config:
        return self.server.config  # type: ignore[attr-defined]

    def _send_json(self, status: int, payload: Dict[str, Any]) -> None:
        body = json.dumps(payload, separators=(",", ":")).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path == "/healthz":
            self._send_json(
                200,
                {"status": "ok", "mode": self.config.mode, "model": self.config.openai_model},
            )
            return
        self._send_json(404, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path != "/analyze":
            self._send_json(404, {"error": "not found"})
            return
        length_header = self.headers.get("Content-Length")
        if length_header is None:
            self._send_json(411, {"error": "Content-Length required"})
            return
        try:
            length = int(length_header)
        except ValueError:
            self._send_json(400, {"error": "invalid Content-Length"})
            return
        if length < 0 or length > self.config.max_body_bytes:
            self._send_json(413, {"error": "request body too large"})
            return
        raw = self.rfile.read(length)
        try:
            job = validate_job(json.loads(raw.decode("utf-8")))
        except (UnicodeDecodeError, ValueError) as exc:
            self._send_json(400, {"error": str(exc)})
            return
        try:
            response = analyze_job(job, self.config)
        except JobError as exc:
            self._send_json(422, {"error": str(exc)})
            return
        except BackendError as exc:
            logging.warning("backend error: %s", exc)
            self._send_json(exc.status, {"error": str(exc)})
            return
        self._send_json(200, response)


class AnalyzeServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, address: Tuple[str, int], config: Config):
        super().__init__(address, AnalyzeHandler)
        self.config = config


def make_server(config: Config, host: Optional[str] = None, port: Optional[int] = None) -> AnalyzeServer:
    """Create a threaded HTTP server bound to the configured address."""
    return AnalyzeServer(
        (config.bind if host is None else host, config.port if port is None else port),
        config,
    )


def main() -> int:
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(levelname)s %(message)s",
    )
    try:
        config = Config.from_env()
    except ValueError as exc:
        logging.error("configuration error: %s", exc)
        return 2
    try:
        server = make_server(config)
    except OSError as exc:
        logging.error("bind failed: %s", exc)
        return 1
    bound_host, bound_port = server.server_address[:2]
    logging.info(
        "analyze backend listening on http://%s:%d (mode=%s model=%s upstream=%s key=%s)",
        bound_host,
        bound_port,
        config.mode,
        config.openai_model,
        config.openai_base_url,
        "set" if config.openai_api_key else "unset",
    )

    def _stop_on_sigterm(signum: int, frame: Any) -> None:
        # Docker stops containers with SIGTERM; unwind serve_forever cleanly.
        raise KeyboardInterrupt

    try:
        signal.signal(signal.SIGTERM, _stop_on_sigterm)
    except (ValueError, OSError):
        pass
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
