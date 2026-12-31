# Voice Agent In Five Minutes

A speech-to-speech voice agent answers a SIP call within minutes using the published LiveForge images and the example Compose stack. The `sipgateway` module accepts the call and publishes its audio into a stream, the `voiceai` bridge streams that audio to a Pipecat realtime bot (`examples/ai-backends/voice/pipecat_realtime_bot.py`) over the Twilio-compatible WebSocket protocol, and the bot connects the socket to one realtime model: OpenAI Realtime or Gemini Live. No model runs in LiveForge.

The stack is for local development only: `liveforge.example.yaml` disables API bearer authentication and TLS and uses the console credentials `admin/admin`. Never expose it or the stack to a public network unchanged.

## Prerequisites

- Docker Engine or Docker Desktop with Compose v2 (`docker compose version`).
- One provider API key: `OPENAI_API_KEY` for `REALTIME_PROVIDER=openai` (default model `gpt-realtime-2.1`), or `GOOGLE_API_KEY` for `REALTIME_PROVIDER=gemini` (default model `models/gemini-live-1`, voice `Aoede`).
- A released version tag, for example `vX.Y.Z`, whose GHCR images exist: `ghcr.io/im-pingo/liveforge`, `liveforge-analyze-backend`, `liveforge-asr-backend`, `liveforge-voice-backend`, `liveforge-chat-bot`, `liveforge-demo-publisher`, and `liveforge-realtime-bot`. Pin the version rather than `latest`. The GHCR packages must be public for anonymous pulls; if they are private, run `docker login ghcr.io` first with a token that can read packages.

## 1. Configure `.env`

From `examples/ai-backends/`, copy `.env.example` to `.env` and append the image pins and provider settings:

```bash
cd examples/ai-backends
cp .env.example .env
cat >> .env <<'EOF'

LIVEFORGE_IMAGE=ghcr.io/im-pingo/liveforge:vX.Y.Z
ANALYZE_BACKEND_IMAGE=ghcr.io/im-pingo/liveforge-analyze-backend:vX.Y.Z
ASR_BACKEND_IMAGE=ghcr.io/im-pingo/liveforge-asr-backend:vX.Y.Z
VOICE_BACKEND_IMAGE=ghcr.io/im-pingo/liveforge-voice-backend:vX.Y.Z
CHAT_BOT_IMAGE=ghcr.io/im-pingo/liveforge-chat-bot:vX.Y.Z
PUBLISHER_IMAGE=ghcr.io/im-pingo/liveforge-demo-publisher:vX.Y.Z
REALTIME_BOT_IMAGE=ghcr.io/im-pingo/liveforge-realtime-bot:vX.Y.Z

REALTIME_PROVIDER=openai
OPENAI_API_KEY=sk-replace-me
EOF
```

For Gemini Live, set `REALTIME_PROVIDER=gemini` and `GOOGLE_API_KEY=...` instead of the two OpenAI lines; `GEMINI_LIVE_MODEL` and `GEMINI_LIVE_VOICE` override the model and voice.

`.env.example` already sets `TWILIO_ACCOUNT_SID=AC00000000000000000000000000000000` and `TWILIO_AUTH_TOKEN=change-me-voice-token`. These are placeholders, not Twilio credentials: LiveForge and the bot use them only to authenticate the Twilio-compatible hang-up endpoint (`voiceai.twilio`), and the token must be 8 to 256 characters without whitespace. Both services read the values from `.env`; keep them in sync if you change the token.

`.env` is git-ignored; never commit it.

## 2. Point The Voice Bridge At The Realtime Bot

The example configuration bridges calls to the dependency-free beep bot at `ws://voice-backend:9100/voice`. Switch `voiceai.endpoint` to the realtime bot and keep a backup of the file:

```bash
sed -i.bak 's|ws://voice-backend:9100/voice|ws://realtime-bot:9200/voice|' liveforge.example.yaml
```

`sed -i.bak` works with both GNU and BSD sed; you can also edit the `voiceai.endpoint` line by hand. Restore the original later with `mv liveforge.example.yaml.bak liveforge.example.yaml`.

## 3. Start The Stack

```bash
docker compose --profile realtime up -d --no-build
```

`--no-build` uses the pinned images and pulls any that are missing. The default services (`liveforge`, `analyze-backend`, `asr-backend`, `voice-backend`, `chat-bot`, `publisher`) run with mock backends and need no key; the `realtime` profile adds `realtime-bot`. `liveforge` starts after the backend health checks pass.

## 4. Check The Bot

```bash
curl -s http://127.0.0.1:9202/healthz
# {"status":"ok","provider":"openai","model":"gpt-realtime-2.1"}
curl -s http://127.0.0.1:8090/api/v1/server/health
docker compose logs realtime-bot
```

The bot validates `REALTIME_PROVIDER` and its API key at startup: a misspelled provider logs `REALTIME_PROVIDER must be one of openai, gemini`, and a missing key stops the container with `missing required environment variable OPENAI_API_KEY` (or `GOOGLE_API_KEY`). The startup line `realtime bot listening on 0.0.0.0:9200 provider=... model=...` confirms the listener.

## 5. Call The Agent

### Without A Phone: SIP Lab Session

The SIP lab creates a real inbound SIP call from an in-process fake device and publishes generated PCMA audio, so the gateway, the bridge, the bot, and the media path run exactly as they do for a phone:

```bash
curl -s -X POST -H 'Content-Type: application/json' \
  -d '{"mode":"publish","device_id":"sip-lab-device","stream_key":"sip/lab","codec":"PCMA"}' \
  http://127.0.0.1:8090/api/v1/sipgateway/lab/sessions
```

The gateway publishes stream `sip/lab`; `voiceai.stream_pattern: "*"` matches it and the bridge opens `ws://realtime-bot:9200/voice`. Check the bridge and the bot:

```bash
curl -s http://127.0.0.1:8090/api/v1/voiceai/calls
curl -s http://127.0.0.1:8090/api/v1/voiceai/status
docker compose logs -f realtime-bot
```

- `GET /api/v1/voiceai/calls` lists an active bridge for `sip/lab` with `direction: inbound`, a `call_id`, and a `frames_sent` counter that grows while the call is up.
- `GET /api/v1/voiceai/status` shows `active_calls: 1` and `playback_frames` growing as the greeting and replies are queued into the call.
- The bot log shows `twilio start ... stream_key=sip/lab direction=inbound`, then `LiveForge voice call connected: stream_key=sip/lab provider=openai`, and `Transcript assistant: ...` for the spoken greeting.

Stop the lab session with the `id` from the POST response:

```bash
curl -s -X DELETE http://127.0.0.1:8090/api/v1/sipgateway/lab/sessions/<id>
```

### Place A Real Call

From a SIP softphone, dial the LiveForge host directly as `sip:agent@<host>:5060`. Any extension works: the user part becomes the stream key `sip/<extension>`, and `voiceai.stream_pattern: "*"` matches every key. The example SIP listener is `:5060` over UDP and TCP, digest authentication is off, and the gateway negotiates PCMA or PCMU, so a softphone configured for direct IP dialing without registration connects.

The phone must reach the address the gateway puts in its SDP answer and the RTP ports it allocates from `sip.gateway.rtp_port_range` (`30000-30100/udp`). The gateway advertises the address derived from `sip.listen`, or the egress address when `sip.listen` is wildcarded (`:5060`). The Compose file publishes `5060/udp` for LiveForge but not the RTP range, and on Docker Desktop the container address is not reachable from the host, so a softphone outside the stack cannot complete the media path. For a real call, run the stack on a Linux host with the softphone on the same host (the container address and UDP range are routable there), or run LiveForge as a native binary on a host the phone can reach.

## 6. Adjust The Agent

Set these in `.env`, then recreate the bot with `docker compose --profile realtime up -d realtime-bot`:

| Variable | Default | Meaning |
| --- | --- | --- |
| `REALTIME_PROVIDER` | `openai` | `openai` (OpenAI Realtime) or `gemini` (Gemini Live) |
| `OPENAI_API_KEY` | empty | Required when `REALTIME_PROVIDER=openai` |
| `OPENAI_REALTIME_MODEL` | `gpt-realtime-2.1` | OpenAI Realtime model |
| `GOOGLE_API_KEY` | empty | Required when `REALTIME_PROVIDER=gemini` |
| `GEMINI_LIVE_MODEL` | `models/gemini-live-1` | Gemini Live model |
| `GEMINI_LIVE_VOICE` | `Aoede` | Gemini Live voice |
| `VOICE_AGENT_INSTRUCTION` | built-in | System instruction; the default asks for short spoken replies without markdown |
| `VOICE_AGENT_GREETING` | `Greet the caller with a short, friendly hello.` | Developer message that starts each call |

The bot sends the greeting as the first turn once the call connects. After that the realtime model detects turns itself (OpenAI semantic turn detection or Gemini Live server-side turn detection) and the pipeline carries only audio, so there is no separate STT, LLM, or TTS service.

## Other Voice Paths

- **Default beep bot** — without switching `voiceai.endpoint` (or after restoring `liveforge.example.yaml`), calls go to the dependency-free `voice-backend`, which plays tones and logs every protocol message. It needs no key.
- **Pipecat STT/LLM/TTS chain** — the `pipecat` profile runs `pipecat_twilio_bot.py` (Deepgram STT, an LLM, Cartesia TTS). Set `DEEPGRAM_API_KEY`, `GOOGLE_API_KEY`, and `CARTESIA_API_KEY`, point `voiceai.endpoint` at `ws://pipecat-bot:9200/voice`, and start `docker compose --profile pipecat up -d --no-build pipecat-bot`.
- **Deepgram ASR** — the named `asr` analyze backend can use Deepgram instead of Whisper: set `ASR_MODE=deepgram` and `DEEPGRAM_API_KEY` (optionally `DEEPGRAM_MODEL` and `DEEPGRAM_LANGUAGE`) and recreate `asr-backend`. Its transcript events feed the transcript module and HLS subtitles.
- **ElevenLabs dubbing** — the `multilingual` profile's dub backend can use ElevenLabs: set `DUB_MODE=elevenlabs` and `ELEVENLABS_API_KEY` (optionally `ELEVENLABS_MODEL_ID`, `ELEVENLABS_VOICE_ID`, or `DUB_VOICE` as the voice ID) and start `docker compose --profile multilingual up -d --no-build`.

See [reference AI backend examples](ai-backend-examples.md) for the environment tables of every backend.

## Troubleshooting

- **`realtime-bot` exits at startup** — `missing required environment variable OPENAI_API_KEY` (or `GOOGLE_API_KEY`) means the selected provider's key is empty, and `REALTIME_PROVIDER must be one of openai, gemini` means the value is misspelled. `docker compose --profile realtime config | grep -E 'REALTIME_PROVIDER|API_KEY'` shows the resolved values; make sure `.env` is in `examples/ai-backends/` next to the compose file.
- **No bridge appears in `GET /api/v1/voiceai/calls`** — the bridge starts only for a publishing inbound call whose stream key matches `voiceai.stream_pattern` (`*` here). Check `GET /api/v1/voiceai/status` `last_error` and `docker compose logs liveforge`. If you edited `liveforge.example.yaml` after the container started, recreate it with `docker compose --profile realtime up -d --force-recreate liveforge`.
- **The bot's hang-up call returns 401** — `TWILIO_AUTH_TOKEN` must equal `voiceai.twilio.auth_token`; both expand from the same `.env` value here, and the token must be 8 to 256 characters without whitespace.
- **The bot connects and greets, but a phone hears nothing** — the phone cannot reach the gateway's advertised SDP address or UDP ports 30000-30100; see [Place A Real Call](#place-a-real-call).
- **`docker compose up --no-build` cannot find an image** — the pinned tag does not exist in GHCR or the package is private. Run `docker login ghcr.io` or fix the version in `.env`. To build all images locally from the checkout instead, remove the `*_IMAGE` lines and run `docker compose --profile realtime up -d --build`.

## Clean Up

```bash
docker compose --profile realtime down
mv liveforge.example.yaml.bak liveforge.example.yaml
```

Add `-v` to `docker compose down` to remove the `liveforge-data` volume. Stopping the stack also ends any running SIP lab session.

## Security Notes

- Local development only: change the console credentials, enable API authentication and TLS, and keep `:5060` and the RTP range on a private network before exposing the stack.
- The placeholder Twilio account SID and token in `.env.example` are not Twilio credentials; they only authenticate LiveForge's Twilio-compatible hang-up endpoint.
- Provider keys stay in `.env` and are passed only to the bot container. Never commit `.env`.
- Calls are transcribed and answered by the configured provider, and the bridge forwards the AIGC notice text (`voiceai.aigc_notice`) in the Twilio `start` event; see [AIGC labeling](aigc-labeling.md).

## Verification

From the repository root:

```bash
go test ./config -run 'TestAIExample|TestReleaseWorkflowSignsAndPublishesSBOMs' -count=1
python3 -m py_compile examples/ai-backends/voice/pipecat_realtime_bot.py
docker compose -f examples/ai-backends/docker-compose.yaml --profile realtime config --quiet
```

`pipecat_realtime_bot.py` depends on Pipecat and the provider SDKs, so it is syntax-checked (`py_compile`) only, like the other Pipecat bot. The Go tests check the compose service definition, the example configuration, and the published `ghcr.io/im-pingo/liveforge-realtime-bot` image.

Related recipes: [voice AI bridge](voice-ai-bridge.md), [reference AI backend examples](ai-backend-examples.md), [SIP gateway management](sipgateway-management.md), [SIP and GB28181 protocol test lab](protocol-test-lab.md), [AIGC labeling](aigc-labeling.md), [local Docker Compose](docker-local.md).
