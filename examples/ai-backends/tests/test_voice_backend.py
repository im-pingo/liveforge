"""Self-tests for examples/ai-backends/voice/{voice_backend,websocket_mini}.py.

Run from the repository root:

    python3 -m unittest discover -s examples/ai-backends/tests -v

The tests use only the Python standard library. They exercise the G.711
mu-law codec, both voice wire protocols (Twilio Media Streams JSON and the
native liveforge protocol) over a real local WebSocket server, and subprocess
smoke tests for the CLI entrypoint.
"""

from __future__ import annotations

import asyncio
import base64
import json
import math
import os
import pathlib
import socket
import struct
import subprocess
import sys
import time
import unittest

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
VOICE_DIR = EXAMPLES_DIR / "voice"
sys.path.insert(0, str(VOICE_DIR))

import voice_backend  # noqa: E402
import websocket_mini  # noqa: E402
from websocket_mini import WebSocketClosed  # noqa: E402

OP_TEXT = websocket_mini.OP_TEXT
OP_BINARY = websocket_mini.OP_BINARY


def test_config(**overrides) -> voice_backend.VoiceConfig:
    values = dict(
        threshold_db=-30.0,
        trigger_frames=3,
        cooldown_ms=0,
        greeting_hz=440.0,
        greeting_ms=60,
        beep_hz=660.0,
        beep_ms=40,
        amplitude=0.35,
    )
    values.update(overrides)
    return voice_backend.VoiceConfig(**values)


def mulaw_b64(pcm: bytes) -> str:
    return base64.b64encode(voice_backend.pcm16_to_mulaw(pcm)).decode("ascii")


def loud_pcm(rate: int, chunk_ms: int = 20) -> bytes:
    return voice_backend.tone_pcm(440.0, chunk_ms, rate, amplitude=0.5)


def twilio_media(stream_sid: str, payload_b64: str) -> str:
    return json.dumps(
        {"event": "media", "streamSid": stream_sid, "media": {"payload": payload_b64}},
        separators=(",", ":"),
    )


def twilio_start(stream_sid: str = "MZ123") -> str:
    return json.dumps(
        {
            "event": "start",
            "sequenceNumber": "1",
            "streamSid": stream_sid,
            "start": {
                "streamSid": stream_sid,
                "accountSid": "AC00000000000000000000000000000000",
                "callSid": "CA123",
                "tracks": ["inbound"],
                "mediaFormat": {"encoding": "audio/x-mulaw", "sampleRate": 8000, "channels": 1},
                "customParameters": {
                    "stream_key": "live/demo",
                    "call_id": "call-1",
                    "direction": "inbound",
                    "aigc_notice": "This call is handled by an AI assistant.",
                },
            },
        },
        separators=(",", ":"),
    )


def native_start(sample_rate: int = 16000) -> str:
    return json.dumps(
        {
            "type": "start",
            "stream_key": "live/demo",
            "call_id": "call-1",
            "direction": "inbound",
            "codec": "PCMU",
            "sample_rate": sample_rate,
            "channels": 1,
            "format": "pcm_s16le",
            "aigc_notice": "This call is handled by an AI assistant.",
        },
        separators=(",", ":"),
    )


async def recv_json(ws, timeout: float = 2.0) -> dict:
    opcode, data = await asyncio.wait_for(ws.recv(), timeout)
    if opcode != OP_TEXT:
        raise AssertionError(f"expected text frame, got opcode {opcode}")
    return json.loads(data.decode("utf-8"))


async def recv_twilio_media_until_mark(ws, name: str):
    """Collect Twilio media events until a mark with the given name arrives."""
    media = []
    while True:
        message = await recv_json(ws)
        event = message.get("event")
        if event == "media":
            media.append(message)
            continue
        if event == "mark" and message.get("mark", {}).get("name") == name:
            return media, message
        raise AssertionError(f"unexpected Twilio message while waiting for mark {name!r}: {message}")


async def recv_native_until_mark(ws, name: str):
    """Collect native binary audio chunks until a text mark with the name arrives."""
    chunks = []
    while True:
        opcode, data = await asyncio.wait_for(ws.recv(), 2.0)
        if opcode == OP_BINARY:
            chunks.append(data)
            continue
        if opcode == OP_TEXT:
            message = json.loads(data.decode("utf-8"))
            if message.get("type") == "mark" and message.get("name") == name:
                return chunks, message
            raise AssertionError(f"unexpected native message while waiting for mark {name!r}: {message}")
        raise AssertionError(f"unexpected opcode {opcode}")


class CodecTests(unittest.TestCase):
    def test_mulaw_known_values(self):
        encode = voice_backend.pcm16_to_mulaw
        self.assertEqual(encode(struct.pack("<h", 0)), b"\xff")
        self.assertEqual(encode(struct.pack("<h", 32767)), b"\x80")
        self.assertEqual(encode(struct.pack("<h", -32768)), b"\x00")
        self.assertEqual(encode(struct.pack("<h", -1)), b"\x7f")
        # Odd trailing byte is ignored.
        self.assertEqual(encode(struct.pack("<h", 0) + b"\x00"), b"\xff")

    def test_mulaw_decode_known_values(self):
        decode = voice_backend.mulaw_to_pcm16
        self.assertEqual(struct.unpack("<h", decode(b"\xff"))[0], 0)
        self.assertEqual(struct.unpack("<h", decode(b"\x80"))[0], 32124)
        self.assertEqual(struct.unpack("<h", decode(b"\x00"))[0], -32124)

    def test_mulaw_roundtrip_quality(self):
        signal = voice_backend.tone_pcm(440.0, 200, 8000, amplitude=0.5)
        decoded = voice_backend.mulaw_to_pcm16(voice_backend.pcm16_to_mulaw(signal))
        self.assertEqual(len(decoded), len(signal))
        signal_samples = struct.unpack(f"<{len(signal) // 2}h", signal)
        decoded_samples = struct.unpack(f"<{len(decoded) // 2}h", decoded)
        error_power = sum((a - b) ** 2 for a, b in zip(signal_samples, decoded_samples))
        signal_power = sum(a * a for a in signal_samples)
        self.assertLess(error_power / signal_power, 0.0025)

    def test_rms_dbfs(self):
        self.assertEqual(voice_backend.rms_dbfs(b""), -120.0)
        self.assertEqual(voice_backend.rms_dbfs(b"\x00\x00"), -120.0)
        self.assertEqual(voice_backend.rms_dbfs(b"\xff"), -120.0)
        tone = voice_backend.tone_pcm(440.0, 20, 8000, amplitude=0.5)
        expected = 20.0 * math.log10(0.5 / math.sqrt(2.0))
        self.assertAlmostEqual(voice_backend.rms_dbfs(tone), expected, delta=0.2)
        loud = voice_backend.rms_dbfs(tone)
        self.assertGreater(loud, -30.0)

    def test_tone_pcm(self):
        tone = voice_backend.tone_pcm(440.0, 20, 8000, amplitude=0.35)
        self.assertEqual(len(tone), 320)
        peak = max(abs(sample) for (sample,) in struct.iter_unpack("<h", tone))
        self.assertLessEqual(peak, int(32767 * 0.35) + 1)
        self.assertEqual(voice_backend.tone_pcm(440.0, 0, 8000), b"")

    def test_pcm_chunks(self):
        tone = voice_backend.tone_pcm(440.0, 60, 8000)
        chunks = voice_backend.pcm_chunks(tone, 8000)
        self.assertEqual(len(chunks), 3)
        self.assertTrue(all(len(chunk) == 320 for chunk in chunks))
        self.assertEqual(b"".join(chunks), tone)
        # A short tail is dropped instead of producing a partial 20 ms frame.
        self.assertEqual(len(voice_backend.pcm_chunks(b"\x00" * 321, 8000)), 1)
        self.assertEqual(len(voice_backend.pcm_chunks(voice_backend.tone_pcm(440.0, 60, 16000), 16000)[0]), 640)

    def test_mulaw_chunks(self):
        tone = voice_backend.tone_pcm(440.0, 60, 8000)
        chunks = voice_backend.mulaw_chunks(tone, 8000)
        self.assertEqual(len(chunks), 3)
        self.assertTrue(all(len(chunk) == 160 for chunk in chunks))

    def test_config_from_env(self):
        cfg = voice_backend.VoiceConfig.from_env({})
        self.assertEqual(cfg.threshold_db, -30.0)
        self.assertEqual(cfg.trigger_frames, 3)
        self.assertEqual(cfg.cooldown_ms, 1500)
        self.assertEqual(cfg.greeting_ms, 300)
        self.assertEqual(cfg.beep_ms, 200)

        cfg = voice_backend.VoiceConfig.from_env(
            {
                "VOICE_THRESHOLD_DB": "-20.5",
                "VOICE_TRIGGER_FRAMES": "5",
                "VOICE_COOLDOWN_MS": "250",
                "VOICE_GREETING_HZ": "500",
                "VOICE_GREETING_MS": "100",
                "VOICE_BEEP_HZ": "800",
                "VOICE_BEEP_MS": "50",
            }
        )
        self.assertEqual(cfg.threshold_db, -20.5)
        self.assertEqual(cfg.trigger_frames, 5)
        self.assertEqual(cfg.cooldown_ms, 250)
        self.assertEqual(cfg.greeting_hz, 500.0)
        self.assertEqual(cfg.greeting_ms, 100)
        self.assertEqual(cfg.beep_hz, 800.0)
        self.assertEqual(cfg.beep_ms, 50)

        for env in (
            {"VOICE_TRIGGER_FRAMES": "0"},
            {"VOICE_COOLDOWN_MS": "-1"},
            {"VOICE_THRESHOLD_DB": "-95"},
            {"VOICE_THRESHOLD_DB": "5"},
            {"VOICE_GREETING_MS": "-1"},
            {"VOICE_BEEP_MS": "-1"},
            {"VOICE_TRIGGER_FRAMES": "abc"},
        ):
            with self.subTest(env=env):
                with self.assertRaises(ValueError):
                    voice_backend.VoiceConfig.from_env(env)


class WebSocketMiniTests(unittest.TestCase):
    def test_accept_key_rfc6455_vector(self):
        self.assertEqual(
            websocket_mini.accept_key("dGhlIHNhbXBsZSBub25jZQ=="), "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
        )

    def test_rejects_non_websocket_request(self):
        async def scenario():
            server = await voice_backend.run_server("127.0.0.1", 0, test_config())
            port = server.sockets[0].getsockname()[1]
            try:
                reader, writer = await asyncio.open_connection("127.0.0.1", port)
                writer.write(b"GET /voice HTTP/1.1\r\nHost: test\r\n\r\n")
                await writer.drain()
                status = await asyncio.wait_for(reader.readline(), 2.0)
                writer.close()
                await writer.wait_closed()
                return status
            finally:
                server.close()
                await server.wait_closed()

        status = asyncio.run(scenario())
        self.assertIn(b"400 Bad Request", status)


class TwilioProtocolTests(unittest.TestCase):
    def test_greeting_trigger_dtmf_and_stop(self):
        cfg = test_config()

        async def scenario():
            server = await voice_backend.run_server("127.0.0.1", 0, cfg)
            port = server.sockets[0].getsockname()[1]
            ws = await websocket_mini.connect("127.0.0.1", port, "/voice")
            try:
                await ws.send_text(json.dumps({"event": "connected", "protocol": "Call", "version": "1.0.0"}))
                await ws.send_text(twilio_start("MZ123"))

                greeting_media, mark = await recv_twilio_media_until_mark(ws, "greeting")
                self.assertEqual(len(greeting_media), 3)
                self.assertEqual(mark["streamSid"], "MZ123")
                for message in greeting_media:
                    self.assertEqual(message["streamSid"], "MZ123")
                    payload = base64.b64decode(message["media"]["payload"], validate=True)
                    self.assertEqual(len(payload), 160)

                loud = mulaw_b64(loud_pcm(8000))
                quiet = base64.b64encode(b"\xff" * 160).decode("ascii")
                # Two loud frames do not trigger; a quiet frame resets the run;
                # the next three loud frames do trigger clear + beep.
                await ws.send_text(twilio_media("MZ123", loud))
                await ws.send_text(twilio_media("MZ123", loud))
                await ws.send_text(twilio_media("MZ123", quiet))
                await ws.send_text(twilio_media("MZ123", loud))
                await ws.send_text(twilio_media("MZ123", loud))
                await ws.send_text(twilio_media("MZ123", loud))

                self.assertEqual(await recv_json(ws), {"event": "clear", "streamSid": "MZ123"})
                beep_media, mark = await recv_twilio_media_until_mark(ws, "beep")
                self.assertEqual(len(beep_media), 2)
                self.assertEqual(mark["streamSid"], "MZ123")
                for message in beep_media:
                    self.assertEqual(len(base64.b64decode(message["media"]["payload"])), 160)

                await ws.send_text(
                    json.dumps({"event": "dtmf", "streamSid": "MZ123", "dtmf": {"digit": "5"}})
                )
                dtmf_media, mark = await recv_twilio_media_until_mark(ws, "dtmf")
                self.assertEqual(len(dtmf_media), 4)  # 80 ms at 20 ms per chunk
                self.assertEqual(mark["streamSid"], "MZ123")

                # A mark receipt is logged and does not produce a reply.
                await ws.send_text(
                    json.dumps({"event": "mark", "streamSid": "MZ123", "mark": {"name": "beep"}})
                )
                # Malformed media and unknown events are ignored.
                await ws.send_text(twilio_media("MZ123", "***bad-base64***"))
                await ws.send_text(json.dumps({"event": "custom", "streamSid": "MZ123"}))
                await ws.send_text(json.dumps({"event": "stop", "streamSid": "MZ123"}))
                with self.assertRaises(WebSocketClosed):
                    await asyncio.wait_for(ws.recv(), 2.0)
            finally:
                await ws.close()
                await ws.close_transport()
                server.close()
                await server.wait_closed()

        asyncio.run(scenario())

    def test_cooldown_suppresses_second_trigger(self):
        cfg = test_config(cooldown_ms=60000)

        async def scenario():
            server = await voice_backend.run_server("127.0.0.1", 0, cfg)
            port = server.sockets[0].getsockname()[1]
            ws = await websocket_mini.connect("127.0.0.1", port, "/voice")
            try:
                await ws.send_text(twilio_start("MZcooldown"))
                await recv_twilio_media_until_mark(ws, "greeting")

                loud = mulaw_b64(loud_pcm(8000))
                for _ in range(3):
                    await ws.send_text(twilio_media("MZcooldown", loud))
                self.assertEqual(
                    await recv_json(ws), {"event": "clear", "streamSid": "MZcooldown"}
                )
                await recv_twilio_media_until_mark(ws, "beep")

                for _ in range(3):
                    await ws.send_text(twilio_media("MZcooldown", loud))
                # No clear may appear for the second burst: the next message is
                # the DTMF beep requested below.
                await ws.send_text(
                    json.dumps({"event": "dtmf", "streamSid": "MZcooldown", "dtmf": {"digit": "7"}})
                )
                dtmf_media, mark = await recv_twilio_media_until_mark(ws, "dtmf")
                self.assertEqual(len(dtmf_media), 4)
                self.assertEqual(mark["streamSid"], "MZcooldown")
                await ws.send_text(json.dumps({"event": "stop", "streamSid": "MZcooldown"}))
                with self.assertRaises(WebSocketClosed):
                    await asyncio.wait_for(ws.recv(), 2.0)
            finally:
                await ws.close()
                await ws.close_transport()
                server.close()
                await server.wait_closed()

        asyncio.run(scenario())


class NativeProtocolTests(unittest.TestCase):
    def test_16k_flow(self):
        cfg = test_config()

        async def scenario():
            server = await voice_backend.run_server("127.0.0.1", 0, cfg)
            port = server.sockets[0].getsockname()[1]
            ws = await websocket_mini.connect("127.0.0.1", port, "/voice")
            try:
                await ws.send_text(native_start(16000))
                greeting, mark = await recv_native_until_mark(ws, "greeting")
                self.assertEqual(len(greeting), 3)
                self.assertTrue(all(len(chunk) == 640 for chunk in greeting))
                self.assertEqual(mark, {"type": "mark", "name": "greeting"})

                loud = loud_pcm(16000)
                self.assertEqual(len(loud), 640)
                for _ in range(3):
                    await ws.send_binary(loud)
                self.assertEqual(await recv_json(ws), {"type": "clear"})
                beep, mark = await recv_native_until_mark(ws, "beep")
                self.assertEqual(len(beep), 2)
                self.assertTrue(all(len(chunk) == 640 for chunk in beep))
                self.assertEqual(mark, {"type": "mark", "name": "beep"})

                # Receipts, VAD signals, and malformed frames are tolerated.
                await ws.send_text(json.dumps({"type": "mark", "name": "beep", "played": True}))
                await ws.send_text(json.dumps({"type": "speech_start", "barge_in": True}))
                await ws.send_text(json.dumps({"type": "speech_end"}))
                await ws.send_text("not json")
                await ws.send_text(json.dumps({"type": "dtmf", "digit": "1", "duration_ms": 100}))
                dtmf, mark = await recv_native_until_mark(ws, "dtmf")
                self.assertEqual(len(dtmf), 4)  # 80 ms at 16 kHz -> 4 x 640 bytes
                self.assertTrue(all(len(chunk) == 640 for chunk in dtmf))
                self.assertEqual(mark, {"type": "mark", "name": "dtmf"})

                await ws.send_text(json.dumps({"type": "stop"}))
                with self.assertRaises(WebSocketClosed):
                    await asyncio.wait_for(ws.recv(), 2.0)
            finally:
                await ws.close()
                await ws.close_transport()
                server.close()
                await server.wait_closed()

        asyncio.run(scenario())

    def test_8k_and_unsupported_sample_rates(self):
        cfg = test_config()

        async def greeting_chunk_size(port: int, sample_rate: int) -> int:
            ws = await websocket_mini.connect("127.0.0.1", port, "/voice")
            try:
                await ws.send_text(native_start(sample_rate))
                greeting, _ = await recv_native_until_mark(ws, "greeting")
                await ws.send_text(json.dumps({"type": "stop"}))
                return len(greeting[0])
            finally:
                await ws.close()
                await ws.close_transport()

        async def scenario():
            server = await voice_backend.run_server("127.0.0.1", 0, cfg)
            port = server.sockets[0].getsockname()[1]
            try:
                size_8k = await greeting_chunk_size(port, 8000)
                size_fallback = await greeting_chunk_size(port, 44100)
                return size_8k, size_fallback
            finally:
                server.close()
                await server.wait_closed()

        size_8k, size_fallback = asyncio.run(scenario())
        self.assertEqual(size_8k, 320)
        self.assertEqual(size_fallback, 320)

    def test_ignores_traffic_before_start(self):
        cfg = test_config()

        async def scenario():
            server = await voice_backend.run_server("127.0.0.1", 0, cfg)
            port = server.sockets[0].getsockname()[1]
            ws = await websocket_mini.connect("127.0.0.1", port, "/voice")
            try:
                # Binary audio and unknown messages before the start message
                # are ignored without locking the protocol.
                await ws.send_binary(loud_pcm(16000))
                await ws.send_text("not json")
                await ws.send_text(json.dumps({"foo": "bar"}))
                await ws.send_text(native_start(16000))
                greeting, _ = await recv_native_until_mark(ws, "greeting")
                self.assertEqual(len(greeting), 3)
                await ws.send_text(json.dumps({"type": "stop"}))
                with self.assertRaises(WebSocketClosed):
                    await asyncio.wait_for(ws.recv(), 2.0)
            finally:
                await ws.close()
                await ws.close_transport()
                server.close()
                await server.wait_closed()

        asyncio.run(scenario())

    def test_cooldown_suppresses_second_trigger(self):
        cfg = test_config(cooldown_ms=60000)

        async def scenario():
            server = await voice_backend.run_server("127.0.0.1", 0, cfg)
            port = server.sockets[0].getsockname()[1]
            ws = await websocket_mini.connect("127.0.0.1", port, "/voice")
            try:
                await ws.send_text(native_start(16000))
                await recv_native_until_mark(ws, "greeting")
                loud = loud_pcm(16000)
                for _ in range(3):
                    await ws.send_binary(loud)
                self.assertEqual(await recv_json(ws), {"type": "clear"})
                await recv_native_until_mark(ws, "beep")

                for _ in range(3):
                    await ws.send_binary(loud)
                await ws.send_text(json.dumps({"type": "dtmf", "digit": "9"}))
                dtmf, mark = await recv_native_until_mark(ws, "dtmf")
                self.assertEqual(len(dtmf), 4)
                self.assertEqual(mark["name"], "dtmf")
                await ws.send_text(json.dumps({"type": "stop"}))
                with self.assertRaises(WebSocketClosed):
                    await asyncio.wait_for(ws.recv(), 2.0)
            finally:
                await ws.close()
                await ws.close_transport()
                server.close()
                await server.wait_closed()

        asyncio.run(scenario())


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_for_port(port: int, proc: subprocess.Popen, deadline_seconds: float = 8.0) -> None:
    deadline = time.monotonic() + deadline_seconds
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise AssertionError(f"voice backend exited early with code {proc.returncode}")
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                return
        except OSError:
            time.sleep(0.05)
    raise AssertionError("voice backend did not start listening")


class SubprocessTests(unittest.TestCase):
    def test_cli_smoke_native(self):
        port = free_port()
        env = {
            "PATH": os.environ.get("PATH", ""),
            "VOICE_BIND": "127.0.0.1",
            "VOICE_PORT": str(port),
            "VOICE_GREETING_MS": "40",
            "VOICE_BEEP_MS": "20",
        }
        proc = subprocess.Popen(
            [sys.executable, str(VOICE_DIR / "voice_backend.py")],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        try:
            wait_for_port(port, proc)

            async def scenario():
                ws = await websocket_mini.connect("127.0.0.1", port, "/voice")
                try:
                    await ws.send_text(native_start(8000))
                    greeting, mark = await recv_native_until_mark(ws, "greeting")
                    await ws.send_text(json.dumps({"type": "stop"}))
                    with self.assertRaises(WebSocketClosed):
                        await asyncio.wait_for(ws.recv(), 2.0)
                    return greeting, mark
                finally:
                    await ws.close()
                    await ws.close_transport()

            greeting, mark = asyncio.run(scenario())
            # 40 ms at 8 kHz -> 320 samples -> 640 bytes -> 2 x 320-byte chunks.
            self.assertEqual(len(greeting), 2)
            self.assertEqual(len(greeting[0]), 320)
            self.assertEqual(mark, {"type": "mark", "name": "greeting"})
        finally:
            proc.terminate()
            try:
                _, stderr = proc.communicate(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                _, stderr = proc.communicate()
        self.assertEqual(proc.returncode, 0, stderr.decode("utf-8", "replace"))

    def test_cli_rejects_bad_config(self):
        env = {"PATH": os.environ.get("PATH", ""), "VOICE_TRIGGER_FRAMES": "0"}
        proc = subprocess.run(
            [sys.executable, str(VOICE_DIR / "voice_backend.py")],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=10,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn(b"configuration error", proc.stderr)


if __name__ == "__main__":
    unittest.main()
