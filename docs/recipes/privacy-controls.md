# Privacy Controls

The optional `privacy` module adds two controls to the AI surface:

- **PII redaction** of bounded text before it is stored or returned, covering rolling transcripts and moderation hit text.
- **Per-stream AI consent** with purpose-level grants for media analysis, transcript storage, and call recording.

The module never touches media. Redaction runs on short text fields (transcript segments and moderation hits), and consent answers are in-process lookups used by the modules that start AI work.

## Configuration

```yaml
privacy:
  enabled: true
  redaction:
    enabled: true
    patterns: [email, credit_card, phone]
    custom:
      - name: ssn
        pattern: '\b\d{3}-\d{2}-\d{4}\b'
  consent:
    default: allow
    persist:
      enabled: true
      storage: file
      path: data/privacy
      retention: 720h
```

| Setting | Reload | Notes |
| --- | --- | --- |
| `privacy.enabled` | restart | Registers the module and its endpoints. |
| `privacy.redaction.enabled` | hot | Defaults to true when the module is enabled. |
| `privacy.redaction.patterns` | hot | Built-ins: `email`, `credit_card`, `ipv4`, `phone`. At most 32, no duplicates. |
| `privacy.redaction.custom` | hot | At most 16 RE2 expressions with lowercase names (`^[a-z][a-z0-9_]{0,31}$`) and patterns up to 512 bytes. |
| `privacy.consent.default` | hot | `allow` or `deny` for streams without an explicit record. Defaults to `allow`. |
| `privacy.consent.persist` | restart | Optional durable consent registry; see [Persistence](#persistence). |

Custom patterns run before the built-ins so a specific identifier format (for example an SSN or national ID) is not swallowed by the broader phone matcher. Built-ins then run in the configured order. Every match is replaced with a typed marker such as `[redacted:email]`, `[redacted:credit_card]`, or `[redacted:ssn]`.

Redaction is best-effort pattern matching, not named-entity recognition. Treat it as a safety net for stored text, not as a guarantee that every identifier is removed.

## Consent

A consent record covers one stream key and one or more purposes:

| Purpose | Gates |
| --- | --- |
| `analyze` | Automatic and manual analysis sessions. |
| `transcript` | Transcript storage from analysis events, HTTP ingest, and voice call transcription. |
| `recording` | Voice AI call recording (which feeds transcription). |

Rules:

- Status is `granted` or `denied`.
- A grant with an empty `purposes` list covers all purposes.
- A denial always stores no granted purposes; `DELETE` withdraws consent by recording a denial.
- Streams without a record resolve to `privacy.consent.default`.
- Records are bounded to 4096 streams and survive a configuration reload. With `privacy.consent.persist.enabled` they also survive restarts; without it they are lost on restart.
- Withdrawal keeps the denial record so modules cannot silently fall back to the default after a restart. `DELETE` with `erase=true` removes the explicit record instead and returns the stream to the configured default.

Enforcement:

- `analyze`: automatic sessions are skipped and counted in `analyze.consent_skips`; manual starts return HTTP 403 with `consent denied for AI processing`.
- `transcript`: analysis segments are dropped and counted in `transcript.consent_drops`; HTTP ingest returns HTTP 403; in-process append returns `core.ErrConsentDenied`, so voice call transcription is skipped.
- `voiceai`: call recording is skipped and counted in `voiceai.consent_skips`; the call itself continues.

## API

| Method and path | Permission | Behavior |
| --- | --- | --- |
| `GET /api/v1/privacy/status` | `server:read` | Redaction patterns, consent default, record count, and durable storage status. |
| `GET /api/v1/privacy/consent` | `privacy:manage` | Export every explicit record as JSON (`{count, records}`) or `ndjson` with `format=ndjson`. |
| `DELETE /api/v1/privacy/consent?confirm=erase_all` | `privacy:manage` | Erase every explicit record from memory and durable storage. Audited. |
| `GET /api/v1/privacy/consent/{stream_key}` | `streams:read` | Effective record; `default: true` when no explicit record exists. |
| `PUT /api/v1/privacy/consent/{stream_key}` | `privacy:manage` | Set a decision. Audited. |
| `DELETE /api/v1/privacy/consent/{stream_key}` | `privacy:manage` | Withdraw consent (deny all purposes); with `erase=true`, delete the explicit record and return `{stream_key, erased}`. Audited. |

`PUT` body:

```json
{"status": "granted", "purposes": ["analyze", "transcript"], "note": "subject consent form 42"}
```

`status` is required; `purposes` is optional (empty grants all); `note` is at most 512 bytes. The authenticated principal is stored as `updated_by`. Responses use `Cache-Control: no-store`.

## Persistence

`privacy.consent.persist` stores each explicit consent decision as one JSON document keyed by the stream key. Enabling it is compliance-grade: every `PUT`, `DELETE`, and erase writes to storage before it updates memory, and a storage failure returns HTTP 503 without changing the in-memory decision. A grant or withdrawal therefore never looks stored when a restart would lose it.

- `storage` is `file` (the default; `local` is an alias) or `s3`. File storage writes one document per stream under `path`; S3 uses the shared `storage.s3` backend under the `privacy/consent` namespace and is validated against the S3 configuration.
- `retention` (for example `720h`, up to ten years; zero keeps records until deleted) prunes records older than the window when they are read or written and on restore. A record that expires reverts its stream to `privacy.consent.default`, so a stale denial cannot outlive the window; exported or retained decisions should be archived before expiry.
- On `Init` every stored record is loaded and validated. A corrupt or `key`-mismatched record fails `Init` rather than silently dropping a denial. Records are capped at 4096; the oldest overflow is deleted.
- `GET /api/v1/privacy/status` reports `persist.enabled`, `persist.backend`, `persist.retention`, `persist.restored`, `persist.expired`, and a sticky `persist.last_error` for the most recent storage failure.
- Persistence settings are restart settings. Reloading the configuration keeps the open store and the loaded records.

Export and erase all explicit records:

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/privacy/consent?format=ndjson" > consent.ndjson

curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/privacy/consent/live/room-1?erase=true"

curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/privacy/consent?confirm=erase_all"
```

## Verification

```bash
CGO_ENABLED=0 go test ./module/privacy ./config -count=1
CGO_ENABLED=0 go test ./module/analyze ./module/transcript ./module/moderation ./module/voiceai -count=1
CGO_ENABLED=0 go test ./module/privacy ./module/transcript ./module/moderation -run Persist -count=1
```

## Limitations

- Redaction uses regular expressions over bounded text; there is no model-based detection, and images or audio are not redacted.
- Consent records are per process; when persistence is enabled each node keeps its own store and cluster nodes do not share consent decisions.
- Withdrawal stops future storage and AI work but does not delete segments or hits already retained; clear them with the transcript, moderation, or erase-all endpoints or wait for retention.
- Persistence applies to consent records only; the transcript and moderation modules have their own `persist` settings for stored segments and hits.
