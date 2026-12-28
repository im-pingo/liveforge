#!/usr/bin/env python3
"""Reference duplex voice backend for LiveForge's ``voiceai`` bridge.

The backend speaks both wire protocols accepted by LiveForge:

``twilio``
    Twilio Media Streams JSON (8 kHz mu-law, base64 in ``media`` events).
    LiveForge connects as the Twilio side, so the backend first receives
    ``connected`` and ``start``.
``liveforge``
    The native protocol: a JSON ``start`` message, binary PCM16 little-endian
    chunks, and JSON control messages (``clear``, ``mark``, ``stop``).

The demo bot is intentionally simple and dependency-free: it plays a greeting
tone on call start, watches caller audio energy, and when the caller speaks it
sends ``clear`` (barge-in), plays a beep, and requests a ``mark`` playback
receipt. Every protocol message is logged so the example doubles as a wire
trace.

Environment variables:

``VOICE_BIND``             listen address (default ``0.0.0.0``)
``VOICE_PORT``             listen port (default ``9100``)
``VOICE_THRESHOLD_DB``     speech energy threshold in dBFS (default ``-30``)
``VOICE_TRIGGER_FRAMES``   consecutive loud 20 ms frames to trigger (default ``3``)
``VOICE_COOLDOWN_MS``      minimum milliseconds between triggers (default ``1500``)
``VOICE_GREETING_HZ``      greeting tone frequency (default ``440``)
``VOICE_GREETING_MS``      greeting tone duration (default ``300``)
``VOICE_BEEP_HZ``          response beep frequency (default ``660``)
``VOICE_BEEP_MS``          response beep duration (default ``200``)
"""

from __future__ import annotations

import asyncio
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
from dataclasses import dataclass
from typing import Dict, List, Optional

from websocket_mini import (
    OP_BINARY,
    OP_TEXT,
    WebSocket,
    WebSocketClosed,
    WebSocketError,
    accept,
)

TWILIO_SAMPLE_RATE = 8000
CHUNK_MS = 20

# G.711 mu-law encoding constants.
_ULAW_BIAS = 0x84
_ULAW_CLIP = 32635


def _build_ulaw_decode_table() -> List[int]:
    table: List[int] = []
    for byte in range(256):
        value = ~byte & 0xFF
        sign = value & 0x80
        exponent = (value >> 4) & 0x07
        mantissa = value & 0x0F
        sample = ((mantissa << 3) + _ULAW_BIAS) << exponent
        sample -= _ULAW_BIAS
        table.append(-sample if sign else sample)
    return table


_ULAW_DECODE = _build_ulaw_decode_table()


def pcm16_to_mulaw(pcm: bytes) -> bytes:
    """Encode signed 16-bit little-endian PCM to G.711 mu-law."""
    usable = len(pcm) - (len(pcm) % 2)
    out = bytearray()
    for (sample,) in struct.iter_unpack("<h", pcm[:usable]):
        sign = 0
        if sample < 0:
            sample = -sample
            sign = 0x80
        if sample > _ULAW_CLIP:
            sample = _ULAW_CLIP
        sample += _ULAW_BIAS
        exponent = 7
        mask = 0x4000
        while exponent > 0 and not (sample & mask):
            exponent -= 1
            mask >>= 1
        mantissa = (sample >> (exponent + 3)) & 0x0F
        out.append((~(sign | (exponent << 4) | mantissa)) & 0xFF)
    return bytes(out)


def mulaw_to_pcm16(data: bytes) -> bytes:
    """Decode G.711 mu-law bytes to signed 16-bit little-endian PCM."""
    out = bytearray()
    for byte in data:
        out += struct.pack("<h", _ULAW_DECODE[byte])
    return bytes(out)


def rms_dbfs(pcm: bytes) -> float:
    """Return the RMS level of signed 16-bit PCM in dBFS (-120 for silence)."""
    usable = len(pcm) - (len(pcm) % 2)
    if usable < 2:
        return -120.0
    total = 0
    count = 0
    for (sample,) in struct.iter_unpack("<h", pcm[:usable]):
        total += sample * sample
        count += 1
    if count == 0:
        return -120.0
    rms = math.sqrt(total / count)
    if rms <= 0:
        return -120.0
    return 20.0 * math.log10(rms / 32768.0)


def tone_pcm(freq_hz: float, duration_ms: int, sample_rate: int, amplitude: float = 0.35) -> bytes:
    """Generate a sine tone as signed 16-bit little-endian mono PCM."""
    count = int(sample_rate * duration_ms / 1000)
    frames = bytearray()
    for index in range(count):
        value = int(32767 * amplitude * math.sin(2 * math.pi * freq_hz * index / sample_rate))
        frames += struct.pack("<h", max(-32768, min(32767, value)))
    return bytes(frames)


def pcm_chunks(pcm: bytes, sample_rate: int, chunk_ms: int = CHUNK_MS) -> List[bytes]:
    """Split PCM16 into fixed-size 20 ms chunks, dropping a short tail."""
    size = int(sample_rate * chunk_ms / 1000) * 2
    if size <= 0:
        return []
    return [pcm[offset : offset + size] for offset in range(0, len(pcm) - size + 1, size)]


def mulaw_chunks(pcm: bytes, sample_rate: int, chunk_ms: int = CHUNK_MS) -> List[bytes]:
    """Encode PCM16 to mu-law and split into fixed-size 20 ms chunks."""
    encoded = pcm16_to_mulaw(pcm)
    size = int(sample_rate * chunk_ms / 1000)
    if size <= 0:
        return []
    return [encoded[offset : offset + size] for offset in range(0, len(encoded) - size + 1, size)]


@dataclass
class VoiceConfig:
    threshold_db: float = -30.0
    trigger_frames: int = 3
    cooldown_ms: int = 1500
    greeting_hz: float = 440.0
    greeting_ms: int = 300
    beep_hz: float = 660.0
    beep_ms: int = 200
    amplitude: float = 0.35

    @classmethod
    def from_env(cls, env: Optional[Dict[str, str]] = None) -> "VoiceConfig":
        env = os.environ if env is None else env

        def number(name: str, default, cast):
            raw = env.get(name, "").strip()
            if not raw:
                return default
            try:
                return cast(raw)
            except ValueError as exc:
                raise ValueError(f"{name} must be a number, got {raw!r}") from exc

        cfg = cls(
            threshold_db=number("VOICE_THRESHOLD_DB", -30.0, float),
            trigger_frames=number("VOICE_TRIGGER_FRAMES", 3, int),
            cooldown_ms=number("VOICE_COOLDOWN_MS", 1500, int),
            greeting_hz=number("VOICE_GREETING_HZ", 440.0, float),
            greeting_ms=number("VOICE_GREETING_MS", 300, int),
            beep_hz=number("VOICE_BEEP_HZ", 660.0, float),
            beep_ms=number("VOICE_BEEP_MS", 200, int),
        )
        if cfg.trigger_frames < 1:
            raise ValueError("VOICE_TRIGGER_FRAMES must be at least 1")
        if cfg.cooldown_ms < 0:
            raise ValueError("VOICE_COOLDOWN_MS must not be negative")
        if cfg.greeting_ms < 0 or cfg.beep_ms < 0:
            raise ValueError("tone durations must not be negative")
        if cfg.threshold_db < -90 or cfg.threshold_db > 0:
            raise ValueError("VOICE_THRESHOLD_DB must be between -90 and 0")
        return cfg


class SessionEnded(Exception):
    """The peer asked to end the call."""


class VoiceSession:
    """One bridged call; auto-detects the wire protocol from the first message."""

    def __init__(self, ws: WebSocket, cfg: VoiceConfig):
        self.ws = ws
        self.cfg = cfg
        self.protocol: Optional[str] = None
        self.stream_sid = ""
        self.call_sid = ""
        self.sample_rate = TWILIO_SAMPLE_RATE
        self.loud_frames = 0
        self.last_trigger = 0.0
        self.log_prefix = "voice"

    async def run(self) -> None:
        try:
            while True:
                opcode, data = await self.ws.recv()
                if opcode == OP_BINARY:
                    await self.handle_binary(data)
                elif opcode == OP_TEXT:
                    await self.handle_text(data)
        except SessionEnded:
            logging.info("%s session ended", self.log_prefix)
        except WebSocketClosed:
            pass
        except WebSocketError as exc:
            logging.warning("%s websocket error: %s", self.log_prefix, exc)
        except Exception:  # pragma: no cover - defensive logging for a long-lived server
            logging.exception("%s session failed", self.log_prefix)
        finally:
            await self.ws.close()
            await self.ws.close_transport()

    # ---- dispatch -----------------------------------------------------

    async def handle_text(self, data: bytes) -> None:
        try:
            message = json.loads(data.decode("utf-8"))
        except (UnicodeDecodeError, ValueError):
            logging.warning("%s ignored malformed JSON text frame", self.log_prefix)
            return
        if not isinstance(message, dict):
            return
        if self.protocol is None:
            event = message.get("event")
            if event in ("connected", "start", "media", "mark", "stop"):
                self.protocol = "twilio"
                await self.handle_twilio(message)
                return
            if message.get("type") == "start":
                self.protocol = "liveforge"
                await self.handle_native_start(message)
                return
            logging.warning("%s ignored first message with unknown shape", self.log_prefix)
            return
        if self.protocol == "twilio":
            await self.handle_twilio(message)
        else:
            await self.handle_native_text(message)

    async def handle_binary(self, data: bytes) -> None:
        if self.protocol != "liveforge":
            return
        await self.observe_audio(data, source="caller")

    # ---- Twilio Media Streams ------------------------------------------

    async def handle_twilio(self, message: Dict) -> None:
        event = message.get("event")
        if event == "connected":
            logging.info("%s twilio connected", self.log_prefix)
            return
        if event == "start":
            start = message.get("start") if isinstance(message.get("start"), dict) else {}
            self.stream_sid = str(message.get("streamSid") or start.get("streamSid") or "")
            self.call_sid = str(start.get("callSid") or "")
            custom = start.get("customParameters") if isinstance(start.get("customParameters"), dict) else {}
            logging.info(
                "%s twilio start stream=%s call=%s stream_key=%s direction=%s",
                self.log_prefix,
                self.stream_sid,
                self.call_sid,
                custom.get("stream_key", ""),
                custom.get("direction", ""),
            )
            await self.play_twilio_tone(self.cfg.greeting_hz, self.cfg.greeting_ms, "greeting")
            return
        if event == "media":
            media = message.get("media") if isinstance(message.get("media"), dict) else {}
            payload = media.get("payload")
            if not isinstance(payload, str) or not payload:
                return
            try:
                ulaw = base64.b64decode(payload, validate=True)
            except (binascii.Error, ValueError):
                logging.warning("%s twilio media payload is not valid base64", self.log_prefix)
                return
            await self.observe_audio(mulaw_to_pcm16(ulaw), source="caller")
            return
        if event == "dtmf":
            dtmf = message.get("dtmf") if isinstance(message.get("dtmf"), dict) else {}
            digit = str(dtmf.get("digit") or "")
            logging.info("%s twilio dtmf digit=%s", self.log_prefix, digit)
            if digit:
                await self.play_twilio_tone(self.cfg.beep_hz, 80, "dtmf")
            return
        if event == "mark":
            mark = message.get("mark") if isinstance(message.get("mark"), dict) else {}
            logging.info("%s twilio mark receipt name=%s", self.log_prefix, mark.get("name", ""))
            return
        if event == "stop":
            logging.info("%s twilio stop stream=%s", self.log_prefix, self.stream_sid)
            raise SessionEnded()
        logging.debug("%s twilio ignored event=%s", self.log_prefix, event)

    async def play_twilio_tone(self, freq_hz: float, duration_ms: int, mark: str) -> None:
        if duration_ms <= 0:
            return
        tone = tone_pcm(freq_hz, duration_ms, TWILIO_SAMPLE_RATE, self.cfg.amplitude)
        for chunk in mulaw_chunks(tone, TWILIO_SAMPLE_RATE):
            await self.send_twilio_media(chunk)
        if mark:
            await self.send_twilio_json(
                {"event": "mark", "streamSid": self.stream_sid, "mark": {"name": mark}}
            )

    async def send_twilio_media(self, ulaw_payload: bytes) -> None:
        await self.send_twilio_json(
            {
                "event": "media",
                "streamSid": self.stream_sid,
                "media": {"payload": base64.b64encode(ulaw_payload).decode("ascii")},
            }
        )

    async def send_twilio_json(self, payload: Dict) -> None:
        await self.ws.send_text(json.dumps(payload, separators=(",", ":")))

    # ---- native liveforge protocol -------------------------------------

    async def handle_native_start(self, message: Dict) -> None:
        self.sample_rate = int(message.get("sample_rate") or 8000)
        if self.sample_rate not in (8000, 16000, 24000):
            logging.warning(
                "%s native start has unsupported sample_rate=%d, using 8000",
                self.log_prefix,
                self.sample_rate,
            )
            self.sample_rate = 8000
        logging.info(
            "%s native start stream_key=%s call_id=%s direction=%s codec=%s rate=%d resume=%s",
            self.log_prefix,
            message.get("stream_key", ""),
            message.get("call_id", ""),
            message.get("direction", ""),
            message.get("codec", ""),
            self.sample_rate,
            bool(message.get("resume", False)),
        )
        await self.play_native_tone(self.cfg.greeting_hz, self.cfg.greeting_ms, "greeting")

    async def handle_native_text(self, message: Dict) -> None:
        kind = message.get("type")
        if kind == "stop":
            logging.info("%s native stop", self.log_prefix)
            raise SessionEnded()
        if kind == "mark":
            logging.info(
                "%s native mark receipt name=%s played=%s",
                self.log_prefix,
                message.get("name", ""),
                message.get("played", ""),
            )
            return
        if kind == "dtmf":
            logging.info(
                "%s native dtmf digit=%s duration_ms=%s",
                self.log_prefix,
                message.get("digit", ""),
                message.get("duration_ms", ""),
            )
            if message.get("digit"):
                await self.play_native_tone(self.cfg.beep_hz, 80, "dtmf")
            return
        if kind in ("speech_start", "speech_end"):
            logging.info("%s native %s barge_in=%s", self.log_prefix, kind, message.get("barge_in", ""))
            return
        logging.debug("%s native ignored type=%s", self.log_prefix, kind)

    async def play_native_tone(self, freq_hz: float, duration_ms: int, mark: str) -> None:
        if duration_ms <= 0:
            return
        tone = tone_pcm(freq_hz, duration_ms, self.sample_rate, self.cfg.amplitude)
        for chunk in pcm_chunks(tone, self.sample_rate):
            await self.ws.send_binary(chunk)
        if mark:
            await self.ws.send_text(json.dumps({"type": "mark", "name": mark}, separators=(",", ":")))

    # ---- shared bot behavior -------------------------------------------

    async def observe_audio(self, pcm: bytes, source: str) -> None:
        level = rms_dbfs(pcm)
        if level >= self.cfg.threshold_db:
            self.loud_frames += 1
        else:
            self.loud_frames = 0
            return
        if self.loud_frames < self.cfg.trigger_frames:
            return
        self.loud_frames = 0
        now = time.monotonic()
        if (now - self.last_trigger) * 1000.0 < self.cfg.cooldown_ms:
            return
        self.last_trigger = now
        logging.info(
            "%s %s speech detected (%.1f dBFS >= %.1f dBFS): clear + beep",
            self.log_prefix,
            source,
            level,
            self.cfg.threshold_db,
        )
        if self.protocol == "twilio":
            await self.send_twilio_json({"event": "clear", "streamSid": self.stream_sid})
            await self.play_twilio_tone(self.cfg.beep_hz, self.cfg.beep_ms, "beep")
        else:
            await self.ws.send_text(json.dumps({"type": "clear"}, separators=(",", ":")))
            await self.play_native_tone(self.cfg.beep_hz, self.cfg.beep_ms, "beep")


async def run_server(host: str = "0.0.0.0", port: int = 9100, cfg: Optional[VoiceConfig] = None) -> asyncio.Server:
    """Start the voice backend and return the asyncio server."""
    config = cfg or VoiceConfig()

    async def handle(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
        try:
            ws = await accept(reader, writer)
        except (WebSocketError, ConnectionError, OSError):
            writer.close()
            try:
                await writer.wait_closed()
            except (ConnectionError, OSError):
                pass
            return
        session = VoiceSession(ws, config)
        await session.run()

    return await asyncio.start_server(handle, host, port)


def main() -> int:
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(levelname)s %(message)s",
    )
    try:
        cfg = VoiceConfig.from_env()
    except ValueError as exc:
        logging.error("configuration error: %s", exc)
        return 2
    host = os.environ.get("VOICE_BIND", "0.0.0.0").strip() or "0.0.0.0"
    raw_port = os.environ.get("VOICE_PORT", "9100").strip() or "9100"
    try:
        port = int(raw_port)
    except ValueError:
        logging.error("VOICE_PORT must be a number, got %r", raw_port)
        return 2

    async def serve() -> None:
        server = await run_server(host, port, cfg)
        bound_host, bound_port = server.sockets[0].getsockname()[:2]
        logging.info(
            "voice backend listening on ws://%s:%d/voice (threshold=%.1f dBFS trigger=%d frames cooldown=%d ms)",
            bound_host,
            bound_port,
            cfg.threshold_db,
            cfg.trigger_frames,
            cfg.cooldown_ms,
        )
        loop = asyncio.get_running_loop()
        stop = asyncio.Event()
        for sig in (signal.SIGINT, signal.SIGTERM):
            try:
                loop.add_signal_handler(sig, stop.set)
            except (NotImplementedError, RuntimeError):
                pass
        try:
            await stop.wait()
        finally:
            server.close()
            await server.wait_closed()

    try:
        asyncio.run(serve())
    except KeyboardInterrupt:
        pass
    return 0


if __name__ == "__main__":
    sys.exit(main())
