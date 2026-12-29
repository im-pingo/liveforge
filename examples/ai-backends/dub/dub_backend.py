#!/usr/bin/env python3
"""Reference out-of-process TTS backend for LiveForge dubbed renditions.

The companion publisher (``dub_publisher.py``) turns transcript segments into
a dubbed audio stream. For every segment it posts the text to ``POST /dub``
and receives a WAV clip (16-bit PCM mono) that it schedules on the companion
stream ``<stream_key><suffix><language>``. LiveForge advertises publishing
companions as HLS audio renditions (``http_stream.dubs``). Two modes:

``mock``
    Synthesizes a deterministic tone whose duration follows the text length.
    No model, no network.
``openai``
    Calls an OpenAI-compatible ``POST /audio/speech`` endpoint with
    ``response_format: wav`` and returns the WAV audio it replies with.

Environment variables:

``DUB_MODE``             ``mock`` (default) or ``openai``
``DUB_BIND``             listen address (default ``0.0.0.0``)
``DUB_PORT``             listen port (default ``9300``)
``DUB_MAX_BODY_BYTES``   request body bound in bytes (default 65536)
``TTS_BASE_URL``         OpenAI-compatible API root (default https://api.openai.com/v1)
``TTS_API_KEY``          bearer token for the upstream API (never logged)
``TTS_MODEL``            request model (default ``tts-1``)
``TTS_VOICE``            default voice when the request omits one (default ``alloy``)
``TTS_TIMEOUT``          upstream timeout in seconds (default 30)

Endpoints:

``GET /healthz``         liveness probe, reports the mode, model, and voice
``POST /dub``            ``{"text", "language", "voice", "start_ms", "end_ms"}`` -> ``audio/wav``
"""

from __future__ import annotations

import array
import io
import json
import logging
import math
import os
import signal
import sys
import urllib.error
import urllib.request
import wave
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Dict, Optional, Tuple

MAX_TEXT_BYTES = 4096
MAX_LANGUAGE_BYTES = 32
MAX_VOICE_BYTES = 64
DEFAULT_MAX_BODY_BYTES = 64 << 10
MAX_AUDIO_BYTES = 8 << 20
SAMPLE_RATE = 16000
SECONDS_PER_CHAR = 0.06
MIN_MOCK_SECONDS = 0.3
MAX_MOCK_SECONDS = 10.0
MOCK_AMPLITUDE = 8000.0
MOCK_BASE_HZ = 220
MOCK_FADE_SECONDS = 0.01


@dataclass
class Config:
    mode: str = "mock"
    bind: str = "0.0.0.0"
    port: int = 9300
    max_body_bytes: int = DEFAULT_MAX_BODY_BYTES
    tts_base_url: str = "https://api.openai.com/v1"
    tts_api_key: str = ""
    tts_model: str = "tts-1"
    tts_voice: str = "alloy"
    tts_timeout: float = 30.0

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

        mode = text("DUB_MODE", "mock").lower()
        if mode not in ("mock", "openai"):
            raise ValueError(f"DUB_MODE must be mock or openai, got {mode!r}")
        timeout = number("TTS_TIMEOUT", 30.0, float)
        if timeout <= 0:
            raise ValueError("TTS_TIMEOUT must be positive")
        return cls(
            mode=mode,
            bind=text("DUB_BIND", "0.0.0.0"),
            port=number("DUB_PORT", 9300, int),
            max_body_bytes=number("DUB_MAX_BODY_BYTES", DEFAULT_MAX_BODY_BYTES, int),
            tts_base_url=text("TTS_BASE_URL", "https://api.openai.com/v1").rstrip("/"),
            tts_api_key=env.get("TTS_API_KEY", "").strip(),
            tts_model=text("TTS_MODEL", "tts-1"),
            tts_voice=text("TTS_VOICE", "alloy"),
            tts_timeout=timeout,
        )


class DubError(ValueError):
    """The dub request document is malformed or outside the bounds."""


class BackendError(RuntimeError):
    """The upstream speech call failed."""

    def __init__(self, message: str, status: int = 502):
        super().__init__(message)
        self.status = status


def _byte_len(text: str) -> int:
    return len(text.encode("utf-8"))


def _optional_text(body: Dict[str, Any], name: str, limit: int) -> str:
    value = body.get(name)
    if value is None:
        return ""
    if not isinstance(value, str):
        raise DubError(f"{name} must be a string")
    cleaned = value.strip()
    if _byte_len(cleaned) > limit:
        raise DubError(f"{name} must not exceed {limit} bytes")
    return cleaned


def _optional_ms(body: Dict[str, Any], name: str) -> Optional[int]:
    value = body.get(name)
    if value is None:
        return None
    if isinstance(value, bool) or not isinstance(value, int):
        raise DubError(f"{name} must be an integer")
    if value < 0:
        raise DubError(f"{name} must not be negative")
    return value


def validate_request(body: Any) -> Dict[str, Any]:
    """Validate a ``POST /dub`` document and return the normalized fields."""
    if not isinstance(body, dict):
        raise DubError("request must be a JSON object")
    text = body.get("text")
    if not isinstance(text, str):
        raise DubError("text must be a string")
    text = text.strip()
    if not text:
        raise DubError("text must not be blank")
    if _byte_len(text) > MAX_TEXT_BYTES:
        raise DubError(f"text must not exceed {MAX_TEXT_BYTES} bytes")
    language = _optional_text(body, "language", MAX_LANGUAGE_BYTES)
    voice = _optional_text(body, "voice", MAX_VOICE_BYTES)
    start_ms = _optional_ms(body, "start_ms")
    end_ms = _optional_ms(body, "end_ms")
    if start_ms is not None and end_ms is not None and end_ms <= start_ms:
        raise DubError("end_ms must be greater than start_ms")
    return {"text": text, "language": language, "voice": voice, "start_ms": start_ms, "end_ms": end_ms}


def build_wav(pcm: bytes, sample_rate: int = SAMPLE_RATE, channels: int = 1) -> bytes:
    """Wrap little-endian PCM16 samples in a WAV container."""
    buffer = io.BytesIO()
    with wave.open(buffer, "wb") as writer:
        writer.setnchannels(channels)
        writer.setsampwidth(2)
        writer.setframerate(sample_rate)
        writer.writeframes(pcm)
    return buffer.getvalue()


def mock_duration_seconds(text: str) -> float:
    return min(MAX_MOCK_SECONDS, max(MIN_MOCK_SECONDS, len(text) * SECONDS_PER_CHAR))


def mock_wav(text: str) -> bytes:
    """Synthesize a deterministic tone whose length follows the text length."""
    duration = mock_duration_seconds(text)
    samples = max(1, int(round(SAMPLE_RATE * duration)))
    frequency = MOCK_BASE_HZ + (sum(text.encode("utf-8")) % 200)
    fade = max(1, int(SAMPLE_RATE * MOCK_FADE_SECONDS))
    pcm = array.array("h", [0]) * samples
    for index in range(samples):
        envelope = min(1.0, index / fade, (samples - 1 - index) / fade)
        value = MOCK_AMPLITUDE * envelope * math.sin(2.0 * math.pi * frequency * index / SAMPLE_RATE)
        pcm[index] = int(round(value))
    return build_wav(pcm.tobytes())


def call_tts(text: str, voice: str, cfg: Config) -> bytes:
    """POST to an OpenAI-compatible speech endpoint and return WAV audio."""
    payload = json.dumps(
        {
            "model": cfg.tts_model,
            "input": text,
            "voice": voice or cfg.tts_voice,
            "response_format": "wav",
        }
    ).encode("utf-8")
    headers = {"Content-Type": "application/json", "Accept": "audio/wav"}
    if cfg.tts_api_key:
        headers["Authorization"] = f"Bearer {cfg.tts_api_key}"
    request = urllib.request.Request(
        cfg.tts_base_url + "/audio/speech", data=payload, headers=headers, method="POST"
    )
    try:
        with urllib.request.urlopen(request, timeout=cfg.tts_timeout) as response:
            audio = response.read(MAX_AUDIO_BYTES + 1)
    except urllib.error.HTTPError as exc:
        raise BackendError(f"upstream returned HTTP {exc.code}", status=502) from exc
    except TimeoutError as exc:
        raise BackendError("upstream request timed out", status=504) from exc
    except urllib.error.URLError as exc:
        reason = getattr(exc, "reason", exc)
        if isinstance(reason, TimeoutError):
            raise BackendError("upstream request timed out", status=504) from exc
        raise BackendError("upstream request failed", status=502) from exc
    if len(audio) > MAX_AUDIO_BYTES:
        raise BackendError("upstream audio exceeds the size limit", status=502)
    if len(audio) < 12 or audio[:4] != b"RIFF" or audio[8:12] != b"WAVE":
        raise BackendError("upstream did not return WAV audio", status=502)
    return audio


def dub(request: Dict[str, Any], cfg: Config) -> bytes:
    """Run the configured mode and return the WAV clip."""
    if cfg.mode == "openai":
        return call_tts(request["text"], request["voice"], cfg)
    return mock_wav(request["text"])


class DubHandler(BaseHTTPRequestHandler):
    server_version = "liveforge-dub-example/1.0"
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

    def _send_audio(self, audio: bytes) -> None:
        self.send_response(200)
        self.send_header("Content-Type", "audio/wav")
        self.send_header("Content-Length", str(len(audio)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(audio)

    def do_GET(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path == "/healthz":
            self._send_json(
                200,
                {
                    "status": "ok",
                    "mode": self.config.mode,
                    "model": self.config.tts_model,
                    "voice": self.config.tts_voice,
                },
            )
            return
        self._send_json(404, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path != "/dub":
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
            body = json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, ValueError) as exc:
            self._send_json(400, {"error": str(exc)})
            return
        if not isinstance(body, dict):
            self._send_json(400, {"error": "request must be a JSON object"})
            return
        try:
            request = validate_request(body)
        except DubError as exc:
            self._send_json(422, {"error": str(exc)})
            return
        try:
            audio = dub(request, self.config)
        except BackendError as exc:
            logging.warning("backend error: %s", exc)
            self._send_json(exc.status, {"error": str(exc)})
            return
        self._send_audio(audio)


class DubServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, address: Tuple[str, int], config: Config):
        super().__init__(address, DubHandler)
        self.config = config


def make_server(config: Config, host: Optional[str] = None, port: Optional[int] = None) -> DubServer:
    """Create a threaded HTTP server bound to the configured address."""
    return DubServer(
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
        "dub backend listening on http://%s:%d (mode=%s model=%s voice=%s upstream=%s key=%s)",
        bound_host,
        bound_port,
        config.mode,
        config.tts_model,
        config.tts_voice,
        config.tts_base_url,
        "set" if config.tts_api_key else "unset",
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
