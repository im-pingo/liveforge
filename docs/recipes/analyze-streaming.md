# Streaming Analysis Sessions

`analyze.mode: stream` keeps one WebSocket open per analysis session and
exchanges media windows and result events on it. The same release adds explicit
session control: an operator can start or stop analysis for a publishing stream
without relying on `analyze.stream_pattern`.

LiveForge still runs no model. The backend owns inference; the stream is a
bounded transport for encoded frames (or JPEG images and 16 kHz PCM when the
session requests those formats) and bounded events. See [sampling and image
frames](analyze-sampling.md) for `sampling`, `format`, `audio_format`, `vad`,
named backends, and event triggers.

## Modes

| Mode | Transport | Use |
| --- | --- | --- |
| `jobs` (default) | One HTTP `POST` per window to `analyze.endpoint` | Stateless or serverless backends |
| `stream` | One WebSocket session per analysis session | Stateful backends that keep decoder state or model context |

## Configuration

```yaml
analyze:
  enabled: true
  mode: stream
  endpoint: "http://127.0.0.1:9000/analyze"
  stream_endpoint: "ws://127.0.0.1:9000/analyze/stream"
  stream_pattern: "*"
  interval: 2s
  timeout: 10s
  queue_size: 8
  workers: 2
  max_job_bytes: 4194304
  max_frames: 600
  video: true
  audio: true
```

- `mode` is `jobs` or `stream`; new sessions use the current value.
- `stream_endpoint` is optional. When empty, `endpoint` is used with `http`
  converted to `ws` and `https` to `wss`.
- `timeout` bounds connect and write operations on the stream.
- `queue_size` bounds the per-connection window queue in stream mode and the
  job queue in jobs mode.
- `headers` are sent on the WebSocket handshake in stream mode.

## Session API

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `POST /api/v1/analyze/sessions` | `analyze:write` | Start a session for a publishing stream |
| `GET /api/v1/analyze/sessions` | `server:read` | List active sessions |
| `DELETE /api/v1/analyze/sessions/{session_id}` | `analyze:write` | Stop one session |

Start request:

```json
{"stream_key": "live/camera1", "backend": "default", "interval_ms": 2000, "sampling": "keyframes", "video": true, "audio": false}
```

- `stream_key` is required and must name a publishing stream.
- `backend` is optional and selects a configured backend; `default` or empty
  uses the top-level settings.
- `interval_ms` is optional, from 100 to 600000; it overrides `analyze.interval`
  for this session.
- `video` / `audio` are optional track overrides.
- `sampling`, `format`, `audio_format`, `vad`, and `duration_ms` are optional
  session policy overrides; see [sampling and image frames](analyze-sampling.md).
- Several sessions may run per stream up to `analyze.max_sessions_per_stream`
  (default 4). Starting beyond the limit, on a non-publishing stream, or
  without a publisher returns `409`; an unknown backend or invalid policy
  returns `400`; an audio codec that cannot be converted to `pcm16k` returns
  `422`.
- The response is `201` with `{"session": {...}}`.

`POST` and `DELETE` are audited. `GET` returns sessions sorted by stream key,
backend, start time, and id.

## Stream protocol

The first server message is a `start` document:

```json
{
  "type": "start",
  "schema_version": 2,
  "session_id": "ana_1f0c...",
  "stream_key": "live/camera1",
  "publisher_id": "rtmp-pub-live/camera1",
  "stream_instance_id": 12,
  "publisher_generation": 34,
  "backend": "default",
  "interval_ms": 2000,
  "sampling": "all",
  "format": "raw",
  "audio_format": "raw",
  "video": true,
  "audio": true,
  "video_codec": "H264",
  "audio_codec": "AAC",
  "video_sequence_header_b64": "Z0LAHtoC...",
  "audio_sequence_header_b64": "EhwB...",
  "sample_rate": 44100,
  "channels": 2
}
```

Each media window is one text message with `"type": "window"`,
`"schema_version": 2`, and the same `job_id`, `window`, `video`, and `audio`
fields as the jobs-mode contract. Payloads are base64 encoded frames.

The backend returns bounded events:

```json
{
  "type": "events",
  "job_id": "0f9c...",
  "window": {"start_ms": 1000, "end_ms": 3000},
  "events": [{"type": "object", "text": "person", "confidence": 0.97}]
}
```

Events pass through the same bounds as jobs mode (256 events, 8192-rune text,
32 labels, 8192-byte data). Each non-empty result emits `EventAnalysisResult`,
mapped by notify to `on_analysis`, with `session_id` in the extra payload.

## Reconnects and ordering

- A failed or closed connection triggers exponential backoff from 1s to 30s.
  The session stays active while its publisher generation lives.
- Every reconnect resends `start` with the same `session_id`. Treat a repeated
  start as a resume; decoder state can be rebuilt from the sequence headers.
- When the session stops, LiveForge sends `{"type":"stop"}` and closes the
  socket. The backend should release per-session state.
- Windows are queued while disconnected. A full queue drops the newest window
  and increments `stream_windows_dropped`; the media path never waits.

## Backfill

At session start, the cached GOP that precedes the live cursor is fed through
the same window builder before live frames. The first window therefore starts
at a keyframe with decoder context even when the session begins mid-GOP. This
applies to jobs and stream modes.

## Session view

Each session reports `id`, `stream_key`, `backend`, `trigger`, `mode`,
`manual`, `state` (`starting`, `running`, `streaming`, or `reconnecting`),
`sampling`, `format`, `audio_format`, `vad`, publisher identity and generation,
`started_at`, optional `expires_at`, `windows_sent`, `windows_dropped`,
`windows_skipped`, `events_received`, `media_bytes`, `decode_errors`, and a
bounded `last_error`.

`GET /api/v1/analyze/status` additionally reports `backends`,
`triggers_enabled`, `active_sessions`, `stream_sessions`,
`stream_windows_sent`, `stream_windows_dropped`, `stream_reconnects`,
`stream_events`, `session_limit_rejects`, `trigger_started`, `trigger_skipped`,
`decode_errors`, and `vad_skips`.

## Verification

```bash
CGO_ENABLED=0 go test ./module/analyze -run 'TestAnalyzeStreamEndpoint|TestStreamingSession|TestSessionBackfills|TestManualSession' -count=1
CGO_ENABLED=0 go test ./module/analyze -run 'TestSession|TestManualSessionBackends' -count=1
CGO_ENABLED=0 go test ./module/analyze ./config -count=1
```
