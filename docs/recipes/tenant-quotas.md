# Tenant Quotas

The optional `quota` module applies per-tenant limits to media and AI work.
It is deliberately stateless: concurrent limits reject new work immediately,
and cost metrics live in a bounded rolling window that resets on restart
unless `quota.persist` is enabled. No database or shared counter is required,
so the same configuration works on a single node and on every cluster node.
With `quota.scope: cluster`, nodes exchange usage through `cluster.peers` so
limits apply across the cluster.

## Endpoints

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `GET /api/v1/quota/status` | `server:read` | Tenant limits, live usage, rolling cost metrics, and rejection counters |
| `GET /api/v1/tenants` | `tenants:read` | Tenant summaries with limits, usage, bound management tokens, API key count, and audit entries |

JSON responses use `Cache-Control: no-store`.

## Configuration

```yaml
quota:
  enabled: true
  window: 1h
  scope: local # or cluster
  tenants:
    - name: tenant-a
      stream_pattern: "live/*"
      max_publishers: 10
      max_subscribers: 100
      max_analyze_sessions: 2
      max_voice_calls: 4
      max_capture_bytes: 1073741824
  persist:
    enabled: true
    path: "/var/lib/liveforge/quota.json"
    interval: 30s
```

- `enabled`, `window`, `scope`, and `persist` require a restart; the `tenants`
  list is hot.
- `scope` is `local` (default) or `cluster`. `cluster` requires
  `cluster.peers.enabled`; see [Cluster scope](#cluster-scope).
- `window` is the rolling period for cost metrics. It accepts `1m`–`24h` and
  defaults to `1h`.
- Tenant names are unique, at most 64 bytes, and are the stable identity used
  in status output and admission accounting.

## Persistence

`quota.persist` stores admitted/rejected counters and the rolling capture,
analyze, and voice usage window as one bounded JSON document so limits survive
restarts. The file is replaced atomically (temp file plus rename, mode 0600)
every `interval` (default 30s) and once more on shutdown. A corrupt, oversized,
symlinked, or non-regular state file fails startup instead of silently resetting
counters. `GET /api/v1/quota/status` then reports a `persist` object with
`enabled`, `healthy`, `last_saved_at`, and a bounded `last_error`; an unhealthy
state keeps memory authoritative and retries on the next interval.

## Matching

Tenants are evaluated in order and the first matching `stream_pattern` wins.
Patterns use Go glob syntax (`path.Match`) against the complete stream key; a
bare `*` matches every stream. Streams that match no tenant are unmanaged:
they are not limited and do not appear in quota status.

Management tokens (`api.auth.tokens[].tenant`) and API keys (`POST
/api/v1/auth/api-keys` with `tenant`) can be bound to one tenant. A tenant
principal lists and manages only that tenant's streams, reads its own tenant
entry, QoE summaries for its tenant, and its tenant's API keys; other requests
return 403.

During a reload, tenants that keep their name keep their historical counters
and rolling metrics, and every live attachment is re-matched against the new
tenant list. A tenant renamed or re-added by a reload counts work that is
still live, and releases decrement whichever tenant matches at release time.
Attachments that match no tenant stay tracked as unmanaged and count again if
a later reload covers them. Removed tenants drop their historical counters and
any pending publish reservations.

## Limits and enforcement

| Limit | Enforced at | Rejection |
| --- | --- | --- |
| `max_publishers` | Synchronous `EventPublish` hook at priority 15, after authentication | The publish is rejected at the protocol layer |
| `max_subscribers` | Synchronous `EventSubscribe` hook at priority 15 | The subscribe is rejected at the protocol layer |
| `max_analyze_sessions` | Manual `POST /api/v1/analyze/sessions` and automatic sessions | Manual start returns HTTP 429; automatic sessions are skipped and counted |
| `max_voice_calls` | `POST /api/v1/voiceai/calls` | HTTP 429; the dialed call is hung up before the bridge is attached |
| `max_capture_bytes` | Capture API and in-process `CaptureService` requests | HTTP 429 for snapshots and clips; alarm enrichment records `snapshot_error`/`clip_error` and still emits the event |

A limit of `0` is unlimited. Concurrent limits count slots, not bytes: one
publisher is one slot regardless of bitrate. `max_capture_bytes` compares
recorded artifact bytes over the rolling window before a new artifact is
created, so concurrent requests can overshoot the budget by the artifacts
already in flight; completed artifacts are authoritative for the next check.

Authentication runs first (priority 10), so requests rejected with 401 or 403
never consume tenant capacity.

### Publisher and subscriber accounting

The synchronous hooks only admit. Live publisher and subscriber usage comes
from the stream hub itself: a publisher counts while it is attached to a stream
and a subscriber counts while its protocol session is attached, whatever
protocol carries it. Releases therefore follow the media, not the lifecycle
events, so a stop event that is delayed or never delivered cannot leak a slot,
and a playlist or segment request that is authorized without attaching a
subscriber (HLS, DASH) consumes nothing.

Between admission and attachment, an admitted publish holds a per-stream
reservation for up to 10 seconds, so concurrent publishes cannot overshoot the
limit. Tenants with `max_publishers: 0` (unlimited) take no reservation.
Republishing onto a stream that already has a publisher or reservation takes
no second slot. A reservation is released when the publisher attaches or when
it expires.

Subscriber admission is a soft check. HLS and DASH authorize a session through
the same hook without attaching a subscriber, so concurrent subscribes can
briefly overshoot `max_subscribers` until their attachments settle; steady-state
usage and releases are exact.

Cluster relays are not tenant usage: a publisher that arrives through a
verified cluster relay and a subscriber that is a relay leg feeding another
node are excluded, so a stream counts once, on the node where the client is
connected. RTMP and SRT relays are recognized by the role-separated HMAC
`cluster_relay` marker signed with `cluster.relay_token` (`publish` for
forward pushes, `play` for origin pulls), and RTP/GB28181 relays by their
authenticated signaling. RTSP relays carry no marker and still count on the
receiving node. Quota rejections surface as
`core.ErrQuotaExceeded`; management endpoints map it to
`429 Too Many Requests`, and protocol servers reject the connection.

## Cost metrics

`GET /api/v1/quota/status` reports `scope` and, per tenant:

- Live usage on this node: `publishers`, `subscribers`, `analyze_sessions`,
  `voice_calls`.
- Rolling window totals: `analyze_bytes` (encoded media submitted to the
  analysis backend), `capture_bytes` (completed snapshot and clip artifacts),
  and `voice_seconds` (connected voice AI bridge time, inbound and outbound).
- Lifetime counters: attached publishers/subscribers
  (`admitted_publishers`, `admitted_subscribers`) and rejections by kind,
  summed under `totals`.
- With `cluster.peers` enabled, `cluster_usage` (the fresh usage peers report
  for the tenant) and a top-level `peers` list with each peer's `fresh`,
  `last_success`, and bounded `error`.

Window metrics are stored in 60 fixed buckets per tenant, so memory is bounded
regardless of traffic. Analysis bytes are recorded when a session ends, so a
long-running session appears in the window at teardown rather than
continuously.

```json
{
  "enabled": true,
  "window": "1h0m0s",
  "scope": "local",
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

## Cluster scope

With `quota.scope: local`, each node enforces limits against its own usage, so
a tenant limit of 10 publishers allows up to 10 per node.

With `quota.scope: cluster` and `cluster.peers` enabled, every admission adds
the usage that fresh peers last reported for the tenant:

```yaml
cluster:
  relay_token: "${LIVEFORGE_CLUSTER_RELAY_TOKEN}"
  origin:
    enabled: true
  peers:
    enabled: true
    node_id: edge-1
    members: [10.0.0.2:8090, 10.0.0.3:8090]
    sync_interval: 5s
    stale_after: 15s
quota:
  enabled: true
  scope: cluster
```

- Each node serves only its local usage at
  `GET /api/v1/cluster/peer/state`, authenticated with `cluster.relay_token`,
  so usage is never counted twice.
- A peer that has not answered within `stale_after` stops counting. A
  partition therefore degrades toward per-node limits rather than blocking
  admission.
- The view is eventually consistent: two nodes admitting in the same sync
  interval can together exceed a limit by up to the work each admitted since
  its last exchange. Use local scope with per-node limits where a hard cap
  matters more than a shared budget.
- Rolling cost metrics (`capture_bytes`, `analyze_bytes`, `voice_seconds`) and
  concurrent AI sessions are exchanged the same way.

See [cluster relay operations](cluster-relay-operations.md#peer-exchange) for
the peer exchange itself.

## Limitations

- Counts are held in memory. Without `quota.persist`, a restart resets
  admissions and rolling metrics; without `quota.scope: cluster`, cluster
  nodes enforce their own local view.
- RTSP cluster relays are not marked and count as tenant usage on the receiving
  node.
- Rolling metrics are not persisted and are not financial billing.
- Cost metrics cover analysis media, capture artifacts, and voice call time.
  Egress bandwidth and subscriber-seconds are not metered.
- Tenant removal during a reload drops that tenant's historical counters and
  pending publish reservations.
- `max_subscribers` admission is a soft check: a burst of concurrent subscribes
  can briefly overshoot the limit before attachments are reported.

## Verification

```bash
CGO_ENABLED=0 go test ./module/quota ./module/analyze ./module/voiceai ./module/capture -count=1
CGO_ENABLED=0 go test ./core -run 'TestStreamHubUsageObserver|TestStreamUsageObserver' -count=1
CGO_ENABLED=0 go test ./module/cluster -run 'TestPeer|TestAIEvent' -count=1
CGO_ENABLED=0 go test ./config ./config/runtime -count=1
```
