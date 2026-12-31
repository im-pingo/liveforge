<div align="center">

# LiveForge

**High-performance multi-protocol live streaming server written in Go**

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![CI](https://github.com/im-pingo/liveforge/actions/workflows/ci.yml/badge.svg)](https://github.com/im-pingo/liveforge/actions/workflows/ci.yml)

**[Documentation](docs/README.md)** · **[Quickstart](docs/quickstart.md)** · **[FAQ](docs/faq.md)** · **[简体中文](README.zh-CN.md)** · **[日本語](README.ja.md)**

</div>

---

LiveForge is a modular live streaming media server that ingests, transmuxes, and delivers audio/video in real time. It supports RTMP, RTSP, SRT, WebRTC (WHIP/WHEP), HLS, LL-HLS, DASH, HTTP-FLV, FMP4, GB28181, and WebSocket streaming from one server binary. The default build has no native FFmpeg requirement; optional audio transcoding requires the `audiocodec` build tag, CGO, and FFmpeg/libav libraries.

![LiveForge Console: Streams live inventory with the 60-second trend detail row](docs/images/console-streams.png)

## Five-Minute Quickstart

1. **Start the server** — run a released image (verify the tag exists and prefer a versioned release over `latest`), or build from source:

   ```bash
   docker run -d --name liveforge \
     -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
     -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
     ghcr.io/im-pingo/liveforge:vX.Y.Z
   ```

   ```bash
   git clone https://github.com/im-pingo/liveforge.git
   cd liveforge
   go build -o liveforge ./cmd/liveforge
   ./liveforge -c configs/liveforge.yaml
   ```

2. **Publish a test stream**:

   ```bash
   ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
     -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
     -c:a aac -f flv rtmp://localhost:1935/live/demo
   ```

3. **Watch it** — open `http://localhost:8090/watch/live/demo`, or use `http://localhost:8080/live/demo.m3u8` (HLS), `http://localhost:8080/live/demo.flv` (HTTP-FLV), or `http://localhost:8080/live/demo.mpd` (DASH).

4. **Open the Console** — `http://localhost:8090/console` (the sample configuration uses `admin` / `admin`; `liveforge init` prints a generated password). Add `?lang=zh-CN` or use the topbar language selector for Simplified Chinese.

> The sample configuration `configs/liveforge.yaml` is for local development. It disables authentication and TLS and uses the development console credentials `admin/admin`; never use it for public exposure. For anything beyond local evaluation, generate a token-authenticated configuration with `liveforge init` (see [Quick Start](#quick-start)) or use the deployment assets under [`deploy/`](deploy).

Full steps: [docs/quickstart.md](docs/quickstart.md) · [中文快速上手](docs/zh-CN/quickstart.md) · [日本語クイックスタート](docs/ja/quickstart.md) · [README.zh-CN.md](README.zh-CN.md) · [README.ja.md](README.ja.md) · [FAQ and troubleshooting](docs/faq.md) · [Documentation index](docs/README.md).

## Highlights

| | Feature | Description |
|-|---------|-------------|
| 🔀 | **Any-to-any protocol bridge** | Push RTMP, pull via WebRTC; push WebRTC, pull via HLS — any combination works |
| 🎵 | **On-demand audio transcoding** | Automatic codec bridging (AAC ↔ Opus ↔ G.711 ↔ MP3) between protocols, powered by FFmpeg/libav |
| 🧠 | **Externalized AI plane** | Optional analysis, moderation, transcripts, capture, automatic highlights, alarm enrichment, SIP voice AI, and viewer chat with external moderation and chat bots — all out-of-process, bounded, MCP-managed, and privacy-gated |
| 📡 | **GB28181 video surveillance** | Full SIP signaling stack, device registration, live invite, playback, PTZ control, alarm handling — plus a built-in device simulator for testing |
| 🌐 | **Multi-protocol cluster** | Origin-edge cascading via RTMP / SRT / RTSP / RTP / GB28181 with HTTP scheduler callback for dynamic topology |
| ⚡ | **LL-HLS** | Low-Latency HLS with fMP4 partial segments, blocking playlist reload (`_HLS_msn`/`_HLS_part`), and delta playlist updates |
| 🖥️ | **Web console** | Permission-aware tabs for Streams, GB28181, AI Operations, Config, Cluster, SIP Calls, Storage, and Security; Recent Audit is inside Security; grouped as Workspace, AI, Operations, and System; English and Simplified Chinese UI with a dark/light theme; Streams has stable rows with inline four-metric trends; `/console/publish` is a WHIP/SIP/GB28181 broadcaster workspace; the AI Operations tab covers moderation review with snapshots/clips, automatic highlights, transcript live view and search, analysis sessions, voice calls, quotas, privacy consent, and viewer chat; Security manages self-service API keys and MFA enrollment |
| 🎬 | **Watch and embed pages** | Shareable `/watch/{stream}` and `/embed/{stream}` pages with the official `liveforge-player.js` (WebRTC → HLS → FLV fallback, simulcast layer selection, AIGC badge, QoE beacons), viewer tokens, and Go, Python, and JavaScript SDK clients |
| 🛡️ | **Production-ready** | Slow consumer protection (EWMA frame dropping), GCC congestion control, per-IP rate limiting, Prometheus metrics |

## AI Architecture And Capabilities

LiveForge treats AI as an externalized capability plane. The server is the media bus, the policy point, and the control plane; models, ASR, vision, LLM, and TTS run outside the process. Every AI feature is optional, bounded, and disabled by default. The result is a single Go binary that can analyze media, moderate content, transcribe speech, capture evidence, enrich alarms, and bridge voice agents without embedding a model runtime or putting inference on the media path.

![LiveForge Console AI Operations workspace: moderation review queue, recent captures, transcript live view, analysis sessions, voice AI calls, tenant quotas, and privacy consent](docs/images/console-ai-operations.png)

Chinese guides: [AI 运维指南](docs/zh-CN/ai-operations.md) · [控制台指南](docs/zh-CN/console.md) · [部署指南](docs/zh-CN/deployment.md) · [配置指南](docs/zh-CN/configuration.md).

### Design Principles

| Principle | What it means in practice |
| --- | --- |
| **Inference stays external** | `analyze` posts bounded jobs or streams WebSocket windows to an HTTP/WebSocket backend and receives events; `voiceai` exchanges PCM16 with a duplex WebSocket backend. No model, GPU runtime, Python, or weights are linked into LiveForge. |
| **Encoded frames only** | Analysis jobs carry H.264/H.265 Annex-B, AAC/Opus/G.711 payloads, timestamps, and sequence headers. The server never decodes video for AI. |
| **One in-process bus** | Modules communicate through `core.EventBus` hooks and small `core` interfaces; protocol and AI modules never import each other. |
| **Off by default, bounded by construction** | Every module sits behind `*.enabled: false`. Queues, windows, retained hits, transcripts, artifacts, sessions, and consent records have fixed caps; overload drops or rejects instead of growing without bound. |
| **The media path never waits** | Analysis reads from its own ring-buffer cursor while publishers keep writing. Slow backends fill bounded queues that drop; quota checks are constant-time; no AI hook sits on the frame-copy path. |
| **Control-plane parity** | Every capability has REST management, and loaded modules extend the MCP tool set, resources, and prompts. Mutating MCP tools require the same RBAC permission, confirm destructive actions through input-required round trips, and write the same audit log as REST. |
| **Privacy is enforced** | The optional `privacy` module redacts text before storage and gates analysis, transcripts, and recording with per-stream consent. |

### End-To-End Architecture

```text
RTMP / RTSP / SRT / WHIP / GB28181
                  │
                  ▼
       core.StreamHub — encoded AVFrame, GOP cache, RingBuffer
        │            │                 │
        │            │                 └── voiceai ── SIP call (G.711; G.722/Opus with audiocodec)
        │            │                          │
        │            │                          └── duplex WebSocket ── PCM16 8 kHz ── ASR/LLM/TTS
        │            │
        │            └── capture ── JPEG snapshot / fMP4 clip ── local disk or S3
        │
        └── analyze ── HTTP jobs or streaming WebSocket ── ASR / vision / LLM backend
                           │
                           ▼
                     bounded events
                           │
                    core.EventBus
        ┌──────────────────┼───────────────────┬────────────────────┐
        ▼                  ▼                   ▼                    ▼
     notify           transcript          moderation          alarm_enrich
   (webhooks)      (rolling text)     (rules + review)    (alarm → snapshot/clip + events)
                           │                   │
                           ▼                   ▼
                  JSON / WebVTT API      review queue / kick

Backend or app ── POST /api/v1/subtitles, /api/v1/metadata ──▶ HLS WebVTT tracks
                                                                (per language), burned-in variant,
                                                                dub audio renditions,
                                                                fMP4 emsg, WebRTC DataChannel
```

A publish enters `core.StreamHub` once. AI modules attach consumers to that stream or to the event bus; only the optional `aigc` label can append an SEI message to keyframes at the stream write path, and no module changes how frames are ingested, cached, or delivered to protocol subscribers. Viewer-facing subtitle and metadata tracks are written through their own APIs; the transcript store and analysis events populate them only when the opt-in `http_stream.subtitles.bridge` or `http_stream.metadata.bridge` is enabled.

### Module Map

| Module | Responsibility | External dependency | Primary settings | Recipe |
| --- | --- | --- | --- | --- |
| `analyze` | GOP-aligned analysis windows as HTTP jobs or one streaming WebSocket per session, with bounded events back | HTTP or WebSocket analysis backend | `analyze.*`, `analyze.mode` | [analysis](docs/recipes/analysis-backend.md), [streaming](docs/recipes/analyze-streaming.md) |
| `capture` | JPEG snapshots and fMP4 clips from live streams | `ffmpeg` for snapshots only | `capture.*`, `capture.storage` | [capture](docs/recipes/media-capture.md), [artifact storage](docs/recipes/artifact-storage.md) |
| `highlight` | Automatic highlight clips from analysis, moderation, and alarm events using DVR rewind or live clips | `capture`; `dvr` for rewind clips | `highlight.*` | [AI highlights](docs/recipes/ai-highlights.md) |
| `transcript` | Rolling per-stream text with time/text filters, WebVTT/SubRip output, cross-stream search, AI summary/chapter insights, and optional file/S3 persistence with export and erase | none | `transcript.*` | [transcript](docs/recipes/transcript.md) |
| `moderation` | Ordered rules and per-room policies over analysis events, review queue, publisher kick, viewer-side mute, cut, or slate with `stream.delay_ms` pre-air delay, and optional hit persistence | `analyze` | `moderation.*`, `stream.delay_ms` | [moderation](docs/recipes/moderation.md), [pre-air moderation](docs/recipes/pre-air-moderation.md) |
| `chat` | Per-stream viewer chat WebSocket with likes, bot and system posts, a pinned product card, chat tokens, external moderation, and `on_chat_message` webhooks | HTTP moderation classifier and chat bot (optional) | `chat.*` | [viewer chat](docs/recipes/viewer-chat.md) |
| `alarm_enrich` | GB28181 alarm → live channel → snapshot/clip → recent events → enriched event | `gb28181`, `capture` | `alarm_enrich.*` | [alarm enrichment](docs/recipes/alarm-enrichment.md) |
| `voiceai` | Duplex voice bridge for SIP calls: selectable 8/16/24 kHz PCM or Twilio Media Streams protocol, outbound dial with allowlist/rate limit, mark receipts, VAD barge-in, DTMF, REFER transfer, mono/duplex recording, ASR write-back | SIP gateway and a WebSocket backend; `audiocodec` for G.722/Opus | `voiceai.*` | [voice AI](docs/recipes/voice-ai-bridge.md) |
| `quota` | Ordered tenant limits and rolling cost metrics | none | `quota.*` | [tenant quotas](docs/recipes/tenant-quotas.md) |
| `billing` | Per-tenant usage metering over calendar-month periods with priced statements, CSV export, and optional persistence | none (`quota` for tenant names) | `billing.*` | [billing](docs/recipes/billing.md) |
| `restream` | Multi-destination RTMP/RTMPS/SRT forwarding with platform presets, URL templates, backup failover, and dub-stream targeting | none | `restream.*` | [restream](docs/recipes/restream.md) |
| `playout` | 24/7 scheduled VOD-as-live channels from files, completed local recordings, and retained DVR segments via external ffmpeg, with EPG JSON/XMLTV and start/stop/switch control | `ffmpeg`; optional `record`, `dvr` | `playout.*` | [playout](docs/recipes/playout.md) |
| `privacy` | PII redaction, per-stream AI consent, and optional consent persistence with export and erase | none | `privacy.*` | [privacy controls](docs/recipes/privacy-controls.md) |
| `aigc` | Stream-level AIGC labels: publish-parameter or API declaration, EU AI Act Article 50 disclosure template, GB 45438 Appendix E metadata export, keyframe SEI injection, inbound SEI and C2PA manifest detection, HLS/fMP4 metadata, burn-in cue | none | `aigc.*` | [AIGC labeling](docs/recipes/aigc-labeling.md) |

### Analysis Paths

`analyze` is the entry point for external media intelligence. It taps encoded frames from streams matching `analyze.stream_pattern`, runs no model in-process, and decodes only when a session requests JPEG frames through an external `ffmpeg` process or 16 kHz PCM audio.

- **Jobs mode** (`analyze.mode: jobs`) posts bounded JSON jobs to an HTTP backend. A video window starts at a keyframe, closes at the next keyframe after `interval`, and carries encoded frames plus sequence headers. A pure-audio stream degrades to interval-based audio windows.
- **Stream mode** (`analyze.mode: stream`) keeps one WebSocket per session. The server sends `start` followed by `type: "window"` messages (schema 2); the backend replies with `type: "events"`. A dropped socket reconnects with 1s→30s backoff and resends the same `start`; a bounded send queue drops the newest windows instead of blocking the stream.
- **Sessions** can start automatically on publish, on alarm or moderation events (`analyze.triggers`), or manually through `POST /api/v1/analyze/sessions` (`analyze:write`) and the matching MCP tools. Several sessions may run per stream across named `analyze.backends` and sampling policies up to `analyze.max_sessions_per_stream` (default 4); starting beyond the limit returns `409`. Sessions starting mid-GOP backfill the cached GOP before the live cursor.
- **Sampling and formats**: `sampling: keyframes` or `fps:N` keeps video keyframes; `format: jpeg` converts sampled frames to JPEG images through `ffmpeg` for vision models; `audio_format: pcm16k` converts audio to 16 kHz mono PCM (`audiocodec` build tag for compressed codecs) and `vad: true` drops silent audio-only windows. See [analyze sampling](docs/recipes/analyze-sampling.md).
- **Cluster dedup** (`analyze.cluster_dedup`, default on): RTMP and SRT relays carry an HMAC stream-key marker and RTP/GB28181 pushes are marked by authenticated signaling; the receiving node recognizes them and skips analysis, so origin and edge do not analyze the same stream twice. RTSP relays are not marked. The marker is never logged, and the token never appears in URLs or status output.

Results are emitted as `core.EventAnalysisResult` through the event bus. `notify` maps them to `on_analysis` webhooks; `transcript` and `moderation` consume them in-process. Queue depths, dropped windows, reconnects, and quota/consent skips are reported by `GET /api/v1/analyze/status` (`server:read`).

### Capture, Evidence, And Alarm Enrichment

`capture` turns a live stream into evidence without exposing the media path:

- **Snapshots** decode the newest video keyframe already in the GOP cache (falling back to the next keyframe) into one JPEG in an external `ffmpeg` process (H.264/H.265). **Clips** remux encoded frames into fragmented MP4 in-process, starting with GOP-cache pre-roll so they open on a keyframe immediately and ending on the next GOP boundary after the requested duration; AAC/MP3/Opus audio is copied, other audio is omitted and marked. **Rewind clips** accept `from`/`to` (RFC 3339 wall clock or media DTS) and remux the overlapping DVR segments, aligned to the last keyframe at or before `from`.
- Artifacts are bounded by count, size, age, and per-capture timeouts, and are served through `GET /api/v1/captures/{capture_id}/content` with `streams:read`. `capture.storage: s3` uploads completed artifacts to the configured S3-compatible bucket and streams them back through ranged reads.
- **Alarm enrichment** (`alarm_enrich`) correlates a GB28181 alarm with a live channel of the reporting device, captures a JPEG snapshot and optionally a clip through the capture service, attaches recent analysis events, and emits `on_alarm_enriched`. Capture failures are recorded as `snapshot_error`/`clip_error` and the enriched event is still emitted.

### Transcripts And Viewer Delivery

Text results are stored by the transcript module and delivered to viewers through explicitly written channels, or copied automatically when the opt-in bridges are enabled. A backend or application that wants live captions posts cues to the subtitle API; setting `http_stream.subtitles.bridge.enabled` copies finalized transcript segments into per-language subtitle tracks, and `http_stream.metadata.bridge.enabled` turns analysis events into timed metadata.

- **Rolling transcript** (`transcript`): finalized `transcript` events from `analyze` and direct `POST /api/v1/transcripts/{stream_key}` ingest are retained per stream with time, text, language, and speaker metadata. `GET` returns JSON with `since_ms`, `until_ms`, `q`, and `limit`, or a WebVTT document with `format=vtt` or SubRip with `format=srt`; `GET /api/v1/transcripts/search?q=` searches every retained transcript across streams; `DELETE` clears one stream. An external pipeline can `PUT` an AI summary and chapter outline to `/api/v1/transcripts/insights/{stream_key}`; JSON queries return it as `insight`. Transcripts survive publisher replacement and are intentionally in-memory unless `transcript.persist` is enabled.
- **HLS subtitle tracks**: cues posted to `POST /api/v1/subtitles/{stream_key}` (`subtitles:write`) carry an optional BCP-47 `language` tag (default `und`) and are served as per-language WebVTT renditions advertised through `EXT-X-MEDIA TYPE=SUBTITLES` in `master.m3u8` when `http_stream.subtitles.enabled` is true. Each language has its own playlist (`subtitles/<lang>.m3u8`, legacy `subtitles.m3u8` for `und`) and segments (`subtitles/<lang>/<seq>.vtt`); `max_languages` bounds how many tracks a stream may keep. Cue times use the stream's media DTS milliseconds.
- **Dub audio renditions**: with `http_stream.dubs.enabled`, publishing companion streams named `<key><suffix><language>` (for example `live/cam1@dub-ja`) are advertised as `EXT-X-MEDIA TYPE=AUDIO` renditions (plus an `Original` rendition) and served from `/{app}/{key}/dub/<lang>.m3u8` with timestamps aligned to the primary stream's program-time anchor.
- **Burned-in subtitles**: `http_stream.subtitles.burn_in` renders the default language's cues into a second HLS variant on demand with an external `ffmpeg` (libass + libx264), mirroring the source window's sequence numbers and discontinuities. H.264/AAC TS sources pass through untouched when no cues are present.
- **Timed metadata**: events posted to `POST /api/v1/metadata/{stream_key}` (`metadata:write`) are written as fMP4 `emsg` boxes ahead of LL-HLS parts and `/{app}/{key}.mp4` fragments, and WebRTC viewers receive them on the `liveforge.metadata` DataChannel. H.264 SEI from the publisher is preserved in remuxed samples.
- **Playlist date ranges**: live TS HLS and LL-HLS playlists carry `EXT-X-PROGRAM-DATE-TIME` (LL-HLS also marks the in-progress segment's parts) and `EXT-X-DATERANGE` tags for timed metadata (`CLASS="com.liveforge.metadata"`) and subtitle cues (`CLASS="com.liveforge.subtitle"`, with `X-LIVEFORGE-LANGUAGE`) overlapping the playlist window, alongside the AIGC date ranges. Event times map linearly from the playlist's program-time anchor.
- **Opt-in bridges**: `http_stream.subtitles.bridge` consumes `core.EventTranscript` payloads (redacted text, language, speaker) and appends them to per-language cue tracks; `http_stream.metadata.bridge` turns `core.EventAnalysisResult` events (filtered by `event_types`) into `urn:liveforge:analysis` timed metadata, redacting text and nested data through the privacy module and fitting each payload within `max_event_bytes`. Both are disabled by default and bounded by `stream_pattern`.

### Moderation And Review

`moderation` evaluates ordered rules against bounded analysis events: event type, label membership, and minimum confidence. `moderation.policies` override the top-level rules for matching rooms; the first pattern wins, and unmatched streams fall back to the default rules. Each match becomes a retained hit with a cooldown per stream and rule.

- Hits start `open` and move through `acknowledged` and `resolved` in a review queue. The reviewer is the authenticated principal; reopening clears review fields, and resolving without a note keeps an earlier note.
- `action: kick` disconnects only the publisher whose ID and generation produced the analyzed window; a replacement publisher is never disconnected.
- `action: mute` replaces viewer audio in the matched DTS window with pre-encoded silence frames (G.711A `0xD5`, G.711U `0xFF`, Opus `F8 FF FE`; other codecs drop the frame) without decoding; `action: cut` drops viewer output from the window start until the first keyframe at or after the window end; `action: slate` disconnects the publisher and plays `moderation.slate_stream` for up to `slate_duration`. Mute and cut affect viewer output only; internal consumers keep the live stream. Blur requires decoding and is not implemented in-process.
- Set `stream.delay_ms` (0–60000, default 0) to hold viewer outputs behind the live edge so analysis and moderation can react before viewers see the window; analysis, moderation, recording, and DVR stay live. See [pre-air moderation](docs/recipes/pre-air-moderation.md).
- Hit text passes through the privacy redactor before it is retained.

Management: `GET /api/v1/moderation/events`, `GET /api/v1/moderation/reviews`, and `POST /api/v1/moderation/reviews/{hit_id}` (`moderation:review`, audited), plus the MCP read/action tools.

### Voice AI

`voiceai` bridges SIP calls to an external duplex voice backend over WebSocket; ASR, the LLM, and TTS stay outside the server.

- **Inbound** calls that match `voiceai.stream_pattern` publish into a stream and get a bridge. **Outbound** calls use `POST /api/v1/voiceai/calls` (`voiceai:call`, audited) with an Opus/G.722/PCMA/PCMU offer (G.711 only on portable builds), publish the remote side, and attach the bridge. Omitting the stream key generates one from `voiceai.outbound.stream_prefix`. Dial targets must match `voiceai.outbound.allowlist` and accepted dials are rate limited per window; transfers have their own allowlist and rate limit.
- **Protocols and rates**: the default `liveforge` protocol exchanges binary PCM16 at `voiceai.sample_rate` (8, 16, or 24 kHz). `voiceai.protocol: twilio` speaks Twilio Media Streams JSON events at 8 kHz μ-law so Pipecat-style Twilio serializers can connect directly, with a self-authenticated Twilio-compatible hang-up endpoint.
- **Codecs**: G.711 is pure Go; G.722 (16 kHz) and Opus (48 kHz) decode and encode through `pkg/audiocodec` on `audiocodec` builds, with resampling to and from the bridge-rate PCM the backend exchanges. Portable builds report `unsupported call codec` instead of silently degrading.
- **Controls**: energy VAD reports `speech_start`/`speech_end` and clears bot playback on barge-in; SIP INFO DTMF digits flow both ways; backend `mark` messages produce playback receipts after queued audio drains; the backend can request an in-dialog REFER transfer; dropped backend sockets reconnect with bounded backoff and `"resume": true` while the call stays up.
- **Recording and transcription**: 16-bit PCM WAV at the bridge rate is written locally or archived to S3, then posted to an HTTP ASR endpoint. The default recording is mono caller audio; `recording.duplex: true` records caller left and agent right as stereo. Returned segments are written into the transcript module with stable `call-<call_id>-<n>` IDs.
- **AI notice**: `voiceai.aigc_notice` forwards notice text in the backend `start` message and optionally plays a pre-recorded 8, 16, or 24 kHz mono WAV to the caller before the backend is dialed.

### Control Plane: REST And MCP

Every AI capability is manageable without touching the media plane.

| Surface | Representative endpoints | Permission |
| --- | --- | --- |
| Analysis | `POST, GET /api/v1/analyze/sessions`, `DELETE /{session_id}`, `GET /api/v1/analyze/status` | `analyze:write`, `server:read` |
| Capture | `POST /api/v1/captures/snapshot/{stream_key}`, `POST /api/v1/captures/clips/{stream_key}`, `GET /api/v1/captures` | `streams:read` |
| Highlights | `GET /api/v1/highlights`, `GET /api/v1/highlights/{highlight_id}`, `GET /api/v1/highlights/status` | `streams:read`, `server:read` |
| Moderation | `GET /api/v1/moderation/events`, `GET /api/v1/moderation/reviews`, `POST /api/v1/moderation/reviews/{hit_id}` | `server:read`, `moderation:review` |
| Transcript | `POST, GET, DELETE /api/v1/transcripts/{stream_key}`, `PUT, GET, DELETE /api/v1/transcripts/insights/{stream_key}`, `GET /api/v1/transcripts/search`, `GET /api/v1/transcripts/status` | `transcripts:write`, `streams:read`, `server:read` |
| Viewer chat | `GET /chat/{stream_key}` (self-authenticated WebSocket), `GET /api/v1/chat/status`, `GET, POST /api/v1/chat/streams/{stream_key}`, `DELETE /api/v1/chat/messages/{message_id}`, `PUT, DELETE /api/v1/chat/products/{stream_key}`, `POST /api/v1/chat/tokens` | `chat:write`, `chat:moderate`, `streams:read`, `server:read` |
| Voice AI | `POST, GET /api/v1/voiceai/calls`, `DELETE /{call_id}`, `GET /api/v1/voiceai/status`; Twilio-compatible `POST /2010-04-01/Accounts/{account_sid}/Calls/{call_sid}` (Basic auth, self-authenticated) | `voiceai:call`, `server:read` |
| Quota | `GET /api/v1/quota/status` | `server:read` |
| Restream | `GET /api/v1/restream/status` | `server:read` |
| Playout | `GET /api/v1/playout/status`, `GET /api/v1/playout/epg`, `GET /api/v1/playout/epg.xml`, `POST /api/v1/playout/channels/{name}/start`, `POST /api/v1/playout/channels/{name}/stop`, `POST /api/v1/playout/channels/{name}/switch` | `server:read`, `streams:read`, `playout:control` |
| Privacy | `GET /api/v1/privacy/status`, `GET, PUT, DELETE /api/v1/privacy/consent/{stream_key}` | `server:read`, `streams:read`, `privacy:manage` |
| AIGC | `GET /api/v1/aigc/status`, `GET /api/v1/aigc/templates`, `GET /api/v1/aigc/streams`, `GET, PUT, DELETE /api/v1/aigc/streams/{stream_key}` | `server:read`, `streams:read`, `aigc:write` |

The MCP control plane at `POST /mcp` (protocol 2026-07-28, stateless Streamable HTTP) reuses the same bearer tokens and console sessions. Its tool set is built per request from the authenticated principal:

- **Read tools**: `liveforge_list_streams`, `liveforge_get_stream`, `liveforge_server_info`, `liveforge_get_transcript` (when transcripts are enabled), `liveforge_snapshot` (when capture is enabled: one bounded JPEG image, at most 2 MiB, gated by privacy consent and capture quota), `liveforge_list_analyze_sessions`, `liveforge_list_moderation_reviews`, `liveforge_list_captures`, `liveforge_list_voice_calls`, and `liveforge_quota_status`.
- **Audited actions**: `liveforge_kick_publisher` (`streams:kick`), `liveforge_start_analysis_session` and `liveforge_stop_analysis_session` (`analyze:write`), `liveforge_review_moderation_hit` (`moderation:review`, reviewer taken from the principal), and `liveforge_dial_voice_call` and `liveforge_hangup_voice_call` (`voiceai:call`). Destructive or open-world actions (`kick_publisher`, `dial_voice_call`, `hangup_voice_call`) do not run on the first call: the server returns an input-required confirmation, and only an accepted, state-matched retry executes and audits the action.

Resources expose streams, stream detail, transcripts, and captures as `liveforge://` URIs; `subscriptions/listen` pushes `notifications/resources/updated` on stream, transcript, and capture events; and the prompts `liveforge_diagnose_stream` and `liveforge_moderation_review` guide an agent through read-only investigation. When `api.oauth.enabled` is true, the server publishes RFC 9728 protected-resource metadata at `/.well-known/oauth-protected-resource` and adds `WWW-Authenticate` challenges; `api.auth.tokens[].resources` optionally binds tokens to a resource audience (RFC 8707). Modules are advertised only when they are loaded; viewers never see mutating tools. REST and MCP share the same controller paths, so validation, quota `429`s, consent `403`s, and reviewer identity cannot drift. See [MCP control plane](docs/recipes/mcp-control-plane.md).

### Tenancy, Cost, And Backpressure

`quota` is admission-time backpressure, not a queue. Ordered tenant globs match the complete stream key; the first match wins and unmatched streams are unmanaged.

- **Concurrent limits**: `max_publishers` and `max_subscribers` reject at the protocol layer through synchronous hooks that run after authentication, so rejected credentials never consume capacity. `max_analyze_sessions` covers automatic and manual sessions; manual starts return `429`, automatic sessions are skipped and counted. `max_voice_calls` returns `429` and hangs up the dialed call before a bridge is attached. `max_capture_bytes` compares completed artifact bytes over the rolling window before creating a new artifact. `max_restream_destinations` caps how many restream destinations one stream may push to; streams over the limit are not restreamed and are counted as `rejected_restream`.
- **Cost metrics**: analysis media bytes, capture artifact bytes, and connected voice seconds are kept in 60 fixed buckets per tenant, so memory stays bounded. Analysis bytes are recorded at session end; voice seconds at bridge teardown.
- **Attachment accounting**: publisher and subscriber usage follows media actually attached to streams, so async stop events and HLS/DASH segment authorization cannot leak slots; verified cluster relays are not tenant usage.
- **No shared store**: there is no database or Redis dependency. By default every node enforces its own view; with `quota.scope: cluster`, nodes exchange per-tenant usage over `cluster.peers` (relay-token authenticated) so limits apply cluster-wide within one sync interval. `GET /api/v1/cluster/ai-events` merges recent AI events from every node. See [tenant quotas](docs/recipes/tenant-quotas.md) and [cluster relay operations](docs/recipes/cluster-relay-operations.md#peer-exchange).

### Privacy And Consent

`privacy` is the policy layer for AI data:

- **Redaction** runs before text is stored. Custom RE2 patterns run first, followed by the built-in `email`, `credit_card`, `ipv4`, and `phone` matchers; matches become `[redacted:name]`. It applies to transcript text (analysis events, HTTP ingest, voice ASR) and moderation hit text.
- **Consent** is recorded per stream for `analyze`, `transcript`, and `recording`. A grant with an empty purpose list covers all purposes; a denial stores none; streams without a record follow `privacy.consent.default` (`allow` by default). Denied analysis skips automatic sessions and returns `403` on manual starts; denied transcript drops analysis segments and returns `403` on ingest; denied recording skips the voice recorder while the call continues.
- Records are bounded to 4096 streams, survive a configuration reload, and reset on restart. Redaction is pattern-based best effort, not named-entity recognition. See [privacy controls](docs/recipes/privacy-controls.md).

### AIGC Labeling

`aigc` labels AI-generated streams without decoding media:

- **Declaration**: publish parameters (`aigc=1` plus optional `aigc_label`, `aigc_generator`, `aigc_provider`, `aigc_content_id`, `aigc_template`, `aigc_disclosure`, and GB 45438 field overrides) or `PUT /api/v1/aigc/streams/{stream_key}` (`aigc:write`, audited). Declarations are bound to the publishing generation and clear when that publisher stops.
- **Templates and formats**: `GET /api/v1/aigc/templates` lists disclosure presets such as `eu-ai-act-art50` (EU AI Act Article 50 wording; a starting point, not a compliance guarantee). `aigc.format` selects the native `liveforge` envelope or `gb45438`, a seven-field `AIGC` object shaped after GB 45438-2025 Appendix E written to SEI, fMP4 `emsg` (`urn:liveforge:aigc:gb45438:2025`), HLS attributes, recording sidecars, and capture artifacts.
- **Implicit SEI**: keyframes receive an H.264/H.265 `user_data_unregistered` SEI message (UUID `liveforgeAIGC\x00\x00\x01`) at most once per `aigc.sei_interval`, reaching every remuxed output. Inbound keyframe SEI is parsed before injection: LiveForge envelopes, GB 45438 `AIGC` documents under any user-data UUID, and the presence of a C2PA manifest store (reported as `inbound_c2pa`, not validated) are exposed on stream state and `on_aigc` events.
- **Manifests and metadata**: HLS playlists carry `#EXT-X-PROGRAM-DATE-TIME` and `CLASS="com.liveforge.aigc"` `EXT-X-DATERANGE` tags; the master playlist carries `EXT-X-SESSION-DATA`; fMP4 outputs carry `emsg` events. The `burn_in` HLS variant prepends an AIGC label cue with an optional disclosure line.
- **Artifacts**: capture artifacts and recording metadata include the stream's `aigc` state at creation and, in `gb45438` format, the seven-field `AIGC` document. See [AIGC labeling](docs/recipes/aigc-labeling.md).

### Cluster Behavior

AI coordination in a cluster is deliberately narrow. `analyze` dedup uses role-separated HMAC relay markers: forward pushes carry a `publish` marker and origin pulls a `play` marker in the RTMP stream name or SRT stream ID, so a marker observed on one leg cannot be replayed as the other. The token is configured by `cluster.relay_token`, never appears in URLs, logs, or status output, and is hot-reloadable. RTP and GB28181 pushes are marked by their authenticated signaling; RTSP relays are not marked. Optional `cluster.peers` shares per-tenant quota usage and recent AI events between nodes, and `quota.scope: cluster` counts fresh peer usage; without it, quotas and consent are enforced per node. See [cluster relay operations](docs/recipes/cluster-relay-operations.md).

### Configuration Quick Start

```yaml
analyze:
  enabled: true
  endpoint: http://127.0.0.1:9000/analyze
  stream_pattern: "live/*"
capture:
  enabled: true
highlight:
  enabled: true
moderation:
  enabled: true
transcript:
  enabled: true
privacy:
  enabled: true
  redaction:
    patterns: [email, credit_card, phone]
  consent:
    default: allow
aigc:
  enabled: true
  implicit_sei: true
  format: liveforge
```

FFmpeg is required only for snapshots, burned-in subtitles, and G.722/Opus voice bridges; clips, jobs-mode analysis, transcripts, moderation, and the control plane are pure Go. S3 storage is optional for capture artifacts, recording and DVR files, and voice recordings.

### Extensibility

A new AI capability is a module, not a fork of the pipeline:

1. Implement `core.Module` (`Name`, `Init`, `Hooks`, `Close`) and register it before the API module.
2. Consume streams through a ring-buffer reader or consume events through `core.EventBus` hooks; never import another protocol or AI module.
3. Expose bounded views or actions through a small `core` interface when another module or the MCP plane needs them.
4. Add its status endpoint, configuration section, schema definition, OpenAPI entry, manifest data, and a recipe. The repository's documentation contract enforces the list.

### Status And Boundaries

The AI roadmap is complete: analysis v2, capture, subtitles and metadata delivery, transcripts, moderation v2, alarm enrichment, voice AI v2, viewer chat, cluster dedup, tenant quotas, MCP module tools, and PII/consent controls.

Known boundaries:

- There is no in-process model, decoder, or inference runtime, by design.
- Redaction is regular-expression based; images and audio are not redacted.
- Transcripts and consent records are in-memory and per process.
- Cluster analysis dedup is implemented; cross-node event aggregation is not.
- Output-side moderation implements `mute`, `cut`, and `slate` (with `stream.delay_ms` for pre-air delay); `blur` is not implemented in-process because it requires decoding.
- WHIP follows RFC 9725 and WHEP follows draft-ietf-wish-whep-05. Session URLs are opaque `Location` tokens, distinct from publisher and subscriber IDs. A missing trickle `If-Match` is accepted instead of `428`, and answers omit `a=rtcp-mux-only` because RFC 8858 forbids it in answers. A clean client close (DTLS `close_notify`) releases the session within milliseconds; an abrupt loss is released when ICE fails (about 30 s) or by `DELETE`. ICE restart, `Link` `rel="ice-server"` headers (configure `webrtc.ice_servers`), and server-side trickle after the answer are not implemented. Media over QUIC and C2PA live video are tracked on the watch list only. See [WHIP/WHEP conformance](docs/recipes/webrtc-whip-whep-conformance.md).

## Features

### Protocols

- **Multi-protocol ingest** — Publish via RTMP, RTSP (TCP + UDP, separate eligible audio/video SETUP tracks), SRT, WebRTC WHIP, or GB28181
- **Multi-protocol playback** — Pull via RTMP, RTSP, SRT, WebRTC WHEP, HLS, LL-HLS, DASH, HTTP-FLV, HTTP-TS, FMP4, or WebSocket
- **Continuous HTTP integrity** — HTTP-FLV, HTTP-TS, FMP4, and their WebSocket outputs terminate on a ring overwrite and never bridge the media gap with a retained post-gap packet
- **Segment overwrite handling** — HLS and LL-HLS discard partial media, reopen the refreshed direct/transformed audio source when needed, and recover at live media with one discontinuity (video waits for a keyframe; audio-only resumes immediately); retained LL-HLS fMP4 media keeps matching immutable versioned init data, while DASH preserves completed single-Period media and retires the affected manager
- **SRT** — Secure Reliable Transport with AES encryption, low-latency MPEG-TS delivery (pure Go via `datarhei/gosrt`)
- **WebRTC** — WHIP (RFC 9725) and WHEP (draft-ietf-wish-whep-05) with a 1 MiB SDP offer limit, ICE Lite, GCC send-side bandwidth estimation, browser-based publish, discovery and OPTIONS responses, unguessable session URLs, strong entity-tags, trickle ICE PATCH with per-request and per-session candidate bounds, and `409` with `Retry-After` for a non-live WHEP stream; see [WHIP/WHEP conformance](docs/recipes/webrtc-whip-whep-conformance.md)
- **Codec support** — H.264, H.265/HEVC, VP8, VP9, AV1, AAC, Opus, G.711 (μ-law/A-law), MP3

### Audio Transcoding

On builds with the `audiocodec` tag and FFmpeg/libav available, LiveForge transparently bridges audio codecs between protocols. When a subscriber requires a different audio codec than the publisher provides, on-demand transcoding kicks in automatically — zero configuration needed. Portable no-CGO builds keep compatible audio pass-through and may omit unsupported audio while retaining playable video.

| Publisher → Subscriber | Codec Path | Use Case |
|----------------------|------------|----------|
| RTMP (AAC) → WebRTC (Opus) | AAC → PCM → Opus | Browser playback of RTMP streams |
| WebRTC (Opus) → RTMP (AAC) | Opus → PCM → AAC | Re-stream browser input to CDN |
| GB28181 (G.711) → HLS (AAC) | G.711 → PCM → AAC | Surveillance camera to web player |
| Any → Any (tagged build) | Decode → Resample → Encode | Supported audio codec combinations |

Transcoding is **shared per target codec** — multiple subscribers requesting the same codec share one transcode pipeline. When the publisher's codec matches the subscriber's, frames pass through with zero overhead.

> Requires the `audiocodec` build tag, CGO, and FFmpeg/libav development libraries at build time. See [Wiki: Audio Transcoding](../../wiki/Audio-Transcoding) for build instructions and details.

For an FFmpeg H.264+AAC RTMP stream, Console HLS/DASH playback retains AAC audio without transcoding. When the server reports audio transcoding unavailable, Console WebRTC requests video only and displays a persistent notice; AAC/MP3 audio-only WebRTC previews show a capability error. Enable the tagged build and `audio_codec.enabled` for AAC-to-Opus WebRTC audio. External WHEP clients that request unsupported audio still receive HTTP 415. See [RTMP playback troubleshooting](docs/recipes/rtmp-to-hls.md).

Long GOPs that exceed the persistent cache limit recover their complete startup sequence from the retained ring buffer. If the keyframe has already left that buffer, playback waits for a fresh keyframe. Console HLS waits for 0.8 seconds of contiguous buffered media before starting and targets 1.5 seconds of live latency; actual latency depends on the stream and network.

### Media Analysis (Out-Of-Process)

The optional `analyze` module taps encoded frames from streams matching `analyze.stream_pattern` and posts bounded JSON jobs to an external HTTP backend. LiveForge does not run a model in-process: by default the backend receives H.264/H.265 Annex-B, AAC/Opus/G.711 frames with timestamps and sequence headers, and returns bounded events. Sessions can request `sampling: keyframes | fps:N`, JPEG image frames decoded by an external `ffmpeg` process (`format: jpeg`), 16 kHz mono PCM (`audio_format: pcm16k`), and VAD gating (`vad: true`) for audio-only windows; named `analyze.backends` route sessions to different backends, and `analyze.triggers` starts bounded sessions on alarm or moderation events. Results are emitted as `on_analysis` notifications. Enable it with `analyze.enabled` and configure `analyze.endpoint`; see [out-of-process media analysis](docs/recipes/analysis-backend.md) and [analyze sampling](docs/recipes/analyze-sampling.md). Status is available at `GET /api/v1/analyze/status`. With `analyze.mode: stream`, one WebSocket session carries windows out and bounded events back; `POST /api/v1/analyze/sessions` (`analyze:write`) starts analysis for a publishing stream, `GET` lists sessions, and `DELETE /api/v1/analyze/sessions/{session_id}` stops one. Sessions starting mid-GOP backfill the cached GOP before the live cursor. With `cluster.relay_token` configured, RTMP/SRT relays carry an HMAC stream-key marker, RTP/GB28181 pushes are marked by authenticated signaling, and `analyze.cluster_dedup` skips them so origin and edge nodes do not analyze the same stream twice. See [streaming analysis sessions](docs/recipes/analyze-streaming.md). Runnable reference backends for both the analysis job contract and the voice bridge, wired together in a local Docker Compose stack, live in `examples/ai-backends/`; see [reference AI backend examples](docs/recipes/ai-backend-examples.md).

### On-Demand Capture

The optional `capture` module turns a live stream into a JPEG snapshot or a bounded fragmented-MP4 clip. Snapshots decode the next video keyframe in an external `ffmpeg` process; clips remux encoded frames in-process, so portable builds need no FFmpeg. Artifacts are bounded by count, size, and age and are served by the management API under `streams:read`: `POST /api/v1/captures/snapshot/{stream_key}`, `POST /api/v1/captures/clips/{stream_key}`, and `GET /api/v1/captures/{capture_id}/content`. See [on-demand snapshots and clips](docs/recipes/media-capture.md); status is available at `GET /api/v1/captures/status`. `capture.storage: s3` uploads completed artifacts to the S3-compatible bucket configured under `storage.s3` (credentials come from named environment variables) and streams them back through ranged reads; see [artifact storage](docs/recipes/artifact-storage.md). Clip requests that supply `from`/`to` create a rewind clip from retained DVR segments. The optional `highlight` module listens for analysis, moderation, and alarm events, requests a rewind clip for each matched window (falling back to a live clip when the DVR does not retain it), and exposes the results at `GET /api/v1/highlights` and `on_highlight` webhooks; see [AI highlights](docs/recipes/ai-highlights.md).

### Alarms And Moderation

GB28181 alarm `MESSAGE` notifications are validated against the device registry, retained in a bounded history, and exposed at `GET /api/v1/gb28181/alarms`; each one is also emitted as an `on_alarm` notification. See [GB28181 alarms](docs/recipes/gb28181-alarms.md).

With `alarm_enrich.enabled`, each alarm is correlated with a live channel of the reporting device, a JPEG snapshot (and optionally a clip) is captured through the `capture` module, recent analysis events for that stream are attached, and the result is emitted as `on_alarm_enriched` for webhooks. See [alarm enrichment](docs/recipes/alarm-enrichment.md). With `alarm_enrich.broadcast`, the enriched alarm is also announced on the camera speaker through GB28181 voice broadcast (templated text, per-stream cooldown).

`gb28181.voice_broadcast` plays text or audio on a device speaker: `POST /api/v1/gb28181/channels/{channel_id}/broadcast` (`gb28181:control`) synthesizes `{"text"}` through an external OpenAI-compatible `/v1/audio/speech` endpoint, or takes a WAV/PCM16 upload, then sends a Broadcast Notify and streams G.711 RTP once the device answers with its audio INVITE. `gb28181.cascade` registers LiveForge as a lower-level platform on an upper GB28181 platform: MD5 digest registration and keepalive, Catalog/DeviceInfo answers, PTZ forwarding, and live relay of downstream channels when the upper platform sends INVITE; `GET /api/v1/gb28181/cascade` reports state. See [GB28181 voice broadcast and cascade](docs/recipes/gb28181-voice-broadcast-cascade.md).

The optional `moderation` module applies ordered rules to the bounded events returned by `analyze`. `moderation.policies` override the default rules for matching rooms: the first matching pattern wins, and unmatched streams fall back to `rules`. Matches are retained at `GET /api/v1/moderation/events`, emitted as `on_moderation`, and deduplicated per stream and rule by a cooldown. Each hit starts `open`; operators acknowledge or resolve it through `GET /api/v1/moderation/reviews` and `POST /api/v1/moderation/reviews/{hit_id}` (`moderation:review`, audited). A rule with `action: kick` disconnects only the publisher that produced the analyzed window; `mute`, `cut`, and `slate` apply viewer-side actions over the matched media window, and `stream.delay_ms` delays viewer-facing outputs so those actions take effect before viewers reach the window. With `moderation.persist`, hits and review state are stored under file or S3 with retention and restored on restart; `GET /api/v1/moderation/export` exports them and `DELETE /api/v1/moderation/reviews/{hit_id}` or `DELETE /api/v1/moderation/reviews?confirm=erase_all` erases them (`moderation:review`). See [analysis-driven moderation](docs/recipes/moderation.md), [pre-air moderation](docs/recipes/pre-air-moderation.md), and [AI data persistence](docs/recipes/ai-data-persistence.md).

### Rolling Transcript

The optional `transcript` module keeps a bounded rolling transcript per stream. It stores finalized segments from `analyze` events of type `transcript` (`text`, `start_ms`, `end_ms`, optional confidence, and `data.language`/`data.speaker`/`data.segment_id`) and from `POST /api/v1/transcripts/{stream_key}` (`transcripts:write`). `GET /api/v1/transcripts/{stream_key}` returns chronological JSON with `since_ms`, `until_ms`, `q`, and `limit`, or a WebVTT document with `format=vtt` or SubRip with `format=srt` (`streams:read`); `GET /api/v1/transcripts/search?q=` searches every retained transcript across streams, newest first (`streams:read`); `DELETE` clears one stream and `GET /api/v1/transcripts/status` reports counters (`server:read`). With `transcript.persist`, each stream's transcript is stored under file or S3 with retention and restored on restart; `GET /api/v1/transcripts/export` exports every stream and `DELETE /api/v1/transcripts?confirm=erase_all` erases them (`transcripts:write`). The `liveforge_get_transcript` MCP tool exposes the same view to agents. See [rolling transcripts](docs/recipes/transcript.md) and [AI data persistence](docs/recipes/ai-data-persistence.md).

### Voice AI For SIP Calls

The optional `voiceai` module bridges SIP calls to an external duplex voice backend over WebSocket. G.711 is bridged in every build; G.722 and Opus are decoded and encoded through FFmpeg on `audiocodec` builds and resampled to and from the bridge-rate PCM the backend exchanges (`voiceai.sample_rate` selects 8, 16, or 24 kHz; the native `liveforge` protocol carries binary PCM16). With `voiceai.protocol: twilio`, LiveForge speaks Twilio Media Streams compatible JSON events at 8 kHz μ-law so Pipecat-style serializers can connect directly, and serves a self-authenticated Twilio-compatible hang-up endpoint. LiveForge decodes call audio to PCM16, streams it to the backend, and encodes returned PCM back into the call with paced RTP playback and barge-in clearing; inbound bridges follow publishing calls, and `POST /api/v1/voiceai/calls` places an outbound call and bridges it after checking the target allowlist and rate limit. Backend sockets reconnect with bounded backoff and `"resume": true` while the call stays up; optional VAD reports speech edges and clears bot playback on barge-in, SIP INFO DTMF digits flow both ways, `mark` messages produce playback receipts, backend requests can transfer the call with SIP REFER after its own allowlist and rate limit, and completed calls can be recorded (mono caller or duplex stereo) and transcribed into the transcript module. ASR, the LLM, and TTS stay outside the server. See [voice AI bridge](docs/recipes/voice-ai-bridge.md); status is available at `GET /api/v1/voiceai/status` and bridges at `GET /api/v1/voiceai/calls`.

### Tenant Quotas And Cost Metrics

The optional `quota` module applies ordered per-tenant limits to stream keys: concurrent publishers and subscribers are rejected at the protocol layer, manual analysis sessions and outbound voice calls return HTTP 429, and capture artifacts are bounded by recorded bytes over a rolling window. Automatic analysis sessions are skipped and counted instead of failing a request. Cost metrics report analysis media bytes, capture artifact bytes, and connected voice call seconds per tenant at `GET /api/v1/quota/status` (`server:read`); window buckets are fixed-size and reset on restart unless `quota.persist` saves the counters and rolling window to a private JSON file. `GET /api/v1/tenants` (`tenants:read`) summarizes each tenant's limits, usage, counters, bound tokens and API keys, and audit entries. Quota checks never block the media path: they are constant-time admissions, while the existing analyze, capture, and voice queues keep absorbing short bursts. See [tenant quotas](docs/recipes/tenant-quotas.md).

### Privacy Controls

The optional `privacy` module adds PII redaction and per-stream AI consent. Redaction applies configured RE2 patterns to bounded text before storage: transcript segments and moderation hit text are rewritten with typed markers such as `[redacted:email]`, using built-in `email`, `credit_card`, `ipv4`, and `phone` patterns plus operator-supplied expressions. Consent is recorded per stream with purpose-level grants for `analyze`, `transcript`, and `recording`; without a grant, automatic analysis sessions are skipped and counted, manual analysis starts and transcript ingest return HTTP 403, analysis transcript segments are dropped, and call recording is skipped, while streams without a record follow `privacy.consent.default`. Management uses `GET /api/v1/privacy/status` and `GET|PUT|DELETE /api/v1/privacy/consent/{stream_key}` (`server:read`/`streams:read` for reads, audited `privacy:manage` for mutations). With `privacy.consent.persist`, explicit consent records are stored under file or S3 with retention and restored on restart; `GET /api/v1/privacy/consent` exports them, `DELETE /api/v1/privacy/consent/{stream_key}?erase=true` erases one record, and `DELETE /api/v1/privacy/consent?confirm=erase_all` erases all of them (`privacy:manage`). Redaction runs before data is stored; it is pattern-based best effort, not entity recognition. See [privacy controls](docs/recipes/privacy-controls.md) and [AI data persistence](docs/recipes/ai-data-persistence.md).

### GB28181 Video Surveillance

Full GB/T 28181 national standard support for connecting IP cameras and NVRs:

- **SIP signaling** — Device registration, keepalive monitoring, digest authentication
- **Catalog query** — Automatic device and channel discovery
- **Live invite** — Server-initiated INVITE to pull live video from cameras
- **Recording playback** — Time-range playback of device-side recordings
- **PTZ control** — Pan/tilt/zoom and preset commands per GB28181 Annex A
- **Alarm handling** — Receive, retain, query, and notify device alarm notifications
- **Voice broadcast** — Play TTS text or uploaded audio on a device speaker as G.711 RTP
- **Upper-platform cascade** — Register to an upper GB28181 platform, answer its catalog, forward PTZ, and relay live channels
- **MPEG-PS demuxing** — RTP/PS stream receiving with H.264 + AAC extraction
- **REST API** — Full device/channel/session management via `/api/v1/gb28181/*`
- **Streams as first-class citizens** — GB28181 streams appear in the stream hub and can be played via any output protocol (HLS, RTMP, WebRTC, etc.)

> See [Wiki: GB28181 Guide](../../wiki/GB28181) for configuration and usage details.

### GB28181 Device Simulator

A built-in simulator (`tools/gb28181-sim`) emulates a GB28181 IPC camera for acceptance testing:

```bash
# Build and run the simulator
go run ./tools/gb28181-sim -server 127.0.0.1:5060 -fps 25

# Customizable: device ID, domain, transport, keepalive, audio toggle
go run ./tools/gb28181-sim \
  -device-id 34020000001110000001 \
  -domain 3402000000 \
  -transport udp \
  -keepalive 30s \
  -no-audio
```

The simulator performs: SIP REGISTER → periodic keepalive → responds to catalog queries → streams RTP/PS (H.264+AAC) on INVITE → handles BYE.

### Cluster

Multi-protocol forwarding and on-demand origin pull for building CDN-like topologies:

- **Forward (push)** — Automatically push streams to downstream nodes when published
- **Origin pull** — Lazily pull from upstream when a subscriber arrives, with idle timeout
- **Multi-protocol relay** — RTMP, SRT, RTSP, RTP, and GB28181 transports
- **HTTP scheduler** — Dynamic target resolution via external HTTP callback, or static target lists
- **Topologies** — Origin-edge, origin-multi-edge, origin-center-edge (three-tier)
- **Retry & resilience** — Configurable retry count, interval, and backoff
- **Forwarding hot path** — Relay readers use independent blocking waits; WHEP uses one condition-backed pump per source or target-audio reader so readiness and atomic reads cannot race; RTMP push reuses FLV encoding buffers, RTSP interleaving uses vectored writes, and relay byte metrics batch after the first observation to reduce per-frame overhead
- **RTSP relay media** — Forwarded RTP uses SDP-declared payload types and clocks plus negotiated SETUP channels; origin pull emits complete video access units with per-track media timestamps and initializes H.264/AAC headers from SDP

> See [Wiki: Cluster Deployment](../../wiki/Cluster-Deployment) for topology examples and configuration.

For focused forwarding measurements, run `go test -bench='BenchmarkRingReader|BenchmarkRTMPConn' -benchmem ./pkg/util ./module/cluster`. Benchmark values depend on the host and are not capacity guarantees.

The production regression suite also covers the cached bitrate-limit admission path and tagged shared-transcode fanout: `go test -run '^$' -bench 'BenchmarkStreamIngressProduction|BenchmarkStreamIngressWithBitrateLimit|BenchmarkRTMPRelaySendMediaFrameProduction|BenchmarkRTSPRelaySendFrameProduction|BenchmarkRelayObservationAccounting' -benchmem -count=3 ./core ./module/cluster` and, with FFmpeg available, `go test -tags audiocodec -run '^$' -bench '^BenchmarkTranscodeReaderFanoutAdmission$' -benchmem -count=3 ./core`. These are bounded regression measurements, not deployment capacity guarantees.

For production-path regression measurements that include stable-publisher Stream admission, ring/GOP writes, complete RTMP FLV/chunk framing, RTSP H.264 packetization/RTP/interleaved framing, and bounded relay-byte accounting, run `go test -run '^$' -bench 'BenchmarkStreamIngressProduction|BenchmarkRTMPRelaySendMediaFrameProduction|BenchmarkRTSPRelaySendFrameProduction|BenchmarkRelayObservationAccounting' -benchmem -count=3 ./core ./module/cluster`. On an Apple M1 Pro with Go 1.26.0, the fixture measured stable Stream ingress at 65.86-67.28 ns/op (29 B/op, 0 allocs/op), RTMP H.264 at 155.1-155.6 ns/op (24 B/op, 3 allocs/op), RTMP AAC at 73.60-73.76 ns/op (21 B/op, 3 allocs/op), RTSP single-NAL H.264 at 1.825-1.833 us/op (4,044 B/op, 9 allocs/op), and RTSP three-packet FU-A H.264 at 4.593-4.605 us/op (9,892 B/op, 23 allocs/op). Stream ingress uses a preallocated 64-second monotonic 25 fps H.264/50 fps G.711A frame pool with shared immutable payloads, no subscribers, bitrate limiting disabled, two retained GOPs, a 300-frame GOP bound, and a 4,096-entry ring. RTMP uses fixed-timestamp media frames and payload-scoped relay accounting; RTSP uses fixed-timestamp RTP input and framed-byte accounting. Both egress fixtures terminate at bounded in-memory writers, excluding socket writes, TCP writev, deadlines, and kernel/network syscall cost. The isolated accounting ns/op values also exclude the production context lookup and are primarily allocation-regression evidence. These paths are deliberately not compared with the older narrower `BenchmarkStreamWriteFrame` microbenchmark, and none of these figures predict subscriber count, concurrency, or deployment capacity.

For the bounded concurrent Stream ingress matrix, run `go test -run '^$' -bench '^BenchmarkStreamIngressMatrix$' -benchtime=100ms -benchmem -count=3 ./core`. It covers 1, 8, and 32 independent streams with 0, 4, and 16 in-process RingBuffer readers per stream; the benchmark and race tests are regression evidence, not deployment capacity guarantees.

For the bounded Prometheus cardinality matrix, run `go test ./module/metrics -run '^$' -bench '^BenchmarkMetricsCardinalityMatrix$' -benchtime=100ms -benchmem -count=3`. It covers 1000 active streams at limits 32 and 512, a 1000-entry exact allowlist, and eight concurrent Gather workers; admission keys are published as an immutable snapshot so stable Gather does not hold the admission mutex.

### LL-HLS (Low-Latency HLS)

Apple LL-HLS implementation for sub-second latency HLS delivery:

- **Partial segments** — Configurable part duration (default 200ms) for fine-grained delivery
- **Blocking playlist reload** — `_HLS_msn` and `_HLS_part` query parameters for server-push style updates
- **Delta playlist** — `_HLS_skip=YES` support to reduce playlist transfer size
- **fMP4 container** — Default fMP4 with TS fallback option
- **fMP4 fragment parsing** — Complete media segments assembled from multiple `moof`/`mdat` fragments are parsed without dropping earlier fragments
- **fMP4 AAC timing** — Omitted AAC sample rate and channel count are derived from the AudioSpecificConfig; the resolved sample rate is reused as the media timescale so DTS intervals remain stable
- **Legacy player compat** — Graceful degradation for players without LL-HLS support (buffered segment delivery)
- **Keyframe-aligned startup** — Cached and live GOP frames remain continuous; HLS, LL-HLS, and DASH segmenters wait for the current publisher generation's required sequence headers and bind those headers, replay frames, and the live cursor from one startup snapshot. The initial Hls.js manifest waits for one complete segment without duplicating its parts. Its bounded wait covers the configured full-segment target plus one part (10-second floor, 30-second cap), and returns 503 instead of a part-only manifest if no full segment becomes available. Blocking reloads retain the latest completed part identities while consuming new low-latency parts. DASH also starts after one complete segment, uses a one-fragment live delay, and refreshes its MPD within two seconds. Manifest and segment write deadlines start immediately before the response write, so delayed readiness does not consume the write window. HLS, LL-HLS, and DASH manifests escape each stream-key segment, DASH URL attributes are XML-safe, and media-segment routing preserves valid keys at arbitrary path depth
- **Generation-safe finalization** — Publisher stop retires the matching HLS, DASH, or LL-HLS manager from new request lookup while it drains every accepted frame through that generation's captured end cursor and finalizes once. A replacement publisher uses a distinct manager and cannot cross-contaminate the retired output. LL-HLS blocking reloads also terminate when the manager stops; HTTP module shutdown force-stops and joins active and draining manager workers

### HLS WebVTT Subtitles

The optional `http_stream.subtitles` rendition is advertised by `GET /{app}/{key}/master.m3u8` (one `EXT-X-MEDIA TYPE=SUBTITLES` entry per language) and served from `GET /{app}/{key}/subtitles.m3u8` (the `und` track) or `/{app}/{key}/subtitles/<lang>.m3u8` plus `/{app}/{key}/subtitles/<lang>/{seq}.vtt`. An external analysis backend posts timed cues to `POST /api/v1/subtitles/{stream_key}` (`subtitles:write`) with an optional BCP-47 `language` tag; cue times use the stream's media DTS domain (`dts_ms` from `analyze`), and the server clips and segments them without decoding media. `GET` accepts `?language=` and reports the tracked `languages`; `DELETE` clears one language with `?language=` or all tracks otherwise. Cues reset on a new publisher generation and are bounded by `max_cues`, `max_text_bytes`, `max_cues_per_request`, and `max_languages`. With `http_stream.subtitles.bridge.enabled`, accepted transcript segments are copied into per-language tracks automatically. See [HLS WebVTT subtitles](docs/recipes/hls-subtitles.md).

With `http_stream.dubs.enabled`, publishing companion streams named `<key><suffix><language>` (default suffix `@dub-`) become `EXT-X-MEDIA TYPE=AUDIO` renditions next to an `Original` rendition. Their segments mirror the companion's completed HLS or LL-HLS segments at `/{app}/{key}/dub/<lang>/{seq}.m4s` (fMP4, with `/dub/<lang>/init.mp4`) or `.ts`, and program times are aligned to the primary stream's anchor. See [dub audio renditions](docs/recipes/dub-audio-renditions.md).

The optional `http_stream.subtitles.burn_in` feature renders those cues into the video and serves a second HLS variant at `GET /{app}/{key}/burned.m3u8` with segments at `/{app}/{key}/burned/{seq}.ts`. Segments are re-encoded on demand by an external ffmpeg with libass and libx264 (`-copyts` keeps the media timeline); cue-less pass-through segments cost no CPU when the source is already H.264/AAC in MPEG-TS. Rendered segments are cached by sequence and cue fingerprint, `workers` bounds concurrent renders, and the master playlist advertises the variant when enabled. See [burned-in subtitles](docs/recipes/burned-subtitles.md).

### fMP4 Timed Metadata

The optional `http_stream.metadata` feature delivers events to fMP4 players as ISO BMFF `emsg` boxes. An external analysis backend posts events to `POST /api/v1/metadata/{stream_key}` (`metadata:write`) using the same media DTS milliseconds as `analyze` and subtitle cues; the server prefixes the LL-HLS fMP4 part or `/{app}/{key}.mp4` fragment that covers each event, and H.264 SEI NAL units survive the remux. Events reset on a new publisher generation, are bounded by `max_events`, `max_event_bytes`, and `max_events_per_request`, and expire after five minutes. With `http_stream.metadata.bridge.enabled`, `analyze` result events (filtered by `event_types`) are turned into `urn:liveforge:analysis` events whose JSON payload carries `type`, `text`, `confidence`, `labels`, and `data`, redacted and fitted within `max_event_bytes`. Plain HLS is MPEG-TS and carries no `emsg`; use the WebVTT rendition for text. See [fMP4 timed metadata](docs/recipes/timed-metadata.md).

### WebRTC DataChannel Metadata

The optional `webrtc.metadata_channel` forwards the same events over a client-created `liveforge.metadata` DataChannel on the WHEP PeerConnection. The client creates the channel before its offer; the server sends one JSON message per event (`type`, `stream_key`, `event` with `time_ms`, `duration_ms`, `scheme_id_uri`, `value`, `id`, and `data`). Delivery is synchronous from the ingest request, bounded per channel (64 messages, 256 KiB buffered), drops under backpressure, and is live-only. See [WebRTC DataChannel timed metadata](docs/recipes/webrtc-datachannel-metadata.md).

### Management & Operations

- **Web console** — Eight permission-aware tabs with multi-protocol preview and a dedicated `/console/publish` broadcaster workspace. All management views share the dark teal, mint/cyan/amber/coral visual system used by the console direction demo. Streams keeps fixed column tracks, restores a Preview action, and expands the selected row with seven compact 60-second trends (bitrate, video FPS, audio FPS, GOP duration, subscribers, viewer latency, and AI events) sampled once per second, plus the stream's unified event timeline. The publish workspace captures the selected camera and microphone for WHIP/WebRTC, SIP, and GB28181, with a shared local preview and outbound statistics. The dedicated `/console/ai` AI operations workspace provides moderation review with snapshot/clip evidence, automatic highlights with status counters, transcript live view and cross-stream search, viewer chat rooms with bot posting and product cards, analysis sessions, voice AI calls, tenant quotas, and privacy consent; viewers are read-only and operator actions stay permission-aware. Recent Audit is a surface inside Security, not a separate tab.
- **REST API** — Stream lifecycle, config refresh/status, cluster status, SIP call control, recording/DVR management, security/audit, GB28181, and public health probes
- **MCP control plane** — The management listener also serves the Model Context Protocol at `POST /mcp` over stateless Streamable HTTP (protocol 2026-07-28). Viewer tokens list streams, read server information, and, when capture is enabled, request one consented, bounded snapshot image; operator/admin tokens additionally disconnect a publisher after input-required confirmation. Enabled optional modules add read tools for analysis sessions, moderation reviews, capture artifacts, voice calls, and tenant quotas, plus audited actions to start or stop analysis, review moderation hits, and dial or hang up voice calls. Resources and `subscriptions/listen` expose streams, transcripts, and captures; two prompts guide diagnosis and moderation review; RFC 9728 protected-resource metadata and token resource audiences support OAuth 2.1 deployments. Tool authorization reuses the REST RBAC roles, and every mutating call is audited. On protocol 2026-07-28 the endpoint serves `server/discover`, validates per-request `_meta` and the `Mcp-Protocol-Version`/`Mcp-Method`/`Mcp-Name` headers, and removes `ping`; MCP Tasks, MCP Apps, sampling, and roots are not supported. The standard-library example `examples/mcp/subscribe_streams.py` prints stream lifecycle updates from `subscriptions/listen`; `examples/mcp/mcp_client.py` is a minimal 2026-07-28 client and `examples/mcp/multi_agent.py` a coordinator/worker template. See [MCP control plane](docs/recipes/mcp-control-plane.md) and [MCP gateway and multi-agent template](docs/recipes/mcp-gateway.md).
- **Auth and RBAC** — Named viewer/operator/admin API tokens, console sessions, JWT/callback publish/subscribe auth, bounded redacted audit trail; self-service API keys (hashed at rest, scoped, optionally tenant-bound and expiring), TOTP MFA with recovery codes, OIDC authorization-code + PKCE console SSO with role mapping, tenant-bound principals, and `GET /api/v1/tenants`. See [auth and TLS](docs/recipes/auth-and-tls.md), [RBAC/audit](docs/recipes/rbac-audit.md), and [audit SIEM export](docs/recipes/audit-siem.md)
- **Recording and DVR** — FLV, fragmented MP4, MP4, MPEG-TS, and HLS recording; new recordings default to fMP4/`.mp4`; every rotated recording file retains the declared tracks and latest codec initialization, starts each track on a zero-based file-local timeline, and remains independently parseable; TS emits PAT/PMT before its first media PES, while classic MP4 rejects non-H.264 video and non-AAC audio before writing output (use fMP4 for those sources), calculates audio/video durations on their independent clocks, saturates version-0 timing fields instead of wrapping, uses signed `ctts` version 1 for negative B-frame composition offsets, and writes expandable AAC ESDS lengths; fMP4 declares AAC directly, converts non-AAC source audio such as G.711, Opus, and MP3 to AAC through the optional `audiocodec`/FFmpeg build, and filters audio to keep playable video-only output when that path is unavailable; a stopped transformed recording drains source frames already committed before finalizing, while publisher-generation completion flushes retained resampler samples, pads the final partial PCM frame, and emits delayed encoder packets exactly once before Record/DVR output closes; DVR TS similarly normalizes audio unsupported by its target; segmentation, storage health, download/range/inline-play/delete management, exact full-ID action routing, retryable cleanup-before-primary deletion, zero-byte session protection, and time-shift status. Recording play/download acquire the global connection budget before opening media and refresh a 10-second write deadline for every media write; `.partial` uploads report `active` and are never served as completed recordings.
- **Recording/DVR state and routing** — Only completed recordings are served by download or inline play; active and failed recordings return JSON `409` without media bytes. Record formats are `flv`, `fmp4`, `mp4`, `ts`, and `hls` (`hls` stores TS), with empty/zero or decimal `B`/`KB`/`MB`/`GB` size limits. Audio-only DVR publishes a segment at the audio DTS duration boundary while its publisher remains online. Generation-bound Record sessions wait only for zero-codec late discovery (the GB28181 SIP/PS path); publishers that declare codecs up front can begin before sequence headers arrive. DVR nested stream-key routes preserve slash hierarchy, reject encoded separators and dot segments, and escape `?`, `#`, and `%` independently per key segment; `/api/v1/server/info` supplies the bound non-zero DVR port and its actual HTTP/TLS scheme.
- **Local protocol labs** — SIP and GB28181 pages run one-shot and persistent fake-device checks locally without another platform or device. SIP uses separate H.264 and PCMA/PCMU RTP/RTCP tracks and never mutates a receive-mode source stream. Receive mode waits for the selected publisher generation's required sequence headers before signaling and treats the selected PCMA/PCMU value as the outbound target codec; a differing source uses a generation-bound shared audio transcode reader when the tagged runtime can produce that target, while H.264 remains on its original live cursor. Known unsupported conversions are rejected immediately. GB28181 publish registers a listening fake device and exercises LiveForge's normal server-initiated live-play and real RTP/RTCP receive path; receive requires H.264 plus direct G.711A or audio that the tagged runtime can convert to G.711A, then admits its source subscriber before module-owned PS/RTP/RTCP egress becomes active; transformed audio uses an independent generation-bound reader while H.264 remains direct. Subscriber-limit rejection fails startup synchronously, while a later media-send failure moves the Lab to `failed` and releases signaling and media resources. The dependency-free moving 160x90 test pattern runs at 25 fps with one IDR per second and audible 20 ms audio frames. Persistent GB28181 sessions renew Keepalive at roughly one-third of `gb28181.keepalive.timeout`. When both modules share one SIP listener, H.264 plus PCMA/PCMU RTP offers route to SIP Gateway while PS/90000 offers route to GB28181
- **Protocol lab admission** — `sip.gateway.max_lab_sessions` and `gb28181.max_lab_sessions` bound active persistent lab sessions independently; the default is 16, terminal history does not consume the limit, non-positive values use the default, and a full ceiling returns HTTP 429 before sockets or media resources are allocated
- **SIP RTP port ownership** — Gateway media pairs skip externally occupied ports and remain socket-bound throughout SDP negotiation; fake Lab endpoints avoid the configured gateway RTP range
- **SIP outbound retirement** — Requested PCMA/PCMU conversion uses an independent publisher-generation-bound audio reader. Each ready frame is packetized before final send admission, then rechecks cancellation and the current publisher generation under the terminal send gate. Terminal teardown closes admission and owned sockets, drains already admitted sends without holding lifecycle or admission locks, and only then publishes terminal state and callbacks; publisher retirement releases the transcode reader and subscriber, reclaims the RTP/RTCP pair, and emits one BYE even when another teardown arrives concurrently
- **SIP overwrite recovery** — Outbound SIP discards retained gap-crossing media and advances only the affected source or target-audio reader. A source gap keeps transformed audio flowing and gates direct H.264 until the newest same-generation sequence header plus IDR; a target-audio gap keeps direct video flowing and resumes audio at live media. Active-generation transformed-audio EOF fails the call as `network_lost`, and the dual-reader parent cancels and joins both media pumps before returning
- **Protocol Lab stream keys** — SIP and GB28181 accept printable ASCII keys up to 256 bytes whose slash-separated segments are non-empty and are neither `.` nor `..`. GB28181 publish uses that requested key only for the loopback simulator; real devices retain `{stream_prefix}/{channel_id}`
- **GB28181 PS compatibility** — Outbound PS converts internal AVCC/HVCC video samples to Annex-B and writes valid MPEG-2 PTS prefixes for PTS-only and PTS+DTS packets so GB28181 receivers can decode video and accept its timestamps
- **GB28181 overwrite recovery** — Outbound PS/RTP serializes source and transformed-audio control results ahead of pending output, discards overwritten and pending pre-gap media, advances only the affected reader, and keeps unaffected media flowing. Source gaps start fresh PS state without resetting RTP sequence and resume H.264 only at the latest post-gap header plus IDR; transformed-audio gaps preserve clean video and PS state without restarting its original 20 ms holdback deadline
- **Lab diagnostics** — Managers retain all active sessions plus the newest 16 terminal records. Failed sessions expose a bounded `last_error` with SIP credentials and bearer tokens removed; session views expose receiver-side RTCP and separate audio/video counters. Playback paths escape each stream-key segment and use actual bound listeners for absolute RTMP/RTSP URLs; Console Lab Preview consumes those returned paths directly
- **Startup rollback** — Listener or module initialization failures report the original error, close only modules whose initialization was attempted, and do not panic while rolling back later uninitialized modules
- **Notifications** — HTTP webhook (HMAC-SHA256 signed, `X-Signature`) and authenticated WebSocket events; browser Origin must match host/port, native clients may omit Origin, and shutdown closes admission. Endpoints choose a payload template (`json`, `slack`, `feishu`, `dingtalk`, or `wecom`) with platform signing for Feishu and DingTalk, and the Console Config Notifications section edits endpoints, tests them, and shows alarm rule examples. `POST /api/v1/notify/test` sends a one-shot test event. See [webhook notifications](docs/recipes/notifications.md).
- **Protocol input guards** — Bounded RTSP control headers/bodies and read deadlines, validated H.264 aggregation/fragment continuity, bounded RTSP/WHIP video assembly with recovery after damaged packets, and GB28181 Program Stream Map CRC/structure, MPEG-2 PES-header, and ADTS frame/configuration checks (including reserved layer and sampling-frequency indices 13-15). A damaged leading ADTS sync can recover later in the same PES without a Program Stream Map; arbitrary nonsync leading bytes require two adjacent complete ADTS frames for AAC detection, so a lone ADTS-shaped run in PCMA data does not lock the codec to AAC. Unknown MPEG-PS start codes are skipped rather than misread as truncated PES; zero-length video PES preserves a following audio packet in the same pack. See [limits and compatibility](docs/recipes/protocol-input-safety.md).
- **Prometheus metrics** — Server-level gauges are always available when enabled; per-stream bitrate/FPS/GOP/subscriber labels are opt-in. Without an allowlist, the configured limit is a Collector-lifetime cardinality budget: active keys are admitted in creation order, retained as scalar keys after their streams disappear, and never replaced by churn. An exact allowlist defines the only eligible keys and the limit still bounds each scrape. `stream_detail_limit: 0` disables per-stream series; negative configured limits are invalid and rejected. Use the management API for current stream detail or an exact allowlist for selected Prometheus labels. AI latency histograms (`liveforge_analyze_roundtrip_seconds`, `liveforge_voiceai_turn_seconds`, `liveforge_voiceai_bargein_seconds`, `liveforge_voiceai_asr_seconds`, `liveforge_capture_snapshot_seconds`) are exported whenever the metrics module is enabled; `metrics.otel_genai: true` (restart-required, default false) adds OpenTelemetry GenAI histograms (`gen_ai_client_operation_duration_seconds`, `gen_ai_client_token_usage`) fed by optional backend `gen_ai` blocks. Viewer QoE is exported as tenant-labeled `liveforge_qoe_*_total` counters and 15-minute `liveforge_qoe_window_*` gauges, with opt-in per-stream `liveforge_stream_qoe_*` gauges under the same `stream_detail` controls. See [docs/recipes/ai-metrics.md](docs/recipes/ai-metrics.md) and [docs/recipes/observability.md](docs/recipes/observability.md).
- **Observability** — Viewer QoE beacons (`POST /api/v1/qoe`) and CTA-5004 CMCD on authorized HTTP streaming requests feed a bounded in-memory store read through `GET /api/v1/qoe/summary` (`window`/`from`/`to` up to 6h, `stream_key`, `tenant`). Ready-to-import Grafana dashboard and Prometheus alert rules live in `deploy/grafana/`. Optional OTLP/HTTP JSON tracing (`tracing.*`, restart-required, default off) exports management API server spans, `event.dispatch`/`event.hook` event bus spans, and `ai.analyze.session`/`ai.voice.call` spans with W3C `traceparent` propagation. `server.log_format: json` emits one JSON log object per line and is hot-reloadable. See [docs/recipes/observability.md](docs/recipes/observability.md)
- **Rate limiting** — Per-IP token bucket for connection flood protection; trusted proxy chains are resolved right-to-left so attacker-controlled XFF prefixes cannot select new buckets
- **HTTP connection timeouts** — API, WebRTC signaling, and metrics listeners bound header parsing to 5 seconds and idle keep-alive connections to 2 minutes; existing write deadlines remain unchanged
- **Slow consumer protection** — EWMA-based lag detection with progressive frame dropping
- **GCC congestion control** — Send-side bandwidth estimation for WebRTC WHEP with adaptive bitrate pacing
- **Replay library and share links** — Completed recordings are listed through `GET /api/v1/replays` with active share counts and the share policy; `POST /api/v1/replays/shares` creates an HMAC-signed, time-limited link when `record.share.enabled` is set with a non-empty `record.share.secret`, `GET /api/v1/replays/shares` lists links, and `DELETE /api/v1/replays/shares/{id}` revokes them (operator/admin, audited). Public `GET /replay/{token}` serves a noindex player page and `GET /replay/{token}/media` streams inline with HTTP Range support without a management credential; unknown tokens return 404 and expired or revoked links return 410. `record.storage` and `dvr.storage` can select the shared `storage.s3` backend for recordings and DVR segments. See [replay library](docs/recipes/replay-library.md).
- **Generation-bound startup** — SIP, GB28181, recording, DVR, and cluster egress capture one publisher snapshot, replay only the required current headers/GOP once, then continue from its live cursor. DVR carries that validated snapshot through retained-index/storage recovery and rechecks the generation immediately before session installation; replacement during setup discards the candidate. DVR shutdown starts its absolute drain deadline before waiting for setup ownership, so blocked setup cannot extend the configured shutdown bound. SIP inbound INVITEs run synchronous publish authorization before RTP allocation and emit matching start/stop lifecycle events after activation, so recording and DVR follow the call. Publisher replacement cancels old readers, pure-audio streams never replay retained history, and sequence-header-only recordings are failed rather than published as successful media
- **Publisher ownership isolation** — Each non-empty publisher ID can create only one generation during a `Stream` object's lifetime. Reusing A after an intervening B is rejected before stream state changes, so delayed A frames, activity, and cleanup cannot affect the active owner; a newly created `Stream` starts a separate identity lifetime. Once stream destruction starts, late cleanup cannot return it to an attachable state or reopen its closed ring
- **Hot GOP-bound reload** — Tightening frame, duration, or byte bounds keeps the shortest keyframe-led playable prefix allowed by all active bounds and may seal it immediately. Duration uses the full unordered min/max DTS span without rewriting media order. With GOP caching enabled, at least one frame or byte bound must remain positive; zero disables only that bound. Relaxation lets only the active retained GOP admit future interleaved frames until the remaining bounds; older GOPs stay trimmed, omitted frames are not restored, and the next keyframe starts a new complete GOP

## Architecture

```mermaid
graph LR
    subgraph Ingest
        OBS[OBS / FFmpeg] -->|RTMP| RTMP_MOD[RTMP Module]
        CAM[IP Camera] -->|RTSP| RTSP_MOD[RTSP Module]
        SRT_PUB[SRT Source] -->|SRT| SRT_MOD[SRT Module]
        BROWSER_PUB[Browser] -->|WHIP| WEBRTC_MOD[WebRTC Module]
        GB_DEV[GB28181 Device] -->|SIP+RTP| GB_MOD[GB28181 Module]
    end

    subgraph Core
        RTMP_MOD --> STREAM[Stream + GOP Cache + Ring Buffer]
        RTSP_MOD --> STREAM
        SRT_MOD --> STREAM
        WEBRTC_MOD --> STREAM
        GB_MOD --> STREAM
        STREAM --> TRANSCODE[Audio Transcode Manager]
        STREAM --> MUXER[Muxer Manager]
    end

    subgraph Delivery
        MUXER -->|HLS / LL-HLS / DASH| HTTP_MOD[HTTP Stream Module]
        MUXER -->|HTTP-FLV / TS / FMP4| HTTP_MOD
        MUXER -->|WebSocket| HTTP_MOD
        STREAM -->|RTMP| RTMP_SUB[RTMP Subscriber]
        STREAM -->|RTSP| RTSP_SUB[RTSP Subscriber]
        STREAM -->|SRT| SRT_SUB[SRT Subscriber]
        TRANSCODE -->|WHEP| WEBRTC_SUB[WebRTC Subscriber]
    end

    subgraph Cluster
        STREAM -->|Forward| FWD[Forward Manager]
        FWD -->|RTMP/SRT/RTSP/RTP/GB| EDGE[Edge Nodes]
        ORIGIN[Origin Servers] -->|Pull| OPL[Origin Pull Manager]
        OPL --> STREAM
    end

    subgraph Management
        API[REST API + Web Console]
        AUTH[Auth Module]
        NOTIFY[Webhook + WS Notifications]
        RECORD[FLV / FMP4 / MP4 / TS / HLS Recording]
        METRICS[Prometheus Metrics]
    end
```

## Quick Start

### Docker (released image)

The release workflow publishes versioned images to `ghcr.io/im-pingo/liveforge` after a `v*` tag completes. Make the GHCR package Public for anonymous pulls, or authenticate with `docker login ghcr.io`. Use a concrete version rather than `latest`. Before the first release, use the local Compose build in [`docs/recipes/docker-local.md`](docs/recipes/docker-local.md).

```bash
docker run -d --name liveforge \
  -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
  -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
  ghcr.io/im-pingo/liveforge:vX.Y.Z
```

Or with docker compose:

```bash
git clone https://github.com/im-pingo/liveforge.git
cd liveforge
docker compose up -d
```

Open `http://localhost:8090/console` to access the web console.

To use a custom config:

```bash
docker run -d --name liveforge \
  -v /path/to/liveforge.yaml:/etc/liveforge/liveforge.yaml:ro \
  -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
  -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
  ghcr.io/im-pingo/liveforge:vX.Y.Z
```

### Build from Source

```bash
git clone https://github.com/im-pingo/liveforge.git
cd liveforge
go build -o liveforge ./cmd/liveforge
./liveforge -c configs/liveforge.yaml
```

> To enable audio transcoding, build with CGO and FFmpeg/libav:
> ```bash
> CGO_ENABLED=1 go build -tags audiocodec -o liveforge ./cmd/liveforge
> ```

### Generate a Safe Starter Config

`liveforge init` writes a configuration that enables token-mode publish/subscribe authentication, generates a random console password, API bearer token, and separate HS256 secrets (file mode `0600`), and turns on only the modules a profile needs. `liveforge doctor` preflights the config, security posture, listener ports, FFmpeg, S3, and output directories before you start the server. `liveforge token` mints a publish or subscribe JWT bound to a stream key.

```bash
./liveforge init --profile minimal -o liveforge.yaml
# Profiles: minimal, ai, live-commerce, surveillance
./liveforge doctor -c liveforge.yaml
./liveforge -c liveforge.yaml
TOKEN=$(./liveforge token -c liveforge.yaml --action publish --stream live/demo)
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

The `ai` profile adds WebRTC, subtitle/metadata bridges, analysis, moderation, transcript, capture, and AIGC labeling; `live-commerce` adds SRT, dubs, recording, and DVR; `surveillance` enables SIP + GB28181 with capture and alarm enrichment. See [CLI setup](docs/recipes/cli-setup.md). The sample `configs/liveforge.yaml` remains a local-development configuration with authentication and TLS disabled and `admin/admin`; never expose it publicly.

### Publish a Stream

**RTMP (OBS / FFmpeg):**
```bash
ffmpeg -re -i input.mp4 -c copy -f flv rtmp://localhost:1935/live/stream1
```

**RTSP:**
```bash
ffmpeg -re -i input.mp4 -c copy -f rtsp rtsp://localhost:8554/live/stream1
```

**SRT:**
```bash
ffmpeg -re -i input.mp4 -c copy -f mpegts "srt://localhost:6000?streamid=publish:/live/stream1"
```

**WebRTC (Browser):**
Open `http://localhost:8090/console/publish`, select WHIP, SIP, or GB28181, choose the camera/microphone and target stream key, then start publishing. All three modes use browser capture and a local preview. SIP requires H.264 plus the selected PCMA/PCMU; GB28181 requires H.264 plus PCMA. The browser must support those codecs and camera access over HTTPS or localhost. SIP/GB28181 capture is relayed through a temporary WHIP source into the real local protocol receiver, so WebRTC and the selected protocol module must be enabled. This path works in portable builds without FFmpeg. Stop releases capture and both sessions; receive/generated-media tests remain on the protocol management pages. See [browser camera publishing](docs/recipes/browser-camera-publishing.md).

The Console can publish H.265/HEVC video with Opus audio when the browser and platform expose an H.265 WebRTC encoder. WHIP maps audio and video RTP onto one session timeline, and HLS/DASH/FLV/TS use a combined transcode reader from the cached GOP source position so target audio history and live source video continue without a first-frame freeze or duplicate cached video. Its FMP4 preview preserves signed B-frame composition offsets on a near-zero timeline established when the shared muxer starts; later subscribers seek to their first buffered timestamp. For G.711 sources, the Console declares AAC in the FMP4 SourceBuffer only when `GET /api/v1/server/info` reports that the configured process can actually transcode both G.711 variants to AAC; portable builds keep the video-only declaration. WHEP Live replays the atomic cached GOP while source video continues from the matching ring cursor, with transcoded target audio read independently. The WebRTC transcode worker waits without consuming the source playback wakeup, so video pacing remains stable even when source audio pauses. The tagged audio build is the complete cross-protocol profile; see [WHIP H.265 + Opus playback verification](docs/recipes/whip-h265-opus-playback.md).

The Console's default WHEP preview uses the cached live startup path, so a normal H.264 GOP does not have to wait for a post-snapshot IDR. Protocol Lab returns distinct `whep`/`whep_live` (`mode=live`) and `whep_realtime` (`mode=realtime`) paths. A requested source audio or video track must negotiate successfully: an unsupported requested codec returns 415 and an internal track setup failure returns 500 instead of silently serving only the other track; disabled or non-receiving offer m-lines remain intentionally omitted. Receiving direction follows media-level attributes first and then session-level attributes, and codec matching requires an exact `rtpmap` name on a payload listed by that m-line. Explicit realtime mode reports a distinct waiting-keyframe state, including mixed feeds whose audio advances while video interframes are still being discarded before the first IDR. During active playback, WHEP binds each source or transformed-audio overwrite to its atomic reader result, discards the retained post-gap frame, and advances only that reader to live. One condition-backed pump exclusively owns each reader's readiness check, atomic read, and live advance; shutdown cancels and joins both pumps before releasing transformed-audio ownership once. A source overwrite preserves established audio while video returns to `waiting_keyframe`, resets pacing/DTS/PTS state, and resumes with the latest same-generation parameter sets plus a keyframe; audio-only playback resumes at the next live frame. A transformed target-audio overwrite leaves clean video continuous, while active expected target-audio EOF terminates as `target_audio_failed` instead of silently degrading to video-only. `GET /webrtc/session/{resource}/status` (the `Location` token) exposes expected media kinds, the first successful sample time and stable `first_media_wait_ms`, per-kind last-advance timestamps, generation, cursor, media counters, actual RTP packet/byte and received RTCP packet counters, and bounded sample-write errors. Dropped counters cover negotiated tracks only; session close preserves one final monotonic transport snapshot before storing the terminal status. Both requested kinds must advance before `playing`; after startup, eight seconds without advancement from any expected kind reports recoverable `media_stalled`, and every stale kind must advance before recovery. The Console names only the stale expected kinds using server timestamps. Real state transitions emit one structured log with generation, cursor, mode, previous/next state, and a bounded error when present; each overwrite emits one bounded warning with reader identity, exact overwrite count, and recovery action. Feed termination closes and releases the session automatically, while at most 64 terminal status records remain readable for up to two minutes. The tagged Chromium matrix verifies SIP publish to GB28181 receive plus WHEP, GB28181 publish to SIP receive plus WHEP, and WHIP H.264/Opus publish to both SIP and GB28181 receive plus WHEP. It requires expected decoded dimensions, advancing media time, increasing video/audio RTP and decoded-frame counters, connected ICE, and non-stalled server RTP/RTCP status; `LIVEFORGE_PROTOCOL_MATRIX_SOAK=60s` extends those checks per second without claiming deployment capacity. See [the technical risk record](docs/TECHNICAL-RISKS.md); SDP success or an `ontrack` callback alone is not proof of playback.

WHEP status also exposes `source_overwrites`. This is the number of source-ring positions lost during recovery and is intentionally separate from `dropped_video` and `dropped_audio`, because a mixed source ring cannot attribute each lost position to one media kind. Direct audio pacing is reset at the same recovery boundary; transformed target-audio pacing remains independent.

When source audio is not directly offered by the browser, WHEP prefers Opus and falls back to an offered PCMU/PCMA target when the configured `audiocodec` runtime can convert it; each answer uses the selected target's RTP format (Opus 48 kHz stereo, G.711 8 kHz mono). The Streams API exposes bounded `transcode_tasks` diagnostics for active conversion readers.

**GB28181:**
Configure your IP camera's SIP server to point at `localhost:5060`, or use the built-in simulator:
```bash
go run ./tools/gb28181-sim -server 127.0.0.1:5060
```

### Play a Stream

| Protocol | URL |
|----------|-----|
| RTMP | `rtmp://localhost:1935/live/stream1` |
| RTSP | `rtsp://localhost:8554/live/stream1` |
| SRT | `srt://localhost:6000?streamid=subscribe:/live/stream1` |
| HLS | `http://localhost:8080/live/stream1.m3u8` |
| LL-HLS | `http://localhost:8080/live/stream1.m3u8` (auto when enabled) |
| DASH | `http://localhost:8080/live/stream1.mpd` |
| HTTP-FLV | `http://localhost:8080/live/stream1.flv` |
| HTTP-TS | `http://localhost:8080/live/stream1.ts` |
| FMP4 | `http://localhost:8080/live/stream1.mp4` |
| WebRTC | Open console → Preview → WebRTC tab |
| Watch / Embed | `http://localhost:8090/watch/live/stream1` or `http://localhost:8090/embed/live/stream1` (official player, WebRTC → HLS → FLV fallback) |

The watch and embed pages live on the management listener and load the official player and SDK assets from `/sdk/`. With subscribe token auth enabled, mint a short-lived viewer token (`POST /api/v1/watch/tokens` or the console Share dialog) and append `?token=`. See [watch, embed, player, and SDKs](docs/recipes/watch-embed-player.md).

Pure-audio AAC publishers produce completed HLS, DASH, and LL-HLS segments while
the source is still live. For stream key `live/audio`, inspect the HLS or LL-HLS
playlist at `/live/audio.m3u8` and a full segment at `/live/audio/0.ts` or
`/live/audio/0.m4s`; inspect DASH at `/live/audio.mpd`, with audio init
`/live/audio/audio_init.mp4` and media `/live/audio/a1.m4s`. LL-HLS
`part_duration` controls partial segments, while `segment_duration` controls
completed full segments and defaults to `1.0` seconds. Without video keyframes,
the first full segment completes near the configured segment target instead of
waiting for source shutdown. DASH media fragments retain one continuous relative
decode timeline even when the publisher's first DTS is zero.

### Web Console

Open `http://localhost:8090/console` for the real-time management dashboard. Preview URLs use the active HTTP/WebRTC listener reported by the server. If another process (for example nginx or a local helper) owns `127.0.0.1:8080`, RTMP and WHEP can work while HTTP-FLV/HLS/DASH/FMP4 preview requests receive that process's 404; release the port or set `http_stream.listen` to an unused address.

The tabs, in order, are Streams, GB28181, AI Operations, Config, Cluster, SIP Calls, Storage, and Security. Recent Audit is a surface inside Security, not a separate tab. The visual groups are Workspace (Streams, GB28181, SIP Calls, Storage), AI (AI Operations), Operations (Cluster), and System (Config, Security). English is the source language and Simplified Chinese is available from the topbar language selector (`?lang=zh-CN` also selects it); the topbar theme toggle switches between dark and light. When the API listener uses TLS, console login issues the HttpOnly, SameSite=Strict `lf_session` cookie with `Secure`; the local plain-HTTP listener leaves `Secure` unset.

- Live stream list with state, codecs, bitrate, FPS, and visible on-demand audio transcode tasks (`source -> target`, state, subscriber count, and bounded errors)
- GOP Cache visualization with keyframe-driven generation, interleaved video/audio frame counts, and duration; audio-only streams show `Not applicable (audio-only)`. Selected-stream trends (bitrate, video FPS, audio FPS, GOP duration, subscribers, viewer latency from QoE aggregates, and AI events from the unified timeline) retain a continuous window across ordinary GOP rotations and reset only for a publisher or counter reset; the detail row also lists the stream's newest timeline events with redacted payload summaries
- Multi-protocol preview player (HTTP-FLV, WS-FLV, HTTP-TS, FMP4, HLS, DASH, WebRTC realtime, and WebRTC Live)
- HLS subtitle tracks in the preview player: Preview reads `GET /api/v1/subtitles/{stream_key}`, plays the `master.m3u8` playlist when languages exist, and offers a subtitle selector (`Subtitles off` by default) backed by hls.js subtitle tracks or native `video.textTracks`
- WHIP, SIP, and GB28181 camera/microphone publishing with local preview and outbound stats
- Permission-aware stream kick/delete, stream Share dialog (watch and embed URLs, iframe embed code, and one-hour viewer-token generation), completed-recording Share dialog (time-limited replay links with lifetime selection, copy, and revoke), and runtime config refresh
- Cluster relay/peer status and SIP call dial/detail/hangup
- Recording metadata/download/inline-play/delete, DVR session/storage status and online HLS preview, security posture, and bounded audit events
- Recording `stream_pattern` matches the complete stream key. Ordinary GB28181 inbound keys are `{gb28181.stream_prefix}/{channel_id}`, so use `gb28181/*` (or `*`) to include them. Recording paths support `${HOME}` in trusted config and `~/...`; they are resolved before storage creation and the resolved root is exposed in recording status. Named-user tilde paths are rejected, and a zero-codec generation-bound session waits for GB28181 media headers before consuming codec-discovered frames; declared-codec publishers can start before sequence headers arrive.
- WHEP preview starts asynchronously received media muted when browser autoplay policy requires it and exposes an Unmute/Mute control without dropping the audio track
- Complete redacted Config document/schema display, read-only Validate, source-aware Apply & Refresh, and writable/read-only status for file, HTTP/HTTPS, Consul, and Redis
- SIP and GB28181 local protocol Test Lab results, including unavailable-module states; both provider sessions can publish or receive persistent H.264 plus G.711 loopback media, show per-track RTP/RTCP/PS counters, stop cleanly, and preview through the available output protocols
- Dedicated `/console/ai` AI operations workspace, opened from the topbar AI Operations button: a read-only operations overview (live streams, live and unique viewers, QoE, AI events, quota rejections, AI billable usage, and top-10 stream QoE), moderation review queue with acknowledge/resolve/reopen, snapshot and clip evidence, and erase; recent captures with authenticated content links; automatic highlights with status counters, stream/state filters, trigger metadata, and clip links; transcript live view with optional follow and cross-stream transcript search; analysis session start and stop; voice AI call dial and hangup; tenant quota usage and rejections; and privacy consent load/save/withdraw/erase. It is a standalone shell route rather than an extra tab, keeps every action permission-aware, and stops polling when hidden or expired. See [console AI operations](docs/recipes/console-ai-operations.md).

DVR playlist and segment GETs run synchronous subscribe authorization hooks only; they do not emit asynchronous subscribe lifecycle events.
Finite DVR playlist and segment responses use a 10-second server write bound. Every admitted success, error, canceled, or timed-out request releases exactly one global connection slot; range requests and `ServeContent` metadata are unchanged.
Recording preview uses the authenticated management API session. DVR preview uses the separate `dvr.listen` HLS listener with non-credentialed CORS, so its subscribe authorization still applies; the Console does not persist or append bearer tokens.

## Configuration

The Console uses English labels, paginated lists, and configuration
drafts that survive background refreshes and reauthentication. Config offers
common controls alongside the full YAML editor, a redacted comparison, and
history/rollback. Apply detects concurrent edits with `If-Match` and returns409
without overwriting a changed document. History is limited to32 documents/16MiB
in the current process and resets on restart. Audit supports filters and NDJSON
export and optional bounded private disk persistence on Linux and macOS via
`api.audit.path`. Common `server.name` is read-only; the diff labels immutable,
restart-required, and hot-reload changes. Drafts and credentials are not stored
in browser storage; only the language preference persists.
See [runtime config operations](docs/recipes/runtime-config-sources.md)
and the [bounded regression gate](docs/recipes/review-regression-gate.md).

LiveForge uses a bootstrap YAML configuration plus an optional runtime source. See [`configs/liveforge.yaml`](configs/liveforge.yaml) for the full reference. The Config page displays the complete redacted effective/desired document and schema, validates candidates, and applies them through file, HTTP/HTTPS, Consul, or Redis when the source is writable; read-only sources return 409. See [`docs/recipes/runtime-config-sources.md`](docs/recipes/runtime-config-sources.md).

The checked-in sample is for local development only: it disables TLS and authentication and uses `admin/admin`. Never expose it publicly unchanged.

Key sections:

| Section | Purpose |
|---------|---------|
| `rtmp` | RTMP ingest/playback (default `:1935`) |
| `rtsp` | RTSP ingest/playback with TCP + UDP (default `:8554`) |
| `http_stream` | HLS, LL-HLS, DASH, HTTP-FLV, HTTP-TS, FMP4, WebSocket (default `:8080`); `http_stream.llhls.segment_duration` controls completed LL-HLS segments |
| `webrtc` | WHIP/WHEP with ICE servers and UDP port range (default `:8443`) |
| `srt` | SRT ingest/playback with AES encryption (default `:6000`) |
| `sip` | SIP signaling server and local SIP Gateway lab (default `:5060`) |
| `gb28181` | GB28181 device management, RTP port range, keepalive, auto-invite |
| `audio_codec` | Enable/disable on-demand audio transcoding |
| `api` | REST API and web console (default `:8090`) |
| `auth` | JWT and HTTP callback authentication |
| `record` | FLV/FMP4/MP4/TS/HLS recording, local or S3 storage, segmentation, completion callback, replay library and share links |
| `dvr` | Time-shift segments, local or S3 storage, retention window, storage and session status |
| `notify` | HTTP webhook and WebSocket notifications |
| `cluster` | Multi-protocol forwarding and origin pull with scheduler |
| `metrics` | Prometheus metrics endpoint (default `:9090`) |
| `limits` | Global connection, stream, and subscriber limits |
| `tls` | TLS certificate and key for HTTPS/secure protocols |
| `stream` | GOP cache and per-GOP frame/duration/byte bounds, ring buffer, idle timeout, slow consumer, feedback; WHIP RID Simulcast and WHEP session-time layer selection |
| `runtime` | Background configuration refresh source: file, HTTP/HTTPS, Consul, or Redis |

Trusted bootstrap/runtime source loading supports environment variable expansion such as `${API_TOKEN}` and `${AUTH_JWT_SECRET}`. Viewer-facing Config Validate never expands the server process environment: it treats references literally, accepts exactly one YAML/JSON document, and rejects unknown root or nested typed fields. Config Apply and trusted runtime source loading remain permissive for source fields not mapped by the typed runtime struct.

### Runtime configuration refresh

The bootstrap file is loaded once. A background manager then polls the selected `runtime.source` and atomically publishes validated snapshots. Application reads use the in-memory snapshot only, so they never block on file or network I/O. Source loads, Config Apply writes, and source close are serialized; Apply waits for the source write before returning 202 with `written_and_refresh_scheduled` and schedules parsing/application/publication asynchronously. Every file, HTTP/HTTPS, Consul, and Redis source defaults to a 4 MiB complete-document/materialization limit, configurable with `runtime.<source>.max_bytes`; Redis hash reads prefer `HSCAN NOVALUES` and use bounded `HKEYS` fallback only for older servers. Flattened Consul/Redis leaves infer only safe booleans, nulls, canonical decimal integers, and finite decimal/exponent floats; leading-zero identifiers, durations, out-of-range values, and YAML-looking strings remain strings. Dotted/slashed flattened paths are canonicalized and sorted; duplicate paths and scalar/container prefix collisions fail closed deterministically. The Config page shows the complete versioned JSON Schema and retains raw desired source YAML, including comments and fields not represented by the typed runtime struct. Its redacted document preserves collection shape: opaque structured sensitive values retain only explicit stable identity fields such as `id`, `name`, `username`, `channel_id`, and `device_id`; valid absolute hierarchical URL scalars are recognized by value even under unmapped non-URL-shaped keys and retain safe scheme/host/port identity while replacing every non-root path with a stable opaque digest marker and removing userinfo/query/fragment. URL-shaped keys retain TURN/opaque, malformed/hostless fail-closed, and plain-address handling; ordinary strings, durations, IDs, and bare host/address values remain unchanged outside that key policy. Ambiguous restoration fails closed. Source failures retain the last valid snapshot. For HTTP sources, the selected `http` or `https` source must match the URL scheme, redirects are disabled, and ETag/Last-Modified validators advance only after a document is accepted; `X-Config-Version` is separate version metadata. Consul KV GET and PUT also reject redirects without dispatching to the target, so `X-Consul-Token` is never forwarded. `SIGHUP` and `POST /api/v1/server/config/refresh` schedule asynchronous refresh; listener/module/TLS/port changes are reported as restart-required and are not partially applied. Status and Prometheus expose accepted, rejected, application-failed, callback-failed, coalesced callback, and pending-restart state. See [`docs/recipes/runtime-config-sources.md`](docs/recipes/runtime-config-sources.md) for file, HTTP, HTTPS, Consul, Redis, Config Validate, and Config Apply examples.

File Apply creates new targets with private mode `0600` and preserves the existing file's permission bits during atomic replacement. Redis Apply writes the document and optional version increment in one `MULTI/EXEC` transaction; transaction errors are returned rather than producing a false success. The refresh response is `202` with `status: scheduled`, while a successful Apply is `202` with `status: written_and_refresh_scheduled`. The Console tracks a monotonic editor revision so a newer local edit cannot be overwritten by a stale desired snapshot after Apply.

After a successful Apply write, the server keeps a pending desired overlay in memory until the source refresh accepts the matching content. `GET /api/v1/server/config/document` therefore shows the submitted desired document across an immediate page reload while the effective document remains the last applied snapshot.

Operators can inspect the redacted loader state at `GET /api/v1/server/config` (protected by the normal API authentication rules).

## Testing Tools

### Full project verification

Run the serial Linux/macOS feature and local performance gate after code changes with Go 1.26, FFmpeg development libraries, and Chrome/H.264 installed:

```sh
CGO_ENABLED=0 go build -o bin/lf-verify ./tools/lf-verify
bin/lf-verify run
```

The private report under `.lf-loop/verify-runs/` gives separate functional and performance conclusions, exact results for the 12 protocol capabilities and 11 operations domains, statement coverage, nine hot-path benchmark medians, and before/after source snapshots. Performance budgets are calibrated only for Apple M1 Pro with Go 1.26.0; another host reports `uncalibrated`. See [project verification](docs/recipes/project-verification.md) for scope and thresholds.

### Loop Engineering executor

`lf-loop` executes trusted local verification tasks with bounded time, source snapshots, strict Go test results and private evidence reports. Available from source on Linux/macOS with Go 1.26+ and Git:

```sh
CGO_ENABLED=0 go build -o bin/lf-loop ./tools/lf-loop
bin/lf-loop run -task tools/lf-loop/tasks/core.json
```

The default portable profile has no audio transcoding or race check. Use `-profile tagged` with a working C/FFmpeg toolchain for those checks. Reports live in ignored `.lf-loop/runs/`. See the [task format, profiles and exit codes](docs/recipes/loop-executor.md).

### lf-test CLI

A comprehensive integration testing tool (`tools/lf-test`) for validating all server features:

```bash
# Push test (supports: rtmp, rtsp, srt, whip, gb28181)
go run ./tools/lf-test push --protocol rtmp --target rtmp://localhost:1935/live/test --realtime

# Play test (supports: rtmp, rtsp, srt, whep, httpflv, wsflv, hls, llhls, dash)
go run ./tools/lf-test play --protocol hls --url http://localhost:8080/live/test.m3u8

# Cluster topology test (auto-launches multi-node cluster)
go run ./tools/lf-test cluster \
  --topology origin-edge \
  --relay-protocol srt \
  --push-protocol rtmp \
  --play-protocol hls

# Auth test
go run ./tools/lf-test auth --target rtmp://localhost:1935/live/test --token <jwt>
```

All commands support `--assert` expressions and `--output json` for CI integration.

### gb28181-sim

See [GB28181 Device Simulator](#gb28181-device-simulator) above.

## Project Structure

```
liveforge/
├── cmd/liveforge/       # Entry point
├── config/              # YAML config loader
├── core/                # Server, Stream, EventBus, StreamHub, MuxerManager, TranscodeManager
├── module/
│   ├── api/             # REST API + web console
│   ├── auth/            # JWT / HTTP callback auth
│   ├── cluster/         # Multi-protocol forwarding + origin pull (RTMP/SRT/RTSP/RTP/GB28181)
│   ├── gb28181/         # GB28181 protocol (SIP signaling, device registry, invite, PTZ, playback, alarm)
│   ├── httpstream/      # HLS, LL-HLS, DASH, HTTP-FLV, HTTP-TS, FMP4, WebSocket
│   ├── metrics/         # Prometheus metrics endpoint
│   ├── notify/          # HTTP webhook + WebSocket notifications
│   ├── dvr/             # Time-shift segment storage and playback
│   ├── record/          # FLV/FMP4/MP4/TS/HLS recording and storage management
│   ├── rtmp/            # RTMP protocol (handshake, chunks, AMF0)
│   ├── rtsp/            # RTSP protocol (TCP + UDP transport)
│   ├── sip/             # SIP transport layer (used by GB28181)
│   ├── sipgateway/      # Inbound/outbound SIP media gateway and call control
│   ├── srt/             # SRT protocol (via datarhei/gosrt)
│   └── webrtc/          # WebRTC WHIP/WHEP + GCC (via pion/webrtc)
├── pkg/
│   ├── audiocodec/      # Audio transcode: FFmpeg-backed decode/encode/resample (AAC, Opus, G.711, MP3)
│   ├── avframe/         # Audio/video frame types
│   ├── codec/           # H.264, H.265, AAC, AV1, Opus, MP3 parsers
│   ├── logger/          # Structured logging
│   ├── muxer/           # FLV, TS, FMP4, MPEG-PS muxers and demuxers
│   ├── portalloc/       # Port range allocator for RTP
│   ├── ratelimit/       # Per-IP token bucket rate limiter
│   ├── rtp/             # Full RTP/RTCP stack with 12+ codec packetizers
│   ├── sdp/             # SDP parser and builder
│   └── util/            # Lock-free SPMC ring buffer
├── tools/
│   ├── gb28181-sim/     # GB28181 device simulator
│   ├── lf-test/         # Integration test CLI (push, play, auth, cluster)
│   └── testkit/         # Reusable test components (push, play, cluster, analyzer, report)
└── test/integration/    # End-to-end integration tests
```

## Testing

The repository has a quick package check and a complete FFmpeg-backed test suite:

```bash
go test ./...
CGO_ENABLED=1 go test -tags audiocodec -race -coverprofile=coverage.out -covermode=atomic ./...
```

The first command skips FFmpeg-tagged transcoding integration tests. The second command is the complete suite and requires Go 1.26 and FFmpeg development libraries.

## Comparison

| Feature | LiveForge | MediaMTX | SRS | Monibuca |
|---------|-----------|----------|-----|----------|
| Language | Go | Go | C++ | Go |
| RTMP | Yes | Yes | Yes | Yes |
| RTSP | Yes (TCP+UDP) | Yes | Yes | Plugin |
| SRT | Yes (pure Go) | Yes | Yes | Plugin |
| WebRTC WHIP/WHEP | Yes | Yes | Yes | Plugin |
| HLS/DASH | Yes | Yes | Yes | Plugin |
| LL-HLS | Yes (fMP4 + blocking reload) | No | Yes | No |
| HTTP-FLV | Yes | No | Yes | Plugin |
| FMP4 streaming | Yes | No | No | No |
| GB28181 | Yes (full SIP + live/playback/PTZ) | No | Yes | Plugin |
| Audio transcoding | Optional (tagged FFmpeg build) | No | Yes | Plugin |
| Cluster relay | Yes (RTMP/SRT/RTSP/RTP/GB28181) | No | Yes | Plugin |
| Web console | Yes (built-in) | No | Yes | Yes |
| Browser publish | Yes (WHIP) | No | No | No |
| Auth (JWT + callback) | Yes | Yes | Yes | Plugin |
| Recording | Yes (FLV/FMP4/MP4/TS/HLS) | Yes | Yes | Plugin |
| Webhooks | Yes (HMAC-signed) | No | Yes | No |
| ICE Lite | Yes | No | No | No |
| Prometheus metrics | Yes | No | Yes | Plugin |
| GCC congestion control | Yes | No | No | No |
| Testing tools | Yes (lf-test CLI + GB28181 sim) | No | No | No |
| Single binary | Yes | Yes | Yes | No |
| License | MIT | MIT | MIT | MIT |

## Documentation

Start with the [documentation index](docs/README.md), organized into Quickstart, Guides, Recipes, Reference, and Concepts. Primary guides are also available in Simplified Chinese ([中文文档](docs/zh-CN/README.md), [README.zh-CN.md](README.zh-CN.md)) and in Japanese ([日本語ドキュメント](docs/ja/README.md), [README.ja.md](README.ja.md)).

| Need | Read |
|------|------|
| First stream in five minutes | [Quickstart](docs/quickstart.md) · [中文快速上手](docs/zh-CN/quickstart.md) · [日本語クイックスタート](docs/ja/quickstart.md) |
| Deploy to production | [Helm chart](deploy/helm/liveforge/README.md) · [Kubernetes manifests](deploy/k8s/README.md) · [systemd](deploy/systemd/README.md) · [production Compose](deploy/compose/README.md) · [deployment guide](docs/zh-CN/deployment.md) |
| Migrate from SRS or MediaMTX | [Migration guide](docs/migrate-from-srs-mediamtx.md) · [中文迁移指南](docs/zh-CN/migrate-from-srs-mediamtx.md) |
| Configure and operate | [Configuration](docs/zh-CN/configuration.md) · [Console](docs/zh-CN/console.md) · [AI operations](docs/zh-CN/ai-operations.md) · [FAQ and troubleshooting](docs/faq.md) · [中文 FAQ](docs/zh-CN/faq.md) |
| Release contents and verification | [Release verification](docs/recipes/release-verification.md) · [FAQ: release contents and cosign verification](docs/faq.md#what-does-a-release-contain) |
| Editions, roadmap, and release policy | [Open-source core and commercial offerings](docs/editions.md) · [Roadmap](ROADMAP.md) · [Release notes and versioning](docs/releases.md) |
| Showcase, demo, and module development | [Reference patterns](docs/showcase.md) · [Local demo site](examples/demo-site/README.md) · [Module development](docs/recipes/module-development.md) |
| Mobile and native clients | [Mobile SDK and native client integration](docs/recipes/mobile-sdk.md) |

A release attaches the Linux (amd64/arm64) and macOS (amd64/arm64) binaries, `SHA256SUMS`, cosign signature bundles (`.bundle`) for each binary and the checksum file, and SPDX SBOMs (`*.spdx.json`) for the main container image and the source tree. Container images are signed keyless by digest. See [release verification](docs/recipes/release-verification.md) for the commands.

For coding agents, start with [`AGENTS.md`](AGENTS.md), [`agent-manifest.json`](agent-manifest.json), and [`llms.txt`](llms.txt). [`skills/liveforge/SKILL.md`](skills/liveforge/SKILL.md) is an Agent Skill operating manual for Claude Code and other Agent Skills-compatible clients. The API contract, configuration schema, and runnable recipes are kept in `docs/` and checked by CI.

Operational recipes: [runtime config](docs/recipes/runtime-config-sources.md), [authentication/TLS](docs/recipes/auth-and-tls.md), [recording/DVR](docs/recipes/recording-dvr-management.md), [replay library and share links](docs/recipes/replay-library.md), [SIP Gateway](docs/recipes/sipgateway-management.md), [SIP/GB28181 protocol test lab](docs/recipes/protocol-test-lab.md), [cluster relay](docs/recipes/cluster-relay-operations.md), [restream](docs/recipes/restream.md), [playout](docs/recipes/playout.md), [billing](docs/recipes/billing.md), [RBAC/audit](docs/recipes/rbac-audit.md), [audit SIEM export](docs/recipes/audit-siem.md), [MCP control plane](docs/recipes/mcp-control-plane.md), [MCP gateway and multi-agent template](docs/recipes/mcp-gateway.md), [media analysis](docs/recipes/analysis-backend.md), [console AI operations](docs/recipes/console-ai-operations.md), [observability](docs/recipes/observability.md), [watch/embed player and SDKs](docs/recipes/watch-embed-player.md), [mobile SDK and native clients](docs/recipes/mobile-sdk.md), [content protection](docs/recipes/content-protection.md), [Kubernetes operator](docs/recipes/kubernetes-operator.md), [module development](docs/recipes/module-development.md), [reference AI backends](docs/recipes/ai-backend-examples.md), [voice agent quickstart](docs/recipes/voice-agent-quickstart.md), [GB28181 voice broadcast and cascade](docs/recipes/gb28181-voice-broadcast-cascade.md), [webhook notifications](docs/recipes/notifications.md), and [release verification](docs/recipes/release-verification.md).

Community: [contributing](CONTRIBUTING.md), [security policy](SECURITY.md), [code of conduct](CODE_OF_CONDUCT.md), [changelog](CHANGELOG.md), and [issue templates](.github/ISSUE_TEMPLATE).

Additional material on the GitHub Wiki:

| Topic | Documentation |
|-------|---------------|
| Home | [Wiki Home](../../wiki) |
| Audio Transcoding | [Audio Transcoding](../../wiki/Audio-Transcoding) |
| GB28181 Guide | [GB28181](../../wiki/GB28181) |
| Cluster Deployment | [Cluster Deployment](../../wiki/Cluster-Deployment) |
| LL-HLS | [LL-HLS](../../wiki/LLHLS) |
| Testing Tools | [Testing Tools](../../wiki/Testing-Tools) |
| Configuration Reference | [Configuration](../../wiki/Configuration) |
| REST API | [REST API](../../wiki/REST-API) |

## Roadmap

The checklist below is the delivered history. The maintained forward-looking roadmap, including what is under evaluation and what is not planned, is [ROADMAP.md](ROADMAP.md); the open-source and commercial boundary is in [docs/editions.md](docs/editions.md), and the release and deprecation policy is in [docs/releases.md](docs/releases.md).

- [x] TLS / HTTPS
- [x] SRT protocol
- [x] Multi-protocol cluster relay (RTMP, SRT, RTSP, RTP, GB28181)
- [x] WebRTC ICE Lite
- [x] WebSocket notifications
- [x] Prometheus metrics
- [x] LL-HLS (partial segments + blocking reload)
- [x] Slow consumer protection (EWMA frame dropping)
- [x] GCC congestion control for WebRTC
- [x] Rate limiting
- [x] GB28181 (SIP + live + playback + PTZ + alarm)
- [x] Optional audio transcoding (AAC, Opus, G.711, MP3; tagged FFmpeg build)
- [x] SIP gateway
- [x] Permission-aware seven-view management console
- [x] Recording/DVR, cluster, security, and audit management APIs, including Storage online preview
- [x] WHIP Simulcast with up to three isolated RID layers, WHEP session-time selection, and local pause of unused noncanonical video processing; see [configuration and boundaries](docs/recipes/whip-simulcast.md)
- [x] MCP control plane for agent stream inspection and audited publisher control, with resources, subscriptions, prompts, input-required confirmation, and OAuth protected-resource metadata; see [MCP control plane](docs/recipes/mcp-control-plane.md)
- [x] Out-of-process media analysis pipeline with encoded-frame jobs, bounded queues, and an authenticated status endpoint; see [media analysis](docs/recipes/analysis-backend.md)
- [x] WHIP RFC 9725 / WHEP draft-05 HTTP conformance: discovery GET/HEAD, OPTIONS `Accept-Post`/`Accept-Patch`, unguessable session URLs, strong ETags, `recvonly`/`sendonly` answers, WHEP `409` with `Retry-After`, and bounded trickle ICE PATCH; see [WHIP/WHEP conformance](docs/recipes/webrtc-whip-whep-conformance.md)

## License

[MIT](LICENSE) — Copyright (c) 2026 Pingos
