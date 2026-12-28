#!/usr/bin/env python3
"""Pipecat bot for LiveForge's Twilio-compatible voice AI bridge.

LiveForge with ``voiceai.protocol: twilio`` connects to this server as the
Twilio side of a Media Streams session. This example accepts that connection
with Pipecat's ``TwilioFrameSerializer`` pointed at LiveForge through
``base_url`` so the serializer's automatic hang-up REST call reaches LiveForge's
``POST /2010-04-01/Accounts/{account_sid}/Calls/{call_sid}`` endpoint instead
of Twilio.

This file is an optional integration example. It needs the packages pinned in
``requirements-pipecat.txt`` (Pipecat 1.19.x, FastAPI, uvicorn) and the API keys
for its STT, LLM, and TTS providers; the dependency-free ``voice_backend.py``
beep bot is the default service in the compose stack and the one covered by the
self-tests.

Environment variables:

``LIVEFORGE_BASE_URL``       LiveForge API root for the hang-up call, e.g.
                             ``http://127.0.0.1:8090`` (required)
``TWILIO_AUTH_TOKEN``        must equal LiveForge ``voiceai.twilio.auth_token``
``TWILIO_ACCOUNT_SID``       optional override; by default the ``accountSid``
                             from LiveForge's ``start`` event is used
``DEEPGRAM_API_KEY``         speech-to-text
``GOOGLE_API_KEY``           LLM
``CARTESIA_API_KEY``         text-to-speech
``PIPECAT_BIND``             listen address (default ``0.0.0.0``)
``PIPECAT_PORT``             listen port (default ``9200``)

Run::

    pip install -r requirements-pipecat.txt
    LIVEFORGE_BASE_URL=http://127.0.0.1:8090 \\
    TWILIO_AUTH_TOKEN=change-me \\
    DEEPGRAM_API_KEY=... GOOGLE_API_KEY=... CARTESIA_API_KEY=... \\
    python3 pipecat_twilio_bot.py
"""

from __future__ import annotations

import json
import os
from typing import Any, Dict, Tuple

import uvicorn
from fastapi import FastAPI, WebSocket
from fastapi.responses import JSONResponse
from loguru import logger
from pipecat.pipeline.pipeline import Pipeline
from pipecat.pipeline.worker import PipelineParams, PipelineWorker
from pipecat.processors.aggregators.llm_context import LLMContext
from pipecat.processors.aggregators.llm_response_universal import LLMContextAggregatorPair
from pipecat.serializers.twilio import TwilioFrameSerializer
from pipecat.services.cartesia.tts import CartesiaTTSService
from pipecat.services.deepgram.stt import DeepgramSTTService
from pipecat.services.google.llm import GoogleLLMService
from pipecat.transports.base_transport import BaseTransport
from pipecat.transports.websocket.fastapi import (
    FastAPIWebsocketParams,
    FastAPIWebsocketTransport,
)
from pipecat.workers.runner import WorkerRunner

app = FastAPI(title="liveforge-pipecat-twilio-bot")

SYSTEM_INSTRUCTION = (
    "You are a friendly voice assistant on a live call. Your replies are read "
    "aloud, so keep them short and conversational. Avoid special characters, "
    "markdown, or lists."
)


def required_env(name: str) -> str:
    value = os.environ.get(name, "").strip()
    if not value:
        raise RuntimeError(f"missing required environment variable {name}")
    return value


async def read_twilio_start(websocket: WebSocket) -> Tuple[str, str, str, Dict[str, str]]:
    """Read LiveForge's connected/start events and return the session facts.

    Returns ``(stream_sid, call_sid, account_sid, custom_parameters)``. The
    websocket must already be accepted; the transport reads all later frames.
    """
    stream_sid = ""
    call_sid = ""
    account_sid = ""
    custom: Dict[str, str] = {}
    for _ in range(4):
        raw = await websocket.receive_text()
        try:
            message: Any = json.loads(raw)
        except ValueError:
            continue
        if not isinstance(message, dict):
            continue
        event = message.get("event")
        if event == "start":
            start = message.get("start") if isinstance(message.get("start"), dict) else {}
            stream_sid = str(message.get("streamSid") or start.get("streamSid") or "")
            call_sid = str(start.get("callSid") or "")
            account_sid = str(start.get("accountSid") or "")
            custom = start.get("customParameters") if isinstance(start.get("customParameters"), dict) else {}
            break
        if event == "stop":
            break
    if not stream_sid:
        raise RuntimeError("LiveForge did not send a Twilio start event")
    return stream_sid, call_sid, account_sid, custom


def build_serializer(stream_sid: str, call_sid: str, account_sid: str) -> TwilioFrameSerializer:
    base_url = required_env("LIVEFORGE_BASE_URL").rstrip("/")
    auth_token = required_env("TWILIO_AUTH_TOKEN")
    resolved_account = os.environ.get("TWILIO_ACCOUNT_SID", "").strip() or account_sid
    if not resolved_account:
        raise RuntimeError("no account SID in the start event and TWILIO_ACCOUNT_SID is unset")
    if not call_sid:
        raise RuntimeError("LiveForge did not include callSid in the start event")
    return TwilioFrameSerializer(
        stream_sid=stream_sid,
        call_sid=call_sid,
        account_sid=resolved_account,
        auth_token=auth_token,
        base_url=base_url,
        params=TwilioFrameSerializer.InputParams(
            audio_in_sample_rate=8000,
            audio_out_sample_rate=8000,
            auto_hang_up=True,
        ),
    )


async def run_bot(transport: BaseTransport, stream_key: str) -> None:
    llm = GoogleLLMService(
        api_key=required_env("GOOGLE_API_KEY"),
        settings=GoogleLLMService.Settings(system_instruction=SYSTEM_INSTRUCTION),
    )
    stt = DeepgramSTTService(api_key=required_env("DEEPGRAM_API_KEY"))
    tts = CartesiaTTSService(
        api_key=required_env("CARTESIA_API_KEY"),
        settings=CartesiaTTSService.Settings(
            voice=os.environ.get("CARTESIA_VOICE_ID", "71a7ad14-091c-4e8e-a314-022ece01c121"),
        ),
    )
    context = LLMContext()
    user_aggregator, assistant_aggregator = LLMContextAggregatorPair(context)
    pipeline = Pipeline(
        [
            transport.input(),
            stt,
            user_aggregator,
            llm,
            tts,
            transport.output(),
            assistant_aggregator,
        ]
    )
    worker = PipelineWorker(
        pipeline,
        params=PipelineParams(audio_in_sample_rate=8000, audio_out_sample_rate=8000),
    )
    runner = WorkerRunner(handle_sigint=False)
    await runner.add_workers(worker)

    @transport.event_handler("on_client_connected")
    async def on_client_connected(transport, client):
        logger.info(f"LiveForge voice call connected: stream_key={stream_key}")

    @transport.event_handler("on_client_disconnected")
    async def on_client_disconnected(transport, client):
        logger.info(f"LiveForge voice call ended: stream_key={stream_key}")
        await runner.cancel()

    await runner.run()


@app.get("/healthz")
async def healthz() -> JSONResponse:
    return JSONResponse({"status": "ok"})


@app.websocket("/voice")
async def voice_websocket(websocket: WebSocket) -> None:
    await websocket.accept()
    try:
        stream_sid, call_sid, account_sid, custom = await read_twilio_start(websocket)
    except Exception as exc:
        logger.warning(f"rejected voice connection: {exc}")
        await websocket.close(code=1008)
        return
    stream_key = custom.get("stream_key", "")
    logger.info(
        f"twilio start stream_sid={stream_sid} call_sid={call_sid} "
        f"stream_key={stream_key} direction={custom.get('direction', '')}"
    )
    try:
        serializer = build_serializer(stream_sid, call_sid, account_sid)
        # allowed_origins=[] disables the Origin check: LiveForge's WebSocket
        # client does not send an Origin header.
        transport = FastAPIWebsocketTransport(
            websocket,
            FastAPIWebsocketParams(
                audio_in_enabled=True,
                audio_out_enabled=True,
                add_wav_header=False,
                allowed_origins=[],
                serializer=serializer,
            ),
        )
        await run_bot(transport, stream_key)
    except Exception as exc:
        logger.exception(f"voice session failed: {exc}")
        try:
            await websocket.close(code=1011)
        except RuntimeError:
            pass


def main() -> None:
    host = os.environ.get("PIPECAT_BIND", "0.0.0.0")
    port = int(os.environ.get("PIPECAT_PORT", "9200"))
    uvicorn.run(app, host=host, port=port, log_level="info")


if __name__ == "__main__":
    main()
