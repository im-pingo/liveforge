# On-Demand Snapshots And Clips

The optional `capture` module turns a live stream into management artifacts:

- **Snapshot** — a JPEG decoded from the newest cached video keyframe.
- **Clip** — a fragmented MP4 remux of a bounded section of the live feed or of
  retained DVR segments (rewind clip).

Inference and decoding stay out of process. LiveForge repackages encoded frames
and either hands one keyframe to an external `ffmpeg` process (snapshots) or
remuxes encoded video and audio into fMP4 without decoding (clips).

## Requirements

- Snapshots need `ffmpeg` in `PATH`, or an absolute `capture.ffmpeg_path`.
- Clips need no external tool and work in portable `CGO_ENABLED=0` builds.
- H.264 and H.265 video with a sequence header are supported for snapshots and
  clips. Clips copy AAC, MP3, or Opus audio; other audio codecs are omitted with
  an `audio_omitted` reason.
- The stream must be publishing when a snapshot or live clip is admitted.
  Rewind clips read retained DVR segments, so the stream may be idle or already
  gone; the `dvr` module must be enabled and still hold segments for the stream.
  The `highlight` module uses the same rewind service to cut clips around
  analysis, moderation, and alarm events; see
  [automatic highlights](ai-highlights.md).

## Configuration

```yaml
capture:
  enabled: true
  storage: local          # local | s3
  stream_pattern: "*"
  ffmpeg_path: ffmpeg
  output_dir: ./captures
  snapshot_timeout: 10s
  clip_timeout: 2m
  default_clip_duration: 10s
  max_clip_duration: 60s
  max_concurrent: 2
  queue_size: 4
  max_artifacts: 256
  retention: 24h
  max_artifact_bytes: 268435456
```

`enabled`, `output_dir`, `max_concurrent`, `queue_size`, `max_artifacts`, and
`retention` are process lifecycle settings: a runtime config reload keeps their
startup values. The remaining fields apply to new requests.

`capture.max_artifact_bytes` bounds both artifact kinds. A snapshot whose JPEG
exceeds it is rejected; a clip that reaches it stops early and is marked
`truncated`.

`capture.storage: s3` uploads completed artifacts to the bucket configured in
`storage.s3` and serves them from there; `output_dir` stays the local staging
directory. See [artifact storage](artifact-storage.md).

## Snapshot

```bash
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/captures/snapshot/live/camera1"
```

The request decodes the newest video keyframe already held in the stream's GOP
cache, so a snapshot completes immediately without waiting for the next
keyframe. When the cache holds no keyframe yet, the request waits for the next
video keyframe at or after admission. Either way it decodes one keyframe with
`ffmpeg`, stores one JPEG, and returns the artifact:

```json
{
  "id": "cap_4f7a0d9c2b8e1155",
  "kind": "snapshot",
  "stream_key": "live/camera1",
  "state": "ready",
  "content_type": "image/jpeg",
  "size_bytes": 84213,
  "created_at": "2026-01-01T00:00:00Z",
  "completed_at": "2026-01-01T00:00:00Z"
}
```

When the GOP cache has no keyframe, a long GOP delays the snapshot until the
next keyframe; `capture.snapshot_timeout` bounds the wait and returns `504` when
no keyframe arrives. Keep `stream.gop_cache` enabled so snapshots hit the cache
without waiting.

Fetch the bytes from the returned ID:

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/captures/cap_4f7a0d9c2b8e1155/content" \
  -o snapshot.jpg
```

## Clip

```bash
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"duration_seconds": 15}' \
  "http://127.0.0.1:8090/api/v1/captures/clips/live/camera1"
```

`duration_seconds` defaults to `capture.default_clip_duration`; it must be at
least 1 second and at most `capture.max_clip_duration`. The request returns
`202 Accepted` with a `running` artifact; the worker remuxes the feed into
fragmented MP4.

A live video clip begins with a pre-roll from the newest video keyframe in the
GOP cache, so it starts on a decodable keyframe immediately instead of waiting
for the next keyframe. `duration_seconds` is counted from the live edge of the
pre-roll. The clip ends at the next keyframe at or after the requested
duration, so the file remains decodable without rewriting the trailing GOP. If
no keyframe arrives within two seconds after the target duration, the worker
ends the clip anyway and sets `truncated: true`. The same flag is set when the
publisher stops, the job reaches `capture.clip_timeout`, or the artifact size
cap is reached. Audio-only streams start on the first audio frame and stop at
the target duration.

Audio is included for AAC, MP3, and Opus. Other audio codecs cannot be
described by the fMP4 writer, so the clip is video-only and carries an
`audio_omitted` reason.

### Rewind Clips

Add `from` and optionally `to` to clip a range from the DVR segment index
instead of the live feed. Both boundaries accept either an RFC 3339 wall-clock
timestamp or a non-negative integer media DTS in milliseconds, and must use the
same domain:

```bash
# Wall-clock range (aligned with EXT-X-PROGRAM-DATE-TIME / segment start times)
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"from":"2026-01-01T10:00:05Z","to":"2026-01-01T10:00:20Z"}' \
  "http://127.0.0.1:8090/api/v1/captures/clips/live/camera1"

# Media DTS range with an explicit duration instead of `to`
curl -sS -X POST \
  -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"from":125000,"duration_seconds":15}' \
  "http://127.0.0.1:8090/api/v1/captures/clips/live/camera1"
```

The range must not exceed `capture.max_clip_duration`; `duration_seconds`
defaults to `capture.default_clip_duration` when `from` is given without `to`.
`duration_seconds` cannot be combined with `to`. The worker selects the DVR
segments overlapping the range and remuxes them into fragmented MP4 without
decoding. Output is aligned to the last video keyframe at or before `from`
(pre-roll), and frames before `to` (exclusive) are included. DVR rotates
segments on keyframes, so the aligned clip stays decodable.

The rewind clip timeline starts at zero. If DVR retention no longer holds part
of the requested range, the clip covers the retained portion and sets
`truncated: true`; if no retained segment overlaps the range the request fails
with `422`. Rewind clips require the `dvr` module; without it the request fails
with `409`.

Poll the artifact until `state` becomes `ready` or `failed`:

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/captures/cap_4f7a0d9c2b8e1155"
```

Then download it:

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/captures/cap_4f7a0d9c2b8e1155/content" \
  -o clip.mp4
```

## Management API

| Method | Path | Permission | Notes |
| --- | --- | --- | --- |
| `POST` | `/api/v1/captures/snapshot/{stream_key}` | `streams:read` | Synchronous JPEG snapshot |
| `POST` | `/api/v1/captures/clips/{stream_key}` | `streams:read` | Asynchronous clip job |
| `GET` | `/api/v1/captures` | `streams:read` | Newest first; `limit` 1–200, default 50 |
| `GET` | `/api/v1/captures/status` | `server:read` | Counters and bounded last error |
| `GET` | `/api/v1/captures/{capture_id}` | `streams:read` | Artifact metadata |
| `GET` | `/api/v1/captures/{capture_id}/content` | `streams:read` | `image/jpeg` or `video/mp4` |

`stream_key` is a greedy tail and may contain slashes. IDs are generated by the
server as `cap_` plus 16 hexadecimal characters; invalid IDs are rejected
before any filesystem lookup.

Status responses use `Cache-Control: no-store`. Artifact content is private and
cached by the client for at most five minutes.

## Errors

| Status | Meaning |
| --- | --- |
| `400` | Missing or invalid stream key, capture ID, `limit`, `duration_seconds`, or rewind range (`from`/`to`) |
| `403` | Stream does not match `capture.stream_pattern` |
| `404` | Stream or artifact not found |
| `409` | Stream is not publishing, DVR recording is not enabled for a rewind clip, or the artifact is still running |
| `422` | No video for a snapshot, no capturable media, unsupported snapshot codec, oversized snapshot, rewind range not retained in DVR, or a failed artifact |
| `429` | Snapshot capacity or the clip queue is full |
| `503` | Capture is disabled or `ffmpeg` cannot be started |
| `504` | No keyframe arrived within `capture.snapshot_timeout` |

A failed snapshot or clip is retained as an artifact with `state: "failed"` and
a bounded `error`, so operators can audit rejected requests.

## Storage And Retention

Artifacts are written under `capture.output_dir` with generated names; stream
keys never become path elements. Files are written to a `.part` file and
renamed only after a complete artifact is available.

Artifact metadata is kept in memory. On process restart, the metadata list is
empty, but files left on disk are reaped once they exceed `capture.retention`
(checked at startup and every ten minutes). When more than
`capture.max_artifacts` records exist, the oldest completed artifact is evicted;
running jobs are never evicted.

The capture store is local-only in this release. It is isolated behind an
internal interface so an object-storage backend can be added without changing
the HTTP contract.

## Notes

- Snapshots and clips are read-only with respect to the stream: they open an
  independent ring reader and never consume frames from other subscribers.
- A publisher generation change or ring overwrite ends the current clip and
  marks it `truncated`; the artifact is still finalized when at least one frame
  was written.
- When the metrics module is enabled, each snapshot request after slot
  admission is recorded in `liveforge_capture_snapshot_seconds{result}` until
  the JPEG is ready or fails; capacity rejections are not observed. See
  [ai-metrics.md](ai-metrics.md).
- The module is registered only when `capture.enabled` is true, before the API
  module snapshots routes.
