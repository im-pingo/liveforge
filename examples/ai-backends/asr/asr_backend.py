#!/usr/bin/env python3
"""Reference out-of-process ASR backend for LiveForge.

LiveForge posts bounded analysis jobs to ``POST /analyze``. This example
implements the job contract for audio-only 16 kHz PCM jobs (``audio_format:
pcm16k``) and returns ``transcript`` events that the transcript module
collects, the subtitle bridge copies into per-language HLS subtitle tracks,
and the dub publisher can translate. Three modes:

``mock``
    Deterministic transcript events derived from the job metadata. No model,
    no network.
``whisper``
    Wraps the PCM frames in a WAV container and posts it to an
    OpenAI-compatible ``/audio/transcriptions`` endpoint (Whisper, or a local
    whisper.cpp / faster-whisper server that speaks the same API), then turns
    the verbose JSON reply into bounded transcript events.
``deepgram``
    Posts the WAV container to Deepgram's pre-recorded ``POST /v1/listen``
    API and turns the utterance (or channel alternative) reply into bounded
    transcript events. The same request works against Deepgram-compatible
    self-hosted endpoints through ``DEEPGRAM_BASE_URL``.

Environment variables:

``ASR_MODE``             ``mock`` (default), ``whisper``, or ``deepgram``
``ASR_BIND``             listen address (default ``0.0.0.0``)
``ASR_PORT``             listen port (default ``9200``)
``ASR_MAX_BODY_BYTES``   request body bound in bytes (default 16777216)
``WHISPER_BASE_URL``     OpenAI-compatible API root (default https://api.openai.com/v1)
``WHISPER_API_KEY``      bearer token for the upstream API (never logged)
``WHISPER_MODEL``        request model (default ``whisper-1``)
``WHISPER_LANGUAGE``     optional language hint, for example ``en`` or ``ja``
``WHISPER_PROMPT``       optional decoding prompt (names, domain words)
``WHISPER_TIMEOUT``      upstream timeout in seconds (default 60)
``DEEPGRAM_BASE_URL``    Deepgram API root (default https://api.deepgram.com)
``DEEPGRAM_API_KEY``     Deepgram API key, sent as ``Authorization: Token`` (never logged)
``DEEPGRAM_MODEL``       request model (default ``nova-3``)
``DEEPGRAM_LANGUAGE``    optional language hint, for example ``en`` or ``multi``
``DEEPGRAM_TIMEOUT``     upstream timeout in seconds (default 60)

Endpoints:

``GET /healthz``         liveness probe, reports the mode and model name
``POST /analyze``        LiveForge analysis job -> ``{"events": [...]}``
"""

from __future__ import annotations

import base64
import binascii
import io
import json
import logging
import math
import os
import signal
import sys
import urllib.error
import urllib.parse
import urllib.request
import uuid
import wave
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Dict, List, Optional, Tuple

MAX_EVENTS = 256
MAX_EVENT_TEXT = 8192
MAX_LANGUAGE = 32
MAX_SEGMENT_ID = 128
PCM16K_CODEC = "PCM_S16LE"
PCM16K_RATE = 16000
PCM16K_CHANNELS = 1
DEFAULT_MAX_BODY_BYTES = 16 << 20
MAX_UPSTREAM_BYTES = 4 << 20


@dataclass
class Config:
    mode: str = "mock"
    bind: str = "0.0.0.0"
    port: int = 9200
    max_body_bytes: int = DEFAULT_MAX_BODY_BYTES
    whisper_base_url: str = "https://api.openai.com/v1"
    whisper_api_key: str = ""
    whisper_model: str = "whisper-1"
    whisper_language: str = ""
    whisper_prompt: str = ""
    whisper_timeout: float = 60.0
    deepgram_base_url: str = "https://api.deepgram.com"
    deepgram_api_key: str = ""
    deepgram_model: str = "nova-3"
    deepgram_language: str = ""
    deepgram_timeout: float = 60.0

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

        mode = text("ASR_MODE", "mock").lower()
        if mode not in ("mock", "whisper", "deepgram"):
            raise ValueError(f"ASR_MODE must be mock, whisper, or deepgram, got {mode!r}")
        timeout = number("WHISPER_TIMEOUT", 60.0, float)
        if timeout <= 0:
            raise ValueError("WHISPER_TIMEOUT must be positive")
        deepgram_timeout = number("DEEPGRAM_TIMEOUT", 60.0, float)
        if deepgram_timeout <= 0:
            raise ValueError("DEEPGRAM_TIMEOUT must be positive")
        return cls(
            mode=mode,
            bind=text("ASR_BIND", "0.0.0.0"),
            port=number("ASR_PORT", 9200, int),
            max_body_bytes=number("ASR_MAX_BODY_BYTES", DEFAULT_MAX_BODY_BYTES, int),
            whisper_base_url=text("WHISPER_BASE_URL", "https://api.openai.com/v1").rstrip("/"),
            whisper_api_key=env.get("WHISPER_API_KEY", "").strip(),
            whisper_model=text("WHISPER_MODEL", "whisper-1"),
            whisper_language=text("WHISPER_LANGUAGE", ""),
            whisper_prompt=text("WHISPER_PROMPT", ""),
            whisper_timeout=timeout,
            deepgram_base_url=text("DEEPGRAM_BASE_URL", "https://api.deepgram.com").rstrip("/"),
            deepgram_api_key=env.get("DEEPGRAM_API_KEY", "").strip(),
            deepgram_model=text("DEEPGRAM_MODEL", "nova-3"),
            deepgram_language=text("DEEPGRAM_LANGUAGE", ""),
            deepgram_timeout=deepgram_timeout,
        )


class JobError(ValueError):
    """The job document is malformed or not an audio-only PCM job."""


class BackendError(RuntimeError):
    """The upstream transcription call failed."""

    def __init__(self, message: str, status: int = 502):
        super().__init__(message)
        self.status = status


def _require_int(value: Any, name: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int):
        raise JobError(f"{name} must be an integer")
    return value


def validate_job(job: Any) -> Dict[str, Any]:
    """Check the generic bounded job contract before any backend work."""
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


def validate_asr_job(job: Dict[str, Any]) -> Dict[str, Any]:
    """Check the ASR-specific contract: an audio-only 16 kHz PCM job."""
    audio = job.get("audio")
    if not isinstance(audio, dict):
        raise JobError("asr backend requires an audio track with audio_format: pcm16k")
    video = job.get("video")
    if isinstance(video, dict) and video.get("frames"):
        raise JobError(
            "asr backend accepts audio-only jobs; set video: false and audio: true "
            "for this backend"
        )
    codec = str(audio.get("codec") or "")
    if codec.upper() != PCM16K_CODEC or str(audio.get("format") or "") != "pcm16k":
        raise JobError(
            "asr backend requires 16 kHz PCM audio; configure audio_format: pcm16k "
            "for this backend"
        )
    if audio.get("sample_rate") not in (None, PCM16K_RATE):
        raise JobError("asr backend requires audio.sample_rate 16000")
    if audio.get("channels") not in (None, PCM16K_CHANNELS):
        raise JobError("asr backend requires mono audio")
    return job


def decode_payload(frame: Dict[str, Any], name: str) -> bytes:
    raw = frame.get("payload_b64", "")
    try:
        return base64.b64decode(raw, validate=True)
    except (binascii.Error, ValueError) as exc:
        raise JobError(f"{name}.payload_b64 is not valid base64") from exc


def collect_pcm(job: Dict[str, Any]) -> bytes:
    """Concatenate the PCM frames of the job in delivery order."""
    chunks: List[bytes] = []
    for index, frame in enumerate(job["audio"]["frames"]):
        payload = decode_payload(frame, f"audio.frames[{index}]")
        # A truncated trailing sample cannot be played back; drop it.
        chunks.append(payload[: len(payload) - (len(payload) % 2)])
    pcm = b"".join(chunks)
    return pcm[: len(pcm) - (len(pcm) % 2)]


def build_wav(pcm: bytes, sample_rate: int = PCM16K_RATE, channels: int = PCM16K_CHANNELS) -> bytes:
    """Wrap little-endian PCM16 samples in a WAV container."""
    buffer = io.BytesIO()
    with wave.open(buffer, "wb") as writer:
        writer.setnchannels(channels)
        writer.setsampwidth(2)
        writer.setframerate(sample_rate)
        writer.writeframes(pcm)
    return buffer.getvalue()


def _clean_text(value: Any) -> str:
    if not isinstance(value, str):
        return ""
    text = " ".join(value.replace("\r", " ").replace("\n", " ").split())
    return text


def _truncate_bytes(text: str, limit: int) -> str:
    encoded = text.encode("utf-8")
    if len(encoded) <= limit:
        return text
    cut = limit
    while cut > 0 and (encoded[cut] & 0xC0) == 0x80:
        cut -= 1
    return encoded[:cut].decode("utf-8", errors="ignore")


def _segment_id(job: Dict[str, Any], index: int) -> str:
    job_id = str(job.get("job_id") or "job")
    return _truncate_bytes(f"{job_id}-seg-{index}", MAX_SEGMENT_ID)


def _language(cfg: Config, reply: Optional[Dict[str, Any]] = None) -> str:
    value = ""
    if isinstance(reply, dict):
        raw = reply.get("language")
        if isinstance(raw, str):
            value = raw.strip()
    if not value:
        value = cfg.whisper_language
    return _truncate_bytes(value, MAX_LANGUAGE)


def _transcript_event(
    job: Dict[str, Any],
    index: int,
    text: str,
    start_ms: int,
    end_ms: int,
    language: str,
    confidence: Optional[float] = None,
) -> Dict[str, Any]:
    event: Dict[str, Any] = {
        "type": "transcript",
        "text": _truncate_bytes(text, MAX_EVENT_TEXT),
        "start_ms": start_ms,
        "end_ms": end_ms,
        "labels": ["asr"],
        "data": {
            "segment_id": _segment_id(job, index),
            "final": True,
        },
    }
    if language:
        event["data"]["language"] = language
    if confidence is not None:
        event["confidence"] = confidence
    return event


def mock_events(job: Dict[str, Any], cfg: Config) -> List[Dict[str, Any]]:
    """Build deterministic transcript events from the job metadata."""
    window = job["window"]
    start_ms = window["start_ms"]
    end_ms = window["end_ms"]
    frames = job["audio"].get("frames") or []
    pcm_bytes = sum(
        len(decode_payload(frame, "audio")) for frame in frames if isinstance(frame, dict)
    )
    language = _language(cfg)
    text = (
        f"mock transcript window ({len(frames)} frames, {pcm_bytes} bytes"
        + (f", {language}" if language else "")
        + ")"
    )
    if end_ms <= start_ms:
        return []
    return [
        _transcript_event(job, 0, text, start_ms, end_ms, language, confidence=0.9)
    ]


def build_multipart(
    fields: List[Tuple[str, str]],
    file_field: str,
    filename: str,
    content_type: str,
    data: bytes,
    boundary: str,
) -> bytes:
    """Encode a small multipart/form-data body with one file part."""
    parts: List[bytes] = []
    for name, value in fields:
        header = (
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="{name}"\r\n\r\n'
        ).encode("utf-8")
        parts.append(header + value.encode("utf-8") + b"\r\n")
    file_header = (
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="{file_field}"; filename="{filename}"\r\n'
        f"Content-Type: {content_type}\r\n\r\n"
    ).encode("utf-8")
    parts.append(file_header + data + b"\r\n")
    parts.append(f"--{boundary}--\r\n".encode("utf-8"))
    return b"".join(parts)


def build_whisper_request(wav: bytes, cfg: Config) -> Tuple[bytes, str]:
    """Return the multipart body and content type for a transcription call."""
    boundary = "----liveforge" + uuid.uuid4().hex
    fields: List[Tuple[str, str]] = [
        ("model", cfg.whisper_model),
        ("response_format", "verbose_json"),
    ]
    if cfg.whisper_language:
        fields.append(("language", cfg.whisper_language))
    if cfg.whisper_prompt:
        fields.append(("prompt", cfg.whisper_prompt))
    body = build_multipart(fields, "file", "audio.wav", "audio/wav", wav, boundary)
    return body, f"multipart/form-data; boundary={boundary}"


def call_whisper(wav: bytes, cfg: Config) -> Dict[str, Any]:
    """POST the WAV audio to an OpenAI-compatible transcriptions endpoint."""
    body, content_type = build_whisper_request(wav, cfg)
    headers = {"Content-Type": content_type, "Accept": "application/json"}
    if cfg.whisper_api_key:
        headers["Authorization"] = f"Bearer {cfg.whisper_api_key}"
    request = urllib.request.Request(
        cfg.whisper_base_url + "/audio/transcriptions",
        data=body,
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=cfg.whisper_timeout) as response:
            payload = response.read(MAX_UPSTREAM_BYTES)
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
    if not isinstance(decoded, dict):
        raise BackendError("upstream response must be a JSON object", status=502)
    return decoded


def _segment_offset_ms(value: Any) -> Optional[int]:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    if math.isnan(number) or math.isinf(number) or number < 0:
        return None
    return int(round(number * 1000))


def _confidence_from_logprob(value: Any) -> Optional[float]:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    if math.isnan(number) or math.isinf(number):
        return None
    return round(min(1.0, max(0.0, math.exp(min(0.0, number)))), 4)


def extract_events(reply: Dict[str, Any], job: Dict[str, Any], cfg: Config) -> List[Dict[str, Any]]:
    """Turn a verbose_json transcription reply into bounded transcript events."""
    window = job["window"]
    window_start = window["start_ms"]
    window_end = window["end_ms"]
    language = _language(cfg, reply)
    events: List[Dict[str, Any]] = []
    segments = reply.get("segments")
    if isinstance(segments, list):
        for index, segment in enumerate(segments):
            if len(events) >= MAX_EVENTS:
                break
            if not isinstance(segment, dict):
                continue
            text = _clean_text(segment.get("text"))
            if not text:
                continue
            start = _segment_offset_ms(segment.get("start"))
            end = _segment_offset_ms(segment.get("end"))
            start_ms = window_start if start is None else window_start + start
            end_ms = window_end if end is None else window_start + end
            start_ms = min(max(start_ms, window_start), window_end)
            end_ms = min(max(end_ms, window_start), window_end)
            if end_ms <= start_ms:
                continue
            events.append(
                _transcript_event(
                    job,
                    index,
                    text,
                    start_ms,
                    end_ms,
                    language,
                    confidence=_confidence_from_logprob(segment.get("avg_logprob")),
                )
            )
    if not events:
        text = _clean_text(reply.get("text"))
        if text and window_end > window_start:
            events.append(
                _transcript_event(
                    job, 0, text, window_start, window_end, language, confidence=0.5
                )
            )
    return events


def build_deepgram_url(cfg: Config) -> str:
    """Return the pre-recorded listen URL with the configured options."""
    params: List[Tuple[str, str]] = [
        ("model", cfg.deepgram_model),
        ("smart_format", "true"),
        ("punctuate", "true"),
        ("utterances", "true"),
    ]
    if cfg.deepgram_language:
        params.append(("language", cfg.deepgram_language))
    return cfg.deepgram_base_url + "/v1/listen?" + urllib.parse.urlencode(params)


def call_deepgram(wav: bytes, cfg: Config) -> Dict[str, Any]:
    """POST the WAV audio to Deepgram's pre-recorded listen endpoint."""
    headers = {"Content-Type": "audio/wav", "Accept": "application/json"}
    if cfg.deepgram_api_key:
        headers["Authorization"] = f"Token {cfg.deepgram_api_key}"
    request = urllib.request.Request(
        build_deepgram_url(cfg),
        data=wav,
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=cfg.deepgram_timeout) as response:
            payload = response.read(MAX_UPSTREAM_BYTES + 1)
    except urllib.error.HTTPError as exc:
        raise BackendError(f"upstream returned HTTP {exc.code}", status=502) from exc
    except TimeoutError as exc:
        raise BackendError("upstream request timed out", status=504) from exc
    except urllib.error.URLError as exc:
        reason = getattr(exc, "reason", exc)
        if isinstance(reason, TimeoutError):
            raise BackendError("upstream request timed out", status=504) from exc
        raise BackendError("upstream request failed", status=502) from exc
    if len(payload) > MAX_UPSTREAM_BYTES:
        raise BackendError("upstream response exceeds the size limit", status=502)
    try:
        decoded = json.loads(payload.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as exc:
        raise BackendError("upstream returned invalid JSON", status=502) from exc
    if not isinstance(decoded, dict):
        raise BackendError("upstream response must be a JSON object", status=502)
    return decoded


def _deepgram_offset_ms(value: Any) -> Optional[int]:
    """Convert a Deepgram seconds offset to milliseconds, keeping negatives."""
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    if math.isnan(number) or math.isinf(number):
        return None
    return int(round(number * 1000))


def _unit_confidence(value: Any) -> Optional[float]:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    if math.isnan(number) or math.isinf(number):
        return None
    return round(min(1.0, max(0.0, number)), 4)


def _deepgram_language(channel: Dict[str, Any], cfg: Config) -> str:
    raw = channel.get("detected_language")
    value = raw.strip() if isinstance(raw, str) else ""
    if not value:
        value = cfg.deepgram_language
    return _truncate_bytes(value, MAX_LANGUAGE)


def extract_deepgram_events(reply: Dict[str, Any], job: Dict[str, Any], cfg: Config) -> List[Dict[str, Any]]:
    """Turn a Deepgram listen reply into bounded transcript events."""
    results = reply.get("results")
    if not isinstance(results, dict):
        raise BackendError("upstream response is missing results", status=502)
    window = job["window"]
    window_start = window["start_ms"]
    window_end = window["end_ms"]
    channels = results.get("channels")
    channel: Dict[str, Any] = {}
    if isinstance(channels, list) and channels and isinstance(channels[0], dict):
        channel = channels[0]
    language = _deepgram_language(channel, cfg)

    def clamped(start_ms: int, end_ms: int) -> Tuple[int, int]:
        return (
            min(max(start_ms, window_start), window_end),
            min(max(end_ms, window_start), window_end),
        )

    events: List[Dict[str, Any]] = []
    utterances = results.get("utterances")
    if isinstance(utterances, list) and window_end > window_start:
        for utterance in utterances:
            if len(events) >= MAX_EVENTS:
                break
            if not isinstance(utterance, dict):
                continue
            text = _clean_text(utterance.get("transcript"))
            if not text:
                continue
            start = _deepgram_offset_ms(utterance.get("start"))
            end = _deepgram_offset_ms(utterance.get("end"))
            start_ms, end_ms = clamped(
                window_start if start is None else window_start + start,
                window_end if end is None else window_start + end,
            )
            if end_ms <= start_ms:
                continue
            events.append(
                _transcript_event(
                    job,
                    len(events),
                    text,
                    start_ms,
                    end_ms,
                    language,
                    confidence=_unit_confidence(utterance.get("confidence")),
                )
            )
    if not events and window_end > window_start:
        alternatives = channel.get("alternatives")
        alternative = (
            alternatives[0]
            if isinstance(alternatives, list) and alternatives and isinstance(alternatives[0], dict)
            else {}
        )
        text = _clean_text(alternative.get("transcript"))
        if text:
            start_ms = window_start
            end_ms = window_end
            words = alternative.get("words")
            if isinstance(words, list):
                offsets = []
                for word in words:
                    if not isinstance(word, dict):
                        continue
                    word_start = _deepgram_offset_ms(word.get("start"))
                    word_end = _deepgram_offset_ms(word.get("end"))
                    if word_start is not None and word_end is not None and word_end > word_start:
                        offsets.append((word_start, word_end))
                if offsets:
                    start_ms, end_ms = clamped(
                        window_start + offsets[0][0],
                        window_start + max(offset[1] for offset in offsets),
                    )
            if end_ms > start_ms:
                events.append(
                    _transcript_event(
                        job,
                        0,
                        text,
                        start_ms,
                        end_ms,
                        language,
                        confidence=_unit_confidence(alternative.get("confidence")),
                    )
                )
    return events


def _model_name(cfg: Config) -> str:
    if cfg.mode == "deepgram":
        return cfg.deepgram_model
    return cfg.whisper_model


def _upstream_settings(cfg: Config) -> Tuple[str, str]:
    if cfg.mode == "deepgram":
        return cfg.deepgram_base_url, cfg.deepgram_api_key
    return cfg.whisper_base_url, cfg.whisper_api_key


def analyze_job(job: Dict[str, Any], cfg: Config) -> Dict[str, Any]:
    """Run the configured mode and return the response document."""
    validate_asr_job(job)
    if cfg.mode in ("whisper", "deepgram"):
        pcm = collect_pcm(job)
        if not pcm:
            return {"events": []}
        wav = build_wav(pcm)
        if cfg.mode == "deepgram":
            reply = call_deepgram(wav, cfg)
            events = extract_deepgram_events(reply, job, cfg)
        else:
            reply = call_whisper(wav, cfg)
            events = extract_events(reply, job, cfg)
        logging.info(
            "%s job=%s stream=%s samples=%d events=%d",
            cfg.mode,
            job.get("job_id", "?"),
            job.get("stream_key", "?"),
            len(pcm) // 2,
            len(events),
        )
        return {"events": events}
    events = mock_events(job, cfg)
    logging.info(
        "mock job=%s stream=%s events=%d",
        job.get("job_id", "?"),
        job.get("stream_key", "?"),
        len(events),
    )
    return {"events": events}


class ASRHandler(BaseHTTPRequestHandler):
    server_version = "liveforge-asr-example/1.0"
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
                {"status": "ok", "mode": self.config.mode, "model": _model_name(self.config)},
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


class ASRServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, address: Tuple[str, int], config: Config):
        super().__init__(address, ASRHandler)
        self.config = config


def make_server(config: Config, host: Optional[str] = None, port: Optional[int] = None) -> ASRServer:
    """Create a threaded HTTP server bound to the configured address."""
    return ASRServer(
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
    upstream_url, upstream_key = _upstream_settings(config)
    logging.info(
        "asr backend listening on http://%s:%d (mode=%s model=%s upstream=%s key=%s)",
        bound_host,
        bound_port,
        config.mode,
        _model_name(config),
        upstream_url,
        "set" if upstream_key else "unset",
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
