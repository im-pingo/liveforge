# Analysis-Driven Moderation

The optional `moderation` module applies policy to the bounded events returned by the `analyze` backend. It never decodes media or calls a model itself, so any backend that classifies a window can drive it.

Moderation is disabled by default and only sees results when `analyze` is enabled and produces events.

## Configuration

```yaml
analyze:
  enabled: true
  endpoint: "http://127.0.0.1:9000/analyze"

moderation:
  enabled: true
  stream_pattern: "*"
  cooldown: 30s
  history_size: 256
  rules:
    - type: moderation
      label: nsfw
      min_score: 0.8
      action: event
    - type: moderation
      label: violence
      min_score: 0.9
      action: kick
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | restart | Registers the module. |
| `stream_pattern` | `*` | hot | Glob matched against the complete stream key before rules are evaluated. |
| `cooldown` | `30s` | hot | Per stream and rule suppression window for duplicate hits. |
| `history_size` | `256` | restart | Retained hit history (1–4096). |
| `rules` | empty | hot | Ordered rules; the first match wins. At least one rule is required when enabled. |

Rule fields:

- `type` (required): analysis event `type`, matched case-insensitively.
- `label` (optional): must appear in the event `labels`, matched case-insensitively.
- `min_score` (optional): minimum event `confidence`, 0–1.
- `action`: `event` (default) records and emits only; `kick` also disconnects the publisher that produced the matching window.

## Behavior

On each `EventAnalysisResult`, LiveForge evaluates the rules against every returned event. A matching rule records a bounded hit (text capped at 512 bytes), emits `EventModeration` (notify event `on_moderation`), and applies the action. Cooldown suppresses repeated hits for the same stream and rule.

A `kick` verifies that the stream still has the publisher and generation that produced the window; a replacement publisher is never disconnected. It then closes the publisher, removes it if still current, and emits `EventPublishStop` with `protocol: moderation`, so analysis and record sessions finalize normally.

## Endpoints

- `GET /api/v1/moderation/status` (`server:read`, `Cache-Control: no-store`): `enabled`, `stream_pattern`, `rules`, `hits`, `kicks`, `suppressed`, `retained`, `last_error`.
- `GET /api/v1/moderation/events` (`server:read`): retained hits newest first; optional `stream_key` and `limit` (default 100).

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/events?limit=20"
```

## Event Payload

```json
{
  "event": "on_moderation",
  "stream_key": "live/camera-1",
  "protocol": "moderation",
  "timestamp": 1791453601,
  "extra": {
    "hit_id": "7",
    "rule": "moderation",
    "label": "violence",
    "event_type": "moderation",
    "confidence": 0.93,
    "text": "bounded matched text",
    "action": "kick",
    "kicked": true
  }
}
```

## Safety

Kick is opt-in per rule; no rule kicks unless it sets `action: kick`. The module never deletes streams or recordings. It disconnects only the publisher whose ID and generation match the analyzed window.
