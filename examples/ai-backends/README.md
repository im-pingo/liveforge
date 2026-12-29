# LiveForge AI Backend Examples

Reference out-of-process backends and a local compose stack for LiveForge's AI
modules. LiveForge itself runs no model: the `analyze` module posts bounded
JSON jobs to an external HTTP backend, and the `voiceai` module bridges SIP
call audio to an external duplex WebSocket backend. This directory provides
dependency-free Python implementations of both contracts, an optional Pipecat
Twilio serializer bot, and a compose stack that wires everything together.

The stack is for local development only. `liveforge.example.yaml` disables API
bearer authentication and TLS and uses the console credentials `admin/admin`;
never expose it or the stack to a public network unchanged.

## Layout

| Path | Purpose |
| --- | --- |
| `docker-compose.yaml` | `liveforge`, `analyze-backend`, `voice-backend`, the sample `publisher`, and the optional `pipecat-bot` profile |
| `liveforge.example.yaml` | LiveForge configuration wired to the example services |
| `liveforge.Dockerfile` | Optional derivative of the stock LiveForge image with the `ffmpeg` CLI installed |
| `.env.example` | Copy to `.env`; holds optional OpenAI and Twilio settings |
| `analyze/analyze_backend.py` | `POST /analyze` analysis job backend with `mock` and `vlm` modes |
| `analyze/Dockerfile` | Image for the analysis backend |
| `publisher/Dockerfile` | Small `ffmpeg`-only image for the sample publisher |
| `voice/voice_backend.py` | Duplex voice backend speaking both `twilio` and native `liveforge` wire protocols |
| `voice/websocket_mini.py` | Standard-library WebSocket helpers used by the voice backend and its tests |
| `voice/pipecat_twilio_bot.py` | Optional Pipecat `TwilioFrameSerializer` bot |
| `voice/requirements-pipecat.txt` | Pinned packages for the Pipecat bot (`pipecat-ai==1.19.0`) |
| `voice/Dockerfile` | Image for the dependency-free voice backend |
| `voice/Dockerfile.pipecat` | Image for the Pipecat bot |
| `tests/` | Standard-library `unittest` suites for both backends |

The example images are built locally from these Dockerfiles by default. When
a `v*` tag release workflow succeeds, it also publishes
`ghcr.io/im-pingo/liveforge-analyze-backend`, `ghcr.io/im-pingo/liveforge-voice-backend`,
and `ghcr.io/im-pingo/liveforge-demo-publisher` tagged with the release version
and `latest`; select a published image with `ANALYZE_BACKEND_IMAGE`,
`VOICE_BACKEND_IMAGE`, or `PUBLISHER_IMAGE` and run `docker compose up -d --no-build`.

## Quick Start

```bash
cd examples/ai-backends
cp .env.example .env        # optional: set TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN
docker compose up -d --build
```

Building needs access to Docker Hub for `python:3.12-slim` and the Go build
image used by the repository root Dockerfile. When images cannot be built
(for example, no registry access), the compose file and example configuration
can still be validated offline with `docker compose config` and the Go tests
listed under [Testing](#testing).

Exposed ports:

| Service | Host ports | Purpose |
| --- | --- | --- |
| `liveforge` | 1935, 8554, 8080, 8443, 6000, 5060/udp, 8090, 9090 | RTMP, RTSP, HTTP streaming, WebRTC, SRT, SIP (voice AI), API + console, Prometheus metrics |
| `analyze-backend` | 9000 | `POST /analyze`, `GET /healthz` |
| `voice-backend` | 9100 | `ws://127.0.0.1:9100/voice` |
| `pipecat-bot` (profile `pipecat`) | 9200 | `ws://127.0.0.1:9200/voice`, `GET /healthz` |
| `publisher` | none | Loops `ffmpeg` testsrc2 + sine audio to `rtmp://liveforge:1935/live/demo` |

Health checks and a test stream:

```bash
curl -s http://127.0.0.1:9000/healthz
curl -s http://127.0.0.1:8090/api/v1/server/health

ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 \
  -f lavfi -i sine=frequency=440:sample_rate=48000 \
  -c:v libx264 -preset veryfast -tune zerolatency -g 50 -c:a aac \
  -f flv rtmp://127.0.0.1:1935/live/demo
```

The `publisher` service pushes the same kind of test stream to
`live/demo` automatically (`-re` paced, restarting when the RTMP connection
drops), so the stack has live input without a manual ffmpeg command. While
the stream publishes, the default `mock` analysis backend emits one `object`
event per raw-video window and one `transcript` event per audio window; the
transcript module collects them under `live/demo`. Inspect the stack through
the console (`http://127.0.0.1:8090/console` and the dedicated AI operations
workspace at `http://127.0.0.1:8090/console/ai`) or with a console session
cookie:

```bash
curl -s -c /tmp/lf.cookies -X POST http://127.0.0.1:8090/console/login \
  -d 'username=admin&password=admin&redirect=/console/ai'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/analyze/status
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/transcripts/live/demo
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/aigc/status
```

## Analysis Backend

`analyze/analyze_backend.py` implements the `analyze` job contract:

- `POST /analyze` accepts a bounded analysis job (`application/json`) and
  returns `{"events": [...]}`. The VLM mode also returns a `gen_ai` block
  (`operation`, `provider`, `request_model`, `response_model`, `input_tokens`,
  `output_tokens`) that feeds the opt-in OpenTelemetry GenAI metrics when
  `metrics.otel_genai: true`.
- `GET /healthz` returns `{"status":"ok","mode":...,"model":...}`.
- Malformed jobs return `400`, an oversized body returns `413`, a missing
  `Content-Length` returns `411`, a VLM job without JPEG frames returns `422`,
  upstream failures return `502`, and upstream timeouts return `504`.

Modes:

- `mock` (default) derives deterministic events from the job metadata and
  payloads: raw video becomes an `object` event (`person`), JPEG frames become
  a `label` event (`image window`), and audio becomes a `transcript` event.
  `PCM_S16LE` audio adds an `rms_dbfs` value to `data`. No model or network
  call is made.
- `vlm` sends JPEG frames (`format: jpeg`) to an OpenAI-compatible
  `/chat/completions` endpoint as `image_url` data URLs, evenly subsampled to
  `OPENAI_MAX_IMAGES`, and turns the reply into bounded events (JSON object,
  JSON list, or a plain-text fallback label). It requires a backend or session
  with JPEG video frames; configure the `vlm` backend in
  `liveforge.example.yaml` (`format: jpeg`, `sampling: fps:1`) or start a
  session with those overrides.

Environment variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `ANALYZE_MODE` | `mock` | `mock` or `vlm` |
| `ANALYZE_BIND` | `0.0.0.0` | Listen address |
| `ANALYZE_PORT` | `9000` | Listen port |
| `ANALYZE_MAX_BODY_BYTES` | `16777216` | Maximum request body size |
| `OPENAI_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible API root |
| `OPENAI_API_KEY` | empty | Bearer token for the upstream API; never logged (logs report `key=set` or `key=unset`) |
| `OPENAI_MODEL` | `gpt-4o-mini` | Request model name |
| `OPENAI_TIMEOUT` | `20` | Upstream timeout in seconds |
| `OPENAI_MAX_IMAGES` | `4` | Maximum JPEG frames sent per job |
| `OPENAI_MAX_TOKENS` | `256` | `max_tokens` sent upstream |
| `ANALYZE_PROMPT` | built-in prompt | Overrides the built-in VLM prompt |

Switch the compose stack to VLM mode by editing `.env`:

```dotenv
ANALYZE_MODE=vlm
OPENAI_BASE_URL=https://api.openai.com/v1
OPENAI_API_KEY=sk-...
OPENAI_MODEL=gpt-4o-mini
```

and recreating the service with `docker compose up -d --build analyze-backend`.

### JPEG Frames And FFmpeg

The stock LiveForge image ships the FFmpeg shared libraries for optional audio
transcoding but no `ffmpeg` binary. The default `mock` backend works on raw
encoded frames and needs no `ffmpeg`; JPEG analysis frames (`vlm` mode) and
snapshot capture spawn `ffmpeg_path`, so build the derivative image that
installs the `ffmpeg` CLI:

```bash
docker compose build liveforge
docker build -f liveforge.Dockerfile -t liveforge:ffmpeg-local .
LIVEFORGE_IMAGE=liveforge:ffmpeg-local docker compose up -d
```

`liveforge.example.yaml` enables capture and defines the named `vlm` backend
plus `analyze.triggers` (`events: [alarm, moderation]`, `backend: vlm`), so
alarm and moderation events start bounded VLM sessions once the derivative
image is in use and the analyze backend runs in `vlm` mode. The moderation
rule matches events with `type: moderation` and label `nsfw`; the built-in VLM
prompt asks the model to emit that event for unsafe content. The default
backend keeps using raw frames.

## Voice Backend

`voice/voice_backend.py` accepts one WebSocket connection per call at
`ws://.../voice` and auto-detects the wire protocol from the first message:

- `twilio`: Twilio Media Streams JSON at 8 kHz μ-law. LiveForge connects as
  the Twilio side and first sends `connected` and `start` events; the backend
  sends `media` events (base64 μ-law, 160-byte 20 ms chunks), `mark`, and
  `clear` events.
- `liveforge`: the native protocol. The first message is a JSON `start` with
  `sample_rate` 8000, 16000, or 24000; audio is binary PCM16 little-endian
  20 ms chunks in both directions, with JSON control messages (`clear`,
  `mark`, `dtmf`, `speech_start`, `speech_end`, `stop`).

The demo bot is deliberately simple and logs every protocol message so it
doubles as a wire trace: it plays a greeting tone and requests a `mark` on
call start, watches caller audio energy, and when the caller speaks for
`VOICE_TRIGGER_FRAMES` consecutive 20 ms frames above `VOICE_THRESHOLD_DB` it
sends `clear` (barge-in), plays a beep, and requests a `mark` receipt. A
`dtmf` message plays a short beep; `stop` ends the session.

| Variable | Default | Meaning |
| --- | --- | --- |
| `VOICE_BIND` | `0.0.0.0` | Listen address |
| `VOICE_PORT` | `9100` | Listen port |
| `VOICE_THRESHOLD_DB` | `-30` | Speech energy threshold in dBFS (-90 to 0) |
| `VOICE_TRIGGER_FRAMES` | `3` | Consecutive loud 20 ms frames that trigger barge-in |
| `VOICE_COOLDOWN_MS` | `1500` | Minimum milliseconds between triggers |
| `VOICE_GREETING_HZ` | `440` | Greeting tone frequency |
| `VOICE_GREETING_MS` | `300` | Greeting tone duration |
| `VOICE_BEEP_HZ` | `660` | Response beep frequency |
| `VOICE_BEEP_MS` | `200` | Response beep duration |

`liveforge.example.yaml` sets `voiceai.protocol: twilio` to match the Twilio
serializer examples. To use the native protocol instead, set
`voiceai.protocol: liveforge` (and optionally `sample_rate: 16000` or `24000`);
the endpoint stays `ws://voice-backend:9100/voice`.

### Twilio Hang-Up Endpoint

With `voiceai.protocol: twilio`, LiveForge also serves the Twilio-compatible
call hang-up endpoint
`POST /2010-04-01/Accounts/{account_sid}/Calls/{call_sid}` when
`voiceai.twilio.auth_token` is set. Basic auth uses `account_sid` as the
username and `auth_token` as the password. The example configuration expands
`${TWILIO_ACCOUNT_SID}` and `${TWILIO_AUTH_TOKEN}` from `.env`; leave both
empty to disable the endpoint (it returns 404 and the `start` event advertises
a placeholder account SID).

### Pipecat Bot

`voice/pipecat_twilio_bot.py` is an optional Pipecat integration built on
`TwilioFrameSerializer`. It requires the packages in
`voice/requirements-pipecat.txt` and provider API keys, so it runs under the
`pipecat` compose profile:

```bash
# .env: set DEEPGRAM_API_KEY, GOOGLE_API_KEY, CARTESIA_API_KEY,
#      TWILIO_ACCOUNT_SID, and TWILIO_AUTH_TOKEN (matching voiceai.twilio)
docker compose --profile pipecat up -d --build pipecat-bot
```

Then point `voiceai.endpoint` at `ws://pipecat-bot:9200/voice` and recreate
`liveforge`. `LIVEFORGE_BASE_URL=http://liveforge:8090` makes the serializer's
automatic hang-up REST call target LiveForge's compatibility endpoint instead
of Twilio. The transport disables the `Origin` check (`allowed_origins=[]`)
because LiveForge's WebSocket client sends no `Origin` header. The dependency
free `voice_backend.py` is the default service and the one covered by the
self-tests; `pipecat_twilio_bot.py` is syntax-checked by `py_compile` only.

## Example Configuration

`liveforge.example.yaml` enables the modules this stack exercises:

- `metrics.otel_genai: true` records OpenTelemetry GenAI histograms from
  backend responses that include a `gen_ai` block.
- `analyze` in `jobs` mode with a raw-frame default backend, a named `vlm`
  backend (`fps:1`, `jpeg`, video only, 5s interval), and `triggers` for
  `alarm` and `moderation` events.
- `moderation` with one rule (`type: moderation`, label `nsfw`, `min_score:
  0.6`, `action: event`).
- `transcript` built from analysis events, `capture`, and `aigc` labeling
  (`implicit_sei` and `publish_params`).
- `voiceai` in `twilio` mode with VAD, barge-in, and the AIGC notice text.
- `quota` for the `demo` tenant over `live/*` and `privacy` redaction and
  consent defaults.
- `sip` with the gateway enabled for inbound voice AI calls.

See the module recipes for the full field reference.

## Testing

From the repository root:

```bash
python3 -m unittest discover -s examples/ai-backends/tests -v
python3 -m py_compile examples/ai-backends/analyze/analyze_backend.py \
  examples/ai-backends/voice/websocket_mini.py \
  examples/ai-backends/voice/voice_backend.py \
  examples/ai-backends/voice/pipecat_twilio_bot.py
go test ./config -run TestAIExample -count=1
docker compose -f examples/ai-backends/docker-compose.yaml config --quiet
docker compose -f examples/ai-backends/docker-compose.yaml --profile pipecat config --quiet
```

The Python suites use only the standard library and loopback sockets (Python
3.10+). They cover the analysis mock mode, the VLM mode against a local fake
OpenAI-compatible upstream (auth header, model, sampled image data URLs, event
parsing, and `gen_ai` usage), HTTP error mapping (`400`, `411`, `413`, `422`,
`502`, `504`), the G.711 μ-law codec, both voice wire protocols over a real
WebSocket server (greeting, barge-in `clear` and beep, DTMF, cooldown,
`mark` receipts, `stop`), and CLI smoke tests for both entrypoints. The Go
test loads `liveforge.example.yaml` through `config.Load`, checks the module
settings, and verifies that the compose build contexts, ports, environment,
health-check dependencies, and endpoint host names match the example
configuration.

## Security Notes

- Local development only: set `api.auth.bearer_token` or named tokens and
  enable TLS, and change the console credentials, before exposing the API.
- Never commit a filled `.env`; `.gitignore` excludes it.
- The analyze backend accepts unauthenticated `POST /analyze` requests. Keep
  it on a private network or behind an authenticating reverse proxy.
- `OPENAI_API_KEY` is sent only to `OPENAI_BASE_URL` and is never logged.
- Jobs and voice streams carry media over plain HTTP/WebSocket in this local
  stack; use TLS (`https://`, `wss://`) and backend `headers` for credentials
  in production.
