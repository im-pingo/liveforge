# LiveForge AI Backend Examples

Reference out-of-process backends and a local compose stack for LiveForge's AI
modules. LiveForge itself runs no model: the `analyze` module posts bounded
JSON jobs to an external HTTP backend, and the `voiceai` module bridges SIP
call audio to an external duplex WebSocket backend. This directory provides
dependency-free Python implementations of both contracts, a Whisper-compatible
speech recognition backend, a text-to-speech dubbing backend with a
companion-stream publisher, a chat bot and moderation backend for viewer
chat, a vertical reframe CLI for capture and highlight clips, a transcript
summarizer CLI for the transcript insight API, a subtitle translator CLI for
translated HLS subtitle tracks, an AI participant avatar publisher CLI, a
multi-source layout compositor CLI for grid, stacked, picture-in-picture,
and timed-switch feeds, a danmaku bridge CLI for neutral JSON Lines feeds,
optional
Pipecat Twilio serializer bots (a separate STT/LLM/TTS chain and a single
speech-to-speech realtime model), and a compose stack that wires everything
together.

The stack is for local development only. `liveforge.example.yaml` disables API
bearer authentication and TLS and uses the console credentials `admin/admin`;
never expose it or the stack to a public network unchanged.

## Layout

| Path | Purpose |
| --- | --- |
| `docker-compose.yaml` | `liveforge`, `analyze-backend`, `asr-backend`, `voice-backend`, `chat-bot`, the sample `publisher`, the optional `multilingual` profile (`dub-backend`, `dub-publisher`), and the optional `pipecat-bot` and `realtime-bot` profiles |
| `liveforge.example.yaml` | LiveForge configuration wired to the example services |
| `liveforge.Dockerfile` | Optional derivative of the stock LiveForge image with the `ffmpeg` CLI installed |
| `.env.example` | Copy to `.env`; holds optional OpenAI, Whisper, Deepgram, TTS, ElevenLabs, realtime provider, Twilio, and chat bot settings |
| `analyze/analyze_backend.py` | `POST /analyze` analysis job backend with `mock` and `vlm` modes |
| `analyze/Dockerfile` | Image for the analysis backend |
| `asr/asr_backend.py` | `POST /analyze` speech recognition backend with `mock`, `whisper`, and `deepgram` modes |
| `asr/Dockerfile` | Image for the ASR backend |
| `chatbot/chat_bot.py` | `POST /webhook` reply bot and `POST /moderate` classifier with `mock` and `openai` modes |
| `chatbot/Dockerfile` | Image for the chat bot backend |
| `dub/dub_backend.py` | `POST /dub` text-to-speech backend with `mock`, `openai`, and `elevenlabs` modes |
| `dub/dub_publisher.py` | Companion-stream publisher that dubs transcript segments onto `<stream>@dub-<language>` |
| `dub/Dockerfile` | Image for the dubbing backend |
| `dub/Dockerfile.publisher` | Image for the dubbing publisher (Python plus `ffmpeg`) |
| `reframe/reframe_backend.py` | Vertical reframe CLI for capture and highlight clips (external `ffmpeg` and `ffprobe`) |
| `reframe/Dockerfile` | Image for the reframe CLI |
| `summarize/summarize_backend.py` | Transcript summarizer CLI that stores a summary and chapter outline through the insight API |
| `summarize/Dockerfile` | Image for the transcript summarizer CLI |
| `translate/translate_subtitles.py` | Subtitle translator CLI that turns new transcript segments into translated HLS subtitle cues |
| `translate/Dockerfile` | Image for the subtitle translator CLI |
| `avatar/avatar_publisher.py` | AI participant publisher CLI that synthesizes script lines with the dub backend and publishes them over WHIP or RTMP |
| `avatar/Dockerfile` | Image for the AI participant publisher (Python plus `ffmpeg`) |
| `layout/layout_compositor.py` | Multi-source layout compositor CLI (grid, hstack, vstack, pip, switch) over WHIP or RTMP with external `ffmpeg` |
| `layout/Dockerfile` | Image for the layout compositor (Python plus `ffmpeg`) |
| `danmaku/danmaku_bridge.py` | Danmaku bridge CLI that posts a neutral JSON Lines feed into viewer chat through the chat API |
| `danmaku/Dockerfile` | Image for the danmaku bridge CLI |
| `publisher/Dockerfile` | Small `ffmpeg`-only image for the sample publisher |
| `voice/voice_backend.py` | Duplex voice backend speaking both `twilio` and native `liveforge` wire protocols |
| `voice/websocket_mini.py` | Standard-library WebSocket helpers used by the voice backend and its tests |
| `voice/pipecat_twilio_bot.py` | Optional Pipecat `TwilioFrameSerializer` bot (Deepgram STT + LLM + Cartesia TTS) |
| `voice/requirements-pipecat.txt` | Pinned packages for the Pipecat bot (`pipecat-ai==1.19.0`) |
| `voice/pipecat_realtime_bot.py` | Optional Pipecat speech-to-speech bot (OpenAI Realtime or Gemini Live) |
| `voice/requirements-realtime.txt` | Pinned packages for the realtime bot (`pipecat-ai[google,openai,websocket]==1.19.0`) |
| `voice/Dockerfile` | Image for the dependency-free voice backend |
| `voice/Dockerfile.pipecat` | Image for the Pipecat bot |
| `voice/Dockerfile.realtime` | Image for the Pipecat realtime bot |
| `tests/` | Standard-library `unittest` suites for all backends and the CLIs |

The example images are built locally from these Dockerfiles by default. When
a `v*` tag release workflow succeeds, it also publishes
`ghcr.io/im-pingo/liveforge-analyze-backend`, `ghcr.io/im-pingo/liveforge-asr-backend`,
`ghcr.io/im-pingo/liveforge-dub-backend`, `ghcr.io/im-pingo/liveforge-dub-publisher`,
`ghcr.io/im-pingo/liveforge-voice-backend`, `ghcr.io/im-pingo/liveforge-demo-publisher`,
`ghcr.io/im-pingo/liveforge-chat-bot`, and `ghcr.io/im-pingo/liveforge-realtime-bot`
tagged with the release version and
`latest`; select a published image with `ANALYZE_BACKEND_IMAGE`,
`ASR_BACKEND_IMAGE`, `DUB_BACKEND_IMAGE`, `DUB_PUBLISHER_IMAGE`,
`VOICE_BACKEND_IMAGE`, `PUBLISHER_IMAGE`, `CHAT_BOT_IMAGE`, or
`REALTIME_BOT_IMAGE` and run
`docker compose up -d --no-build`. Pin a release version rather than `latest`
outside local trials. The [voice agent quickstart](../../docs/recipes/voice-agent-quickstart.md)
walks through a published-image voice agent in about five minutes.

## Quick Start

```bash
cd examples/ai-backends
cp .env.example .env        # optional: set provider keys and Twilio credentials
docker compose up -d --build
# Optional multilingual dubbing stack (dub-backend + dub-publisher):
docker compose --profile multilingual up -d --build
```

The default stack runs the mock analyze and mock ASR backends, so the
transcript store, HLS subtitles, highlight clips, and transcript search work
without any API key. The `multilingual` profile adds the dubbing backend and
publisher, which turn transcript segments into a companion audio stream.

Building needs access to Docker Hub for `python:3.12-slim` and the Go build
image used by the repository root Dockerfile. When images cannot be built
(for example, no registry access), the compose file and example configuration
can still be validated offline with `docker compose config` and the Go tests
listed under [Testing](#testing).

Exposed ports:

| Service | Host ports | Purpose |
| --- | --- | --- |
| `liveforge` | 1935, 8554, 8080, 8443, 6000, 5060/udp, 8090, 9090, 8070 | RTMP, RTSP, HTTP streaming, WebRTC, SRT, SIP (voice AI), API + console, Prometheus metrics, DVR playback |
| `analyze-backend` | 9000 | `POST /analyze`, `GET /healthz` |
| `asr-backend` | 9201 | `POST /analyze`, `GET /healthz` |
| `voice-backend` | 9100 | `ws://127.0.0.1:9100/voice` |
| `chat-bot` | 9400 | `POST /webhook`, `POST /moderate`, `GET /healthz` |
| `dub-backend` (profile `multilingual`) | 9300 | `POST /dub`, `GET /healthz` |
| `dub-publisher` (profile `multilingual`) | none | Publishes `rtmp://liveforge:1935/live/demo@dub-ja` |
| `pipecat-bot` (profile `pipecat`) | 9200 | `ws://127.0.0.1:9200/voice`, `GET /healthz` |
| `realtime-bot` (profile `realtime`) | 9202 | `ws://127.0.0.1:9202/voice`, `GET /healthz` |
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
named `asr` backend sends pcm16k audio windows to the mock ASR backend, which
emits `transcript` events as well. The transcript module collects them under
`live/demo`, the subtitle bridge serves them as a WebVTT HLS subtitle track,
and the highlight module turns matching analysis events into rewind clips cut
from the DVR segments. Inspect the stack through the console
(`http://127.0.0.1:8090/console` and the dedicated AI operations workspace at
`http://127.0.0.1:8090/console/ai`) or with a console session cookie:

```bash
curl -s -c /tmp/lf.cookies -X POST http://127.0.0.1:8090/console/login \
  -d 'username=admin&password=admin&redirect=/console/ai'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/analyze/status
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/transcripts/live/demo
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/transcripts/search?q=window'
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/transcripts/live/demo?format=srt'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/highlights
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/highlights/status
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

## ASR Backend

`asr/asr_backend.py` implements the same `analyze` job contract for
audio-only `pcm16k` jobs and returns `transcript` events:

- `POST /analyze` accepts a bounded analysis job and returns
  `{"events": [...]}`. Each event has `type: "transcript"` and a `data`
  object with `language`, optional `speaker` and `segment_id`, and `final`
  (the transcript module ignores non-final events).
- `GET /healthz` returns `{"status":"ok","mode":...,"model":...}`.
- Malformed jobs return `400`, an oversized body returns `413`, a missing
  `Content-Length` returns `411`, a job that is not an audio-only `pcm16k`
  window returns `422`, upstream failures return `502`, and upstream
  timeouts return `504`.

Modes:

- `mock` (default) derives deterministic transcript events from the job
  metadata. No model or network call is made.
- `whisper` wraps the decoded PCM frames in a WAV container and posts it as
  `multipart/form-data` to an OpenAI-compatible `/audio/transcriptions`
  endpoint (Whisper, or a local whisper.cpp or faster-whisper server that
  speaks the same API), then turns the verbose JSON segments into bounded
  transcript events whose offsets are relative to the job window.
- `deepgram` posts the WAV container to Deepgram's pre-recorded
  `POST /v1/listen` endpoint (`model`, `smart_format=true`, `punctuate=true`,
  `utterances=true`, optional `language`) with `Authorization: Token <key>`
  and `Content-Type: audio/wav`. Utterances become transcript events with
  offsets relative to the job window; when a reply has no utterances, the
  first channel alternative's transcript is used and its word timings bound
  the event when present. `results.channels[0].detected_language` sets the
  event language, falling back to `DEEPGRAM_LANGUAGE`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ASR_MODE` | `mock` | `mock`, `whisper`, or `deepgram` |
| `ASR_BIND` | `0.0.0.0` | Listen address |
| `ASR_PORT` | `9200` | Listen port (the compose service uses `9201`) |
| `ASR_MAX_BODY_BYTES` | `16777216` | Maximum request body size |
| `WHISPER_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible API root |
| `WHISPER_API_KEY` | empty | Bearer token for the upstream API; never logged |
| `WHISPER_MODEL` | `whisper-1` | Request model name |
| `WHISPER_LANGUAGE` | empty | Optional language hint, for example `en` or `ja` |
| `WHISPER_PROMPT` | empty | Optional decoding prompt for names and domain words |
| `WHISPER_TIMEOUT` | `60` | Upstream timeout in seconds |
| `DEEPGRAM_BASE_URL` | `https://api.deepgram.com` | Deepgram API root |
| `DEEPGRAM_API_KEY` | empty | Deepgram API key sent as `Authorization: Token`; never logged |
| `DEEPGRAM_MODEL` | `nova-3` | Request model name |
| `DEEPGRAM_LANGUAGE` | empty | Optional language hint, for example `en` or `multi` |
| `DEEPGRAM_TIMEOUT` | `60` | Upstream timeout in seconds |

The example configuration defines the named `asr` backend
(`video: false`, `audio: true`, `audio_format: pcm16k`, `vad: true`,
`endpoint: http://asr-backend:9201/analyze`) and `transcript` with
`from_analysis: true`, so transcript events fill the transcript store and the
HLS subtitle bridge without extra wiring. The compose service listens on
9201 because the optional `pipecat-bot` publishes host port 9200. Switch to
Whisper by editing `.env`:

```dotenv
ASR_MODE=whisper
WHISPER_BASE_URL=https://api.openai.com/v1
WHISPER_API_KEY=sk-...
WHISPER_MODEL=whisper-1
WHISPER_LANGUAGE=en
```

and recreating the service with `docker compose up -d --build asr-backend`.
The compose file passes `DEEPGRAM_BASE_URL`, `DEEPGRAM_API_KEY`,
`DEEPGRAM_MODEL`, and `DEEPGRAM_LANGUAGE` through for `ASR_MODE=deepgram`.

## Chat Bot And Moderation Backend

`chatbot/chat_bot.py` implements the two out-of-process chat contracts with
only the Python standard library:

- `POST /webhook` receives LiveForge `on_chat_message` webhook payloads
  (`notify.http.endpoints`). When `CHATBOT_WEBHOOK_SECRET` is set it requires
  an `X-Signature` header holding the hex HMAC-SHA256 of the raw body and
  rejects missing or mismatched signatures with `401`. Other events and
  `bot`/`system` messages are ignored so the bot cannot reply to itself. The
  reply is posted through `POST /api/v1/chat/streams/{stream_key}` with
  `kind: "bot"` and the configured display name. Webhook retries are
  deduplicated by `message_id`; a failed reply post returns `502` or `504`
  and is retried when LiveForge redelivers the webhook.
- `POST /moderate` implements `chat.moderation.endpoint`: it accepts
  `{"stream_key","name","text"}` and returns
  `{"action":"allow|block|redact","text":...,"reason":...}`.
- `GET /healthz` returns `{"status":"ok","mode":...,"model":...}`.
- Malformed bodies return `400`, a missing `Content-Length` returns `411`,
  an oversized body returns `413`, and upstream LiveForge or model failures
  return `502` or `504`.

Modes:

- `mock` (default) returns deterministic replies (greetings, product or help
  questions, and a generic acknowledgement) and keyword moderation: messages
  containing a `CHATBOT_BLOCK_WORDS` entry are blocked, e-mail addresses and
  long digit runs are redacted with `[redacted]`, and everything else is
  allowed.
- `openai` generates replies and moderation verdicts with an
  OpenAI-compatible `/chat/completions` endpoint. The moderator prompt asks
  for a JSON verdict; an unparsable or incomplete verdict returns `502`,
  which the chat module handles according to `chat.moderation.fail_open`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `CHATBOT_MODE` | `mock` | `mock` or `openai` |
| `CHATBOT_BIND` | `0.0.0.0` | Listen address |
| `CHATBOT_PORT` | `9400` | Listen port |
| `CHATBOT_MAX_BODY_BYTES` | `1048576` | Maximum request body size |
| `CHATBOT_WEBHOOK_SECRET` | empty | Shared secret for `X-Signature` verification; empty accepts unsigned webhooks |
| `CHATBOT_API_BASE` | `http://127.0.0.1:8090` | LiveForge API base URL (`LIVEFORGE_BASE_URL` is a fallback) |
| `CHATBOT_TOKEN` | empty | Bearer token with `chat:write` for posting replies (`LIVEFORGE_TOKEN` is a fallback) |
| `CHATBOT_API_TIMEOUT` | `5` | LiveForge API timeout in seconds |
| `CHATBOT_BOT_NAME` | `LiveForge Bot` | Display name of bot replies |
| `CHATBOT_REPLY_PREFIX` | empty | Prefix prepended to every reply |
| `CHATBOT_MAX_REPLY_BYTES` | `400` | Reply text bound in bytes |
| `CHATBOT_BLOCK_WORDS` | `spam,scam` | Comma-separated mock block list |
| `CHATBOT_DEDUPE_SIZE` | `1024` | Remembered message IDs for webhook retries; `0` disables |
| `CHATBOT_SYSTEM_PROMPT` | built-in | System prompt for `openai` mode |
| `OPENAI_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible API root |
| `OPENAI_API_KEY` | empty | Bearer token for the upstream API; never logged |
| `OPENAI_MODEL` | `gpt-4o-mini` | Request model name |
| `OPENAI_TIMEOUT` | `20` | Upstream timeout in seconds |
| `OPENAI_MAX_TOKENS` | `128` | `max_tokens` sent upstream |

The example configuration enables `chat` on `*` with
`moderation.endpoint: http://chat-bot:9400/moderate` and a `notify` webhook
endpoint at `http://chat-bot:9400/webhook` that lists `on_chat_message` in
`events` and signs deliveries with `${CHATBOT_WEBHOOK_SECRET}`.
`on_chat_message` is an opt-in event, so endpoints with an empty event filter
do not receive it. Open `http://127.0.0.1:8090/watch/live/demo` in two
windows, post a message such as `hello`, and the bot replies in the room.
Switch to a model by editing `.env`:

```dotenv
CHATBOT_MODE=openai
OPENAI_API_KEY=sk-...
OPENAI_MODEL=gpt-4o-mini
```

and recreating the service with `docker compose up -d --build chat-bot`.

## Multilingual Dubbing Stack

The `multilingual` profile turns transcript segments into a dubbed companion
audio stream:

```bash
docker compose --profile multilingual up -d --build
```

- `dub-backend` implements `POST /dub` with a JSON body
  `{"text", "language", "voice", "start_ms", "end_ms"}` and replies with a
  16-bit PCM mono WAV clip (`audio/wav`, `Cache-Control: no-store`).
  `mock` (default) synthesizes a deterministic tone whose duration follows
  the text length; `openai` calls an OpenAI-compatible `POST /audio/speech`
  endpoint with `response_format: "wav"`; `elevenlabs` calls
  `POST /v1/text-to-speech/{voice_id}?output_format=pcm_16000` with the
  `xi-api-key` header and wraps the raw 16 kHz PCM reply in a WAV container
  (a reply that is already RIFF/WAVE is returned as-is). In `elevenlabs` mode
  the request `voice` field is the ElevenLabs voice ID and must match
  `[A-Za-z0-9_-]{1,64}`, otherwise the request fails with `422`. `GET
  /healthz` reports the mode, model, and voice. Malformed requests return
  `400`, semantic errors `422`, oversized bodies `413`, upstream failures
  `502`, and timeouts `504`.
- `dub-publisher` polls `GET /api/v1/transcripts/{stream_key}` every second,
  asks `dub-backend` for each new segment, resamples the WAV to 16 kHz mono
  PCM, schedules it on the primary stream's media timeline (silence between
  segments), and pipes the continuous audio to an external `ffmpeg`
  subprocess that encodes AAC and publishes the companion stream
  `live/demo@dub-ja` to the RTMP listener. The companion timeline starts at
  the first segment's `start_ms`; when the primary stream restarts and its
  transcript timestamps fall back near zero, the publisher restarts the
  companion from the new timeline.
- LiveForge advertises publishing companions as HLS audio renditions when
  `http_stream.dubs` is enabled (the example configuration sets `suffix:
  "@dub-"` and `max_renditions: 8`). The companion appears as an extra
  `EXT-X-MEDIA TYPE=AUDIO` entry in `http://127.0.0.1:8080/live/demo/master.m3u8`.

`dub-backend` environment:

| Variable | Default | Meaning |
| --- | --- | --- |
| `DUB_MODE` | `mock` | `mock`, `openai`, or `elevenlabs` |
| `DUB_BIND` | `0.0.0.0` | Listen address |
| `DUB_PORT` | `9300` | Listen port |
| `DUB_MAX_BODY_BYTES` | `65536` | Maximum request body size |
| `TTS_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible API root |
| `TTS_API_KEY` | empty | Bearer token for the upstream API; never logged |
| `TTS_MODEL` | `tts-1` | Request model name |
| `TTS_VOICE` | `alloy` | Default voice when the request omits one |
| `TTS_TIMEOUT` | `30` | Upstream timeout in seconds |
| `ELEVENLABS_BASE_URL` | `https://api.elevenlabs.io` | ElevenLabs API root |
| `ELEVENLABS_API_KEY` | empty | ElevenLabs API key sent as `xi-api-key`; never logged |
| `ELEVENLABS_MODEL_ID` | `eleven_multilingual_v2` | Request model |
| `ELEVENLABS_VOICE_ID` | `21m00Tcm4TlvDq8ikWAM` | Default voice ID when the request omits one |
| `ELEVENLABS_TIMEOUT` | `30` | Upstream timeout in seconds |

`dub-publisher` environment:

| Variable | Default | Meaning |
| --- | --- | --- |
| `DUB_SOURCE_KEY` | `live/demo` | Primary stream key whose transcript is dubbed |
| `DUB_LANGUAGE` | `ja` | Companion language tag |
| `DUB_API_BASE` | `http://liveforge:8090` | LiveForge API base URL |
| `DUB_API_TOKEN` | empty | Optional API bearer token; never logged |
| `DUB_RTMP_BASE` | `rtmp://liveforge:1935` | RTMP base URL |
| `DUB_SUFFIX` | `@dub-` | Companion suffix (must match `http_stream.dubs.suffix`) |
| `DUB_BACKEND_URL` | `http://dub-backend:9300` | Dub backend base URL |
| `DUB_VOICE` | empty | Optional TTS voice override |
| `DUB_FFMPEG` | `ffmpeg` | ffmpeg binary |
| `DUB_POLL_INTERVAL` | `1` | Transcript poll interval in seconds |
| `DUB_SAMPLE_RATE` | `16000` | PCM sample rate fed to ffmpeg |
| `DUB_CHUNK_MS` | `20` | PCM chunk duration in milliseconds |
| `DUB_AAC_BITRATE` | `64k` | AAC bitrate |
| `DUB_QUERY_LIMIT` | `50` | Segments requested per poll |
| `DUB_START_OFFSET_MS` | `0` | Extra offset added to the first timeline anchor |
| `DUB_RESET_TOLERANCE_MS` | `30000` | How far behind the timeline a segment may be before it starts a new timeline |

Switch to a real TTS provider by editing `.env`:

```dotenv
DUB_MODE=openai
TTS_BASE_URL=https://api.openai.com/v1
TTS_API_KEY=sk-...
TTS_MODEL=tts-1
TTS_VOICE=alloy
DUB_LANGUAGE=ja
```

and recreating the services with
`docker compose --profile multilingual up -d --build`. Or switch to
ElevenLabs:

```dotenv
DUB_MODE=elevenlabs
ELEVENLABS_API_KEY=...
ELEVENLABS_MODEL_ID=eleven_multilingual_v2
ELEVENLABS_VOICE_ID=21m00Tcm4TlvDq8ikWAM
DUB_LANGUAGE=ja
```

The compose file passes `ELEVENLABS_BASE_URL`, `ELEVENLABS_API_KEY`,
`ELEVENLABS_MODEL_ID`, and `ELEVENLABS_VOICE_ID` through to `dub-backend`.

## Vertical Reframing CLI

LiveForge does not crop or transcode video in-process: recordings, DVR
rewind clips, snapshots, and highlight clips are produced by the external
`ffmpeg` capture backend and stored as files. `reframe/reframe_backend.py`
turns such a clip into a vertical (or any other aspect ratio) rendition with
the external `ffmpeg` and `ffprobe` binaries:

1. Probe the source dimensions with `ffprobe`, or pass `--width` and
   `--height` to skip probing.
2. Choose a focus point. `--focus-x` and `--focus-y` set it directly (0..1,
   default centered); `--model-focus` extracts a few JPEG frames with
   `ffmpeg` and sends them to an OpenAI-compatible `/chat/completions`
   endpoint, which replies with the subject position.
3. Crop the largest rectangle with the target aspect ratio around the focus
   point, scale it to the output size, and encode an H.264/AAC MP4.
   `--dry-run` prints the plan (crop, scale, filter, command) as JSON without
   encoding.

```bash
python3 examples/ai-backends/reframe/reframe_backend.py \
  --input highlight.mp4 --output vertical.mp4
python3 examples/ai-backends/reframe/reframe_backend.py \
  --input highlight.mp4 --output vertical.mp4 --aspect 9:16 \
  --model-focus --model-url http://127.0.0.1:8000/v1 --model gpt-4o-mini
python3 examples/ai-backends/reframe/reframe_backend.py \
  --input in.mp4 --output out.mp4 --width 1920 --height 1080 \
  --focus-x 0.3 --dry-run
```

Environment variables (used as option defaults): `OPENAI_BASE_URL`,
`OPENAI_API_KEY`, `OPENAI_MODEL` (default `gpt-4o-mini`), `OPENAI_TIMEOUT`
(default `30`), `REFRAME_FFMPEG`, and `REFRAME_FFPROBE`. The image wraps the
CLI with `ffmpeg` installed:

```bash
docker build -t liveforge-reframe:local examples/ai-backends/reframe
docker run --rm -v "$PWD:/work" liveforge-reframe:local \
  --input /work/highlight.mp4 --output /work/vertical.mp4
```

See the vertical reframing recipe for how highlight clips are produced and
reframed.

## Transcript Summarizer CLI

`summarize/summarize_backend.py` produces the summary and chapter outline
stored by the transcript insight API (`PUT /api/v1/transcripts/insights/{stream_key}`):

1. Read finalized segments from `GET /api/v1/transcripts/{stream_key}`, or
   from a saved JSON response with `--transcript-file`.
2. Send the timestamped transcript lines to an OpenAI-compatible
   `/chat/completions` endpoint and ask for a JSON summary and chapters
   anchored on the segment millisecond timestamps.
3. Validate, order, and bound the reply (at most 200 chapters, 16 KiB
   summary, 256-byte titles, 2048-byte chapter summaries), then store it as
   the stream insight. `--dry-run` prints the insight JSON without storing it.

```bash
python3 examples/ai-backends/summarize/summarize_backend.py \
  --stream-key live/meeting --model-url http://127.0.0.1:8000/v1
python3 examples/ai-backends/summarize/summarize_backend.py \
  --stream-key live/meeting --transcript-file transcript.json \
  --model-url http://127.0.0.1:8000/v1 --model gpt-4o-mini --dry-run
```

Environment variables (used as option defaults): `LIVEFORGE_URL`,
`LIVEFORGE_TOKEN`, `OPENAI_BASE_URL`, `OPENAI_API_KEY`, and `OPENAI_MODEL`
(default `gpt-4o-mini`). The token is sent only to the LiveForge API root and
the model key only to the model URL; neither is logged.

```bash
docker build -t liveforge-summarize:local examples/ai-backends/summarize
docker run --rm liveforge-summarize:local \
  --stream-key live/meeting --base-url http://liveforge:8090 \
  --model-url http://host.docker.internal:8000/v1
```

See the rolling transcript recipe for the insight API fields and limits.

## Subtitle Translator CLI

`translate/translate_subtitles.py` turns new transcript segments into
translated subtitle tracks:

1. Poll `GET /api/v1/transcripts/{stream_key}` for segments not seen before.
2. Translate each batch of lines into the target languages through an
   OpenAI-compatible `/chat/completions` endpoint, expecting a JSON
   `{"lines": [...]}` reply.
3. Post the translated cues per language to `POST /api/v1/subtitles/{stream_key}`
   in requests of at most 32 cues, so the player offers each language as a
   WebVTT track. `--dry-run` prints the cues without posting them.

```bash
python3 examples/ai-backends/translate/translate_subtitles.py \
  --stream-key live/demo --languages ja,zh-Hans \
  --model-url http://127.0.0.1:8000/v1 --once
```

Environment variables (used as option defaults): `LIVEFORGE_URL`,
`LIVEFORGE_TOKEN`, `TRANSLATE_LANGUAGES`, `OPENAI_BASE_URL`,
`OPENAI_API_KEY`, and `OPENAI_MODEL` (default `gpt-4o-mini`). The token is
sent only to the LiveForge API root and the model key only to the model URL;
neither is logged.

```bash
docker build -t liveforge-translate:local examples/ai-backends/translate
docker run --rm -e LIVEFORGE_TOKEN -e OPENAI_API_KEY liveforge-translate:local \
  --stream-key live/demo --base-url http://liveforge:8090 \
  --languages ja,zh-Hans --model-url http://host.docker.internal:8000/v1
```

See the translated subtitles recipe for language tags, batching, and error
handling.

## AI Participant Publisher

`avatar/avatar_publisher.py` publishes an AI-generated audio/video program as
a regular LiveForge participant:

1. Read a script from `--script-file` (plain text or JSON) or `--text`.
2. Request a 16-bit mono WAV clip per line from the dub backend
   (`POST /dub`) and join the clips with pauses into one program.
3. Publish the program with the external `ffmpeg`: an avatar image
   (`--image`), an avatar video loop (`--video`), or a generated solid color
   is the video; `--protocol whip` posts to `--whip-url` with `-f whip` (the
   ffmpeg build must have the WHIP muxer) and `--protocol rtmp` posts to
   `--rtmp-url` with `-f flv`. `--loop` repeats the program, and
   `--dry-run` prints the redacted plan without TTS or ffmpeg.

```bash
python3 examples/ai-backends/avatar/avatar_publisher.py \
  --stream-key live/agent --text "Welcome to the show." \
  --tts-url http://127.0.0.1:9300 \
  --whip-url http://127.0.0.1:8443/webrtc/whip --token "$LIVEFORGE_TOKEN"
```

Environment variables (used as option defaults): `TTS_BACKEND_URL`,
`LIVEFORGE_WHIP_URL`, `LIVEFORGE_RTMP_URL`, `LIVEFORGE_TOKEN`, `FFMPEG_BIN`,
`AVATAR_WORK_DIR`, `AVATAR_LANGUAGE`, and `AVATAR_VOICE`. The token is
appended to the publish URL as `?token=` and is never printed.

```bash
docker build -t liveforge-avatar:local examples/ai-backends/avatar
docker run --rm -e LIVEFORGE_TOKEN -v "$PWD:/work" liveforge-avatar:local \
  --stream-key live/agent --script-file /work/script.txt \
  --image /work/avatar.png --tts-url http://dub-backend:9300 \
  --whip-url http://liveforge:8443/webrtc/whip
```

See the AI participant recipe for the script format, avatar inputs, and the
voiceai interaction flow.

## Layout Compositor

`layout/layout_compositor.py` composites several live streams into one
multi-source feed with an external `ffmpeg`:

1. Give 2 to 9 live `--input` sources (RTMP, HTTP-FLV, RTSP, SRT).
2. Choose `--layout grid` (default), `hstack`, `vstack`, `pip`, or
   `switch`. Every layer is scaled and padded into its cell; `pip`
   overlays input 1 in a corner of input 0 (`--pip-width`,
   `--pip-position`, `--margin`), and `switch` overlays inputs 1..N-1
   over input 0 during `--switch INDEX:START_MS-END_MS` windows.
3. Map one input's audio (`--audio-input`, default `0`) and publish the
   encoded H.264/AAC (RTMP) or H.264/Opus (WHIP) output to `--whip-url`
   or `--rtmp-url`. `--dry-run` prints the redacted plan without
   running ffmpeg.

```bash
python3 examples/ai-backends/layout/layout_compositor.py \
  --stream-key live/mix --layout grid \
  --input rtmp://127.0.0.1:1935/live/cam1 \
  --input rtmp://127.0.0.1:1935/live/cam2 \
  --whip-url http://127.0.0.1:8443/webrtc/whip --token "$LIVEFORGE_TOKEN"
```

Environment variables (used as option defaults): `LIVEFORGE_WHIP_URL`,
`LIVEFORGE_RTMP_URL`, `LIVEFORGE_TOKEN`, and `FFMPEG_BIN`. The token is
appended to the publish URL as `?token=` and is never printed.

```bash
docker build -t liveforge-layout:local examples/ai-backends/layout
docker run --rm -e LIVEFORGE_TOKEN liveforge-layout:local \
  --stream-key live/mix --layout pip \
  --input rtmp://liveforge:1935/live/cam1 \
  --input rtmp://liveforge:1935/live/cam2 \
  --whip-url http://liveforge:8443/webrtc/whip
```

See the multi-camera layout recipe for every layout, the switch schedule
rules, and the option reference.

## Danmaku Bridge

`danmaku/danmaku_bridge.py` posts external danmaku or comments into the
LiveForge viewer chat from a neutral JSON Lines feed:

1. Your own authorized collector writes one JSON object per line with
   `text` (1 to 4096 bytes), optional `name`, `kind` (`bot` or
   `system`), and `id` (dedupe key). Private platform protocols are not
   implemented; see the danmaku bridge recipe for the authorization
   cautions.
2. The bridge skips invalid lines with a warning, deduplicates repeated
   `id` values in a bounded set (`--dedupe-size`), and paces posts
   (`--rate`, default 10 per second).
3. Each message is posted with `POST /api/v1/chat/streams/{stream_key}`
   using a `chat:write` bearer token; `401`/`403` stop the bridge, while
   `429`, `5xx`, and network errors are retried (`--retries`).
4. On end of input the bridge prints a JSON summary with `read`,
   `posted`, `skipped`, `duplicates`, and `failed`; `--dry-run`
   validates the feed without posting.

```bash
python3 examples/ai-backends/danmaku/danmaku_bridge.py \
  --stream-key live/demo --base-url http://127.0.0.1:8090 \
  --token "$LIVEFORGE_TOKEN" < feed.jsonl
```

Environment variables (used as option defaults): `LIVEFORGE_URL` and
`LIVEFORGE_TOKEN`.

```bash
docker build -t liveforge-danmaku:local examples/ai-backends/danmaku
tail -F feed.jsonl | docker run --rm -i -e LIVEFORGE_TOKEN liveforge-danmaku:local \
  --stream-key live/demo --base-url http://liveforge:8090
```

See the danmaku bridge recipe for the line schema, cautions, and the
option reference.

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

### Pipecat Realtime Bot

`voice/pipecat_realtime_bot.py` is the speech-to-speech variant of the
Pipecat example: instead of separate STT, LLM, and TTS services it connects
the Twilio serializer to one realtime model, selected with
`REALTIME_PROVIDER` (`openai` for OpenAI Realtime, `gemini` for Gemini Live).
It requires the packages in `voice/requirements-realtime.txt` and one
provider API key, so it runs under the `realtime` compose profile:

```bash
# .env: set REALTIME_PROVIDER and OPENAI_API_KEY or GOOGLE_API_KEY, plus
#      TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN (matching voiceai.twilio)
docker compose --profile realtime up -d --build realtime-bot
```

Then point `voiceai.endpoint` at `ws://realtime-bot:9200/voice` and recreate
`liveforge`. The service publishes host port 9202. The bot validates the
provider and its API key at startup, reports `{"status":"ok","provider":...,
"model":...}` on `GET /healthz`, and starts each call with a short greeting
after the model's system instruction. Like `pipecat_twilio_bot.py` it is
syntax-checked by `py_compile` only; the published
`ghcr.io/im-pingo/liveforge-realtime-bot` image carries the pinned
dependencies.

| Variable | Default | Meaning |
| --- | --- | --- |
| `REALTIME_PROVIDER` | `openai` | `openai` or `gemini` |
| `OPENAI_API_KEY` | empty | Required for `openai` |
| `OPENAI_REALTIME_MODEL` | `gpt-realtime-2.1` | OpenAI Realtime model |
| `GOOGLE_API_KEY` | empty | Required for `gemini` |
| `GEMINI_LIVE_MODEL` | `models/gemini-live-1` | Gemini Live model |
| `GEMINI_LIVE_VOICE` | `Aoede` | Gemini Live voice |
| `VOICE_AGENT_INSTRUCTION` | built-in | System instruction for the model |
| `VOICE_AGENT_GREETING` | built-in | Developer message that starts the call |
| `PIPECAT_BIND` | `0.0.0.0` | Listen address |
| `PIPECAT_PORT` | `9200` | Listen port |

See the voice agent quickstart recipe for a published-image walkthrough.

## Example Configuration

`liveforge.example.yaml` enables the modules this stack exercises:

- `metrics.otel_genai: true` records OpenTelemetry GenAI histograms from
  backend responses that include a `gen_ai` block.
- `analyze` in `jobs` mode with a raw-frame default backend, a named `vlm`
  backend (`fps:1`, `jpeg`, video only, 5s interval), a named `asr` backend
  (audio-only `pcm16k` with VAD), and `triggers` for `alarm` and `moderation`
  events.
- `http_stream.subtitles` with the transcript bridge enabled and
  `http_stream.dubs` (`suffix: "@dub-"`, `max_renditions: 8`) for dubbed HLS
  audio renditions.
- `moderation` with one rule (`type: moderation`, label `nsfw`, `min_score:
  0.6`, `action: event`).
- `transcript` built from analysis events (search, VTT/SRT/JSON export,
  retention, and optional S3 archive), `capture`, and `aigc` labeling
  (`implicit_sei`, `publish_params`, and `format: liveforge`).
- `highlight` with rewind clips from `analysis`, `moderation`, and `alarm`
  events (`pre_roll`/`post_roll` 5s, 10s live clips, 30s cooldown, 24h
  retention) and `dvr` storing `live/*` segments under `/data/dvr` for 10m
  and serving them on `:8070`.
- `voiceai` in `twilio` mode with VAD, barge-in, and the AIGC notice text.
- `quota` for the `demo` tenant over `live/*` and `privacy` redaction and
  consent defaults.
- `sip` with the gateway enabled for inbound voice AI calls.
- `chat` on `*` with open access, highlight announcements, and
  `moderation.endpoint` at `http://chat-bot:9400/moderate`, plus a `notify`
  webhook to `http://chat-bot:9400/webhook` that lists the opt-in
  `on_chat_message` event and signs it with `${CHATBOT_WEBHOOK_SECRET}`.

See the module recipes for the full field reference.

## Testing

From the repository root:

```bash
python3 -m unittest discover -s examples/ai-backends/tests -v
python3 -m py_compile examples/ai-backends/analyze/analyze_backend.py \
  examples/ai-backends/asr/asr_backend.py \
  examples/ai-backends/chatbot/chat_bot.py \
  examples/ai-backends/danmaku/danmaku_bridge.py \
  examples/ai-backends/dub/dub_backend.py \
  examples/ai-backends/dub/dub_publisher.py \
  examples/ai-backends/layout/layout_compositor.py \
  examples/ai-backends/reframe/reframe_backend.py \
  examples/ai-backends/summarize/summarize_backend.py \
  examples/ai-backends/translate/translate_subtitles.py \
  examples/ai-backends/avatar/avatar_publisher.py \
  examples/ai-backends/voice/websocket_mini.py \
  examples/ai-backends/voice/voice_backend.py \
  examples/ai-backends/voice/pipecat_twilio_bot.py \
  examples/ai-backends/voice/pipecat_realtime_bot.py
go test ./config -run TestAIExample -count=1
docker compose -f examples/ai-backends/docker-compose.yaml config --quiet
docker compose -f examples/ai-backends/docker-compose.yaml --profile multilingual config --quiet
docker compose -f examples/ai-backends/docker-compose.yaml --profile pipecat config --quiet
docker compose -f examples/ai-backends/docker-compose.yaml --profile realtime config --quiet
```

The Python suites use only the standard library and loopback sockets (Python
3.10+). They cover the analysis mock mode, the VLM mode against a local fake
OpenAI-compatible upstream (auth header, model, sampled image data URLs, event
parsing, and `gen_ai` usage), HTTP error mapping (`400`, `411`, `413`, `422`,
`502`, `504`), the ASR `mock`, `whisper`, and `deepgram` modes against fake
transcription upstreams, the dub backend `mock`, `openai`, and `elevenlabs`
modes against fake speech upstreams, the chat bot webhook and moderation contracts (signature
verification, reply posting, loop prevention, retry deduplication, mock and
OpenAI modes against fake LiveForge and OpenAI-compatible servers), the
companion publisher scheduler (segment placement, timeline reset, ffmpeg
restarts, catch-up), the reframe CLI (crop geometry, probe and frame
extraction, model focus, dry-run plans, exit codes), the summarize CLI
(prompt building, reply parsing and bounds, transcript fetch, insight PUT,
dry-run), the subtitle translator CLI, the AI participant publisher CLI,
the layout compositor CLI (size and switch parsing, filtergraphs for grid,
stacked, picture-in-picture, and timed-switch layouts, WHIP/RTMP commands,
dry-run, exit codes), the danmaku bridge CLI (line parsing and bounds,
chat API posting, dedupe, rate limiting, retries, fatal errors), the
G.711 μ-law
codec, both voice wire protocols over a real WebSocket server (greeting,
barge-in `clear` and beep, DTMF, cooldown, `mark` receipts, `stop`), and CLI
smoke tests for all entrypoints. The Go test loads `liveforge.example.yaml`
through `config.Load`, checks the module settings, and verifies that the
compose build contexts, ports, environment, health-check dependencies, and
endpoint host names match the example configuration.

## Security Notes

- Local development only: set `api.auth.bearer_token` or named tokens and
  enable TLS, and change the console credentials, before exposing the API.
- Never commit a filled `.env`; `.gitignore` excludes it.
- The analyze, ASR, dub, and chat bot backends accept unauthenticated `POST`
  requests. The chat bot verifies `X-Signature` on `/webhook` when
  `CHATBOT_WEBHOOK_SECRET` is set, but `/moderate` is unauthenticated. Keep
  them on a private network or behind an authenticating reverse proxy.
- `OPENAI_API_KEY`, `WHISPER_API_KEY`, `DEEPGRAM_API_KEY`, `TTS_API_KEY`,
  `ELEVENLABS_API_KEY`, `LIVEFORGE_TOKEN`, and the realtime bot's provider
  keys are sent only to their configured base URLs and are never logged (the
  logs report `key=set` or `key=unset`).
- Jobs and voice streams carry media over plain HTTP/WebSocket in this local
  stack; use TLS (`https://`, `wss://`) and backend `headers` for credentials
  in production.
