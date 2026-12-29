# LiveForge Project Progress

> Source-aligned project status. Update this file only after implementation and a passing verification path exist.
>
> Last updated: 2026-12-25

## Current Status

LiveForge is a Go 1.26+ modular streaming server with multi-protocol ingest/playback, protocol bridging, management operations, optional FFmpeg audio transcoding, runtime configuration refresh, and multi-node relay.

Previously identified incomplete or unclosed runtime features are implemented and documented. WHIP follows RFC 9725 and WHEP follows draft-ietf-wish-whep-05 HTTP resource semantics (`docs/recipes/webrtc-whip-whep-conformance.md`); the WHEP draft, Media over QUIC, and C2PA live video are tracked in Deferred Work. WHIP Simulcast ingest (up to three isolated RID layers with local pause of unused noncanonical video processing) and WHEP session-time layer selection are implemented and documented in `docs/recipes/whip-simulcast.md`; `stream.simulcast` settings remain restart-required, and mid-session adaptive layer switching is not implemented. SIP and GB28181 persistent fake-device publish/receive signaling and RTP/RTCP loopback are implemented and verified at their providers. Record now matches ordinary GB28181 prefixed stream keys, resolves user-home recording paths, waits for zero-codec generations to expose startup media headers, and preserves the legacy declared-codec startup path. The Console WHEP H.264 regression is fixed and browser-verified; PERF-001 Stream ingress and PERF-007 Prometheus cardinality now have bounded concurrent regression evidence and remain subject only to deployment-specific capacity testing, leaving no deferred runtime feature.

## Review Items

- **WEBRTC-001 (P0)**: Closed. The default Console and protocol-lab WHEP path uses atomic `mode=live` GOP startup; explicit realtime mode retains its waiting-keyframe semantics, while feed status and bounded diagnostics distinguish waiting, codec mismatch, write failure, generation end, and media stall.
- **WEBRTC-002 (P1)**: Closed for the supported matrix. Chromium coverage verifies real H.264/VP8 playback when the browser advertises H.264, SIP/GB28181/WHIP cross-protocol paths, decoded dimensions, advancing media time, RTP/RTCP counters, and non-stalled server status; browsers without H.264 receive an explicit environment skip, while Pion negotiation coverage remains required. The 60-second soak and bounded egress/fanout benchmarks are repeatable regression gates; their host/network limits are documented and are not deployment capacity promises.
- Performance, lifecycle, resource, security, and functional-boundary findings are recorded with source locations in [docs/TECHNICAL-RISKS.md](TECHNICAL-RISKS.md). PERF-001 and PERF-007 are closed as bounded regression risks; their local benchmarks are not deployment capacity guarantees.

Release artifacts remain conditional: source builds are available from the repository; versioned binaries and GHCR images exist only after a `v*` tag completes the Release workflow. Portable release binaries use `CGO_ENABLED=0` and do not provide audio transcoding. Tagged source builds and the Dockerfile use `audiocodec` plus FFmpeg.

## Implemented Capabilities

### Core And Protocols

- Shared stream hub, lifecycle events, GOP/ring buffers, statistics, resource limits, graceful drain, rollback-capable module reload, startup rollback limited to attempted modules, and slow-consumer handling.
- Stream ingress uses a dedicated write-sequence lock for frame/generation state and RingBuffer publication, a fixed `writeMu -> mu` lifecycle lock order, atomic subscriber totals, and concurrent multi-stream/multi-reader regression coverage.
- RTMP ingest/playback and FLV bridging.
- RTSP ingest/playback over TCP interleaving and UDP, including separate audio/video track SETUP compatibility with unique, in-range, session-eligible track validation before transport allocation.
- Pure-Go SRT ingest/playback with MPEG-TS and optional encryption.
- WebRTC WHIP/WHEP publish/play with a 1 MiB SDP offer limit and HTTP 413 rejection, ICE trickle, session DELETE/PATCH, CORS preflight, ICE Lite, GCC, and browser console integration.
- WHIP (RFC 9725) and WHEP (draft-ietf-wish-whep-05) HTTP conformance: GET/HEAD discovery, OPTIONS `Accept-Post`/`Accept-Patch` with a 7200 s preflight `Access-Control-Max-Age`, CORS validators (including on `429`), unguessable session URLs distinct from publisher and subscriber IDs, strong entity-tags, `recvonly`/`sendonly` answers with bundle-only and first-direction handling, WHEP `409` with `Retry-After: 2` while not live or when a generation ends during setup, trickle ICE PATCH with bounded fragments, RFC 8839 candidate syntax checks, a 256-candidate per-session budget, and `If-Match`, and ICE-restart rejection with the session left up; a missing `If-Match` is accepted instead of `428`, and answers omit `a=rtcp-mux-only` because RFC 8858 forbids it in answers; clean client closes (DTLS `close_notify`) and DTLS handshake failures release sessions promptly; ICE restart, `Link` `rel="ice-server"` headers, and server-side trickle after the answer are not implemented.
- Browser-verified WHIP H.265 + Opus bridging to HTTP-FLV, WS-FLV, HTTP-TS, FMP4, HLS, DASH, WHEP realtime, and WHEP Live; WHEP uses codec-specific HEVC parameter-set conversion, an atomic GOP/source-ring cursor transition, and an independent target-audio transcode reader.
- HLS, LL-HLS, DASH, HTTP-FLV, HTTP-TS, FMP4, and WebSocket playback; HLS/LL-HLS/DASH segmenters wait for required sequence headers and bind headers, GOP replay, and live cursor from one publisher-generation snapshot. LL-HLS initial manifests avoid duplicate completed PART delivery, while blocking reloads retain the latest completed PART identity across segment transitions. HLS/DASH manifest and media paths escape every stream-key segment, DASH URL attributes are XML-safe, and routing preserves arbitrarily deep valid keys.
- GB28181 SIP registration/keepalive/catalog, live view start/stop, playback start/stop, PTZ, alarm handling, session/device management, fast in-process self-test coverage, and persistent loopback fake-device publish/receive labs with real signaling/media and cleanup verification.
- SIP TCP/UDP listener cancellation is treated as normal shutdown without ERROR noise; unexpected listener failures while the service context is active remain ERROR with transport metadata.
- Optional audio transcoding for AAC, Opus, G.711, and MP3 when built with `CGO_ENABLED=1 -tags audiocodec` and FFmpeg libraries.

### Runtime Configuration

- Bootstrap YAML defaults, normalization, validation, and environment expansion.
- Selectable `file`, HTTP/HTTPS, Consul, and Redis sources.
- Immediate load plus periodic background polling with bounded load timeout.
- Atomic immutable snapshot and typed-key reads without file/network I/O, refresh waits, or status-lock contention.
- Coalesced asynchronous manual refresh from `SIGHUP` and `POST /api/v1/server/config/refresh`.
- Last-valid snapshot retention on source, parse, validation, immutable-change, or module-application failure.
- Exact hot/restart/immutable path classification; restart-required desired state is retained in `pending_restart` while effective values stay unchanged.
- Prepare/apply/publication ordering with reloader rollback on later application rejection.
- Status and Prometheus counters for accepted, rejected, application-failed, callback-failed, superseded callback, consecutive failure, and pending restart state.
- Callback coalescing retains the latest transition and increments `DroppedCallbacks` for superseded pending notifications.
- Source loads, Config Apply writes, and close are serialized by a cancellable source-I/O gate; Apply returns 202 only after the source write succeeds, while parse/application/publication remain asynchronous.
- A successful ConfigWriter write publishes a pending desired overlay immediately; stale asynchronous source reads cannot overwrite it, and the overlay is cleared only after matching content is successfully applied.

### Management, Security, And Console

- Public `GET /api/v1/server/health`; protected stream, server, config, cluster, SIP Gateway, recording/DVR, security, audit, GB28181, and debug operations.
- Named bearer tokens with viewer/operator/admin RBAC, legacy admin bearer compatibility, and role-bearing console sessions.
- MCP control plane at `POST /mcp` on the management listener: protocol 2026-07-28 over stateless MCP Streamable HTTP (go-sdk v1.9.1), management authentication, resource tools and templates with `subscriptions/listen` updates, two investigation prompts, per-request tool filtering by RBAC role, and RFC 9728 OAuth protected-resource metadata with optional RFC 8707 token resource audiences (`api.oauth`, hot-reloadable).
- The deprecated `auth.api.bearer_token` migrates only when `api.auth.bearer_token` is empty; the current path wins when both exist.
- Bounded in-memory audit plus structured logs for authentication failures, authorization denials, console login failures, rate-limited mutations, mutation outcomes, and accepted config application.
- Audit metadata removes keys containing token, secret, password, or authorization.
- Permission-aware console tabs, in order: Streams, GB28181, Config, Cluster, SIP Calls, Storage, and Security. Recent Audit is a surface inside Security, not a separate tab. Visual groups are Workspace (Streams, GB28181, SIP Calls, Storage), Operations (Cluster), and System (Config, Security); Config/Security are not peer video-stream tabs. Actions are enabled only for the active role.
- Viewer delivery pages and SDKs: `GET /watch/{stream_key}` and `GET /embed/{stream_key}` on the management listener embed the player config and load the official `liveforge-player.js` (WebRTC WHEP `mode=live` → HLS → FLV fallback, WHEP 415 retry without audio, simulcast layer selection, AIGC badge refresh, QoE beacons) plus allowlisted `/sdk/` assets (`liveforge-player.js`, `liveforge.js`, `hls.min.js`, `mpegts.min.js`); `POST /api/v1/watch/tokens` (`streams:read`) mints HS256 viewer tokens (409 unless subscribe auth is `token` or `token+callback` with a secret); the public `POST /api/v1/qoe` beacon feeds a bounded in-memory store (512 streams, 2048 sessions) read through `GET /api/v1/qoe/summary` (`server:read`); stream detail reports `simulcast_layers`; the Console Streams row Share dialog shows watch/embed URLs, iframe code, and one-hour token generation; Go, Python, and JavaScript SDK clients cover the same API. See `docs/recipes/watch-embed-player.md`.
- Dedicated `/console/ai` AI operations workspace (standalone shell route, not a tab): moderation review queue with acknowledge/resolve/reopen, snapshot/clip evidence and erase; recent captures with authenticated content links; transcript live view with follow; analysis session start/stop; voice AI call dial/hangup; tenant quota usage and rejections; and privacy consent load/save/withdraw/erase. The topbar AI Operations button opens it from `/console`; login preserves `redirect=/console/ai` and rejects other return targets. Viewers are read-only, operator controls are permission-aware, polling stops on hidden tabs or session expiry, and every request goes through the same-origin `apiFetch` helper without browser storage of credentials. See `docs/recipes/console-ai-operations.md`.
- Config exposes the complete redacted effective/desired YAML document, retains raw source comments/unmapped fields, embeds and displays the complete versioned JSON Schema, and supports source details, writable state, Validate, and Apply & Refresh. `config:read` is available to viewers; `config:reload` is limited to operators/admins. File, HTTP/HTTPS, Consul, and Redis source writers are covered by source-specific tests; read-only sources return 409.
- SIP and GB28181 console pages expose fast local self-tests at `GET /api/v1/sipgateway/test` and `GET /api/v1/gb28181/test`, with no remote platform dependency. SIP fake-peer checks REGISTER/401/digest, dual-track H.264 plus PCMA/PCMU INVITE/200/ACK/BYE, rejection/timeout, RTP, and RTCP; GB28181 fake-device checks REGISTER, Keepalive, Catalog, PS INVITE/SDP/ACK/BYE, rejection/timeout, H.264 plus 8 kHz mono G.711A PS/RTP, and RTCP. Both providers also expose persistent publish/receive fake-device sessions with loopback signaling/media, aggregate and per-track counters, duplicate-identity rejection, idempotent stop, and socket/dialog/goroutine cleanup. The shared dependency-free sample is a moving 160x90 constrained-baseline pattern at 25 fps with one IDR per second and audible 20 ms audio frames. Persistent failure snapshots expose bounded redacted `last_error`; Streams reports keyframe-driven GOP generation with interleaved video/audio counts and duration, while audio-only streams show startup GOP as not applicable. Availability is claimed only after focused lab, RTP sequence-header, browser Console, and race verification pass.
- TLS API listeners set `Secure` on the HttpOnly, SameSite=Strict `lf_session` cookie; plain HTTP development listeners leave it unset.
- Redacted runtime config, security, cluster relay/peer, call, recording, storage, DVR, and audit status.
- Prometheus per-stream admission uses an immutable atomic key snapshot: stable gathers do not hold the admission mutex, exact allowlists remain sorted and bounded, and both per-gather and lifetime `stream_key` cardinality stay within `stream_detail_limit`.

### Recording And DVR

- FLV, fragmented MP4, MP4, MPEG-TS, and HLS recording. New recordings default to fMP4 with `.mp4` extension, and Storage reports `state=disabled` with HTTP 200 when the record module is absent.
- fMP4 Record and DVR MPEG-TS normalize G.711 and other target-incompatible audio to AAC through the shared optional FFmpeg path; portable builds filter that audio and retain playable video-only output.
- Stream pattern selection, duration/size segmentation, path templates, completion callbacks, retry/failure preservation, and storage health.
- Authenticated recording list/status/detail, HTTP range download, inline browser playback, and admin delete operations.
- Storage Console actions preview completed recordings and DVR sessions with available segments; recording media uses the management session while DVR media remains on its separate listener without browser bearer-token persistence.
- DVR playlist/segment serving with synchronous-only subscribe authorization and no asynchronous subscribe lifecycle emission, retention cleanup, storage/session status, and Prometheus metrics.
- DVR media registration is valid on Go 1.26 and dispatches `GET /dvr/{app}/{key}.m3u8` and `GET /dvr/{app}/{key}/{filename}`, including nested stream keys. Encoded path separators, dot segments, and extra resource levels return 404 before playback authorization or storage lookup.

### Media Analysis (Optional)

- Out-of-process `analyze` module: matches streams by glob, taps encoded frames from the ring buffer, posts bounded JSON jobs to an external HTTP backend, and runs no model in-process. Optional session policies convert sampled video frames to JPEG through an external `ffmpeg` process and audio to 16 kHz PCM (G.711 in-process; other compressed codecs with `-tags audiocodec`).
- Video windows start at a keyframe and close at the next keyframe after `analyze.interval`; audio-only windows start on the first audio frame; ring overwrites abandon the window; generation end flushes the final valid window.
- Inputs and outputs are bounded: job bytes and frame counts, a small worker pool and queue, a 1 MiB response limit, 256 events, bounded text/labels/data, and per-job timeouts. A full queue drops the newest job without blocking ingress.
- Results emit `EventAnalysisResult`, mapped by notify to `on_analysis`. `GET /api/v1/analyze/status` reports bounded counters and a credential-redacted endpoint under `server:read`.
- `analyze.mode` selects `jobs` (one HTTP POST per window) or `stream` (one WebSocket session per analysis session). Stream mode sends a `start` document, one `type: window` message per window, and reads bounded `type: events` responses; reconnects resend `start` with the same session id and back off from 1s to 30s.
- Session control: `POST /api/v1/analyze/sessions` (`analyze:write`, audited) starts a session for a publishing stream with optional backend, interval, track, sampling, format, audio format, VAD, and duration overrides; `GET /api/v1/analyze/sessions` lists sessions (`server:read`); `DELETE /api/v1/analyze/sessions/{session_id}` stops one. Several sessions may run per stream up to `analyze.max_sessions_per_stream` (default 4); starting beyond the limit returns 409, an unknown backend or invalid policy returns 400, an unsupported audio conversion returns 422, denied consent returns 403, and exhausted quota returns 429.
- Sampling and formats: `sampling` accepts `all`, `keyframes`, or `fps:N`; `format: jpeg` converts sampled H.264/H.265 frames to JPEG images through an external `ffmpeg` process; `audio_format: pcm16k` delivers 16 kHz mono PCM (G.711 in-process, AAC/Opus/MP3/G722/Speex with `-tags audiocodec`); `vad: true` drops silent audio-only windows and counts `windows_skipped`/`vad_skips`.
- Named backends and triggers: `analyze.backends` defines named backends that inherit top-level settings and override transport, sampling, tracks, and headers; publish events start one session per matching backend. `analyze.triggers` starts bounded sessions on alarm or moderation events, resolving alarm `device_id` through gb28181 when no stream key is present, with per-stream/event cooldown and `trigger_started`/`trigger_skipped` counters. See `docs/recipes/analyze-sampling.md`.
- Cluster dedup: with a shared `cluster.relay_token`, RTMP and SRT relays carry a role-separated HMAC-SHA256 marker over the role (`publish` for forward pushes, `play` for origin pulls) and stream key; the receiving cluster module verifies publish markers in the publish hook and play markers in the subscribe hook and sets `cluster_relay=true`, and RTP/GB28181 pushes are marked by their authenticated signaling. `analyze.cluster_dedup` (default true) skips those publishers, incrementing `cluster_skips`, so origin and edge nodes do not analyze the same stream twice. A missing or mismatched token disables marking; RTSP relays are not tagged.
- Sessions starting mid-GOP backfill the cached GOP before the live cursor, so the first window begins on a keyframe with decoder context. Session views report state, counters, and a bounded last error; status adds `mode` and stream counters.
- AI latency metrics: when the metrics module is enabled, each jobs or stream round-trip is recorded in `liveforge_analyze_roundtrip_seconds` (`mode`, `backend`, `result`). Backend responses may include an optional `gen_ai` block (`operation`, `provider`, `request_model`, `response_model`, `input_tokens`, `output_tokens`); with `metrics.otel_genai: true` (restart-required, default false) it feeds the OpenTelemetry GenAI histograms `gen_ai_client_operation_duration_seconds` and `gen_ai_client_token_usage` with sanitized, bounded labels. See `docs/recipes/ai-metrics.md`.

### Media Capture (Optional)

- The optional `capture` module provides on-demand JPEG snapshots and bounded fragmented-MP4 clips remuxed in-process from encoded frames. Snapshots decode the newest GOP-cache keyframe immediately through an external ffmpeg process and only wait for the next video keyframe when the cache has none; live clips are seeded with the GOP-cache pre-roll from its latest keyframe. Portable builds need no ffmpeg for clips.
- Snapshots accept H.264/H.265 streams with a sequence header and are bounded by `snapshot_timeout` and `max_artifact_bytes`; unsupported codecs, missing keyframes, and an unavailable ffmpeg return typed 422/504/503 responses.
- Clips start at the next video keyframe (first audio frame for audio-only), end at the next GOP boundary at or after the requested duration with a two-second grace hard stop, and set `truncated` when the publisher stops, the job times out, or the size cap is reached. Audio is copied for AAC/MP3/Opus and omitted otherwise with an `audio_omitted` reason.
- Rewind clips accept `from`/`to` as RFC 3339 wall-clock times or non-negative media DTS milliseconds in one time domain (or `from` plus `duration_seconds`/`default_clip_duration`); the capture module selects retained DVR segments through `core.DVRClipSource`, starts at the last keyframe at or before `from` for decoder context, excludes frames at or after `to`, normalizes the output timeline to zero, and sets `truncated` when only part of the range is retained. DVR unavailable returns 409 and an unretained range returns 422.
- Artifacts use generated `cap_` IDs under `capture.output_dir`, are evicted oldest-first at `max_artifacts`, and are reaped after `retention`. Metadata is in memory. Capture and artifact reads require `streams:read`; status requires `server:read` and JSON responses use `Cache-Control: no-store`.
- `capture.storage: s3` uploads completed artifacts to the S3-compatible bucket configured under `storage.s3` (endpoint, region, bucket, prefix, credential environment variable names, path style) and serves them through ranged GET reads behind `http.ServeContent`. Eviction and retention delete remote objects; startup lists the prefix and reaps objects older than `retention`. Recordings and DVR remain local in this release.
- Snapshot latency is recorded in `liveforge_capture_snapshot_seconds{result}` from slot admission to a ready JPEG or failure when the metrics module is enabled; capacity rejections are not observed. See `docs/recipes/ai-metrics.md`.

### HLS WebVTT Subtitles (Optional)

- Live TS HLS and LL-HLS media playlists also emit a `CLASS="com.liveforge.subtitle"` `EXT-X-DATERANGE` per cue overlapping the playlist window (`ID` stable per language/start/end/text, `START-DATE`, `END-DATE`, `DURATION`, `X-LIVEFORGE-TEXT`, `X-LIVEFORGE-START-MS`, `X-LIVEFORGE-END-MS`, `X-LIVEFORGE-LANGUAGE`).
- `http_stream.subtitles` advertises one `TYPE=SUBTITLES` rendition per language track in `GET /{app}/{key}/master.m3u8` and serves `/subtitles.m3u8` (legacy `und` track) or `/subtitles/{lang}.m3u8` plus `/subtitles/{seq}.vtt` or `/subtitles/{lang}/{seq}.vtt`. The existing media playlist remains at `/{app}/{key}.m3u8`.
- Cues are appended through `POST /api/v1/subtitles/{stream_key}` (`subtitles:write`) with an optional BCP-47 `language` tag (canonicalized; blank maps to `und`), cleared with `DELETE` (`?language=` for one track, otherwise all), and inspected with `GET` (`streams:read`, `?language=`, reporting `language`, `languages`, and `cues`). Times use the stream's media DTS milliseconds, matching analyze `dts_ms`; cues are clipped to each media segment and rebased to segment start.
- The subtitle playlist mirrors the active HLS or LL-HLS full-segment window with matching sequence numbers and per-segment `EXT-X-PROGRAM-DATE-TIME`; LL-HLS partial segments are not subtitled. The default track is `und` when present, otherwise the lexically first language.
- Bounds: `max_cues` per language track, `max_text_bytes` per cue, `max_cues_per_request`, `max_languages` (1–64, default 8; a new language beyond the cap returns HTTP 422 while existing languages keep accepting cues), a ten-minute cue span, and 1024 tracks. Cues reset on a new publisher generation and are removed on stream destroy.
- `http_stream.subtitles.bridge` (disabled by default, requires `subtitles.enabled`) copies segments from `core.EventTranscript` payloads into per-language cue tracks: the transcript module attaches the accepted, redacted segments under `transcript_segments`; the bridge canonicalizes the language (`und` on invalid tags), normalizes and bounds text by `max_text_bytes`, redacts through `privacy`, skips invalid spans, and ignores languages beyond `max_languages`. `stream_pattern` (glob, ≤256 bytes) filters streams.
- `http_stream.subtitles.burn_in` serves a second HLS variant at `/{app}/{key}/burned.m3u8` with `/{app}/{key}/burned/{seq}.ts` segments, rendering the default language's cues. Rendering is on demand: the server writes overlapping cues to a temporary SRT, runs an external ffmpeg (`subtitles` filter, libx264, `-copyts`) over the segment, validates the MPEG-TS output, and caches it by segment and cue fingerprint. Cue-less segments pass through when the source is H.264/AAC in MPEG-TS and are re-encoded otherwise; fMP4 sources always convert to MPEG-TS. `workers`, `timeout`, `cache_segments`, `cache_bytes`, and `max_segment_bytes` bound the work; renders are coalesced per segment, and the master playlist advertises the variant.
- `http_stream.dubs` (disabled by default) discovers publishing companion streams named `<key><suffix><language>` (default suffix `@dub-`, canonical non-`und` tag, up to `max_renditions`), advertises them as `EXT-X-MEDIA TYPE=AUDIO` entries next to an `Original` rendition pointing at the sibling media playlist, and adds `AUDIO="audio"` to the primary variant. `/{app}/{key}/dub/{lang}.m3u8` mirrors the companion's completed segments as `dub/{lang}/{seq}.m4s` (LL-HLS fmp4 with `EXT-X-MAP` at `dub/{lang}/init.mp4`, served from `GetFullSegment`) or `.ts` (LL-HLS ts or plain HLS); program times are mapped from the primary stream's first segment anchor, falling back to the companion's own program time. Unknown languages, extension mismatches, and non-fMP4 init requests return 404; a publishing companion without a completed segment returns 503.

### fMP4 Timed Metadata (Optional)

- `http_stream.metadata` delivers externally produced events as ISO BMFF `emsg` version 1 boxes. Events are appended through `POST /api/v1/metadata/{stream_key}` (`metadata:write`), cleared with `DELETE`, and inspected with `GET` (`streams:read`). Times use the stream's media DTS milliseconds, matching analyze `dts_ms` and subtitle cues.
- LL-HLS fMP4 parts are prefixed with the events whose `time_ms` falls inside the part window; the continuous `/{app}/{key}.mp4` output does the same per fragment and rebases event times with its media timeline. MPEG-TS HLS carries no `emsg`, but live TS HLS and LL-HLS playlists carry a `CLASS="com.liveforge.metadata"` `EXT-X-DATERANGE` per event overlapping the playlist window, aligned with `EXT-X-PROGRAM-DATE-TIME` (`ID`, `START-DATE`, optional `END-DATE`/`DURATION`, `X-LIVEFORGE-SCHEME`, `X-LIVEFORGE-VALUE`, `X-LIVEFORGE-TIME-MS`, optional `X-LIVEFORGE-DURATION-MS`, and hex `X-LIVEFORGE-DATA` up to 256 bytes). LL-HLS playlists also emit `EXT-X-PROGRAM-DATE-TIME` for completed segments and the in-progress segment's parts.
- Remuxed fMP4 keeps H.264 SEI NAL units and H.265 prefix/suffix SEI; only parameter sets and AUD are stripped. `data` is arbitrary JSON written byte-for-byte into `message_data`; `scheme_id_uri` defaults to `urn:liveforge:metadata`.
- Bounds: `max_events` per stream, `max_event_bytes` per event, `max_events_per_request`, a ten-minute event duration, a five-minute retention window, and 1024 tracks. Events reset on a new publisher generation and are removed on stream destroy.
- `http_stream.metadata.bridge` (disabled by default, requires `metadata.enabled`) consumes `core.EventAnalysisResult` events: `stream_pattern` filters streams and `event_types` (≤64 entries, case-insensitive) filters event types. Each event becomes a metadata event with scheme `urn:liveforge:analysis`, value = lowercased type (≤256 bytes), `time_ms` = `start_ms`, and `duration_ms` = clamped `end_ms - start_ms`; `data` is JSON carrying `type`, optional `text`, `confidence`, `labels`, and `data`, with text, labels, and nested data strings redacted by `privacy` and fitted within `max_event_bytes` by dropping `data`, then `labels`, then shrinking `text`. Accepted events enter the same bounded registry and are emitted on `core.EventMetadata` synchronously.

### WebRTC DataChannel Metadata (Optional)

- `webrtc.metadata_channel` forwards accepted `http_stream.metadata` events over a client-created `liveforge.metadata` DataChannel on the WHEP PeerConnection. The client must create the channel before its offer; WHEP does not renegotiate.
- One JSON text message per event carries `type`, `stream_key`, and the event fields (`time_ms`, `duration_ms`, `scheme_id_uri`, `value`, `id`, `data`). Times use media DTS milliseconds.
- Fan-out is synchronous from the ingest request, so events in one request stay ordered. Each channel has a 64-message queue and a 256 KiB buffered cap; slow subscribers drop their own events instead of blocking media.
- Delivery is live-only; later viewers can read retained events through `GET /api/v1/metadata/{stream_key}`. The feature flag is checked when a channel is accepted and on every fan-out.

### Output Delay And Pre-Air Moderation (Optional)

- `stream.delay_ms` (0–60000, default 0, hot) holds viewer-facing outputs behind the live edge: viewer protocols read the ring buffer at a delayed DTS-based release cursor, while analysis, moderation, recording, DVR, capture, voice AI, cluster relay, and the management API stay on the live cursor. The ring buffer reserves extra capacity for the configured delay; changing `delay_ms` at runtime resets delay tracking, and a new publisher generation releases delayed frames before starting.
- `moderation` rule actions `mute`, `cut`, and `slate` extend the existing `event` and `kick`. `mute` replaces viewer audio in the matched DTS window with pre-encoded silence (G.711 A-law `0xD5`, G.711 μ-law `0xFF`, Opus `F8 FF FE`; other codecs drop the frame) without decoding. `cut` drops viewer output from the window start until the first video keyframe at or after the window end and resumes every viewer there. `slate` requires `moderation.slate_stream` to be publishing and viewer-ready, disconnects the offending publisher, republishes the backup source through an internal publisher for up to `slate_duration` (default 30s), replays its GOP cache, and rebases DTS to the target's live clock.
- The action window comes from the analysis event's `start_ms`/`end_ms`, then the `window` (`core.AnalysisWindow`) attached to `EventAnalysisResult`, then `rule.duration` (default 5s) from the live DTS. Hits and `on_moderation` events record `applied`, `window_start_ms`, `window_end_ms`, and `slate_stream`; `GET /api/v1/moderation/status` adds `mutes`, `cuts`, and `slates`. Blur is not implemented in-process because it requires decoding.

### Alarms And Moderation (Optional)

- GB28181 alarm `MESSAGE` notifications are validated against the device registry, retained in a fixed 512-entry history, and emitted as `EventAlarm`, mapped by notify to `on_alarm`. `GET /api/v1/gb28181/alarms` filters by `device_id`, `method`, and `type` under `gb28181:read`.
- `alarm_enrich` correlates an alarm with a live channel of the reporting device, captures a JPEG snapshot (and optionally a clip) through the capture service, attaches recent analysis events, and emits `EventAlarmEnriched`/`on_alarm_enriched`. Capture errors are reported in the event; a bounded worker queue drops under load. Status is exposed under `server:read`.
- `alarm_enrich.broadcast` renders a templated announcement (`{alarm_id}`, `{device_id}`, `{priority}`, `{method}`, `{type}`, `{alarm_time}`, `{stream_key}`) and plays it on the enriched channel through GB28181 voice broadcast with a per-stream cooldown; the event carries `broadcast` or `broadcast_error`.

### GB28181 Voice Broadcast And Cascade (Optional)

- `gb28181.voice_broadcast` sends a MANSCDP Broadcast Notify, accepts the device audio INVITE, answers `sendonly` G.711 (PCMA/PCMU), and streams 20 ms RTP. Text goes through an external OpenAI-compatible `/v1/audio/speech` endpoint (`response_format: wav`); uploads accept WAV or PCM16, resampled to 8 kHz mono. API: `POST`/`DELETE /api/v1/gb28181/channels/{channel_id}/broadcast` (`gb28181:control`), `GET /api/v1/gb28181/broadcasts` (`gb28181:read`).
- `gb28181.cascade` registers LiveForge on one upper platform with MD5 digest (401/407), keepalive and re-registration after three failures; answers Catalog/DeviceInfo from channels matching `channel_prefix`; forwards DeviceControl; relays live Play to the upper platform (reusing the published stream or inviting the downstream device, waiting for H.264, reusing the offered `y=` SSRC); rejects Playback/Download with 488; propagates BYE both ways. Upper-platform requests must carry `upper_sip_id` and come from its IP when configured as a literal. `GET /api/v1/gb28181/cascade` reports state and counters.
- SIP dispatch lets a handler claim a request (`Claim()` on the transaction) so later handlers on the shared listener do not see it; unclaimed requests keep the fan-out behavior.
- Video-only H.264 sources are now accepted for GB28181 outbound PS (cascade relay and receive), muxed without an audio track.
- Interoperability is verified with in-process fake SIP peers only; real IPC and upper-platform testing is pending.
- The optional `moderation` module evaluates ordered rules against bounded analysis events (event type, label membership, minimum confidence). Matching hits are retained, emitted as `EventModeration`/`on_moderation`, and deduplicated per stream and rule by a cooldown.
- A rule with `action: kick` disconnects only the publisher whose ID and generation produced the analyzed window; replacement publishers are never disconnected. `mute`, `cut`, and `slate` apply viewer-side pre-air actions as described in Output Delay And Pre-Air Moderation. Status and hit history are exposed under `server:read`.
- `moderation.policies` override the default `rules` for streams matching an ordered per-room glob; the first match wins and unmatched streams fall back to the top-level rules.
- Hits start `open` and move through a review queue: `GET /api/v1/moderation/reviews` lists by state, and `POST /api/v1/moderation/reviews/{hit_id}` (`moderation:review`, audited) acknowledges, resolves, or reopens a hit with a bounded note and the authenticated reviewer. Review state is in memory unless `moderation.persist` is enabled.
- `moderation.persist` (file or S3, retention, restart settings) stores one JSON document per hit keyed by hit ID, restores hits oldest first trimmed to `history_size`, persists new hits best-effort, persists review updates first (HTTP 503 leaves memory unchanged), and prunes expired hits on restore and through a background sweeper. `GET /api/v1/moderation/export` (`moderation:review`) exports all hits oldest first as JSON or `ndjson`; `DELETE /api/v1/moderation/reviews/{hit_id}` and `DELETE /api/v1/moderation/reviews?confirm=erase_all` erase hits from memory and storage. Status reports a `persist` object. See [AI data persistence](recipes/ai-data-persistence.md).

### Rolling Transcript (Optional)

- The optional `transcript` module keeps a bounded in-memory rolling transcript per stream. It stores `type: "transcript"` events from the analysis backend (honoring `final: false`, `data.segment_id` upserts, `data.language`, and `data.speaker`) and segments appended through `POST /api/v1/transcripts/{stream_key}` (`transcripts:write`).
- `GET /api/v1/transcripts/{stream_key}` requires `streams:read`, filters by `since_ms`, `until_ms`, `q`, and `limit` (latest matches in chronological order), and renders WebVTT with `format=vtt`, rebased to the earliest returned segment. `DELETE` clears one stream; `GET /api/v1/transcripts/status` requires `server:read`. JSON responses use `Cache-Control: no-store`.
- Bounds: `max_segments`, `max_bytes`, `max_text_bytes`, `max_segments_per_request`, `retention`, and `max_streams` (least-recently-used eviction). Transcripts survive publisher replacement and are not persisted across restarts unless `transcript.persist` is enabled. The `liveforge_get_transcript` MCP tool exposes the same query.
- `transcript.persist` (file or S3, retention, restart settings) stores one JSON document per stream keyed by stream key, restores transcripts trimmed and pruned by the same bounds, persists new segments best-effort, and deletes storage first for explicit clears and erase-all (HTTP 503 leaves memory unchanged). `GET /api/v1/transcripts/export` (`transcripts:write`) exports every transcript as JSON or `ndjson`; `DELETE /api/v1/transcripts?confirm=erase_all` erases all transcripts. Status reports a `persist` object. See [AI data persistence](recipes/ai-data-persistence.md).

### AIGC Labeling (Optional)

- The optional `aigc` module adds stream-level labels for AI-generated content. `aigc.enabled` is a restart setting; `stream_pattern`, `implicit_sei`, `sei_interval`, and `publish_params` are hot.
- Declarations come from publish parameters matched case-insensitively (`aigc=1|true|yes|on` activates, `aigc=0|false|no|off` suppresses, and `aigc_label`, `aigc_generator`, `aigc_provider`, `aigc_content_id` each declare on their own) or from `PUT /api/v1/aigc/streams/{stream_key}` (`aigc:write`, operator/admin, audited; body `label`, `generator`, `provider`, `content_id`, unknown fields rejected, 4 KiB cap). `DELETE` clears the declaration. Declarations bind to the publishing generation and clear on publish stop.
- Implicit SEI: when a declaration is active and `implicit_sei` is true, `core.Stream` clones due keyframes (never sequence headers or interframes) and appends an H.264 type-6 or H.265 type-39 `user_data_unregistered` SEI with UUID `liveforgeAIGC\x00\x00\x01` and JSON envelope `{"v":1,"label","generator","provider","content_id"}` at most once per `sei_interval`. Because injection runs at the stream write path, the label reaches HTTP-FLV, HLS, DASH, fMP4, WebRTC, RTSP, and SRT outputs.
- Inbound SEI with the same UUID is parsed from keyframes before injection and exposed as `inbound` (`inbound_at`, `inbound_dts_ms`); label changes emit `EventAIGC` (notify `on_aigc`, with `aigc_state` and `aigc_change` = `publish`/`api`/`inbound`). `GET /api/v1/streams` includes `aigc` when present.
- API: `GET /api/v1/aigc/status` (`server:read`), `GET /api/v1/aigc/streams` and `GET /api/v1/aigc/streams/{stream_key}` (`streams:read`), `PUT` and `DELETE /api/v1/aigc/streams/{stream_key}` (`aigc:write`). JSON uses `Cache-Control: no-store`.
- HLS media playlists (TS live HLS and LL-HLS) emit `#EXT-X-PROGRAM-DATE-TIME` before each segment and open-ended `#EXT-X-DATERANGE` tags (`CLASS="com.liveforge.aigc"`); master playlists emit `#EXT-X-SESSION-DATA` entries (`com.liveforge.aigc.*`); fMP4 outputs carry `emsg` events with scheme `urn:liveforge:aigc:2026`; the `burn_in` variant prepends an AIGC cue to each rendered segment. Capture artifacts and recording `.liveforge.json` metadata include the stream's `aigc` state at creation.

### Voice AI Bridge (Optional)

- The optional `voiceai` module bridges supported SIP calls to an external duplex WebSocket backend. G.711 is built in; G.722 and Opus are decoded and encoded with FFmpeg on `audiocodec` builds and resampled to and from the bridge-rate PCM the backend exchanges. `voiceai.sample_rate` selects 8, 16, or 24 kHz PCM16 for `liveforge` backends; the `twilio` protocol speaks Twilio Media Streams compatible JSON events (connected/start/media/mark/clear/dtmf/stop) with 8 kHz capped μ-law audio for Pipecat-style serializers.
- Outbound calls: `POST /api/v1/voiceai/calls` (`voiceai:call`, audited) dials a SIP target with an Opus/G.722/PCMA/PCMU offer (G.711 only on portable builds), publishes the remote side into a fresh stream, and attaches the bridge with `direction: outbound`; `GET /api/v1/voiceai/calls` lists bridges and `DELETE /api/v1/voiceai/calls/{call_id}` stops the bridge and hangs up. Requires `voiceai.outbound.enabled`. Targets must match `voiceai.outbound.allowlist` (case-insensitive globs; empty denies all) and accepted dials are bounded by `outbound.rate_limit` per `outbound.rate_window`; denials return 403 (`dial_rejects`) and rate limits 429 (`dial_rate_limited`).
- Reconnect: a dropped or failed backend socket retries with bounded exponential backoff (1s up to `reconnect_max_delay`, default 30s) while the call stays up, sending `resume: true`; `reconnect: false` restores one-connection behavior.
- Transfer: backend `{"type":"transfer","target"}` sends an in-dialog SIP REFER with `Refer-To` after checking `voiceai.transfer.allowlist` and `transfer.rate_limit` per `transfer.rate_window` (`transfer_rejects`, `transfer_rate_limited`); the peer performs the transfer and the bridge stays up until the dialog ends.
- Playback receipts: backend `{"type":"mark","name"}` returns `{"type":"mark","name","played":true}` once queued playback has drained (immediately when idle, and immediately for pending marks on `clear`), counted in `marks`.
- Recording and transcription: `voiceai.recording` writes 16-bit PCM WAV at the bridge sample rate under `dir` (local retention and duration caps) or archives it to `storage.s3`; `recording.duplex` writes a stereo WAV with caller left and backend playback right. `voiceai.transcribe` posts completed WAVs to an HTTP ASR endpoint and writes returned segments into the `transcript` module with stable `call-<call_id>-<n>` IDs.
- Barge-in controls: energy VAD (`voiceai.vad`: `threshold_db`, `min_speech_ms`, `hangover_ms`, `barge_in`) emits `speech_start`/`speech_end` text messages and clears queued playback when the caller speaks over the bot.
- DTMF: in-dialog SIP INFO `application/dtmf-relay` digits are forwarded to the backend and emitted as `on_dtmf` (`call_id`, `digit`, `duration_ms`); backend `{"type":"dtmf","digit","duration_ms"}` sends a SIP INFO to the call's remote target.
- Playback uses a bounded queue of about two seconds, 20 ms RTP pacing, and a `clear` control message for barge-in.
- AI notice: `voiceai.aigc_notice.enabled` sends a single-line notice `text` (up to 512 bytes, default `This call is handled by an AI assistant.`) in the start message, and an optional 16-bit mono PCM WAV `audio` at 8, 16, or 24 kHz (up to 30s) is resampled, encoded with the call codec, and played in paced 20 ms frames before the backend is dialed.
- Twilio hang-up: the self-authenticated `POST /2010-04-01/Accounts/{account_sid}/Calls/{call_sid}` endpoint (Basic auth with `voiceai.twilio.account_sid` and `voiceai.twilio.auth_token`; only when `protocol: twilio`) stops matching bridges, hangs up the SIP call, releases quota, and returns Twilio-shaped JSON errors (20404/20003/20001/21220).
- `GET /api/v1/voiceai/status` reports protocol, effective sample rate, a credential-redacted endpoint, bounded counters (`marks`, `transfer_rejects`, `transfer_rate_limited`, `dial_rejects`, `dial_rate_limited`, and the existing counters), `aigc_notice_enabled`, and `aigc_notices` under `server:read` with `Cache-Control: no-store`.
- Voice latency metrics: with the metrics module enabled, `liveforge_voiceai_turn_seconds` measures VAD `speech_end` to the first queued agent audio frame, `liveforge_voiceai_bargein_seconds` measures caller speech onset to playback cleared, and `liveforge_voiceai_asr_seconds{result}` measures recording transcription round-trips. The transcription response accepts an optional `gen_ai` block for the OTel GenAI histograms. See `docs/recipes/ai-metrics.md`.

### Reference AI Backend Examples

- `examples/ai-backends/` contains dependency-free Python reference backends for the `analyze` and `voiceai` contracts plus a local Compose stack (`docker-compose.yaml` with `liveforge`, `analyze-backend`, `voice-backend`, and the optional `pipecat-bot` profile) and `liveforge.example.yaml`, which loads through `config.Load`.
- `analyze/analyze_backend.py` serves `POST /analyze` and `GET /healthz`: `mock` mode (default) derives deterministic `object`, `label`, and `transcript` events from job metadata without a model; `vlm` mode posts JPEG frames to an OpenAI-compatible `/chat/completions` endpoint as `image_url` data URLs and returns events plus a `gen_ai` usage block. Errors map to `400`, `411`, `413`, `422`, `502`, and `504`.
- `voice/voice_backend.py` accepts one WebSocket per call at `/voice` and auto-detects the `twilio` (8 kHz μ-law Media Streams JSON) or native `liveforge` (PCM16 binary at 8/16/24 kHz) protocol from the first message; it plays a greeting, sends `clear` plus a beep on speech barge-in, beeps on DTMF, and logs protocol messages. `voice/pipecat_twilio_bot.py` is an optional Pipecat `TwilioFrameSerializer` bot (profile `pipecat`, `ws://pipecat-bot:9200/voice`) using `LIVEFORGE_BASE_URL` for the hang-up REST call.
- The stock LiveForge image ships FFmpeg libraries but no `ffmpeg` CLI; `liveforge.Dockerfile` builds a derivative image with `ffmpeg` for snapshots and JPEG analysis frames (`LIVEFORGE_IMAGE=liveforge:ffmpeg-local`). The example stack and configuration are local-development only (no bearer token, no TLS, `admin/admin`); the images are built locally and are not published.
- Evidence: `examples/ai-backends/tests/test_analyze_backend.py`, `examples/ai-backends/tests/test_voice_backend.py`, `config/examples_test.go`, and `docs/recipes/ai-backend-examples.md`.

### Tenant Quotas (Optional)

- The optional `quota` module applies ordered per-tenant limits to stream keys. Tenants match by glob; the first match wins and streams without a match are unmanaged. `GET /api/v1/quota/status` reports limits, live usage, rolling cost metrics, and rejection counters under `server:read`.
- Concurrent limits: `max_publishers` and `max_subscribers` are enforced by synchronous publish/subscribe hooks at priority 15, after authentication, so rejected credentials never consume capacity. `max_analyze_sessions` covers manual and automatic analysis sessions; manual starts return HTTP 429 and automatic sessions are skipped and counted. `max_voice_calls` rejects outbound calls with HTTP 429 and hangs up the dialed call before attaching a bridge.
- Capture budget: `max_capture_bytes` compares completed artifact bytes over the rolling window before creating a new artifact. The capture API and in-process capture service return HTTP 429; alarm enrichment records the error and still emits the enriched event.
- Cost metrics: encoded analysis media bytes, completed capture artifact bytes, and connected voice call seconds are kept in 60 fixed buckets per tenant, so memory stays bounded. Analysis bytes are recorded at session end; voice seconds at bridge teardown. Metrics reset on restart.
- Attachment accounting: hooks only admit; live publisher/subscriber usage comes from a `core.StreamUsageObserver` the stream hub calls when publishers and subscribers attach and detach, so asynchronous stop events, HLS/DASH segment authorization, and stream destruction cannot leak or double count slots. An admitted publish holds a 10-second per-stream reservation until it attaches, so concurrent publishes cannot overshoot `max_publishers`. Verified cluster relay publishers and `cluster-` relay legs are excluded, so a stream counts once, where the client is connected.
- Cluster scope: `quota.scope: cluster` (restart) adds the usage fresh peers report through `cluster.peers` to every admission; status adds `scope`, per-tenant `cluster_usage`, and `peers`. Stale peers (`stale_after`) stop counting, so a partition degrades toward per-node limits. The view is eventually consistent within one sync interval.
- Reload: `enabled`, `window`, and `scope` require a restart; `tenants` is hot. Reload keeps counts and metrics for tenants that keep their name and drops state for removed tenants; subscriber releases return to the tenant that counted them.
- Quota rejections surface as `core.ErrQuotaExceeded`; no queue or shared store is involved. Existing analyze, capture, and voice queues remain the burst absorbers, so quota never blocks the media path.

### Privacy Controls (Optional)

- The optional `privacy` module adds PII redaction and per-stream AI consent. `privacy.enabled` is a restart setting; redaction patterns and the consent default are hot.
- Redaction compiles built-in `email`, `credit_card`, `ipv4`, and `phone` patterns plus up to 16 custom RE2 expressions. Custom patterns run first so specific identifiers are not swallowed by the phone matcher; matches become `[redacted:name]`. The module is applied to transcript text (analysis, HTTP ingest, voice ASR) and moderation hit text, and each consumer reports its own counter.
- Consent records one stream key with purposes `analyze`, `transcript`, and `recording`; a grant with an empty list covers all, and a denial stores none. Missing records follow `privacy.consent.default` (`allow`/`deny`). Records are bounded to 4096 streams, survive reloads, and reset on restart unless `privacy.consent.persist` is enabled.
- Enforcement: denied analysis skips automatic sessions (`analyze.consent_skips`) and returns HTTP 403 on manual starts; denied transcripts drop analysis segments (`transcript.consent_drops`) and return HTTP 403 on ingest; denied recording skips the recorder (`voiceai.consent_skips`) while the call continues. In-process append returns `core.ErrConsentDenied`.
- API: `GET /api/v1/privacy/status` (`server:read`), `GET /api/v1/privacy/consent/{stream_key}` (`streams:read`), `PUT` and `DELETE /api/v1/privacy/consent/{stream_key}` (`privacy:manage`, operator/admin, audited). JSON uses `Cache-Control: no-store`; `PUT` accepts `status`, optional `purposes`, and a bounded `note`, and records the authenticated principal.
- Persistence: `privacy.consent.persist` (file or S3, retention, restart settings) stores each explicit decision as one document keyed by stream key, restores and validates records on `Init` (a corrupt record fails `Init`), persists before memory changes (HTTP 503 on failure), and expires records by retention. `GET /api/v1/privacy/consent` (`privacy:manage`) exports every explicit record as JSON or `ndjson`; `DELETE /api/v1/privacy/consent/{stream_key}?erase=true` erases one record and `DELETE /api/v1/privacy/consent?confirm=erase_all` erases all of them. Status reports a `persist` object. See [AI data persistence](recipes/ai-data-persistence.md).

### MCP Module Tools (Optional)

- The MCP control plane now reflects loaded modules. Read tools appear only when their module is registered: `liveforge_list_analyze_sessions` (`analyze`), `liveforge_list_moderation_reviews` (`moderation`), `liveforge_list_captures` (`capture`), `liveforge_list_voice_calls` (`voiceai`), and `liveforge_quota_status` (`quota`).
- Audited actions are advertised only when the module exists and the principal holds the permission: `liveforge_start_analysis_session` and `liveforge_stop_analysis_session` (`analyze:write`), `liveforge_review_moderation_hit` (`moderation:review`, reviewer taken from the authenticated principal), and `liveforge_dial_voice_call` and `liveforge_hangup_voice_call` (`voiceai:call`).
- `liveforge_snapshot` (`streams:read`, capture) returns one bounded base64 image content item (JPEG by default, at most 2 MiB, 15-second timeout) plus artifact metadata. It is the only tool that returns media; clips remain on the REST capture endpoints. It enforces privacy consent for the analyze purpose and capture quota, and every call is audited (success, error, or denied).
- Destructive or open-world tools (`liveforge_kick_publisher`, `liveforge_dial_voice_call`, `liveforge_hangup_voice_call`) use the MCP multi-round-trip input-required flow: the first call returns an elicitation input named `confirm` with a stateless `requestState` derived from the tool and target and performs nothing; only a retry carrying an accepted response with the matching state executes and audits the action. Declined, missing, or mismatched responses return an error without executing or auditing. Tool annotations are hints only and are never treated as authorization.
- Resources expose `liveforge://streams`, `liveforge://streams/{+key}`, `liveforge://transcripts/{+stream_key}` (transcript), `liveforge://captures`, and `liveforge://captures/{id}` (capture) as JSON text; missing resources return resource-not-found (-32602). `subscriptions/listen` is backed by a stateless per-request hub fed by async event-bus hooks, pushing `notifications/resources/updated` for stream create/destroy/publish/stop, transcript, and capture events with a 5-second per-notification write timeout. Prompts `liveforge_diagnose_stream` and `liveforge_moderation_review` describe read-only investigation steps.
- OAuth 2.1 resource-server metadata: with `api.oauth.enabled`, `GET /.well-known/oauth-protected-resource` and the path-scoped `/.well-known/oauth-protected-resource/mcp` publish RFC 9728 metadata (404 when disabled). Management 401/403 responses for `/mcp` carry `WWW-Authenticate: Bearer` challenges with `resource_metadata`, `invalid_token` or `insufficient_scope`, and `scope`. `api.auth.tokens[].resources` optionally binds tokens to a resource audience (RFC 8707). LiveForge does not run an authorization server; CIMD is the authorization server's responsibility. The MCP Tasks extension is not supported because go-sdk v1.9.1 has no Tasks API.
- Modules expose these views through small `core` interfaces (`core.AnalyzeSessionController`, `core.ModerationQueue`, `core.CaptureCatalog`, `core.VoiceCallController`, `core.QuotaStatusReader`) so the API package never imports protocol modules. The operator role now includes `moderation:review`, matching the documented REST behavior.
- Both `liveforge_start_analysis_session` and the REST endpoint share one controller path, so validation, quota rejection (HTTP 429), and errors are identical.

### SIP Gateway

- Inbound and outbound calls, codec negotiation, RTP/RTCP port management, bounded concurrency, call status, dial/detail/hangup API, console operations, local self-test, and Prometheus metrics. Inbound INVITEs run synchronous publish authorization before RTP allocation, then emit generation-matched publish start/stop lifecycle events so Record and DVR sessions follow SIP calls and finalize on hangup.
- Stable HTTP mappings for invalid input, missing streams/calls, codec mismatch, capacity/port exhaustion, setup failure, and unavailable module states.

### Cluster Relay

- Forward push and on-demand origin pull over RTMP, SRT, RTSP, RTP, and GB28181.
- Static or HTTP-scheduled targets, retry policy, idle cleanup, bounded relay pool, health checks, peer eviction/recovery, status API, and finite-cardinality metrics.
- RTP/GB signaling paths are configurable and protected by management RBAC.
- Node signaling resolves credentials from the current atomic config on every request: `api.auth.bearer_token` first, otherwise the first named admin token.
- Credential rotation is hot. Configured auth without a usable admin token fails locally before contacting a peer.
- Peer response bodies and returned/logged errors are bounded and redacted.
- Relay markers: with `cluster.relay_token`, RTMP/SRT pushes and origin pulls carry a role-separated HMAC `cluster_relay` marker (`publish` for pushes, `play` for origin pulls) verified by synchronous publish/subscribe hooks, so a marker sniffed from one leg cannot be replayed as the other; RTP/GB28181 pushes are marked by authenticated signaling; RTP/GB pull legs attach as `cluster-rtp`/`cluster-gb28181` subscribers. Marked relays are skipped by analyze dedup and tenant quota. RTSP relays are not marked. Relay logs and parse errors show scheme, host, and path only, never the marker.
- Peer exchange (`cluster.peers`, default off): nodes poll each member's `GET /api/v1/cluster/peer/state` every `sync_interval` with the relay token for per-tenant local usage, and buffer recent analysis/moderation/alarm/enriched-alarm/AIGC events (privacy-redacted, size-bounded) in a ring. `GET /api/v1/cluster/ai-events` (`cluster:read`) merges every node's events newest first and reports unreachable peers per node. Peer event responses are bounded by a 4 MiB byte budget that strips oversized payloads and reports `truncated`, peer-reported usage is clamped to non-negative sane bounds, and an in-flight sync never recreates a removed member. Peer endpoints accept only the relay token. Members, node ID, interval, timeout, and staleness are hot; the switch and ring shape require a restart. Verified with in-process httptest peers.

### Tooling And Release

- `lf-test`, GB28181 simulator, and shared testkit packages have meaningful package tests and CI-compatible output/exit behavior.
- No-native-dependency quick check: `go test ./...`.
- Tagged baseline requires Go 1.26 and FFmpeg development libraries:

```bash
CGO_ENABLED=1 go build -tags audiocodec ./cmd/liveforge
CGO_ENABLED=1 go test -tags audiocodec -race \
  -coverprofile=coverage.out -covermode=atomic ./...
```

- GitHub Actions uses Node 24-compatible action majors: checkout/setup-go/upload-artifact v7, Docker setup-buildx/login v4, build-push v7, golangci-lint v9, and action-gh-release v3.
- Release binaries cover linux/darwin on amd64/arm64 with the portable no-CGO profile. The tagged Docker build contains the FFmpeg audio profile.

## Completion Evidence

| Closure | Evidence |
| --- | --- |
| Permission-aware seven-view console and accessible operations | `5929f99` |
| RTSP separate audio/video multi-track SETUP | `08911ea` |
| Meaningful CLI/tool package tests | `7df71a0` |
| Cluster peer error bounding/redaction and final security hardening | `ef20a1a` |
| Go 1.26 DVR media route registration, strict pre-auth dispatch, and bounded lifecycle | Real-listener tests in `module/dvr/route_test.go` |
| SIP listener shutdown logging and active-failure classification | Real-listener log tests in `module/sip/listener_shutdown_test.go` |
| GB28181 live/playback stop route and `gb28181:control` permission | Registered and covered in `module/gb28181` and `module/api` tests |
| Runtime callback coalescing counter | `DroppedCallbacks` status/metrics path and manager tests |
| Cluster credential hot rotation/no-admin failure | RTP/GB transport credential tests and cluster operations recipe |
| WHIP H.265 + Opus eight-protocol browser playback | Codec-specific Annex-B tests, atomic WHEP Live snapshot test, and `docs/recipes/whip-h265-opus-playback.md` |
| Storage recording availability and unified fMP4 playback | `module/record/record_test.go`, `module/api/recording_test.go`, and `RecordingStatusResponse` contract |
| Config document/schema/validate/apply and five runtime sources | `module/api/config_api_test.go`, `config/runtime/source_test.go`, and `docs/recipes/runtime-config-sources.md` |
| CONFIG-004 through CONFIG-009 runtime/API hardening | `config/runtime/source_test.go`, `config/runtime/manager_test.go`, `module/api/console_management_test.go`, `module/api/openapi_contract_test.go`, and the synchronized schema/recipe/OpenAPI docs |
| SIP/GB28181 fast self-tests and persistent provider labs | `module/api/config_api_test.go`, `module/api/protocol_testlab_api_test.go`, `module/sipgateway/lab_test.go`, `module/gb28181/lab_test.go`, and `docs/recipes/protocol-test-lab.md` |
| ARCH-033 unified HTTP header and idle timeouts | `module/api`, `module/webrtc`, and `module/metrics` `TestHTTPServerTimeouts`; `docs/recipes/auth-and-tls.md` |
| PERF-001 bounded Stream ingress concurrency | `core/stream_capacity_test.go`, `core/stream_test.go`, and `BenchmarkStreamIngressMatrix` covering 1/8/32 streams with 0/4/16 readers under default and race suites |
| PERF-007 bounded Prometheus cardinality and concurrent Gather | `module/metrics/metrics_test.go`, `module/metrics/collector_benchmark_test.go`, `TestMetricsConcurrentGatherProgressesWhileAdmissionLockHeld`, and `BenchmarkMetricsCardinalityMatrix` |
| AI latency histograms and optional OTel GenAI metrics | `internal/genai/genai_test.go`, `module/analyze/metrics_test.go`, `module/voiceai/metrics_test.go`, `module/capture/metrics_test.go`, `module/metrics/metrics_test.go` (`TestMetricsOtelGenAIRequiresOptIn`), and `docs/recipes/ai-metrics.md` |
| Console AI operations workspace | `module/api/console_ai_test.go` (`TestConsoleAIWorkspaceContract`, `TestConsoleAIWorkspaceBrowserBehavior`, `TestConsoleAIWorkspaceViewerIsReadOnly`), `module/api/module_test.go` (`TestConsoleSessionAuth`), and `docs/recipes/console-ai-operations.md` |
| Reference AI backend examples and local Compose stack | `examples/ai-backends/tests/test_analyze_backend.py`, `examples/ai-backends/tests/test_voice_backend.py` (`python3 -m unittest discover -s examples/ai-backends/tests`), `config/examples_test.go` (`TestAIExampleConfigLoads`, `TestAIExampleComposeStack`), and `docs/recipes/ai-backend-examples.md` |
| WHIP/WHEP HTTP conformance | `module/webrtc/standards_test.go` (`TestWHIPAndWHEPResourcesAnswerGETWithoutContent`, `TestWHEPHeadAdvertisesDiscoveryProfile`, `TestOptionsAdvertisesAcceptedMediaTypes`, `TestWHIPCreatedResponseCarriesStrongETagAndRecvonlyAnswer`, `TestSessionURLIsNotThePublisherOrSubscriberID`, `TestSDPContentTypeIsMatchedAsAMediaType`, `TestWHEPAnswerIsSendonlyForSendrecvOffer`, `TestBundleOnlySectionsCountAsActiveMedia`, `TestWHEPNotLiveReturnsConflictWithRetryAfter`, `TestWHEPGenerationRacesAreAnsweredAsNotLive`, `TestWHIPRejectsUnsupportedTrackCountsWith422`, `TestSessionPatchFollowsTrickleICESemantics`, `TestTrickleBudgetStopsApplyingCandidates`, `TestTrickleCandidateBudgetIsPerSession`, `TestTrickleFragmentParserBoundsInput`, `TestCandidateSyntaxFollowsRFC8839`, `TestReceiveOnlyWHEPOfferRewritesOnlySendrecvMedia`, `TestPeerConnectionTerminalStatesCloseSessions`, `TestAnswersAdvertiseRTCPMuxWithoutRTCPMuxOnly`), `module/webrtc/session_release_test.go` (`TestCleanClientCloseReleasesSessions`, `TestDTLSFailureReleasesWHIPSession`), `module/webrtc/reload_test.go` (`TestOnReloadReplacesSignalingRateLimiter`), `core/stream_test.go` (`TestAddSubscriberForGenerationReportsInactiveGeneration`), `module/api/openapi_contract_test.go` (`TestOpenAPIIncludesMiddlewareResponseStatuses`), and `docs/recipes/webrtc-whip-whep-conformance.md` |
| GB28181 voice broadcast, alarm announcements, and upper-platform cascade | `module/gb28181/broadcast_test.go` (`TestBroadcastStreamsG711ToDevice`, `TestBroadcastTimesOutWithoutInvite`, `TestBroadcastSpoofedInviteIsNotClaimed`), `module/gb28181/broadcast_audio_test.go`, `module/gb28181/tts_test.go`, `module/gb28181/cascade_test.go` (`TestCascadeRegisterAnswersDigestChallenge`, `TestCascadeInviteRelaysDownstreamDevice`, `TestCascadeDownstreamCloseSendsByeUpward`, `TestCascadeIsFromUpper`), `module/gb28181/cascade_digest_test.go`, `module/alarmenrich/broadcast_test.go`, `module/sip/dispatch_test.go`, `config/gb28181_test.go`, and `docs/recipes/gb28181-voice-broadcast-cascade.md` |
| Viewer pages, watch tokens, QoE, and SDK clients | `module/api/watch_test.go` (`TestHandleWatchTokenMintsVerifiableToken`, `TestWatchPageRendersPlayerConfig`, `TestEmbedPageIsMinimalAndNoIndex`, `TestSDKHandlerServesAllowlistedAssets`, `TestWatchEmbedAndQoERoutesWithAPIAuth`), `module/api/qoe_test.go` (`TestHandleQoEReportAndSummary`, `TestQoEPublicBeaconPassesSecurityHandler`), `module/api/console_share_test.go`, `module/api/simulcast_api_test.go`, `pkg/authtoken/authtoken_test.go`, `sdk/go/liveforge/liveforge_test.go`, `sdk/python/tests/test_liveforge.py`, and `docs/recipes/watch-embed-player.md` |

## Operations Documentation

- API: `docs/api/openapi.yaml`
- Configuration and reload annotations: `docs/config/config.schema.json`
- Runtime sources: `docs/recipes/runtime-config-sources.md`
- WHIP H.265 + Opus playback: `docs/recipes/whip-h265-opus-playback.md`
- WHIP/WHEP HTTP conformance: `docs/recipes/webrtc-whip-whep-conformance.md`
- Authentication/TLS and bearer migration: `docs/recipes/auth-and-tls.md`
- RBAC/audit: `docs/recipes/rbac-audit.md`
- Recording/DVR: `docs/recipes/recording-dvr-management.md`
- SIP Gateway: `docs/recipes/sipgateway-management.md`
- Cluster relay: `docs/recipes/cluster-relay-operations.md`
- Release artifact verification: `docs/recipes/release-verification.md`
- AI latency metrics and OTel GenAI semantics: `docs/recipes/ai-metrics.md`
- Console AI operations workspace: `docs/recipes/console-ai-operations.md`
- Reference AI backend examples and local Compose stack: `docs/recipes/ai-backend-examples.md`
- GB28181 voice broadcast and upper-platform cascade: `docs/recipes/gb28181-voice-broadcast-cascade.md`
- Watch/embed pages, official player, viewer tokens, QoE, and SDK clients: `docs/recipes/watch-embed-player.md`

Every operations recipe uses loopback-safe examples, authenticated requests, expected success/failure codes, diagnostics/metrics, rollback, and recovery. Each warns that `configs/liveforge.yaml` disables TLS/auth and uses `admin/admin`, so it must never be publicly exposed unchanged.

The final review synchronization records accepted-only HTTP validators, strict HTTP/HTTPS scheme matching with redirects disabled, serialized writable/read-only Config source semantics, raw complete redacted Config documents plus embedded schema, pre-allocation RTSP SETUP validation, synchronous-only DVR authorization, TLS-bound secure console cookies, the 1 MiB WHIP/WHEP offer limit, local SIP/GB28181 signaling/media labs, unified fMP4 recording defaults, and the canonical seven-tab console contract across the manifest, Agent summaries, user READMEs, schema, OpenAPI, and operations recipes.

The 2026-09-03 closure loop passed `go test ./... -count=1`, `go test -race ./... -count=1`, `go vet ./...`, portable and `audiocodec` builds, embedded schema/doc checks, and the tagged race/coverage suite. The 60-second Chromium protocol matrix passed all three SIP/GB28181/WHIP scenarios; bounded production, RTP, metrics, and transcode benchmarks also passed. WebRTC Simulcast was deferred at that time and was later implemented (WHIP RID ingest and WHEP session-time layer selection; see `docs/recipes/whip-simulcast.md`).

## Deferred Work

| Feature | Configuration | Status |
| --- | --- | --- |
| Simulcast layer selection and automatic layer pausing | `stream.simulcast.*` | Implemented for WHIP RID ingest (up to three isolated layers, local pause of unused noncanonical video processing) and WHEP session-time layer selection; all fields are restart-required. Mid-session adaptive layer switching is not implemented |
| Media over QUIC (MoQ) transport | none | Watch list only. MoQ Transport is draft-ietf-moq-transport-23 (2026-11-02), not an RFC; drafts 14, 16, 17, and 23 do not interoperate. Re-evaluate when published as an RFC or a frozen draft with at least two interoperable implementations you must talk to, or when a target CDN, player, or deployment needs a MoQ relay |
| C2PA live video signing | none | Watch list only. C2PA 2.3 Chapter 19 Live Video and 2.5 section 16 Live Media exist, but c2pa-rs keeps live video behind the `unstable_live_video` feature flag, c2patool exposes `live-video-sign`, and the dash.js live integration is open PR #5102. AIGC labeling (SEI, fMP4 `emsg`, HLS `EXT-X-DATERANGE`, optional burn-in) remains the in-band mechanism. Re-evaluate when c2pa-rs removes the gate and a stable live HLS/DASH signing and validation path exists |
| WHEP draft revisions | none | Implemented against draft-ietf-wish-whep-05 (document dated 2026-10-11, posted 2026-10-12; IESG state AD Evaluation::Revised I-D Needed on 2026-12-25, so a revised draft is expected), which may change before publication; WHIP is RFC 9725 (2025-03). Re-evaluate whenever a new WHEP draft or the RFC is published |

AI media analysis, semantic search, and other AI adaptations are roadmap opportunities, not incomplete claims against the current streaming runtime.

## Verification Contract

Run focused tests for changed modules, then:

```bash
tools/check-agent-docs_test.sh
CHECK_AGENT_DOCS_DIFF=1 tools/check-agent-docs.sh
go test ./...
CGO_ENABLED=1 go build -tags audiocodec ./cmd/liveforge
CGO_ENABLED=1 go test -tags audiocodec -race \
  -coverprofile=coverage.out -covermode=atomic ./...
```

Performance regression matrices:

```bash
go test -run '^$' -bench '^BenchmarkStreamIngressMatrix$' -benchtime=100ms -benchmem -count=3 ./core
go test ./module/metrics -run '^$' -bench '^BenchmarkMetricsCardinalityMatrix$' -benchtime=100ms -benchmem -count=3
```

Do not claim Docker images, release assets, optional audio transcoding, or Simulcast behavior beyond `docs/recipes/whip-simulcast.md` without the corresponding artifact/build/runtime verification.

Ring-buffer overwrite tests assert exact lost-position counts only when the reader cannot consume concurrently: before it starts, or while it is paused inside the overwrite observer. A running reader may consume a frame between writes, so those tests assert ordering and the recovery restart instead.

Analysis sampling tests wait for the session media-bytes counter after receiving a job: `emitWindow` increments the counter after the job is accepted by the buffered queue, so receiving the job does not imply the counter has already been updated.
