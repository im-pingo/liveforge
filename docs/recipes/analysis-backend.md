# Out-Of-Process Media Analysis

The optional `analyze` module taps encoded frames from matching streams and posts bounded jobs to an external HTTP backend. LiveForge runs no model; the backend owns all inference. By default LiveForge passes encoded frames through untouched; a session can optionally ask for JPEG image frames (decoded by an external `ffmpeg` process) or 16 kHz PCM audio (converted in-process for G.711, or for other compressed codecs in an `audiocodec` build), as described in [sampling, image frames, PCM audio and event triggers](analyze-sampling.md).

Analysis is disabled by default. It is a management-plane integration: jobs carry encoded media, and results return as bounded events.

## Configuration

```yaml
analyze:
  enabled: true
  mode: jobs
  endpoint: "http://127.0.0.1:9000/analyze"
  stream_endpoint: ""
  stream_pattern: "*"
  cluster_dedup: true
  interval: 2s
  timeout: 10s
  queue_size: 8
  workers: 2
  max_job_bytes: 4194304
  max_frames: 600
  video: true
  audio: true
  sampling: "all"
  format: "raw"
  audio_format: "raw"
  vad: false
  vad_threshold_db: -45
  ffmpeg_path: "ffmpeg"
  max_sessions_per_stream: 4
  headers:
    Authorization: "Bearer ${ANALYZE_TOKEN}"
  backends: []
  triggers:
    enabled: false
    events: ["alarm", "moderation"]
    backend: "default"
    duration: 30s
    cooldown: 30s
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | restart | Registers the module. |
| `mode` | `jobs` | hot | `jobs` posts one request per window; `stream` keeps a WebSocket session open. See [streaming analysis sessions](analyze-streaming.md). |
| `endpoint` | empty | hot | Absolute HTTP or HTTPS URL. Used for jobs and as the stream fallback. Keep credentials in `headers`, not in the URL. |
| `stream_endpoint` | empty | hot | Optional absolute ws(s) URL for `mode: stream`. |
| `stream_pattern` | `*` | hot | Glob matched against the complete stream key. New publish events use the current pattern. |
| `cluster_dedup` | `true` | hot | Skip publish events verified as cluster relays so origin and edge nodes do not analyze the same stream twice. Requires `cluster.relay_token`; see [cluster dedup](#cluster-dedup). |
| `interval` | `2s` | hot | Target window length. Video windows close at the next keyframe after the interval. |
| `timeout` | `10s` | hot | Per-job backend request timeout. |
| `queue_size` | `8` | restart | Bounded job queue. A full queue drops the newest job and increments `jobs_dropped`. |
| `workers` | `2` | restart | Concurrent backend requests. |
| `max_job_bytes` | `4194304` | hot | Raw encoded payload bound per job (1 KiB to 64 MiB). |
| `max_frames` | `600` | hot | Frame bound per job (1 to 100000). |
| `video` / `audio` | `true` | hot | Enabled tracks. At least one must be enabled. |
| `sampling` | `all` | hot | `all`, `keyframes`, or `fps:N` (0.1 to 30). See [sampling and image frames](analyze-sampling.md). |
| `format` | `raw` | hot | `raw` sends encoded frames; `jpeg` converts sampled video frames to JPEG images through `ffmpeg_path`. |
| `audio_format` | `raw` | hot | `raw` sends encoded audio; `pcm16k` sends 16 kHz mono signed 16-bit PCM. |
| `vad` | `false` | hot | Drop silent audio-only `pcm16k` windows. Requires `audio_format: pcm16k`, `audio: true`, and `video: false`. |
| `vad_threshold_db` | `-45` | hot | VAD speech threshold in dBFS (-90 to 0). |
| `ffmpeg_path` | `ffmpeg` | hot | ffmpeg binary for JPEG conversion; must not be blank when `format: jpeg`. |
| `max_sessions_per_stream` | `4` | hot | Concurrent sessions per stream (0 to 64, where 0 selects 4). Automatic, triggered, and manual sessions share the limit. |
| `headers` | empty | hot | Additional request headers. Newlines are rejected. |
| `backends` | empty | hot | Named backends that inherit top-level settings; see [named backends](analyze-sampling.md#named-backends). |
| `triggers` | disabled | hot | Start bounded sessions on alarm or moderation events; see [event triggers](analyze-sampling.md#event-triggers). |

Active sessions retain their creation policy; `stream_pattern`, `interval`, sampling, format, VAD, and track toggles apply to new sessions and jobs. Named backends and triggers are explained in [sampling, image frames, PCM audio and event triggers](analyze-sampling.md).

## Cluster dedup

In a cluster, the origin and every edge that receives a relay publish the same stream key, so an edge would otherwise run a second analysis of the same media. With a shared `cluster.relay_token`, the relaying node appends an HMAC-SHA256 marker over the relay role (`publish` for forward pushes, `play` for origin pulls) and the stream key to the RTMP stream name or the SRT stream ID (`?cluster_relay=<hex>`). The receiving node's `cluster` module verifies the marker against the matching role in a synchronous publish or subscribe hook and sets `cluster_relay=true`; RTP and GB28181 pushes are marked by their authenticated signaling. `analyze.cluster_dedup` skips those publish events and increments `cluster_skips` in `GET /api/v1/analyze/status`. See [relay markers](cluster-relay-operations.md#relay-markers).

- The relay token itself never appears in the stream name, request logs, or status output; only the HMAC digest does.
- A missing or mismatched relay token disables marking and verification, so analysis behavior is unchanged.
- RTSP relays are not tagged: ANNOUNCE carries no query parameters to the publish event, so analysis still runs on RTSP relay receivers.
- A forged marker cannot suppress analysis without the shared relay token.

## Job Contract

LiveForge posts one JSON document per window. Payloads are base64-encoded encoded frames; sequence headers are included so the backend can decode without guessing.

```json
{
  "schema_version": 1,
  "job_id": "0f9c...",
  "stream_key": "live/camera-1",
  "publisher_id": "rtmp-pub-live/camera-1",
  "stream_instance_id": 12,
  "publisher_generation": 34,
  "window": {"start_ms": 1000, "end_ms": 3000},
  "video": {
    "codec": "H264",
    "sequence_header_b64": "Z0LAHtoC...",
    "frames": [
      {"type": "keyframe", "dts_ms": 1000, "pts_ms": 1000, "payload_b64": "..."},
      {"type": "interframe", "dts_ms": 1040, "pts_ms": 1040, "payload_b64": "..."}
    ]
  },
  "audio": {
    "codec": "AAC",
    "sequence_header_b64": "EhwB...",
    "sample_rate": 44100,
    "channels": 2,
    "frames": [
      {"dts_ms": 1000, "pts_ms": 1000, "payload_b64": "..."}
    ]
  }
}
```

- Video windows start at a keyframe.
- A ring overwrite abandons the current window instead of bridging the gap, matching the repository's continuity rules.
- A publisher-generation end flushes the final valid window.
- Audio-only mode starts windows on the first audio frame.
- A source codec change closes the current window; video waits for the next keyframe.

## Response Contract

The backend returns bounded events:

```json
{
  "events": [
    {
      "type": "transcript",
      "text": "hello world",
      "start_ms": 1000,
      "end_ms": 2400,
      "confidence": 0.94,
      "labels": ["zh"],
      "data": {"speaker": "1"}
    }
  ]
}
```

Limits enforced by LiveForge:

- Response body at most 1 MiB.
- At most 256 events; empty event types are dropped.
- `text` at most 8192 runes, labels at most 32 entries of 256 runes.
- `data` is dropped when its JSON exceeds 8192 bytes.
- Non-2xx responses, invalid JSON, and timeouts are counted as `jobs_failed`; the media path is unaffected.

The response may include an optional `gen_ai` object reporting model usage;
it is parsed leniently and never fails the job:

```json
{
  "events": [{"type": "transcript", "text": "hello world"}],
  "gen_ai": {
    "operation": "chat",
    "provider": "openai",
    "request_model": "gpt-4o",
    "response_model": "gpt-4o-2024-08-06",
    "input_tokens": 120,
    "output_tokens": 30
  }
}
```

Stream-mode `events` messages accept the same `gen_ai` object next to `job_id`
and `events`. See [ai-metrics.md](ai-metrics.md) for the OTel GenAI histograms
and label rules.

## Metrics

When the metrics module is enabled, each job or stream window round-trip is
recorded in `liveforge_analyze_roundtrip_seconds` with `mode` (`jobs` or
`stream`), `backend`, and `result` (`ok` or `error`) labels. Stream-mode
round-trips measure from the window write until the matching `events` message
arrives; unmatched or duplicate events are ignored. With
`metrics.otel_genai: true`, the same calls also record
`gen_ai_client_operation_duration_seconds` and `gen_ai_client_token_usage`
when the backend returns a `gen_ai` block. See [ai-metrics.md](ai-metrics.md).

## Event Delivery

Each non-empty result emits `core.EventAnalysisResult`. The notification module maps it to `on_analysis`:

```json
{
  "event": "on_analysis",
  "stream_key": "live/camera-1",
  "protocol": "analyze",
  "timestamp": 1760000000,
  "extra": {
    "job_id": "0f9c...",
    "window": {"start_ms": 1000, "end_ms": 3000},
    "events": [{"type": "transcript", "text": "hello world"}]
  }
}
```

Configure `notify.http.endpoints` to deliver these events. The module does not emit an event when the backend returns no events or the job fails.

## Session Control

`POST /api/v1/analyze/sessions` starts a session for a publishing stream,
`GET /api/v1/analyze/sessions` lists active sessions, and
`DELETE /api/v1/analyze/sessions/{session_id}` stops one. Mutations require
`analyze:write` (operator/admin, audited); listing requires `server:read`.
Multiple sessions may run per stream across backends and sampling policies up
to `analyze.max_sessions_per_stream` (default 4); starting beyond the limit, on
a non-publishing stream, or without a publisher returns `409`. An unknown
backend or invalid sampling, format, audio format, VAD, interval, or duration
returns `400`; an audio codec that cannot be converted to `pcm16k` returns
`422`; denied privacy consent returns `403`; exhausted tenant quota returns
`429`.

The request accepts optional `backend`, `interval_ms` (100 to 600000),
`video`/`audio`, `sampling` (`all`, `keyframes`, or `fps:N`), `format` (`raw`
or `jpeg`), `audio_format` (`raw` or `pcm16k`), `vad`, and `duration_ms`
(1000 to 3600000). See [sampling, image frames, PCM audio and event
triggers](analyze-sampling.md).

Each session view reports its id, `backend`, `trigger` (`publish`, `manual`,
`alarm`, or `moderation`), mode, manual flag, state, `sampling`, `format`,
`audio_format`, `vad`, publisher identity, started time, optional `expires_at`,
`windows_sent`, `windows_dropped`, `windows_skipped`, `events_received`,
`media_bytes`, `decode_errors`, and a bounded `last_error`. A session that
starts mid-GOP backfills the cached GOP before the live cursor, so its first
window begins on a keyframe with decoder context. See [streaming analysis
sessions](analyze-streaming.md) for the WebSocket transport.

## Status

```bash
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8090/api/v1/analyze/status
```

The response exposes `enabled`, `mode`, a credential-redacted `endpoint`,
`stream_pattern`, `backends`, `triggers_enabled`, `active_streams`,
`active_sessions`, `stream_sessions`, `jobs_sent`, `jobs_failed`,
`jobs_dropped`, `cluster_skips`, `quota_rejects`, `consent_skips`,
`session_limit_rejects`, `trigger_started`, `trigger_skipped`,
`events_emitted`, `reader_overwrites`, `decode_errors`, `vad_skips`,
`stream_windows_sent`, `stream_windows_dropped`, `stream_reconnects`,
`stream_events`, and a bounded `last_error`. The endpoint requires an
authenticated viewer, operator, or admin principal (`server:read`).

## Failure Behavior

- A slow or failing backend cannot block ingress: jobs are queued and dropped at the queue bound.
- Each request is bounded by `timeout`; in-flight requests are canceled on module shutdown.
- Backend error bodies are not copied into logs or status; only the HTTP status is recorded.
- The module never retries a failed job. Add retries inside the backend if needed.

## Backend Examples

- ASR: decode the audio track (ADTS/AAC, Opus, or G.711), run whisper.cpp, sherpa-onnx, or a cloud API, and return `transcript` events.
- Vision: decode the video track (H.264/H.265 Annex-B with the included sequence header), run YOLO/ONNX or a vision model, and return `label` or `object` events.
- Content moderation: classify frames and return `moderation` events with labels; a downstream consumer can call the management kick API.

The backend is responsible for codec support. LiveForge passes through what the publisher sent.

## Verification

```bash
CGO_ENABLED=0 go test ./module/analyze ./config -count=1
CGO_ENABLED=0 go test ./... -count=1
```

## Limitations

- No in-process model runtime. JPEG conversion uses an external `ffmpeg`
  process; `pcm16k` converts G.711 in-process and other compressed audio only
  with the `audiocodec` build tag.
- No backend-side job acknowledgement in jobs mode.
- Latency and failures are exposed as Prometheus histograms when the metrics
  module is enabled; per-job detail remains in the status endpoint and logs.
- Streaming sessions are live-only; a disconnected backend misses windows
  instead of receiving a replay. Tune `queue_size` if short gaps are expected.
- Jobs carry encoded media over HTTP; use TLS and a private network for production backends.
