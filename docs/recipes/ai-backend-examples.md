# Reference AI Backend Examples

`examples/ai-backends/` contains runnable reference implementations of the out-of-process AI contracts plus a local Docker Compose stack that wires them to LiveForge. LiveForge itself runs no model: the `analyze` module posts bounded JSON jobs to an external HTTP backend, and the `voiceai` module bridges SIP call audio to an external duplex WebSocket backend. The examples show what a backend must accept and return without depending on any model SDK or package beyond the Python standard library: an analysis backend, a Whisper- and Deepgram-compatible speech recognition (ASR) backend, an OpenAI- and ElevenLabs-compatible text-to-speech dubbing backend with a companion-stream publisher, a chat bot and moderation backend, a vertical reframe CLI, a transcript summarizer CLI, a subtitle translator CLI, an AI participant publisher CLI, a multi-source layout compositor CLI, a danmaku bridge CLI, and the voice backend. Optional Pipecat bots (a separate STT/LLM/TTS chain and a single speech-to-speech realtime model) show the Twilio-compatible bridge with third-party packages.

The stack is for local development only. `liveforge.example.yaml` disables API bearer authentication and TLS and uses the console credentials `admin/admin`; never expose it or the stack to a public network unchanged. The example images are built locally from the checked-in Dockerfiles by default. A successful `v*` tag release workflow also publishes `ghcr.io/im-pingo/liveforge-analyze-backend`, `ghcr.io/im-pingo/liveforge-asr-backend`, `ghcr.io/im-pingo/liveforge-dub-backend`, `ghcr.io/im-pingo/liveforge-dub-publisher`, `ghcr.io/im-pingo/liveforge-voice-backend`, `ghcr.io/im-pingo/liveforge-demo-publisher`, `ghcr.io/im-pingo/liveforge-chat-bot`, and `ghcr.io/im-pingo/liveforge-realtime-bot` with the release version and `latest` tags; verify a tag exists before selecting it through `ANALYZE_BACKEND_IMAGE`, `ASR_BACKEND_IMAGE`, `DUB_BACKEND_IMAGE`, `DUB_PUBLISHER_IMAGE`, `VOICE_BACKEND_IMAGE`, `PUBLISHER_IMAGE`, `CHAT_BOT_IMAGE`, or `REALTIME_BOT_IMAGE` with `docker compose up -d --no-build`. See [voice agent quickstart](voice-agent-quickstart.md) for a published-image walkthrough.

## Layout

| Path | Purpose |
| --- | --- |
| `docker-compose.yaml` | `liveforge`, `analyze-backend`, `asr-backend`, `voice-backend`, `chat-bot`, the sample `publisher`, the optional `multilingual` profile (`dub-backend`, `dub-publisher`), and the optional `pipecat-bot` and `realtime-bot` profiles |
| `liveforge.example.yaml` | LiveForge configuration wired to the example services |
| `liveforge.Dockerfile` | Optional derivative of the stock LiveForge image with the `ffmpeg` CLI installed |
| `.env.example` | Copy to `.env`; holds optional OpenAI, Whisper, Deepgram, TTS, ElevenLabs, realtime provider, Twilio, and chat bot settings |
| `analyze/analyze_backend.py` | `POST /analyze` analysis job backend with `mock` and `vlm` modes |
| `asr/asr_backend.py` | `POST /analyze` speech recognition backend with `mock`, `whisper`, and `deepgram` modes |
| `chatbot/chat_bot.py` | `POST /webhook` reply bot and `POST /moderate` classifier with `mock` and `openai` modes |
| `dub/dub_backend.py` | `POST /dub` text-to-speech backend with `mock`, `openai`, and `elevenlabs` modes |
| `dub/dub_publisher.py` | Companion-stream publisher that dubs transcript segments onto `<stream>@dub-<language>` |
| `reframe/reframe_backend.py` | Vertical reframe CLI for capture and highlight clips (external `ffmpeg` and `ffprobe`) |
| `summarize/summarize_backend.py` | Transcript summarizer CLI that stores a summary and chapter outline through the insight API |
| `translate/translate_subtitles.py` | Subtitle translator CLI that posts translated cues to the HLS subtitle API |
| `avatar/avatar_publisher.py` | AI participant publisher CLI that synthesizes script lines with the dub backend and publishes over WHIP or RTMP |
| `layout/layout_compositor.py` | Multi-source layout compositor CLI for grid, hstack, vstack, picture-in-picture, and timed-switch feeds over WHIP or RTMP |
| `danmaku/danmaku_bridge.py` | Danmaku bridge CLI that posts a neutral JSON Lines feed into viewer chat through the chat API |
| `publisher/Dockerfile` | Small `ffmpeg`-only image for the sample publisher |
| `voice/voice_backend.py` | Duplex voice backend speaking both the `twilio` and native `liveforge` wire protocols |
| `voice/websocket_mini.py` | Standard-library WebSocket helpers used by the voice backend and its tests |
| `voice/pipecat_twilio_bot.py` | Optional Pipecat `TwilioFrameSerializer` bot (Deepgram STT + LLM + Cartesia TTS) |
| `voice/pipecat_realtime_bot.py` | Optional Pipecat speech-to-speech bot (OpenAI Realtime or Gemini Live) |
| `voice/requirements-pipecat.txt`, `voice/requirements-realtime.txt` | Pinned packages for the Pipecat bots |
| `voice/Dockerfile.pipecat`, `voice/Dockerfile.realtime` | Images for the Pipecat bots |
| `tests/` | Standard-library `unittest` suites for all backends and the CLIs |

## Quick Start

```bash
cd examples/ai-backends
cp .env.example .env        # optional: set provider keys and Twilio credentials
docker compose up -d --build
# Optional multilingual dubbing stack (dub-backend + dub-publisher):
docker compose --profile multilingual up -d --build
```

The default stack runs the mock analyze and mock ASR backends, so the transcript store, HLS subtitles, highlight clips, and transcript search work without any API key. The compose stack includes a sample `publisher` that loops a synthetic `testsrc2` + sine stream to `rtmp://liveforge:1935/live/demo`, so the AI pipeline (analysis events, rolling transcript, console AI workspace, highlights) has live input immediately after `docker compose up -d --build`. Building needs access to Docker Hub for `python:3.12-slim`, `debian:bookworm-slim`, and the Go build image used by the repository root Dockerfile. When images cannot be built, validate the compose file and example configuration offline instead:

```bash
docker compose -f examples/ai-backends/docker-compose.yaml config --quiet
docker compose -f examples/ai-backends/docker-compose.yaml --profile multilingual config --quiet
docker compose -f examples/ai-backends/docker-compose.yaml --profile pipecat config --quiet
docker compose -f examples/ai-backends/docker-compose.yaml --profile realtime config --quiet
go test ./config -run TestAIExample -count=1
```

| Service | Host ports | Purpose |
| --- | --- | --- |
| `liveforge` | 1935, 8554, 8080, 8443, 6000, 5060/udp, 8090, 9090, 8070 | RTMP, RTSP, HTTP streaming, WebRTC, SRT, SIP (voice AI), API and console, Prometheus metrics, DVR playback |
| `analyze-backend` | 9000 | `POST /analyze`, `GET /healthz` |
| `asr-backend` | 9201 | `POST /analyze`, `GET /healthz` |
| `voice-backend` | 9100 | `ws://127.0.0.1:9100/voice` |
| `chat-bot` | 9400 | `POST /webhook`, `POST /moderate`, `GET /healthz` |
| `dub-backend` (profile `multilingual`) | 9300 | `POST /dub`, `GET /healthz` |
| `dub-publisher` (profile `multilingual`) | none | Publishes `rtmp://liveforge:1935/live/demo@dub-ja` |
| `publisher` | none | Loops a synthetic H.264/AAC stream to `rtmp://liveforge:1935/live/demo` |
| `pipecat-bot` (profile `pipecat`) | 9200 | `ws://127.0.0.1:9200/voice`, `GET /healthz` |
| `realtime-bot` (profile `realtime`) | 9202 | `ws://127.0.0.1:9202/voice`, `GET /healthz` |

## Example Configuration

`liveforge.example.yaml` is loaded through `config.Load`, so it passes the same validation as any checked-in configuration. It enables:

- `metrics.otel_genai: true` to record OpenTelemetry GenAI histograms from backend responses that include a `gen_ai` block (the `vlm` analysis backend reports usage).
- `analyze` in `jobs` mode with a raw-frame default backend at `http://analyze-backend:9000/analyze`, a named `vlm` backend (`fps:1`, `format: jpeg`, video only, 5s interval), a named `asr` backend (`http://asr-backend:9201/analyze`, audio-only `pcm16k` with VAD), and `triggers` for `alarm` and `moderation` events.
- `http_stream.subtitles` with the transcript bridge enabled and `http_stream.dubs` (`suffix: "@dub-"`, `max_renditions: 8`) for dubbed HLS audio renditions.
- `moderation` with one rule (`type: moderation`, label `nsfw`, `min_score: 0.6`, `action: event`).
- `transcript` built from analysis events (search, VTT/SRT/JSON export, retention, and optional S3 archive), `capture` writing to `/data/captures`, and `aigc` labeling (`implicit_sei`, `publish_params`, and `format: liveforge`; the same recipe documents the `gb45438` export and the `eu-ai-act-art50` disclosure template).
- `highlight` with rewind clips from `analysis`, `moderation`, and `alarm` events (`pre_roll`/`post_roll` 5s, 10s live clips, 30s cooldown, 24h retention) and `dvr` storing `live/*` segments under `/data/dvr` for 10m and serving them on `:8070`.
- `voiceai` in `twilio` mode (`ws://voice-backend:9100/voice`, 8 kHz) with VAD, barge-in, and the AIGC notice text; `twilio.account_sid` and `twilio.auth_token` expand `${TWILIO_ACCOUNT_SID}` and `${TWILIO_AUTH_TOKEN}` from the environment.
- `quota` for the `demo` tenant over `live/*` and `privacy` redaction and consent defaults.
- `sip` with the gateway enabled for inbound voice AI calls.
- `chat` on `*` with open access, highlight announcements, and `moderation.endpoint` at `http://chat-bot:9400/moderate`, plus a `notify` webhook to `http://chat-bot:9400/webhook` that lists the opt-in `on_chat_message` event and signs it with `${CHATBOT_WEBHOOK_SECRET}`.

See the module recipes for the full field reference: [media analysis](analysis-backend.md), [voice AI bridge](voice-ai-bridge.md), [moderation](moderation.md), [rolling transcripts](transcript.md), [automatic highlights](ai-highlights.md), [HLS subtitles](hls-subtitles.md), [dub audio renditions](dub-audio-renditions.md), [viewer chat](viewer-chat.md), [tenant quotas](tenant-quotas.md), [privacy controls](privacy-controls.md), and [AIGC labeling](aigc-labeling.md).

## Analysis Backend

`analyze/analyze_backend.py` implements the `analyze` job contract. `POST /analyze` accepts a bounded analysis job (`application/json`) and returns `{"events": [...]}`; `GET /healthz` returns `{"status":"ok","mode":...,"model":...}`.

- `mock` (default) derives deterministic events from job metadata and payloads and makes no network call: raw video becomes an `object` event (`person`), JPEG frames become a `label` event (`image window`), and audio becomes a `transcript` event (`PCM_S16LE` audio adds `rms_dbfs` to `data`). The default configuration keeps video and audio streams publishing without a model.
- `vlm` sends JPEG frames (`format: jpeg`) to an OpenAI-compatible `/chat/completions` endpoint as `image_url` data URLs, evenly subsampled to `OPENAI_MAX_IMAGES`, and turns the reply into bounded events (JSON object, JSON list, or a plain-text fallback label). It also returns a `gen_ai` block (`operation`, `provider`, `request_model`, `response_model`, `input_tokens`, `output_tokens`) that feeds the opt-in GenAI metrics. It requires JPEG video frames; configure the `vlm` backend or start a session with those overrides.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ANALYZE_MODE` | `mock` | `mock` or `vlm` |
| `ANALYZE_BIND` | `0.0.0.0` | Listen address |
| `ANALYZE_PORT` | `9000` | Listen port |
| `ANALYZE_MAX_BODY_BYTES` | `16777216` | Maximum request body size |
| `OPENAI_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible API root |
| `OPENAI_API_KEY` | empty | Bearer token for the upstream API; never logged (startup logs report `key=set` or `key=unset`) |
| `OPENAI_MODEL` | `gpt-4o-mini` | Request model name |
| `OPENAI_TIMEOUT` | `20` | Upstream timeout in seconds |
| `OPENAI_MAX_IMAGES` | `4` | Maximum JPEG frames sent per job |
| `OPENAI_MAX_TOKENS` | `256` | `max_tokens` sent upstream |
| `ANALYZE_PROMPT` | built-in prompt | Overrides the built-in VLM prompt |

Switch the compose stack to VLM mode by setting `ANALYZE_MODE=vlm`, `OPENAI_BASE_URL`, `OPENAI_API_KEY`, and optionally `OPENAI_MODEL` in `.env`, then recreate the service with `docker compose up -d --build analyze-backend`.

Error mapping: malformed or invalid jobs return `400`, a missing `Content-Length` returns `411`, an oversized body returns `413`, a VLM job without JPEG frames returns `422`, upstream failures or invalid upstream replies return `502`, and upstream timeouts return `504`. Timeouts and non-2xx responses surface in LiveForge as `jobs_failed`; see [media analysis](analysis-backend.md) for the job and response bounds.

### JPEG Frames And FFmpeg

The stock LiveForge image ships the FFmpeg shared libraries for optional audio transcoding but no `ffmpeg` binary. The default `mock` backend works on raw encoded frames and needs no `ffmpeg`; JPEG analysis frames (`vlm` mode) and snapshot capture spawn `ffmpeg_path`, so build the derivative image that installs the `ffmpeg` CLI:

```bash
docker compose build liveforge
docker build -f liveforge.Dockerfile -t liveforge:ffmpeg-local .
LIVEFORGE_IMAGE=liveforge:ffmpeg-local docker compose up -d
```

Once the derivative image is in use and the analyze backend runs in `vlm` mode, alarm and moderation events start bounded `vlm` sessions through `analyze.triggers` (`events: [alarm, moderation]`, `backend: vlm`). The moderation rule matches events with `type: moderation` and label `nsfw`; the built-in VLM prompt asks the model to emit that event for unsafe content.

## ASR Backend

`asr/asr_backend.py` implements the same `analyze` job contract for audio-only `pcm16k` jobs and returns `transcript` events that the transcript module stores, the subtitle bridge copies into HLS subtitle tracks, and the dub publisher can voice.

- `POST /analyze` accepts a bounded analysis job and returns `{"events": [...]}`; each event has `type: "transcript"` and a `data` object with `language`, optional `speaker` and `segment_id`, and `final` (`final: false` is ignored by the transcript module). `GET /healthz` returns `{"status":"ok","mode":...,"model":...}`.
- `mock` (default) derives deterministic transcript events from the job metadata without a model or network call.
- `whisper` wraps the decoded PCM frames in a WAV container and posts it as `multipart/form-data` to an OpenAI-compatible `/audio/transcriptions` endpoint (Whisper, or a local whisper.cpp or faster-whisper server that speaks the same API), then turns the verbose JSON segments into bounded transcript events whose offsets are relative to the job window.
- `deepgram` posts the WAV container to Deepgram's pre-recorded `POST /v1/listen` endpoint (`model`, `smart_format=true`, `punctuate=true`, `utterances=true`, optional `language`) with `Authorization: Token <key>` and `Content-Type: audio/wav`. Utterances become transcript events with offsets relative to the job window; when a reply has no utterances, the first channel alternative's transcript is used and its word timings bound the event when present. `results.channels[0].detected_language` sets the event language, falling back to `DEEPGRAM_LANGUAGE`.
- Error mapping: malformed jobs return `400`, a missing `Content-Length` returns `411`, an oversized body returns `413`, a job that is not an audio-only `pcm16k` window returns `422`, upstream failures return `502`, and upstream timeouts return `504`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ASR_MODE` | `mock` | `mock`, `whisper`, or `deepgram` |
| `ASR_BIND` | `0.0.0.0` | Listen address |
| `ASR_PORT` | `9200` | Listen port (the compose service uses `9201` because `pipecat-bot` and `realtime-bot` publish host ports 9200 and 9202) |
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

Switch the compose stack to Whisper by setting `ASR_MODE=whisper`, `WHISPER_BASE_URL`, `WHISPER_API_KEY`, and optionally `WHISPER_MODEL` and `WHISPER_LANGUAGE` in `.env`, then recreate the service with `docker compose up -d --build asr-backend`. For Deepgram set `ASR_MODE=deepgram`, `DEEPGRAM_API_KEY`, and optionally `DEEPGRAM_MODEL`, `DEEPGRAM_LANGUAGE`, and `DEEPGRAM_BASE_URL`; the compose file passes those variables through.

## Chat Bot And Moderation Backend

`chatbot/chat_bot.py` implements the two out-of-process chat contracts with only the Python standard library:

- `POST /webhook` receives LiveForge `on_chat_message` webhook payloads. When `CHATBOT_WEBHOOK_SECRET` is set it requires an `X-Signature` header holding the hex HMAC-SHA256 of the raw body and rejects missing or mismatched signatures with `401`. Other events and `bot`/`system` messages are ignored so the bot cannot reply to itself. The reply is posted through `POST /api/v1/chat/streams/{stream_key}` with `kind: "bot"` and the configured display name. Webhook retries are deduplicated by `message_id`; a failed reply post returns `502` or `504` and is retried when LiveForge redelivers the webhook.
- `POST /moderate` implements `chat.moderation.endpoint`: it accepts `{"stream_key","name","text"}` and returns `{"action":"allow|block|redact","text":...,"reason":...}`. `GET /healthz` returns `{"status":"ok","mode":...,"model":...}`.
- Error mapping: malformed bodies return `400`, a missing `Content-Length` returns `411`, an oversized body returns `413`, and upstream LiveForge or model failures return `502` or `504`.
- `mock` (default) returns deterministic replies and keyword moderation: messages containing a `CHATBOT_BLOCK_WORDS` entry are blocked, e-mail addresses and long digit runs are redacted with `[redacted]`, and everything else is allowed.
- `openai` generates replies and moderation verdicts with an OpenAI-compatible `/chat/completions` endpoint. An unparsable or incomplete verdict returns `502`, which the chat module handles according to `chat.moderation.fail_open`.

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

The example configuration enables `chat` on `*` with `moderation.endpoint: http://chat-bot:9400/moderate` and a `notify` webhook endpoint at `http://chat-bot:9400/webhook` that lists `on_chat_message` in `events` and signs deliveries with `${CHATBOT_WEBHOOK_SECRET}`. `on_chat_message` is an opt-in event, so endpoints with an empty event filter do not receive it. Switch the compose stack to a model by setting `CHATBOT_MODE=openai`, `OPENAI_API_KEY`, and optionally `OPENAI_MODEL` in `.env`, then recreate the service with `docker compose up -d --build chat-bot`. See [viewer chat](viewer-chat.md) for the chat module configuration and protocol.

## Multilingual Dubbing Stack

The `multilingual` compose profile turns transcript segments into a dubbed companion audio stream:

```bash
docker compose --profile multilingual up -d --build
```

- `dub/dub_backend.py` implements `POST /dub` with a JSON body `{"text", "language", "voice", "start_ms", "end_ms"}` and replies with a 16-bit PCM mono WAV clip (`audio/wav`, `Cache-Control: no-store`). `mock` (default) synthesizes a deterministic tone whose duration follows the text length; `openai` calls an OpenAI-compatible `POST /audio/speech` endpoint with `response_format: "wav"`; `elevenlabs` calls `POST /v1/text-to-speech/{voice_id}?output_format=pcm_16000` with the `xi-api-key` header and wraps the raw 16 kHz PCM reply in a WAV container (a reply that is already RIFF/WAVE is returned as-is). In `elevenlabs` mode the request `voice` field is the ElevenLabs voice ID and must match `[A-Za-z0-9_-]{1,64}`, otherwise the request fails with `422`. `GET /healthz` reports the mode, model, and voice. Error mapping: malformed requests return `400`, semantic errors `422`, oversized bodies `413`, upstream failures `502`, and timeouts `504`.
- `dub/dub_publisher.py` polls `GET /api/v1/transcripts/{stream_key}` every second, asks `dub-backend` for each new segment, resamples the WAV to 16 kHz mono PCM, schedules it on the primary stream's media timeline (silence between segments), and pipes the continuous audio to an external `ffmpeg` subprocess that encodes AAC and publishes the companion stream `live/demo@dub-ja` to the RTMP listener. The companion timeline starts at the first segment's `start_ms`; when the primary stream restarts and its transcript timestamps fall back near zero, the publisher restarts the companion from the new timeline.
- With `http_stream.dubs` enabled (the example configuration sets `suffix: "@dub-"` and `max_renditions: 8`), LiveForge advertises publishing companions as `EXT-X-MEDIA TYPE=AUDIO` entries in `http://127.0.0.1:8080/live/demo/master.m3u8`. See [dub audio renditions](dub-audio-renditions.md).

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

Switch to a real TTS provider by setting `DUB_MODE=openai`, `TTS_BASE_URL`, `TTS_API_KEY`, and optionally `TTS_MODEL`, `TTS_VOICE`, and `DUB_LANGUAGE` in `.env`, then recreate the services with `docker compose --profile multilingual up -d --build`. For ElevenLabs set `DUB_MODE=elevenlabs`, `ELEVENLABS_API_KEY`, and optionally `ELEVENLABS_MODEL_ID`, `ELEVENLABS_VOICE_ID`, `DUB_VOICE`, and `DUB_LANGUAGE`; the compose file passes `ELEVENLABS_BASE_URL`, `ELEVENLABS_API_KEY`, `ELEVENLABS_MODEL_ID`, and `ELEVENLABS_VOICE_ID` through.

## Vertical Reframing CLI

`reframe/reframe_backend.py` turns a capture or highlight clip into a vertical (or any other aspect ratio) rendition with the external `ffmpeg` and `ffprobe` binaries: it probes the source, chooses a focus point (`--focus-x`/`--focus-y`, centered by default, or `--model-focus` through an OpenAI-compatible `/chat/completions` endpoint), crops the largest rectangle of the target aspect around that point, scales it, and encodes H.264/AAC MP4. `--dry-run` prints the plan as JSON without encoding. See [vertical reframing](vertical-reframing.md) for the full option reference and the highlight-clip workflow.

```bash
python3 examples/ai-backends/reframe/reframe_backend.py \
  --input highlight.mp4 --output vertical.mp4 --aspect 9:16
docker build -t liveforge-reframe:local examples/ai-backends/reframe
docker run --rm -v "$PWD:/work" liveforge-reframe:local \
  --input /work/highlight.mp4 --output /work/vertical.mp4
```

## Transcript Summarizer CLI

`summarize/summarize_backend.py` reads finalized segments from `GET /api/v1/transcripts/{stream_key}` (or `--transcript-file`), sends timestamped lines to an OpenAI-compatible `/chat/completions` endpoint, validates and bounds the JSON reply, and stores it with `PUT /api/v1/transcripts/insights/{stream_key}`; `--dry-run` prints the insight without storing it. Environment defaults: `LIVEFORGE_URL`, `LIVEFORGE_TOKEN`, `OPENAI_BASE_URL`, `OPENAI_API_KEY`, `OPENAI_MODEL`. See [rolling transcripts](transcript.md) for the insight API and [AI backend examples](ai-backend-examples.md) for the rest of the stack.

## Subtitle Translator CLI

`translate/translate_subtitles.py` polls `GET /api/v1/transcripts/{stream_key}`, translates each unseen segment into the target languages through an OpenAI-compatible `/chat/completions` endpoint (in batches of up to 8 lines, expecting a JSON `{"lines": [...]}` reply), and posts the cues to `POST /api/v1/subtitles/{stream_key}` in requests of at most 32 cues; `--dry-run` prints the cues without posting them. Environment defaults: `LIVEFORGE_URL`, `LIVEFORGE_TOKEN`, `TRANSLATE_LANGUAGES`, `OPENAI_BASE_URL`, `OPENAI_API_KEY`, `OPENAI_MODEL`. See [translated subtitles](translated-subtitles.md) for the language tags, batching, and error handling.

## AI Participant Publisher

`avatar/avatar_publisher.py` reads a script (`--script-file` plain text or JSON, or `--text`), requests one 16-bit mono WAV clip per line from the dub backend `POST /dub`, joins them with pauses into one program WAV, and publishes it with an external `ffmpeg` over WHIP (`-f whip` to `<whip-url>/<stream_key>`, requiring the ffmpeg WHIP muxer) or RTMP (`-f flv` to `<rtmp-url>/<stream_key>`). The video is a looped avatar image (`--image`), a looped avatar video (`--video`), or a generated solid color; `--loop` repeats the program and `--dry-run` prints the redacted plan without TTS or ffmpeg. Environment defaults: `TTS_BACKEND_URL`, `LIVEFORGE_WHIP_URL`, `LIVEFORGE_RTMP_URL`, `LIVEFORGE_TOKEN`, `FFMPEG_BIN`, `AVATAR_WORK_DIR`, `AVATAR_LANGUAGE`, `AVATAR_VOICE`. See [AI participant](ai-participant.md) for the script format, WHIP/RTMP details, and the voiceai interaction flow.

## Layout Compositor

`layout/layout_compositor.py` reads 2 to 9 live `--input` URLs with an external `ffmpeg`, builds a `-filter_complex` graph for `--layout grid`, `hstack`, `vstack`, `pip`, or `switch`, maps the audio of `--audio-input` (default `0`), and publishes H.264 with AAC (RTMP) or Opus (WHIP) to `<whip-url>/<stream_key>` or `<rtmp-url>/<stream_key>`. `pip` overlays input 1 on input 0 (`--pip-width`, `--pip-position`, `--margin`); `switch` overlays inputs 1..N-1 over input 0 during non-overlapping `--switch INDEX:START_MS-END_MS` windows. `--dry-run` prints the redacted plan without running ffmpeg. Environment defaults: `LIVEFORGE_WHIP_URL`, `LIVEFORGE_RTMP_URL`, `LIVEFORGE_TOKEN`, `FFMPEG_BIN`. See [multi-camera layout](multicamera-layout.md) for every layout and the schedule rules.

## Danmaku Bridge

`danmaku/danmaku_bridge.py` reads a neutral JSON Lines feed from standard input or `--file` (objects with `text`, optional `name`, `kind` = `bot` or `system`, and `id` dedupe key), skips invalid lines with a warning, deduplicates recent `id` values (`--dedupe-size`), and posts each message to `POST /api/v1/chat/streams/{stream_key}` with a `chat:write` bearer token at `--rate` messages per second. HTTP `401`/`403` stop the bridge; `429`, `5xx`, and network errors retry (`--retries`, `--retry-delay`). `--dry-run` validates without posting. Environment defaults: `LIVEFORGE_URL`, `LIVEFORGE_TOKEN`. The bridge speaks no platform protocol; see [danmaku bridge](danmaku-bridge.md) for the authorization cautions and the line schema.

## Voice Backend

`voice/voice_backend.py` accepts one WebSocket connection per call at `ws://.../voice` and auto-detects the wire protocol from the first message:

- `twilio`: Twilio Media Streams JSON at 8 kHz μ-law. LiveForge connects as the Twilio side and first sends `connected` and `start` events; the backend sends `media` events (base64 μ-law, 160-byte 20 ms chunks), `mark`, and `clear` events.
- `liveforge`: the native protocol. The first message is a JSON `start` with `sample_rate` 8000, 16000, or 24000; audio is binary PCM16 little-endian 20 ms chunks in both directions, with JSON control messages (`clear`, `mark`, `dtmf`, `speech_start`, `speech_end`, `stop`).

The demo bot logs every protocol message so it doubles as a wire trace: it plays a greeting tone and requests a `mark` on call start, watches caller audio energy, and when the caller speaks for `VOICE_TRIGGER_FRAMES` consecutive 20 ms frames above `VOICE_THRESHOLD_DB` it sends `clear` (barge-in), plays a beep, and requests a `mark` receipt. A `dtmf` message plays a short beep; `stop` ends the session.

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

To use the native protocol instead of the example's `twilio` protocol, set `voiceai.protocol: liveforge` (and optionally `sample_rate: 16000` or `24000`); the endpoint stays `ws://voice-backend:9100/voice`.

With `voiceai.protocol: twilio`, LiveForge serves the Twilio-compatible hang-up endpoint `POST /2010-04-01/Accounts/{account_sid}/Calls/{call_sid}` when `voiceai.twilio.auth_token` is set, using HTTP Basic with `account_sid` as the username. Leave both values empty to disable the endpoint (it returns `404`).

### Pipecat Bot

`voice/pipecat_twilio_bot.py` is an optional Pipecat integration built on `TwilioFrameSerializer`. It requires the packages in `voice/requirements-pipecat.txt` (`pipecat-ai==1.19.0`) and provider API keys, so it runs under the `pipecat` compose profile:

```bash
# .env: set DEEPGRAM_API_KEY, GOOGLE_API_KEY, CARTESIA_API_KEY,
#      TWILIO_ACCOUNT_SID, and TWILIO_AUTH_TOKEN (matching voiceai.twilio)
docker compose --profile pipecat up -d --build pipecat-bot
```

Then point `voiceai.endpoint` at `ws://pipecat-bot:9200/voice` and recreate `liveforge`. `LIVEFORGE_BASE_URL=http://liveforge:8090` makes the serializer's automatic hang-up REST call target LiveForge's compatibility endpoint instead of Twilio. The transport disables the `Origin` check (`allowed_origins=[]`) because LiveForge's WebSocket client sends no `Origin` header. The dependency-free `voice_backend.py` is the default service and the one covered by the self-tests; `pipecat_twilio_bot.py` is syntax-checked only.

### Pipecat Realtime Bot

`voice/pipecat_realtime_bot.py` is the speech-to-speech variant: instead of separate STT, LLM, and TTS services it connects the Twilio serializer to one realtime model selected with `REALTIME_PROVIDER` (`openai` for OpenAI Realtime, `gemini` for Gemini Live), so turn detection is server-side and the pipeline is only the transport, the context aggregator pair, and the realtime service. It requires `voice/requirements-realtime.txt` (`pipecat-ai[google,openai,websocket]==1.19.0`) and one provider API key, so it runs under the `realtime` compose profile:

```bash
# .env: set REALTIME_PROVIDER and OPENAI_API_KEY or GOOGLE_API_KEY, plus
#      TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN (matching voiceai.twilio)
docker compose --profile realtime up -d --build realtime-bot
```

Then point `voiceai.endpoint` at `ws://realtime-bot:9200/voice` and recreate `liveforge`. The service publishes host port 9202. The bot validates the provider and its API key at startup, reports `{"status":"ok","provider":...,"model":...}` on `GET /healthz`, and starts each call with a short greeting after the model's system instruction. Like the other Pipecat bot it is syntax-checked only. See [voice agent quickstart](voice-agent-quickstart.md) for the published-image walkthrough and the provider tables.

## Diagnostics And Verification

Publish a test stream and inspect the running stack:

```bash
curl -s http://127.0.0.1:9000/healthz
curl -s http://127.0.0.1:8090/api/v1/server/health

ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 \
  -f lavfi -i sine=frequency=440:sample_rate=48000 \
  -c:v libx264 -preset veryfast -tune zerolatency -g 50 -c:a aac \
  -f flv rtmp://127.0.0.1:1935/live/demo

curl -s -c /tmp/lf.cookies -X POST http://127.0.0.1:8090/console/login \
  -d 'username=admin&password=admin&redirect=/console/ai'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/analyze/status
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/transcripts/live/demo
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/transcripts/search?q=window'
curl -s -b /tmp/lf.cookies 'http://127.0.0.1:8090/api/v1/transcripts/live/demo?format=srt'
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/highlights
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/highlights/status
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/aigc/status
curl -s -b /tmp/lf.cookies http://127.0.0.1:8090/api/v1/chat/status
curl -s http://127.0.0.1:9400/healthz
curl -s http://127.0.0.1:8080/live/demo/master.m3u8
```

While the stream publishes, the default `mock` analysis backend emits one `object` event per raw-video window and one `transcript` event per audio window, and the named `asr` backend sends pcm16k audio windows to the mock ASR backend, which also emits `transcript` events. The transcript module collects them under `live/demo`, the subtitle bridge serves them as a WebVTT HLS subtitle track, and the highlight module turns matching analysis events into rewind clips cut from the DVR segments. The console AI operations workspace at `http://127.0.0.1:8090/console/ai` shows the same status through the management APIs.

Self-tests from the repository root:

```bash
python3 -m unittest discover -s examples/ai-backends/tests -v
python3 -m py_compile examples/ai-backends/analyze/analyze_backend.py \
  examples/ai-backends/asr/asr_backend.py \
  examples/ai-backends/chatbot/chat_bot.py \
  examples/ai-backends/danmaku/danmaku_bridge.py \
  examples/ai-backends/dub/dub_backend.py \
  examples/ai-backends/dub/dub_publisher.py \
  examples/ai-backends/reframe/reframe_backend.py \
  examples/ai-backends/summarize/summarize_backend.py \
  examples/ai-backends/translate/translate_subtitles.py \
  examples/ai-backends/avatar/avatar_publisher.py \
  examples/ai-backends/layout/layout_compositor.py \
  examples/ai-backends/voice/websocket_mini.py \
  examples/ai-backends/voice/voice_backend.py \
  examples/ai-backends/voice/pipecat_twilio_bot.py \
  examples/ai-backends/voice/pipecat_realtime_bot.py
go test ./config -run TestAIExample -count=1
```

The Python suites use only the standard library and loopback sockets (Python 3.10+). They cover the analysis mock mode, the VLM mode against a fake OpenAI-compatible upstream, HTTP error mapping, the ASR `mock`, `whisper`, and `deepgram` modes against fake transcription upstreams, the chat bot webhook and moderation contracts (signature verification, reply posting, loop prevention, retry deduplication, mock and OpenAI modes against fake LiveForge and OpenAI-compatible servers), the dub backend `mock`, `openai`, and `elevenlabs` modes against fake speech upstreams, the companion publisher scheduler (segment placement, timeline reset, ffmpeg restarts, catch-up), the reframe CLI (crop geometry, probe and frame extraction, model focus, dry-run plans, exit codes), the summarize CLI (prompt building, reply parsing and bounds, transcript fetch, insight PUT, dry-run), the subtitle translator CLI (language canonicalization, reply parsing, batching, dedupe, dry-run, exit codes), the AI participant publisher CLI (script parsing, WAV assembly, TTS requests, WHIP/RTMP ffmpeg commands, dry-run, exit codes), the layout compositor CLI (size and switch parsing, filtergraphs for every layout, WHIP/RTMP commands, dry-run, exit codes), the danmaku bridge CLI (line parsing and bounds, chat API posting, dedupe, rate limiting, retries, fatal errors), the G.711 μ-law codec, both voice wire protocols over a real WebSocket server, and CLI smoke tests for all entrypoints. The Go test loads `liveforge.example.yaml` through `config.Load` and verifies that the compose build contexts, ports, environment, health-check dependencies, and endpoint host names match the example configuration.

## Recovery And Rollback

- A failed `docker compose up` usually means the base images cannot be pulled; fix registry access or validate offline with `docker compose config`.
- `analyze` jobs failing with `jobs_failed`: check `analyze-backend` logs and `GET /api/v1/analyze/status`; `mock` mode needs no external service, so failures point at networking or configuration.
- VLM jobs returning `422`: the job had no JPEG frames. Confirm the session or named backend uses `format: jpeg` with `sampling: keyframes` or `fps:N`, and that the LiveForge image has the `ffmpeg` CLI.
- ASR jobs returning `422`: the `asr` named backend must send audio-only `pcm16k` windows (`video: false`, `audio: true`, `audio_format: pcm16k`). Check `GET /api/v1/analyze/status` for the `asr` backend session and `docker compose logs asr-backend`.
- No dub rendition in the HLS master playlist: confirm the stack was started with `--profile multilingual`, `http_stream.dubs` is enabled with the same suffix as `DUB_SUFFIX`, the source stream has transcript segments, and `dub-publisher` logs show the companion publishing to `rtmp://liveforge:1935`.
- Highlights stay `failed`: the rewind clip needs retained DVR segments for the stream (check `dvr` is enabled and `GET /api/v1/highlights/status` `last_error`); without a retained range the module falls back to a live clip, which needs the stream to be publishing.
- Snapshots or JPEG frames fail with ffmpeg unavailable: rebuild the derivative image (`liveforge:ffmpeg-local`) and recreate the stack with `LIVEFORGE_IMAGE=liveforge:ffmpeg-local`.
- Chat messages are broadcast without a bot reply: check `GET /api/v1/chat/status` for `moderation_errors` and `last_error`, `docker compose logs chat-bot`, and that the `notify` endpoint lists `on_chat_message` in `events`. A `401` in the bot log means `CHATBOT_WEBHOOK_SECRET` differs between the bot and the `notify` endpoint secret; a `502` means the bot could not post its reply to `CHATBOT_API_BASE` (the example config disables API authentication, so `CHATBOT_TOKEN` can stay empty).
- To roll back, stop the stack with `docker compose down` (add `-v` to remove the `liveforge-data` volume); nothing outside `examples/ai-backends/` is modified.

## Security Notes

- Local development only: set `api.auth.bearer_token` or named tokens and enable TLS, and change the console credentials, before exposing the API.
- Never commit a filled `.env`; `.gitignore` excludes it.
- The analyze, ASR, dub, and chat bot backends accept unauthenticated `POST` requests. The chat bot verifies `X-Signature` on `/webhook` when `CHATBOT_WEBHOOK_SECRET` is set, but `/moderate` is unauthenticated. Keep them on a private network or behind an authenticating reverse proxy.
- `OPENAI_API_KEY`, `WHISPER_API_KEY`, `DEEPGRAM_API_KEY`, `TTS_API_KEY`, `ELEVENLABS_API_KEY`, and the realtime bot's provider keys are sent only to their configured base URLs and are never logged (startup logs report `key=set` or `key=unset`).
- Jobs and voice streams carry media over plain HTTP/WebSocket in this local stack; use TLS (`https://`, `wss://`) and backend `headers` for credentials in production.

Related recipes: [media analysis](analysis-backend.md), [sampling and image frames](analyze-sampling.md), [voice AI bridge](voice-ai-bridge.md), [voice agent quickstart](voice-agent-quickstart.md), [AI latency metrics](ai-metrics.md), [automatic highlights](ai-highlights.md), [vertical reframing](vertical-reframing.md), [multi-camera layout](multicamera-layout.md), [HLS subtitles](hls-subtitles.md), [translated subtitles](translated-subtitles.md), [AI participant](ai-participant.md), [danmaku bridge](danmaku-bridge.md), [dub audio renditions](dub-audio-renditions.md), [viewer chat](viewer-chat.md), [console AI operations](console-ai-operations.md), and [local Docker deployment](docker-local.md).
