# AI Data Persistence

Three AI modules can keep their records across restarts: `privacy` consent
decisions, `transcript` segments, and `moderation` hits. Persistence is
optional and disabled by default; without it those modules keep records in
memory only, bounded by their in-memory limits.

Each module has its own `persist` section with the same shape:

```yaml
privacy:
  enabled: true
  consent:
    persist:
      enabled: true
      storage: file
      path: data/privacy
      retention: 720h

transcript:
  enabled: true
  persist:
    enabled: true
    storage: s3
    retention: 168h

moderation:
  enabled: true
  persist:
    enabled: true
    storage: file
    path: data/moderation
    retention: 720h
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | restart | Enables durable storage for the module. |
| `storage` | `file` | restart | `file` (`local` is an alias) or `s3`. |
| `path` | empty | restart | Directory for file storage; required when `storage` is `file`. |
| `retention` | `0` | restart | Maximum age of stored records (1s to ten years). `0` keeps records until they are deleted. |

All persistence fields are restart settings. Reloading the configuration keeps
the open store; existing in-memory state is unaffected.

## Storage layout

- **File**: each record is one JSON file under `path`, named by the SHA-256
  hash of the record key (`<sha256>.json`). The file wraps the key and payload
  as `{"key": "...", "data": {...}}`, so arbitrary stream keys are safe as
  record keys and the store can rebuild keys on load. The directory is created
  on startup if needed.
- **S3**: each record is one object in the shared `storage.s3` bucket under a
  module namespace: `privacy/consent`, `transcript`, or `moderation/hits`.
  Object names are `<namespace>/<sha256>.json`. S3 storage validates the
  `storage.s3` section at config validation time; credentials come from the
  configured environment variables, as for artifact storage.
- Keys are bounded to 512 bytes and documents to 4 MiB. Storing anything other
  than valid JSON is rejected.

S3 is not required to be a dedicated bucket for AI data. The namespaces keep
the three modules apart inside one shared prefix. Use separate `path`
directories for file storage so namespaces do not collide.

## Behavior

The three modules share the same lifecycle rules:

- **Restore on `Init`**: every stored document is loaded before the module
  serves traffic. Restored records go through the same bounds as live data
  (`history_size` for moderation hits, `max_segments`/`max_bytes`/`max_streams`
  for transcripts, 4096 records for consent). Overflow is deleted from storage.
  Restored IDs advance the module's sequence so new records never collide.
- **Expiry**: `retention` is enforced by a prune on restore and by a background
  sweeper whose interval is half the retention window, clamped to 1s–5m.
  Expired records leave memory and their documents are deleted. Without
  `retention`, records stay until deleted by history eviction or an explicit
  erase.
- **Failure policy**: writes for new records are best-effort and record a
  sticky `last_error` in status while the in-memory record stays usable.
  Explicit mutations (consent changes, review updates, clears, erases) write
  storage first and return HTTP 503 without changing memory if storage fails.
  A corrupt stored document is skipped with `last_error`; a failure to list
  storage fails `Init` so the operator notices instead of silently starting
  empty.
- **Per-process scope**: each node owns its own store. Cluster nodes do not
  share consent, transcripts, or hits.

Module-specific notes:

- **Privacy consent**: every decision persists before memory is updated, and a
  corrupt consent record fails `Init` (compliance-grade: a lost denial must not
  silently revert to the default). Expired records revert their stream to
  `privacy.consent.default`. Withdrawal keeps the denial; `erase=true` or the
  erase-all endpoint removes the explicit record.
- **Transcript**: each stream's transcript is one document keyed by stream
  key. New segments are written after they enter memory. An explicit clear or
  erase-all deletes the document first; segment eviction deletes the document
  best-effort.
- **Moderation**: each hit is one document keyed by hit ID. Hits are restored
  oldest first and trimmed to `history_size`. Review updates persist first.
  Erase-all also deletes stored documents that are not in memory, so a hit
  restored into another node's memory or left behind by a failed delete cannot
  survive a wholesale erase.

## Status

Each module reports a `persist` object in its status endpoint
(`/api/v1/privacy/status`, `/api/v1/transcripts/status`,
`/api/v1/moderation/status`):

| Field | Meaning |
| --- | --- |
| `enabled` | Whether durable storage is active. |
| `backend` | `file` or `s3`; omitted when disabled. |
| `retention` | Configured retention string; omitted when zero. |
| `restored` | Records restored during `Init`. |
| `expired` | Records pruned for exceeding retention. |
| `last_error` | Most recent storage failure; sticky until the process restarts. |

## Export and erase

Each module exposes compliance export and erase endpoints. Export is intended
for archives and backups; the bounded per-item query endpoints remain the
day-to-day views. `format=ndjson` streams one record per line, which avoids
building one large JSON document.

| Module | Export | Erase one | Erase all |
| --- | --- | --- | --- |
| Privacy consent | `GET /api/v1/privacy/consent?format=json\|ndjson` (`privacy:manage`) | `DELETE /api/v1/privacy/consent/{stream_key}?erase=true` (`privacy:manage`) | `DELETE /api/v1/privacy/consent?confirm=erase_all` (`privacy:manage`) |
| Transcript | `GET /api/v1/transcripts/export?format=json\|ndjson` (`transcripts:write`) | `DELETE /api/v1/transcripts/{stream_key}` (`transcripts:write`) | `DELETE /api/v1/transcripts?confirm=erase_all` (`transcripts:write`) |
| Moderation hits | `GET /api/v1/moderation/export?format=json\|ndjson` (`moderation:review`) | `DELETE /api/v1/moderation/reviews/{hit_id}` (`moderation:review`) | `DELETE /api/v1/moderation/reviews?confirm=erase_all` (`moderation:review`) |

Responses:

- Privacy export: `{count, records}`; records are sorted by stream key.
- Transcript export: `{count, transcripts}` with `{stream_key, segments}` in
  stream-key order.
- Moderation export: `{count, hits}` oldest first, preserving the timeline.
- Erase responses: `{erased: n}` for erase-all; `{stream_key, erased}` or
  `{hit_id, erased}` for single erases. Erasing a missing record returns
  `erased: false`.

Wholesale erases require `confirm=erase_all`; a missing or wrong value returns
HTTP 400. Privacy mutations and moderation review mutations are audited.

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/export?format=ndjson" > moderation.ndjson

curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/moderation/reviews/7"

curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/privacy/consent/live/room-1?erase=true"
```

## Verification

```bash
CGO_ENABLED=0 go test ./config ./internal/docstore -count=1
CGO_ENABLED=0 go test ./module/privacy ./module/transcript ./module/moderation -run Persist -count=1
```

## Limitations

- Persistence is per process; there is no shared store across cluster nodes.
- Records are not encrypted at rest by LiveForge; use file permissions,
  storage encryption, and S3 bucket policy.
- File storage writes one file per record; very large transcript or hit counts
  multiply file count, so prefer S3 or bounded retention for high volume.
- The sweeper runs only while the process is up; expired documents that pile
  up while the server is stopped are pruned on the next `Init`.
