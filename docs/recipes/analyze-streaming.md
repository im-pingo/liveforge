# Streaming Analysis Sessions

`analyze.mode: stream` keeps one WebSocket open per analysis session and
exchanges media windows and result events on it. The same release adds explicit
session control: an operator can start or stop analysis for a publishing stream
without relying on `analyze.stream_pattern`.

LiveForge still never decodes media or runs a model. The backend owns inference;
the stream is a bounded transport for encoded frames and bounded events.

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
{"stream_key": "live/camera1", "interval_ms": 2000, "video": true, "audio": false}
```

- `stream_key` is required and must name a publishing stream.
- `interval_ms` is optional, from 100 to 600000; it overrides `analyze.interval`
  for this session.
- `video` / `audio` are optional track overrides.
- One session exists per stream. A second start returns `409`.
- The response is `201` with `{"session": {...}}`.

`POST` and `DELETE` are audited. `GET` returns sessions sorted by stream key.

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
  "interval_ms": 2000,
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

Each session reports `id`, `stream_key`, `mode`, `manual`, `state`
(`starting`, `running`, `streaming`, or `reconnecting`), publisher identity and
generation, `started_at`, `windows_sent`, `windows_dropped`, `events_received`,
`media_bytes`, and a bounded `last_error`.

`GET /api/v1/analyze/status` additionally reports `mode`, `stream_sessions`,
`stream_windows_sent`, `stream_windows_dropped`, `stream_reconnects`, and
`stream_events`.

## Verification

```bash
CGO_ENABLED=0 go test ./module/analyze -run 'TestAnalyzeStreamEndpoint|TestStreamingSession|TestSessionBackfills|TestManualSession' -count=1
CGO_ENABLED=0 go test ./module/analyze ./config -count=1
```
