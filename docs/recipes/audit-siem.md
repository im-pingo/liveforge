# Audit Export to SIEM

The management audit store can forward every sanitized audit entry to a
syslog collector as newline-delimited JSON or ArcSight CEF. Forwarding is best
effort: events go through a bounded in-memory queue and are dropped while the
queue is full, so the request path never blocks on a slow or unreachable
collector. Durable local history remains available through
`api.audit.path` and the audit query API; the SIEM sink is an export, not the
source of truth.

The sink forwards the same entries returned by `GET /api/v1/audit`: content is
already bounded and sanitized, credentials and request bodies are never part of
an entry, and metadata keys that look like secrets are removed before memory,
disk, log, or SIEM delivery. All `api.audit.siem.*` settings require a restart.

## Configuration

```yaml
api:
  audit:
    max_entries: 1000
    siem:
      enabled: true
      network: tcp          # udp (default) or tcp
      address: "10.0.0.5:6514"
      format: cef           # json (default) or cef
      timeout: 2s           # dial and write timeout, 100ms..30s
      queue_size: 1024      # 16..65536 queued events
```

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Start the forwarding worker at API module startup |
| `network` | `udp` | `udp` sends one datagram per event; `tcp` writes newline-delimited events over a reconnecting stream |
| `address` | — | Collector `host:port`; required when enabled |
| `format` | `json` | `json` writes one JSON object per event; `cef` writes one ArcSight CEF line |
| `timeout` | `2s` | Dial and write deadline per attempt, `100ms`..`30s` |
| `queue_size` | `1024` | Bounded hand-off queue between the audit store and the worker, `16`..`65536` |

The API refuses to start when an enabled sink has an invalid network, format,
address, timeout, or queue size. A disabled sink ignores its remaining fields.

## Wire formats

JSON is the persisted NDJSON record shape:

```json
{"time":"2026-12-30T12:00:00Z","request_id":"req-1","principal":"alice","role":"operator","tenant":"acme","action":"stream.delete","resource":"streams/live/demo","result":"success","remote_addr":"192.0.2.10:5555","metadata":{"stream_key":"live/demo"}}
```

CEF uses device vendor and product `LiveForge`, the running server version as
device version, the audit action as event class ID and name, and these
extensions:

| Extension | Value |
| --- | --- |
| `rt` | Event time in Unix milliseconds |
| `suser` | Principal |
| `cs1Label=role` / `cs1` | Role |
| `cs2Label=tenant` / `cs2` | Tenant, omitted when empty |
| `cs3Label=requestId` / `cs3` | Request ID |
| `cs4Label=resource` / `cs4` | Resource |
| `src` | Remote host without port |
| `outcome` | Audit result such as `success` or `denied` |
| `msg` | Audit action |
| `cs5Label=metadata` / `cs5` | Sorted JSON object of metadata, omitted when empty |

Severity maps `success` and `allowed` to 3, `denied` to 6, `failure`,
`failed`, and `error` to 7, and any other result to 5. Header values escape
backslashes and pipes; extension values escape backslashes, equals signs, and
newlines. TCP writes append a newline; UDP writes send one event per datagram.

## Status, failures, and recovery

`GET /api/v1/security/status` includes `audit_siem`:

```json
{
  "enabled": true,
  "network": "tcp",
  "address": "10.0.0.5:6514",
  "format": "cef",
  "healthy": true,
  "sent_total": 42,
  "failed_total": 0,
  "dropped_total": 0
}
```

After a failed write `healthy` becomes false and `last_error` holds a bounded
message until the next successful write clears it. TCP connections are opened
lazily, closed on failure, retried once for the failed event, and reopened for
the next event; UDP failures close the socket so the next event dials again.
Because write success does not prove a collector consumed the event, treat
delivery as best effort and reconcile with local persistence when a guarantee
is required. During shutdown the API stops the worker after finishing an
in-flight write, bounded by `timeout`, and `audit_siem.enabled` reports false
once the store is closed.

Operator checklist:

- Point the sink at a test collector first and confirm events arrive.
- Keep `queue_size` large enough for audit bursts; watch `dropped_total`.
- Alert when `healthy` is false or `failed_total` climbs.
- Keep syslog transport on a trusted network segment; the sink uses plain UDP
  or TCP and does not encrypt or authenticate transport.

The checked-in `configs/liveforge.yaml` is for local development only: it
disables TLS and authentication and uses `admin/admin`. Never expose it
publicly unchanged; follow [rbac-audit](rbac-audit.md) and
[auth-and-tls](auth-and-tls.md) when enabling audit export.
