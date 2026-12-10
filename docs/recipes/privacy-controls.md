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
```

| Setting | Reload | Notes |
| --- | --- | --- |
| `privacy.enabled` | restart | Registers the module and its endpoints. |
| `privacy.redaction.enabled` | hot | Defaults to true when the module is enabled. |
| `privacy.redaction.patterns` | hot | Built-ins: `email`, `credit_card`, `ipv4`, `phone`. At most 32, no duplicates. |
| `privacy.redaction.custom` | hot | At most 16 RE2 expressions with lowercase names (`^[a-z][a-z0-9_]{0,31}$`) and patterns up to 512 bytes. |
| `privacy.consent.default` | hot | `allow` or `deny` for streams without an explicit record. Defaults to `allow`. |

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
- Records are bounded to 4096 streams, survive a configuration reload, and are lost on restart.

Enforcement:

- `analyze`: automatic sessions are skipped and counted in `analyze.consent_skips`; manual starts return HTTP 403 with `consent denied for AI processing`.
- `transcript`: analysis segments are dropped and counted in `transcript.consent_drops`; HTTP ingest returns HTTP 403; in-process append returns `core.ErrConsentDenied`, so voice call transcription is skipped.
- `voiceai`: call recording is skipped and counted in `voiceai.consent_skips`; the call itself continues.

## API

| Method and path | Permission | Behavior |
| --- | --- | --- |
| `GET /api/v1/privacy/status` | `server:read` | Redaction patterns, consent default, and record count. |
| `GET /api/v1/privacy/consent/{stream_key}` | `streams:read` | Effective record; `default: true` when no explicit record exists. |
| `PUT /api/v1/privacy/consent/{stream_key}` | `privacy:manage` | Set a decision. Audited. |
| `DELETE /api/v1/privacy/consent/{stream_key}` | `privacy:manage` | Withdraw consent (deny all purposes). Audited. |

`PUT` body:

```json
{"status": "granted", "purposes": ["analyze", "transcript"], "note": "subject consent form 42"}
```

`status` is required; `purposes` is optional (empty grants all); `note` is at most 512 bytes. The authenticated principal is stored as `updated_by`. Responses use `Cache-Control: no-store`.

## Verification

```bash
CGO_ENABLED=0 go test ./module/privacy ./config -count=1
CGO_ENABLED=0 go test ./module/analyze ./module/transcript ./module/moderation ./module/voiceai -count=1
```

## Limitations

- Redaction uses regular expressions over bounded text; there is no model-based detection, and images or audio are not redacted.
- Consent records are in memory and per process; cluster nodes do not share them.
- Withdrawal stops future storage and AI work but does not delete segments or hits already retained; clear them with the transcript delete endpoint or wait for retention.
