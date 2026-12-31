# Automatic Highlights

The optional `highlight` module turns analysis results, moderation hits, and
enriched alarms into capture clips. LiveForge never decodes media or runs a
model for highlights: the triggers come from the `analyze`, `moderation`, and
`alarm_enrich` modules, and the clip itself is produced by the `capture`
module (a DVR rewind clip when the event carries a media window, otherwise a
live clip).

## Requirements

- `capture` must be enabled; a configuration with `highlight.enabled: true`
  and `capture.enabled: false` is rejected at load time.
- Rewind clips read retained DVR segments, so the `dvr` module must be enabled
  and still hold segments for the stream. When the DVR does not retain the
  window (DVR disabled or range not retained), the job falls back to a live
  clip of `duration`. Other rewind failures, such as a stream outside
  `capture.stream_pattern`, a full capture queue, or a timed-out job, fail the
  highlight instead of recording a different clip.
- The `alarm` trigger listens to enriched alarms (`alarm_enrich`), not raw
  alarms.

## Configuration

```yaml
highlight:
  enabled: true
  stream_pattern: "*"
  events: ["analysis", "moderation", "alarm"]
  analysis_types: []          # empty matches every analysis event type
  labels: []                  # empty matches every label / alarm type
  min_confidence: 0.0
  pre_roll: 5s
  post_roll: 5s
  duration: 10s               # live clip length and fallback
  max_clip: 60s               # rewind range cap
  rewind: true
  cooldown: 30s               # per stream
  workers: 2
  queue_size: 16
  timeout: 2m
  max_highlights: 256
  retention: 24h
```

Validation bounds: `events` holds up to 8 entries from `analysis`,
`moderation`, and `alarm`; `analysis_types` up to 32 entries of 64 bytes;
`labels` up to 64 entries of 128 bytes; `min_confidence` 0..1; `pre_roll` and
`post_roll` 0..1m; `max_clip` 1s..10m; `duration` at least 1s and at most
`max_clip`; `cooldown` 0..1h; `workers` 1..16; `queue_size` 1..1024;
`timeout` 1s..10m and greater than `duration`; `max_highlights` 1..10000;
`retention` 1m..720h. When the module is enabled, `max_clip` must not exceed
`capture.max_clip_duration`.

`highlight.enabled`, `highlight.queue_size`, `highlight.workers`, and
`highlight.max_highlights` are restart settings; every other field applies to
new triggers on a runtime reload.

## Triggers

Each matching event requests one clip; the module applies a per-stream
cooldown, so a burst of events produces at most one highlight per `cooldown`
window. Triggers skipped by the cooldown are counted as `skipped`, and
triggers rejected by a full queue are counted as `dropped`; a dropped trigger
does not start the cooldown.

- `analysis` — matches `EventAnalysisResult` events. An event matches when its
  `type` is in `analysis_types` (case-insensitive, empty matches all), one of
  its labels is in `labels` (empty matches all), and its confidence is at
  least `min_confidence`. When the event has no span of its own, the analysis
  window attached to the result is used.
- `moderation` — matches `EventModeration` hits by the underlying analysis
  event type, label, and confidence. Hits that carry `window_start_ms` and
  `window_end_ms` request a rewind clip. Manual operator actions (`manual:
  true`) are ignored: they re-emit a hit that already produced its highlight.
- `alarm` — matches `EventAlarmEnriched` alarms by alarm type against
  `labels` (empty matches all). Alarms carry no media window, so they request
  a live clip.

When the trigger has a media window and `rewind` is true, the requested range
is `start_ms - pre_roll` to `end_ms + post_roll`, clamped at zero. A range
longer than `max_clip` is shortened from the end: the post-roll is trimmed
first, then the pre-roll, and finally the tail of the event, so the clip
always includes the start of the event.

The DVR indexes a segment only after it closes, so a rewind job waits
`post_roll + dvr.segment_duration + 2s` after its trigger before it requests
the clip; `timeout` starts after this wait. The wait occupies a worker, so
size `workers` for the expected trigger rate. The clip is requested through
the capture module's rewind service, which cuts retained DVR segments and
normalizes the clip timeline to zero. A clip that covers only part of the
window is still `ready` and reports `truncated: true`.

Without a window or with `rewind: false`, the module requests a live clip of
`duration` seconds. A rewind whose window the DVR does not retain falls back
to a live clip, drops the window fields from the record, and is counted as
`live_fallbacks`.

## API

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `GET /api/v1/highlights` | `streams:read` | List retained highlights newest first |
| `GET /api/v1/highlights/{highlight_id}` | `streams:read` | Read one highlight |
| `GET /api/v1/highlights/status` | `server:read` | Module status and counters |

`GET /api/v1/highlights` accepts `stream_key` (exact), `state`
(`pending`, `ready`, or `failed`), and `limit` (1..200, default 50). The
response is `{"highlights": [...]}`:

```json
{
  "id": "hl_5c1f0e2a9b7d4c31",
  "stream_key": "live/demo",
  "state": "ready",
  "trigger": "analysis",
  "event_type": "object",
  "label": "person",
  "text": "person",
  "confidence": 0.88,
  "window_start_ms": 1000,
  "window_end_ms": 13000,
  "capture_id": "cap_4f7a0d9c2b8e1155",
  "content_path": "/api/v1/captures/cap_4f7a0d9c2b8e1155/content",
  "size_bytes": 184223,
  "duration_ms": 12000,
  "created_at": "2026-01-01T00:00:00Z",
  "completed_at": "2026-01-01T00:00:03Z"
}
```

- `state` starts as `pending`, becomes `ready` with the `capture_id`,
  `content_path`, `size_bytes`, and `duration_ms` of the finished clip, or
  `failed` with an `error`. `window_start_ms` and `window_end_ms` are the
  requested media DTS window of a rewind clip and are omitted for live clips,
  including a rewind that fell back to a live clip. `truncated: true` marks a
  ready clip that covers only part of the requested window.
- The clip content is a capture artifact; fetch it from `content_path`
  (`GET /api/v1/captures/{capture_id}/content`, `streams:read`). The artifact
  follows the capture retention and storage policy, including S3 storage.
- Highlights are held in memory and reset on restart. Completed records are
  bounded by `max_highlights` (oldest evicted first) and expire `retention`
  after completion; pending records stay until their job finishes.
- `GET /api/v1/highlights/status` reports `enabled`, `stream_pattern`,
  `events`, `rewind`, `workers`, `queue_size`, `queue_depth`, `active_jobs`,
  `retained`, `triggered`, `ready`, `failed`, `dropped`, `skipped`,
  `live_fallbacks`, and `last_error`.

## Events, webhooks, and timeline

When a highlight reaches `ready` or `failed`, the module emits
`core.EventHighlight` with `highlight_id`, `trigger`, `state`, `event_type`,
`label`, `capture_id`, `content_path`, `truncated` (only when true), and
`error` in the event extra.

- The `notify` module maps the event to the `on_highlight` webhook event.
- The unified event timeline (`GET /api/v1/events/timeline`) records it as
  `on_highlight`.
- The AI Operations console view shows the highlight counters, a filterable
  highlight list, and links to the clip content.

## Example

```bash
curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/highlights?stream_key=live/demo&state=ready&limit=20"

curl -sS -H "Authorization: Bearer $LIVEFORGE_TOKEN" \
  "http://127.0.0.1:8090/api/v1/highlights/status"
```

The reference AI backend stack enables the module with the mock analyze
backend, so highlights appear without any model: see
[AI backend examples](ai-backend-examples.md). To turn a highlight clip into a
vertical rendition, see [vertical reframing](vertical-reframing.md).
