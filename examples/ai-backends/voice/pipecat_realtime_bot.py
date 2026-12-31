#!/usr/bin/env python3
"""Pipecat speech-to-speech bot for LiveForge's Twilio-compatible voice AI bridge.

LiveForge with ``voiceai.protocol: twilio`` connects to this server as the
Twilio side of a Media Streams session. Unlike ``pipecat_twilio_bot.py``, which
chains separate speech-to-text, LLM, and text-to-speech services, this example
uses one speech-to-speech model over a WebSocket: OpenAI Realtime or Gemini
Live. Both drive turn detection server-side, so the pipeline is only the
transport, a context aggregator pair, and the realtime service.

This file is an optional integration example. It needs the packages pinned in
``requirements-realtime.txt`` (Pipecat 1.19.x with the ``openai`` and
``google`` extras, FastAPI, uvicorn) and one provider API key; the
dependency-free ``voice_backend.py`` beep bot is the default service in the
compose stack and the one covered by the self-tests.

Environment variables:

``LIVEFORGE_BASE_URL``       LiveForge API root for the hang-up call, e.g.
                             ``http://127.0.0.1:8090`` (required)
``TWILIO_AUTH_TOKEN``        must equal LiveForge ``voiceai.twilio.auth_token``
``TWILIO_ACCOUNT_SID``       optional override; by default the ``accountSid``
                             from LiveForge's ``start`` event is used
``REALTIME_PROVIDER``        ``openai`` (default) or ``gemini``
``OPENAI_API_KEY``           required when the provider is ``openai``
``OPENAI_REALTIME_MODEL``    OpenAI Realtime model (default ``gpt-realtime-2.1``)
``GOOGLE_API_KEY``           required when the provider is ``gemini``
``GEMINI_LIVE_MODEL``        Gemini Live model (default ``models/gemini-live-1``)
``GEMINI_LIVE_VOICE``        Gemini Live voice (default ``Aoede``)
``VOICE_AGENT_INSTRUCTION``  system instruction for the model
``VOICE_AGENT_GREETING``     developer message that starts the call
``PIPECAT_BIND``             listen address (default ``0.0.0.0``)
``PIPECAT_PORT``             listen port (default ``9200``)

Run::

    pip install -r requirements-realtime.txt
    LIVEFORGE_BASE_URL=http://127.0.0.1:8090 \\
    TWILIO_AUTH_TOKEN=change-me \\
    REALTIME_PROVIDER=openai OPENAI_API_KEY=... \\
    python3 pipecat_realtime_bot.py
"""

from __future__ import annotations

import json
import os
from typing import Any, Dict, Tuple

import uvicorn
from fastapi import FastAPI, WebSocket
from fastapi.responses import JSONResponse
from loguru import logger
from pipecat.frames.frames import LLMRunFrame
from pipecat.pipeline.pipeline import Pipeline
from pipecat.pipeline.worker import PipelineParams, PipelineWorker
from pipecat.processors.aggregators.llm_context import LLMContext
from pipecat.processors.aggregators.llm_response_universal import (
    AssistantTurnStoppedMessage,
    LLMContextAggregatorPair,
    UserTurnMessageAddedMessage,
)
from pipecat.serializers.twilio import TwilioFrameSerializer
from pipecat.services.google.gemini_live.llm import GeminiLiveLLMService
from pipecat.services.openai.realtime.events import (
    AudioConfiguration,
    AudioInput,
    InputAudioNoiseReduction,
    InputAudioTranscription,
    SemanticTurnDetection,
    SessionProperties,
)
from pipecat.services.openai.realtime.llm import OpenAIRealtimeLLMService
from pipecat.transports.base_transport import BaseTransport
from pipecat.transports.websocket.fastapi import (
    FastAPIWebsocketParams,
    FastAPIWebsocketTransport,
)
from pipecat.workers.runner import WorkerRunner

app = FastAPI(title="liveforge-pipecat-realtime-bot")

PROVIDERS = ("openai", "gemini")
DEFAULT_OPENAI_REALTIME_MODEL = "gpt-realtime-2.1"
DEFAULT_GEMINI_LIVE_MODEL = "models/gemini-live-1"
DEFAULT_GEMINI_LIVE_VOICE = "Aoede"
DEFAULT_SYSTEM_INSTRUCTION = (
    "You are a friendly voice assistant on a live call. Your replies are read "
    "aloud, so keep them short and conversational. Avoid special characters, "
    "markdown, or lists."
)
DEFAULT_GREETING = "Greet the caller with a short, friendly hello."


def required_env(name: str) -> str:
    value = os.environ.get(name, "").strip()
    if not value:
        raise RuntimeError(f"missing required environment variable {name}")
    return value


def env_text(name: str, default: str) -> str:
    value = os.environ.get(name, "").strip()
    return value if value else default


def select_provider() -> str:
    provider = env_text("REALTIME_PROVIDER", "openai").lower()
    if provider not in PROVIDERS:
        raise RuntimeError(
            f"REALTIME_PROVIDER must be one of {', '.join(PROVIDERS)}, got {provider!r}"
        )
    return provider


def provider_model(provider: str) -> str:
    if provider == "gemini":
        return env_text("GEMINI_LIVE_MODEL", DEFAULT_GEMINI_LIVE_MODEL)
    return env_text("OPENAI_REALTIME_MODEL", DEFAULT_OPENAI_REALTIME_MODEL)


def validate_provider_config(provider: str) -> None:
    """Fail fast at startup when the selected provider has no API key."""
    if provider == "gemini":
        required_env("GOOGLE_API_KEY")
    else:
        required_env("OPENAI_API_KEY")


def build_realtime_service(provider: str):
    """Create the speech-to-speech service for the selected provider."""
    instruction = env_text("VOICE_AGENT_INSTRUCTION", DEFAULT_SYSTEM_INSTRUCTION)
    if provider == "gemini":
        return GeminiLiveLLMService(
            api_key=required_env("GOOGLE_API_KEY"),
            settings=GeminiLiveLLMService.Settings(
                model=provider_model(provider),
                system_instruction=instruction,
                voice=env_text("GEMINI_LIVE_VOICE", DEFAULT_GEMINI_LIVE_VOICE),
            ),
        )
    return OpenAIRealtimeLLMService(
        api_key=required_env("OPENAI_API_KEY"),
        settings=OpenAIRealtimeLLMService.Settings(
            model=provider_model(provider),
            system_instruction=instruction,
            session_properties=SessionProperties(
                audio=AudioConfiguration(
                    input=AudioInput(
                        transcription=InputAudioTranscription(),
                        turn_detection=SemanticTurnDetection(),
                        noise_reduction=InputAudioNoiseReduction(type="near_field"),
                    )
                ),
            ),
        ),
    )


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


async def run_bot(transport: BaseTransport, stream_key: str, provider: str) -> None:
    llm = build_realtime_service(provider)
    context = LLMContext()
    user_aggregator, assistant_aggregator = LLMContextAggregatorPair(context)
    pipeline = Pipeline(
        [
            transport.input(),
            user_aggregator,
            llm,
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
        logger.info(f"LiveForge voice call connected: stream_key={stream_key} provider={provider}")
        context.add_message(
            {"role": "developer", "content": env_text("VOICE_AGENT_GREETING", DEFAULT_GREETING)}
        )
        await worker.queue_frames([LLMRunFrame()])

    @transport.event_handler("on_client_disconnected")
    async def on_client_disconnected(transport, client):
        logger.info(f"LiveForge voice call ended: stream_key={stream_key}")
        await runner.cancel()

    @user_aggregator.event_handler("on_user_turn_message_added")
    async def on_user_turn_message_added(aggregator, message: UserTurnMessageAddedMessage):
        logger.info(f"Transcript user: {message.content}")

    @assistant_aggregator.event_handler("on_assistant_turn_stopped")
    async def on_assistant_turn_stopped(aggregator, message: AssistantTurnStoppedMessage):
        logger.info(f"Transcript assistant: {message.content}")

    await runner.run()


@app.get("/healthz")
async def healthz() -> JSONResponse:
    provider = select_provider()
    return JSONResponse({"status": "ok", "provider": provider, "model": provider_model(provider)})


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
        provider = select_provider()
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
        await run_bot(transport, stream_key, provider)
    except Exception as exc:
        logger.exception(f"voice session failed: {exc}")
        try:
            await websocket.close(code=1011)
        except RuntimeError:
            pass


def main() -> None:
    provider = select_provider()
    validate_provider_config(provider)
    host = os.environ.get("PIPECAT_BIND", "0.0.0.0")
    port = int(os.environ.get("PIPECAT_PORT", "9200"))
    logger.info(
        f"realtime bot listening on {host}:{port} provider={provider} model={provider_model(provider)}"
    )
    uvicorn.run(app, host=host, port=port, log_level="info")


if __name__ == "__main__":
    main()
