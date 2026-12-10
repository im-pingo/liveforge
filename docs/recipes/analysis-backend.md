# Out-Of-Process Media Analysis

The optional `analyze` module taps encoded frames from matching streams and posts bounded jobs to an external HTTP backend. LiveForge does not decode media, load a model, or add a native dependency; the backend owns all inference.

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
  headers:
    Authorization: "Bearer ${ANALYZE_TOKEN}"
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
| `headers` | empty | hot | Additional request headers. Newlines are rejected. |

Active sessions retain their creation policy; `stream_pattern`, `interval`, and track toggles apply to new sessions and jobs.

## Cluster dedup

In a cluster, the origin and every edge that receives a relay publish the same stream key, so an edge would otherwise run a second analysis of the same media. With a shared `cluster.relay_token`, the forwarding node appends an HMAC-SHA256 marker over the stream key to the RTMP stream name (`?cluster_relay=<hex>`). The receiving node's `cluster` module verifies the marker in a synchronous publish hook and sets `cluster_relay=true`; `analyze.cluster_dedup` skips those publish events and increments `cluster_skips` in `GET /api/v1/analyze/status`.

- The relay token itself never appears in the stream name, request logs, or status output; only the HMAC digest does.
- A missing or mismatched relay token disables marking and verification, so analysis behavior is unchanged.
- Only RTMP relay pushes are tagged today. RTSP, SRT, RTP, and GB28181 relays do not propagate query parameters to publish events, so analysis still runs on those receivers.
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
One session exists per stream, so a duplicate start returns `409`.

Each session view reports its id, mode, manual flag, state, publisher identity,
started time, `windows_sent`, `windows_dropped`, `events_received`,
`media_bytes`, and a bounded `last_error`. A session that starts mid-GOP
backfills the cached GOP before the live cursor, so its first window begins on
a keyframe with decoder context. See [streaming analysis sessions](analyze-streaming.md)
for the WebSocket transport.

## Status

```bash
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8090/api/v1/analyze/status
```

The response exposes `enabled`, `mode`, a credential-redacted `endpoint`,
`active_streams`, `stream_sessions`, `jobs_sent`, `jobs_failed`,
`jobs_dropped`, `events_emitted`, `reader_overwrites`,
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

- No in-process decode, frame extraction, snapshot, or model runtime.
- No backend-side job acknowledgement in jobs mode.
- No Prometheus counters yet; use the status endpoint.
- Streaming sessions are live-only; a disconnected backend misses windows
  instead of receiving a replay. Tune `queue_size` if short gaps are expected.
- Jobs carry encoded media over HTTP; use TLS and a private network for production backends.
