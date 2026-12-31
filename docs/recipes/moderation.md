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
  slate_stream: "live/backup"
  slate_duration: 30s
  persist:
    enabled: true
    storage: file
    path: data/moderation
    retention: 720h
  rules:
    - type: moderation
      label: nsfw
      min_score: 0.8
      action: slate
    - type: moderation
      label: profanity
      min_score: 0.8
      action: mute
      duration: 3s
    - type: moderation
      label: violence
      min_score: 0.9
      action: kick
  policies:
    - stream_pattern: "live/room-42"
      cooldown: 10s
      slate_stream: "live/room-42-backup"
      slate_duration: 20s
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
| `slate_stream` | empty | hot | Backup stream key played by rules with `action: slate`. |
| `slate_duration` | `30s` | hot | Maximum time a slate stays on air (0–10m). |
| `rules` | empty | hot | Default ordered rules for streams that match no policy; the first match wins. |
| `policies` | empty | hot | Ordered per-room policies; the first matching `stream_pattern` wins. |
| `persist` | disabled | restart | Optional durable hit storage (file or s3) with retention; see [Persistence](#persistence). |

Rule fields:

- `type` (required): analysis event `type`, matched case-insensitively.
- `label` (optional): must appear in the event `labels`, matched case-insensitively.
- `min_score` (optional): minimum event `confidence`, 0–1.
- `action`: `event` (default) records and emits only; `kick` disconnects the publisher that produced the matching window; `mute` replaces viewer audio in the matched window with pre-encoded silence frames; `cut` drops viewer output until the next keyframe at or after the window end; `slate` disconnects the publisher and plays `slate_stream` for up to `slate_duration`. `mute`, `cut`, and `slate` change viewer output only — internal consumers such as recording, DVR, and analysis are unaffected by mute and cut.
- `duration` (optional): action window for `mute` and `cut` when the analysis event has no `start_ms`/`end_ms` bounds (0–10m; default 5s).

### Per-room policies

`policies` let one node apply different rules to different rooms. Each entry
matches `stream_pattern` against the complete stream key, in order; the first
match wins and uses that policy's `rules` and `cooldown`. Streams that match no
policy fall back to the top-level `rules` and `cooldown`. When `policies` are
present, the top-level `rules` may be empty: unmatched streams are then ignored
instead of falling back.

The top-level `stream_pattern` still gates the module: a stream outside it is
never evaluated. A policy's `slate_stream` and `slate_duration` fall back to
the top-level values when empty or zero. `enabled` and `history_size` require
a restart; policies, rules, cooldowns, and slate settings are hot and apply to
the next analyzed window.

## Behavior

On each `EventAnalysisResult`, LiveForge evaluates the rules against every returned event. A matching rule records a bounded hit (text capped at 512 bytes), emits `EventModeration` (notify event `on_moderation`), and applies the action. Cooldown suppresses repeated hits for the same stream and rule.

A `kick` verifies that the stream still has the publisher and generation that produced the window; a replacement publisher is never disconnected. It then closes the publisher, removes it if still current, and emits `EventPublishStop` with `protocol: moderation`, so analysis and record sessions finalize normally.

A `mute` or `cut` resolves the media DTS window from the event `start_ms`/`end_ms`, then from the analysis result's `window` (`core.AnalysisWindow`), then from the rule `duration` starting at the stream's live DTS. It installs a viewer-only output directive on the stream, which never affects internal consumers. Mute replaces audio in the window with pre-encoded silence (G.711 A-law `0xD5`, G.711 μ-law `0xFF`, Opus `F8 FF FE`; other codecs drop the frame). Cut drops frames from the window start until the first video keyframe at or after the window end, then resumes every viewer there. Pair these actions with `stream.delay_ms` so the matched window is still ahead of viewers when the analysis result arrives; see [pre-air moderation](pre-air-moderation.md).

A `slate` verifies the stream and publisher generation, requires `slate_stream` to be publishing and viewer-ready, disconnects the offending publisher, and republishes the backup source into the stream through an internal publisher for up to `slate_duration`. The backup's GOP cache is replayed and DTS is rebased to the target's live clock; the event carries `slate`, `slate_stream`, `slate_duration_ms`, and `replaced_publisher`. When the slate ends the stream waits for a new publisher. If the backup is unavailable the original publisher stays on air and the hit records `applied: false`.

## Endpoints

- `GET /api/v1/moderation/status` (`server:read`, `Cache-Control: no-store`): `enabled`, `stream_pattern`, `rules`, `policies`, `hits`, `kicks`, `mutes`, `cuts`, `slates`, `suppressed`, `retained`, `open`, `reviewed`, `last_error`, and `persist`.
- `GET /api/v1/moderation/events` (`server:read`): retained hits newest first; optional `stream_key`, `status`, and `limit` (default 100).
- `GET /api/v1/moderation/reviews` (`server:read`): the review queue, defaulting to `status=open`; accepts `status=open|acknowledged|resolved|all`, `stream_key`, and `limit`.
- `POST /api/v1/moderation/reviews/{hit_id}` (`moderation:review`, audited): body `{"status":"acknowledged"|"resolved"|"open","note":"..."}`. Reopening clears the reviewer, note, and review timestamp; resolving without a new note keeps the previous note.
- `POST /api/v1/moderation/actions` (`moderation:review`, audited): apply `mute`, `cut`, or `slate` to a retained hit's stream on demand; see [Manual actions](#manual-actions).
- `DELETE /api/v1/moderation/reviews/{hit_id}` (`moderation:review`): erase one hit from memory and durable storage; returns `{hit_id, erased}`.
- `DELETE /api/v1/moderation/reviews?confirm=erase_all` (`moderation:review`): erase every retained hit; returns `{erased}`.
- `GET /api/v1/moderation/export` (`moderation:review`): export every retained hit oldest first as JSON (`{count, hits}`) or `ndjson` with `format=ndjson`.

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
the audit log. Hits remain in the bounded history (`history_size`) and are
restored on restart when `moderation.persist` is enabled; otherwise the review
state does not survive a restart.

## Manual actions

The review queue can also act on a stream without waiting for the next rule
match. `POST /api/v1/moderation/actions` resolves the retained hit, applies the
action to its stream at the current live DTS, and records the outcome in an
`on_moderation` event with `manual: true` and the authenticated token name as
`operator`:

```bash
# Mute viewer audio for two seconds from the current live position.
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"hit_id":"7","action":"mute","duration_ms":2000}' \
  "http://127.0.0.1:8090/api/v1/moderation/actions"

# Cut viewer output until the next keyframe, using the default five-second window.
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"hit_id":"7","action":"cut"}' \
  "http://127.0.0.1:8090/api/v1/moderation/actions"

# Switch to a specific slate source for ten seconds.
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"hit_id":"7","action":"slate","slate_stream":"live/backup","duration_ms":10000}' \
  "http://127.0.0.1:8090/api/v1/moderation/actions"
```

- `hit_id` and `action` are required. `action` is case-insensitive and accepts
  `mute`, `cut`, or `slate`.
- `duration_ms` is optional and bounded to 100–300000. Mute and cut default to
  five seconds of viewer directive; slate defaults to the resolved policy's
  `slate_duration` (top level or per-room) and overrides it when supplied.
- `slate_stream` is only valid with `slate`. It overrides the policy
  `slate_stream` for this action; the source must already be publishing and
  viewer-ready.
- The response is the applied outcome: `hit_id`, `stream_key`, `action`,
  `applied`, `kicked`, `window_start_ms`, `window_end_ms`, `duration_ms`,
  `slate_stream`, `manual`, and `operator`.
- Errors are JSON `{"error": "..."}` with `Cache-Control: no-store`: 400 for an
  invalid action, duration, slate configuration, or request body; 404 for an
  unknown hit; 409 when the stream is not publishing, the slate source is not
  ready, or the action cannot be applied.

Manual actions use the same viewer-only directive path as rule actions, so
recording, DVR, and analysis keep the live stream. The console exposes the same
calls as one-click `Mute`, `Cut`, and `Slate` buttons on each moderation row,
with an inline thumbnail of the newest ready snapshot for the stream; see
[console AI operations](console-ai-operations.md).

## Persistence

Setting `moderation.persist.enabled` stores one JSON document per hit, keyed by
the hit ID, and restores it on `Init`:

- `storage` is `file` (the default; `local` is an alias) or `s3`. File storage
  writes one document per hit under `path`; S3 uses the shared `storage.s3`
  backend under the `moderation/hits` namespace and is validated against the
  S3 configuration.
- New hits are written best-effort after they enter the bounded history: a
  storage failure sets a sticky `persist.last_error` while the hit stays in
  memory and continues to drive its action. Review updates persist first and
  return HTTP 503 without changing memory if the write fails.
- Restored hits are ordered oldest first and trimmed to `history_size`; the
  trimmed overflow documents are deleted. The ID sequence continues after the
  highest restored numeric ID.
- `persist.retention` (zero keeps hits until deleted) expires hits by age on
  restore and through a background sweeper; expired hits leave memory and their
  documents are deleted. This is independent of the in-memory `history_size`.
- Evicting the oldest hit, erasing one hit, and erase-all delete the durable
  documents; a storage failure returns HTTP 503 and leaves memory unchanged.
  Erase-all also deletes any stored document not present in memory.
- A corrupt stored document is skipped with `persist.last_error`; a document
  store load failure fails `Init`.
- `GET /api/v1/moderation/status` reports `persist.enabled`, `persist.backend`,
  `persist.retention`, `persist.restored`, `persist.expired`, and
  `persist.last_error`.

Export and erase for compliance:

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/export?format=ndjson" > moderation.ndjson

curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/reviews/7"

curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/reviews?confirm=erase_all"
```

Export lists hits oldest first so a compliance archive preserves the timeline.
Erasing a hit bypasses the review queue, so export first when the record must
be retained for audit.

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
    "action": "mute",
    "kicked": false,
    "applied": true,
    "window_start_ms": 120000,
    "window_end_ms": 123000
  }
}
```

Hits expose the same fields: `action` (`event`, `kick`, `mute`, `cut`, or
`slate`), `kicked`, `applied`, `window_start_ms`, `window_end_ms`, and
`slate_stream`. Manual actions add `manual: true` and `operator` to the event.

## Safety

Kick, slate, mute, and cut are opt-in per rule. The module never deletes
streams or recordings. Kick and slate disconnect only the publisher whose ID
and generation match the analyzed window; slate also requires a ready backup
stream. Mute and cut only change viewer output and are bounded by the window
and the stream's retained ring buffer.
