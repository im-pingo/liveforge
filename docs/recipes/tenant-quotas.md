# Tenant Quotas

The optional `quota` module applies per-tenant limits to media and AI work
inside one LiveForge process. It is deliberately stateless: concurrent limits
reject new work immediately, and cost metrics live in a bounded rolling window
that resets on restart. No database or shared counter is required, so the same
configuration works on a single node and on every cluster node.

## Endpoints

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `GET /api/v1/quota/status` | `server:read` | Tenant limits, live usage, rolling cost metrics, and rejection counters |

JSON responses use `Cache-Control: no-store`.

## Configuration

```yaml
quota:
  enabled: true
  window: 1h
  tenants:
    - name: tenant-a
      stream_pattern: "live/*"
      max_publishers: 10
      max_subscribers: 100
      max_analyze_sessions: 2
      max_voice_calls: 4
      max_capture_bytes: 1073741824
```

- `enabled` and `window` require a restart; the `tenants` list is hot.
- `window` is the rolling period for cost metrics. It accepts `1m`–`24h` and
  defaults to `1h`.
- Tenant names are unique, at most 64 bytes, and are the stable identity used
  in status output and admission accounting.

## Matching

Tenants are evaluated in order and the first matching `stream_pattern` wins.
Patterns use Go glob syntax (`path.Match`) against the complete stream key; a
bare `*` matches every stream. Streams that match no tenant are unmanaged:
they are not limited and do not appear in quota status.

During a reload, tenants that keep their name keep their live counts and
rolling metrics. Removed tenants drop their state; active admissions for a
removed tenant are released as no-ops when the publisher, subscriber, session,
or call ends.

## Limits and enforcement

| Limit | Enforced at | Rejection |
| --- | --- | --- |
| `max_publishers` | Synchronous `EventPublish` hook at priority 15, after authentication | The publish is rejected at the protocol layer |
| `max_subscribers` | Synchronous `EventSubscribe` hook at priority 15 | The subscribe is rejected at the protocol layer |
| `max_analyze_sessions` | Manual `POST /api/v1/analyze/sessions` and automatic sessions | Manual start returns HTTP 429; automatic sessions are skipped and counted |
| `max_voice_calls` | `POST /api/v1/voiceai/calls` | HTTP 429; the dialed call is hung up before the bridge is attached |
| `max_capture_bytes` | Capture API and in-process `CaptureService` requests | HTTP 429 for snapshots and clips; alarm enrichment records `snapshot_error`/`clip_error` and still emits the event |

A limit of `0` is unlimited. Concurrent limits count admissions, not bytes:
one publisher is one slot regardless of bitrate. `max_capture_bytes` compares
recorded artifact bytes over the rolling window before a new artifact is
created, so concurrent requests can overshoot the budget by the artifacts
already in flight; completed artifacts are authoritative for the next check.

Authentication runs first (priority 10), so requests rejected with 401 or 403
never consume tenant capacity. Quota rejections surface as
`core.ErrQuotaExceeded`; management endpoints map it to
`429 Too Many Requests`, and protocol servers reject the connection.

## Cost metrics

`GET /api/v1/quota/status` reports, per tenant:

- Live admissions: `publishers`, `subscribers`, `analyze_sessions`,
  `voice_calls`.
- Rolling window totals: `analyze_bytes` (encoded media submitted to the
  analysis backend), `capture_bytes` (completed snapshot and clip artifacts),
  and `voice_seconds` (connected voice AI bridge time, inbound and outbound).
- Lifetime counters: admitted publishers/subscribers and rejections by kind,
  summed under `totals`.

Window metrics are stored in 60 fixed buckets per tenant, so memory is bounded
regardless of traffic. Analysis bytes are recorded when a session ends, so a
long-running session appears in the window at teardown rather than
continuously.

```json
{
  "enabled": true,
  "window": "1h0m0s",
  "tenants": [
    {
      "name": "tenant-a",
      "stream_pattern": "live/*",
      "limits": {
        "max_publishers": 10,
        "max_subscribers": 100,
        "max_analyze_sessions": 2,
        "max_voice_calls": 4,
        "max_capture_bytes": 1073741824
      },
      "usage": {
        "publishers": 3,
        "subscribers": 12,
        "analyze_sessions": 1,
        "voice_calls": 0,
        "capture_bytes": 5242880,
        "analyze_bytes": 15728640,
        "voice_seconds": 420
      },
      "counters": {
        "admitted_publishers": 18,
        "admitted_subscribers": 44,
        "rejected_publishers": 0,
        "rejected_subscribers": 2,
        "rejected_analyze": 1,
        "rejected_voice": 0,
        "rejected_capture": 3
      }
    }
  ],
  "totals": {
    "admitted_publishers": 18,
    "admitted_subscribers": 44,
    "rejected_publishers": 0,
    "rejected_subscribers": 2,
    "rejected_analyze": 1,
    "rejected_voice": 0,
    "rejected_capture": 3
  }
}
```

## Backpressure

Quota enforcement is admission-time backpressure, not a queue. The media path
never waits for quota: publish and subscribe checks are constant-time counter
updates, and AI admission failures return immediately. Existing bounded queues
(`analyze.queue_size`, capture workers, the voice bridge queue) still absorb
short bursts; quota only caps how much work a tenant may hold at once.

## Limitations

- Counts are per process. A restart resets admissions and rolling metrics;
  cluster nodes enforce their own local view.
- Rolling metrics are not persisted and are not financial billing.
- Cost metrics cover analysis media, capture artifacts, and voice call time.
  Egress bandwidth and subscriber-seconds are not metered.
- Tenant removal during a reload drops that tenant's historical counters.

## Verification

```bash
CGO_ENABLED=0 go test ./module/quota ./module/analyze ./module/voiceai ./module/capture -count=1
CGO_ENABLED=0 go test ./config ./config/runtime -count=1
```
