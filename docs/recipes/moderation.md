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
  policies:
    - stream_pattern: "live/room-42"
      cooldown: 10s
      rules:
        - type: moderation
          label: spam
          min_score: 0.7
          action: event
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | restart | Registers the module. |
| `stream_pattern` | `*` | hot | Glob matched against the complete stream key before rules are evaluated. |
| `cooldown` | `30s` | hot | Per stream and rule suppression window for duplicate hits. |
| `history_size` | `256` | restart | Retained hit history (1–4096). |
| `rules` | empty | hot | Default ordered rules for streams that match no policy; the first match wins. |
| `policies` | empty | hot | Ordered per-room policies; the first matching `stream_pattern` wins. |

Rule fields:

- `type` (required): analysis event `type`, matched case-insensitively.
- `label` (optional): must appear in the event `labels`, matched case-insensitively.
- `min_score` (optional): minimum event `confidence`, 0–1.
- `action`: `event` (default) records and emits only; `kick` also disconnects the publisher that produced the matching window.

### Per-room policies

`policies` let one node apply different rules to different rooms. Each entry
matches `stream_pattern` against the complete stream key, in order; the first
match wins and uses that policy's `rules` and `cooldown`. Streams that match no
policy fall back to the top-level `rules` and `cooldown`. When `policies` are
present, the top-level `rules` may be empty: unmatched streams are then ignored
instead of falling back.

The top-level `stream_pattern` still gates the module: a stream outside it is
never evaluated. `enabled` and `history_size` require a restart; policies,
rules, and cooldowns are hot and apply to the next analyzed window.

## Behavior

On each `EventAnalysisResult`, LiveForge evaluates the rules against every returned event. A matching rule records a bounded hit (text capped at 512 bytes), emits `EventModeration` (notify event `on_moderation`), and applies the action. Cooldown suppresses repeated hits for the same stream and rule.

A `kick` verifies that the stream still has the publisher and generation that produced the window; a replacement publisher is never disconnected. It then closes the publisher, removes it if still current, and emits `EventPublishStop` with `protocol: moderation`, so analysis and record sessions finalize normally.

## Endpoints

- `GET /api/v1/moderation/status` (`server:read`, `Cache-Control: no-store`): `enabled`, `stream_pattern`, `rules`, `policies`, `hits`, `kicks`, `suppressed`, `retained`, `open`, `reviewed`, `last_error`.
- `GET /api/v1/moderation/events` (`server:read`): retained hits newest first; optional `stream_key`, `status`, and `limit` (default 100).
- `GET /api/v1/moderation/reviews` (`server:read`): the review queue, defaulting to `status=open`; accepts `status=open|acknowledged|resolved|all`, `stream_key`, and `limit`.
- `POST /api/v1/moderation/reviews/{hit_id}` (`moderation:review`, audited): body `{"status":"acknowledged"|"resolved"|"open","note":"..."}`. Reopening clears the reviewer, note, and review timestamp; resolving without a new note keeps the previous note.

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/events?limit=20"
```

## Review queue

Each hit starts in `open`. An operator acknowledges or resolves it without
deleting the hit, so the moderation record stays intact:

```bash
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"status":"acknowledged","note":"checking the room"}' \
  "http://127.0.0.1:8090/api/v1/moderation/reviews/7"

curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/reviews?status=open&limit=20"
```

The updated hit records `status`, `reviewer` (the authenticated token name),
`note` (up to 512 bytes), and `reviewed_at`. Review mutations are written to
the audit log. Hits remain in the bounded in-memory ring; the review state is
not persisted across restarts.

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
