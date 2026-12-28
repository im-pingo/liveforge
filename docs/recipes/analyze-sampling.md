# Analyze Sampling, Image Frames, PCM Audio and Event Triggers

Analysis sessions no longer send every encoded frame to one backend. A session
can sample video (`keyframes` or `fps:N`), deliver JPEG image frames to a
vision model, deliver 16 kHz mono PCM to a speech model, drop silent audio
windows with VAD, and target one of several named backends. Alarm and
moderation events can start bounded sessions without an operator.

LiveForge still runs no model in-process. JPEG conversion shells out to
`ffmpeg`; G.711 is converted in-process and other compressed audio codecs need
the optional `audiocodec` build tag.

## Sampling

`analyze.sampling` and the session `sampling` field accept:

| Value | Meaning |
| --- | --- |
| `all` | Default. Send every video frame in windows that start at a keyframe. |
| `keyframes` | Send only video keyframes. Audio frames still join the open window. |
| `fps:N` | Keep at most `N` video frames per second (`N` from 0.1 to 30) as keyframes. |

Raw jobs never decode interframes, so `keyframes` and `fps:N` without
`format: jpeg` deliver keyframes only; the effective rate is bounded by the
stream's keyframe interval. Windows close at the next eligible frame after
`interval`.

## JPEG frames

`format: jpeg` keeps a bounded GOP in memory from the last keyframe and decodes
each sampled frame to a JPEG image with an external `ffmpeg` process:

- Requires `sampling: keyframes` or `sampling: fps:N`; `format: jpeg` with
  `sampling: all` is rejected.
- Requires `video: true`.
- `ffmpeg_path` selects the binary (default `ffmpeg`); it must not be blank
  when JPEG is active.
- Video track metadata uses codec `JPEG`; frames have `"type": "image"` and the
  payload is the complete JPEG file.

```json
{"stream_key": "live/camera1", "sampling": "fps:1", "format": "jpeg"}
```

## PCM audio

`audio_format: pcm16k` converts audio to 16 kHz mono signed 16-bit little-endian
PCM. The audio track metadata reports codec `PCM_S16LE`, `sample_rate: 16000`,
and `channels: 1`; sequence headers are not sent.

- G.711A and G.711U are converted in-process in every build.
- AAC, Opus, MP3, G722, and Speex need a binary built with
  `-tags audiocodec` (CGO enabled).
- G.729 and other codecs are rejected: a manual start returns `422`, and an
  automatic or triggered session is not created.

## VAD gate

`vad: true` drops windows whose PCM contains no speech. It requires
`audio_format: pcm16k`, `audio: true`, and `video: false`.

- Speech is sampled in 20 ms chunks; a chunk counts as speech at or above
  `vad_threshold_db` (default `-45` dBFS, valid range -90 to 0).
- A window counts as speech after 200 ms of speech; once detected, 300 ms of
  hangover keeps following silent chunks in the speech state.
- Silent windows are not sent. They increment the session's `windows_skipped`
  and the status counter `vad_skips`.

## Named backends

```yaml
analyze:
  enabled: true
  endpoint: "http://127.0.0.1:9000/analyze"
  stream_pattern: "*"
  interval: 2s
  timeout: 10s
  sampling: "all"
  format: "raw"
  audio_format: "raw"
  vad: false
  vad_threshold_db: -45
  ffmpeg_path: "ffmpeg"
  max_sessions_per_stream: 4
  headers:
    Authorization: "Bearer ${ANALYZE_TOKEN}"
  backends:
    - name: vlm
      endpoint: "http://127.0.0.1:9100/vlm"
      sampling: "fps:1"
      format: "jpeg"
      video: true
      audio: false
      interval: 5s
    - name: asr
      mode: stream
      stream_endpoint: "ws://127.0.0.1:9200/asr/stream"
      audio_format: "pcm16k"
      vad: true
      video: false
      audio: true
  triggers:
    enabled: true
    events: ["alarm", "moderation"]
    backend: vlm
    duration: 30s
    cooldown: 30s
```

- `name` must match `[A-Za-z0-9][A-Za-z0-9_.-]{0,31}`, must be unique, and
  must not be `default`. An empty backend name selects `default`.
- Named backends inherit every top-level setting and may override `mode`,
  `endpoint`, `stream_endpoint`, `stream_pattern`, `interval`, `headers`,
  `sampling`, `format`, `audio_format`, `vad`, `video`, and `audio`.
- Setting `endpoint` without `stream_endpoint` clears the inherited stream
  endpoint so the override applies to both transports.
- A non-empty `headers` map replaces the top-level headers; omit it to inherit.
- On publish, LiveForge starts one automatic session per backend whose pattern
  matches, up to `max_sessions_per_stream` (default 4, range 0 to 64 where 0
  selects the default). Starts beyond the limit increment
  `session_limit_rejects`. Manual, triggered, and automatic sessions share the
  limit.

## Event triggers

```yaml
  triggers:
    enabled: true
    events: ["alarm", "moderation"]
    backend: vlm
    stream_pattern: "live/*"
    sampling: "fps:2"
    format: "jpeg"
    audio_format: "raw"
    interval: 1s
    duration: 30s
    cooldown: 30s
```

- `events` accepts `alarm` and `moderation`, each once, and must not be empty
  when enabled.
- `backend` selects a configured backend (empty selects `default`);
  `sampling`, `format`, `audio_format`, and `interval` override the backend
  policy for triggered sessions.
- `duration` is 1s to 1h (default 30s); the session stops automatically when it
  expires. `cooldown` is 0 to 1h (default 30s) and suppresses repeated triggers
  for the same stream and event.
- `stream_pattern` defaults to `analyze.stream_pattern`.
- A `moderation` event starts a session for its `stream_key`.
- An `alarm` event uses `stream_key` when present; otherwise it resolves the
  publishing stream from `device_id` through the `gb28181` module.
- Triggered sessions start only for a publishing stream with a publisher and
  granted privacy consent for the `analyze` purpose. Starts increment
  `trigger_started`; skipped events increment `trigger_skipped`.

## Session API changes

`POST /api/v1/analyze/sessions` accepts one session request:

```json
{
  "stream_key": "live/camera1",
  "backend": "vlm",
  "interval_ms": 2000,
  "video": true,
  "audio": false,
  "sampling": "fps:1",
  "format": "jpeg",
  "audio_format": "raw",
  "vad": false,
  "duration_ms": 30000
}
```

- `backend` defaults to `default`; an unknown name returns `400`.
- `sampling`, `format`, `audio_format`, `vad`, `video`, and `audio` override
  the resolved backend policy for that session; invalid combinations return
  `400`.
- `duration_ms` is 1000 to 3600000 and stops the session automatically;
  omitted or zero runs until stopped or the publisher changes.
- Several sessions may run for one stream. Starting beyond
  `max_sessions_per_stream`, on a non-publishing stream, or without a
  publisher returns `409`.
- An audio codec that cannot be converted to `pcm16k` returns `422`; denied
  consent returns `403`; exhausted tenant quota returns `429`.

Each session view adds `backend`, `trigger` (`publish`, `manual`, `alarm`, or
`moderation`), `sampling`, `format`, `audio_format`, `vad`, optional
`expires_at`, `windows_skipped`, and `decode_errors`.

`GET /api/v1/analyze/status` adds `backends`, `triggers_enabled`,
`active_sessions`, `cluster_skips`, `session_limit_rejects`, `trigger_started`,
`trigger_skipped`, `decode_errors`, and `vad_skips`.

## Verification

```bash
CGO_ENABLED=0 go test ./config -run 'TestAnalyze' -count=1
CGO_ENABLED=0 go test ./module/analyze -run 'TestSampling|TestSession|TestVAD|TestGOP|TestJPEG|TestManualSession|TestPublish|TestTrigger|TestAlarmTrigger|TestProcessUsesBackend' -count=1
DEVELOPER_DIR=/Library/Developer/CommandLineTools CGO_ENABLED=1 go test -tags audiocodec ./module/analyze -run 'TestCompressedAudio' -count=1
```
