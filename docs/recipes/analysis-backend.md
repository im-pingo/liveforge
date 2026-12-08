# Out-Of-Process Media Analysis

The optional `analyze` module taps encoded frames from matching streams and posts bounded jobs to an external HTTP backend. LiveForge does not decode media, load a model, or add a native dependency; the backend owns all inference.

Analysis is disabled by default. It is a management-plane integration: jobs carry encoded media, and results return as bounded events.

## Configuration

```yaml
analyze:
  enabled: true
  endpoint: "http://127.0.0.1:9000/analyze"
  stream_pattern: "*"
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
| `endpoint` | empty | hot | Absolute HTTP or HTTPS URL. Keep credentials in `headers`, not in the URL. |
| `stream_pattern` | `*` | hot | Glob matched against the complete stream key. New publish events use the current pattern. |
| `interval` | `2s` | hot | Target window length. Video windows close at the next keyframe after the interval. |
| `timeout` | `10s` | hot | Per-job backend request timeout. |
| `queue_size` | `8` | restart | Bounded job queue. A full queue drops the newest job and increments `jobs_dropped`. |
| `workers` | `2` | restart | Concurrent backend requests. |
| `max_job_bytes` | `4194304` | hot | Raw encoded payload bound per job (1 KiB to 64 MiB). |
| `max_frames` | `600` | hot | Frame bound per job (1 to 100000). |
| `video` / `audio` | `true` | hot | Enabled tracks. At least one must be enabled. |
| `headers` | empty | hot | Additional request headers. Newlines are rejected. |

Active sessions retain their creation policy; `stream_pattern`, `interval`, and track toggles apply to new sessions and jobs.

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

## Status

```bash
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8090/api/v1/analyze/status
```

The response exposes `enabled`, a credential-redacted `endpoint`, `active_streams`, `jobs_sent`, `jobs_failed`, `jobs_dropped`, `events_emitted`, `reader_overwrites`, and a bounded `last_error`. The endpoint requires an authenticated viewer, operator, or admin principal (`server:read`).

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
- No per-stream analysis override or backend-side job acknowledgement.
- No Prometheus counters yet; use the status endpoint.
- Jobs carry encoded media over HTTP; use TLS and a private network for production backends.
