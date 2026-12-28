# GB28181 Alarm Enrichment

The optional `alarm_enrich` module turns a GB28181 alarm into an enriched
webhook: it correlates the reporting device with a live channel stream,
captures a JPEG snapshot (and optionally a short clip) through the `capture`
module, attaches recent analysis events for that stream, and emits
`EventAlarmEnriched` (notify event `on_alarm_enriched`). No model runs in
process; the payload carries a content path so an external system can fetch
the snapshot and describe it.

## Requirements

- `gb28181.enabled` and `capture.enabled`.
- The reporting device must be registered and expose at least one catalog
  channel.
- A channel stream must be live on this node. The module resolves the device's
  channels to `<gb28181.stream_prefix>/<channel_id>` and picks the first
  candidate that matches `alarm_enrich.stream_pattern` and exists in the
  stream hub.
- `analyze` is optional; without it the event has no `recent_events`.

## Configuration

```yaml
alarm_enrich:
  enabled: true
  stream_pattern: "*"
  snapshot: true
  clip: false
  clip_duration: 10s
  timeout: 30s
  workers: 2
  queue_size: 8
  max_recent_events: 5
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | restart | Registers the module. |
| `stream_pattern` | `*` | hot | Glob applied to resolved stream keys. |
| `snapshot` | `true` | hot | Capture a JPEG snapshot. |
| `clip` | `false` | hot | Capture a bounded clip after the snapshot. |
| `clip_duration` | `10s` | hot | Clip length, 1s–1m. |
| `timeout` | `30s` | hot | Bound for one job, including captures. |
| `workers` | `2` | restart | Concurrent enrichment jobs, 1–8. |
| `queue_size` | `8` | restart | Pending alarms before dropping new ones. |
| `max_recent_events` | `5` | hot | Analysis events attached per alarm, 0–32. |

At least one of `snapshot` or `clip` must be enabled.

## Behavior

1. `EventAlarm` is queued; a full queue increments `dropped` and logs a
   bounded last error without blocking the alarm path.
2. The device ID is resolved through the GB28181 catalog. An alarm whose
   device has no live matching channel increments `unresolved` and is skipped.
3. The snapshot request decodes the newest GOP-cache keyframe immediately
   (falling back to waiting for the next video keyframe) and runs the same
   ffmpeg path as `POST /api/v1/captures/snapshot/{stream_key}`. A clip, when
   enabled, uses the capture clip worker, includes the GOP-cache pre-roll, and
   waits up to `timeout`.
4. Up to `max_recent_events` analysis events retained for that stream are
   copied into the event.
5. `EventAlarmEnriched` is emitted asynchronously. Capture failures do not
   suppress the event: `snapshot_error` and `clip_error` describe them.

The original `on_alarm` notification is still emitted by the GB28181 module.

## Event payload

```json
{
  "event": "on_alarm_enriched",
  "stream_key": "gb28181/34020000001310000001",
  "protocol": "alarm-enrich",
  "extra": {
    "alarm_id": "7",
    "device_id": "34020000001320000001",
    "priority": "1",
    "method": "5",
    "type": "1",
    "snapshot": {
      "id": "cap_1a2b3c4d",
      "kind": "snapshot",
      "state": "ready",
      "content_type": "image/jpeg",
      "size_bytes": 48213,
      "content_path": "/api/v1/captures/cap_1a2b3c4d/content"
    },
    "recent_events": [
      {"type": "object", "text": "person", "confidence": 0.92},
      {"type": "transcript", "text": "help me", "start_ms": 12400}
    ]
  }
}
```

The content path uses the normal management authentication; the external
consumer needs `streams:read`.

## Status

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/alarm-enrich/status"
```

`GET /api/v1/alarm-enrich/status` requires `server:read` and reports the
enabled flags, queue depth, retained recent-event streams, and counters for
alarms, enriched events, dropped alarms, unresolved devices, and failed
emissions, plus a bounded `last_error`.

## Limitations

- Recent analysis events and counters are in memory and do not survive a
  restart.
- Only catalog channels are considered; an alarm without a live channel is
  skipped.
- The clip path costs the configured clip duration per alarm; keep `clip`
  disabled on high-alarm deployments.
- The enriched event is delivered through notify webhooks; there is no
  management API to list enrichment history.
