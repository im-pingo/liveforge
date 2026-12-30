# Multi-Tenant Usage Billing

The optional `billing` module meters per-tenant usage over calendar-month
billing periods and prices it against a configured rate card. It meters
publisher and subscriber live time, voice AI call time, bytes submitted to
analysis backends, and completed capture artifact bytes — the same quantities
the quota module enforces — and keeps the twelve newest closed periods for
statements. Amounts are integer micros (1e-6 currency units), so no
floating-point rounding is involved. Billing produces statements and CSV
exports only: it does not issue invoices, collect payments, or compute tax.

Billing resolves each stream's tenant through the quota module's tenant table
(`quota.tenants` ordered glob match; unmatched streams belong to the `default`
tenant). Run it alongside `quota`; without quota every stream is the `default`
tenant.

## Endpoints

| Endpoint | Permission | Purpose |
| --- | --- | --- |
| `GET /api/v1/billing/status` | `billing:read` | Configuration summary, current period bounds, plans, bindings, history periods, persist health |
| `GET /api/v1/billing/usage` | `billing:read` | Priced statements and totals for one period |
| `GET /api/v1/billing/usage.csv` | `billing:read` | The same statements as a CSV download |

The viewer and operator roles include `billing:read`; admin implies it. JSON
and CSV responses use `Cache-Control: no-store`. When `billing.enabled` is
false the endpoints are still registered but report `enabled: false` with no
statements.

The endpoints accept these query parameters:

| Query | Default | Meaning |
| --- | --- | --- |
| `period` | current period | Billing period in `YYYY-MM` form; a malformed or future period returns 400 |
| `tenant` | all tenants | Restrict statements (and CSV rows) to one tenant name |

Tenant-bound principals (tokens and API keys with a `tenant`) may read
`GET /api/v1/billing/status`, and may read `usage` or `usage.csv` only with
`tenant=<their tenant>`; any other billing request is denied with 403.

`GET /api/v1/billing/usage` returns the period view:

```json
{
  "enabled": true,
  "currency": "USD",
  "timezone": "UTC",
  "period": "2026-12",
  "start": "2026-12-01T00:00:00Z",
  "end": "2027-01-01T00:00:00Z",
  "current": true,
  "statements": [
    {
      "tenant": "tenant-a",
      "plan": "pro",
      "base_fee_micros": 49000000,
      "usage": {
        "publisher_seconds": 361800,
        "subscriber_seconds": 0,
        "voice_seconds": 3600,
        "analyze_bytes": 5905580032,
        "capture_bytes": 1073741824
      },
      "charges": {
        "publisher_hours": {"quantity": 361800, "included": 360000, "billable": 1800, "micros": 10000},
        "subscriber_hours": {"quantity": 0, "included": 0, "billable": 0, "micros": 0},
        "voice_hours": {"quantity": 3600, "included": 0, "billable": 3600, "micros": 50000},
        "analyze_gib": {"quantity": 5905580032, "included": 5368709120, "billable": 536870912, "micros": 50000},
        "capture_gib": {"quantity": 1073741824, "included": 2147483648, "billable": 0, "micros": 0}
      },
      "usage_micros": 110000,
      "total_micros": 49110000
    }
  ],
  "totals": {"base_fee_micros": 49000000, "usage_micros": 110000, "total_micros": 49110000}
}
```

`GET /api/v1/billing/usage.csv` returns the same statements with
`Content-Type: text/csv; charset=utf-8` and
`Content-Disposition: attachment; filename="billing-<period>.csv"`:

```
period,currency,tenant,plan,publisher_seconds,subscriber_seconds,voice_seconds,analyze_bytes,capture_bytes,publisher_charge_micros,subscriber_charge_micros,voice_charge_micros,analyze_charge_micros,capture_charge_micros,base_fee_micros,usage_micros,total_micros
2026-12,USD,tenant-a,pro,0,0,3600,5905580032,0,0,0,50000,50000,0,49000000,100000,49100000
```

A malformed `period` returns 400 with a JSON `{"error": "..."}` body for both
endpoints.

## Configuration

```yaml
billing:
  enabled: true
  currency: USD
  timezone: UTC
  default_plan: free
  plans:
    - name: free
      included_publisher_hours: 10
      included_subscriber_hours: 100
    - name: pro
      base_fee_micros: 49000000
      included_publisher_hours: 100
      included_subscriber_hours: 1000
      included_voice_hours: 10
      included_analyze_gib: 5
      included_capture_gib: 2
      publisher_hour_micros: 20000
      subscriber_hour_micros: 1000
      voice_hour_micros: 50000
      analyze_gib_micros: 100000
      capture_gib_micros: 10000
  tenants:
    - name: tenant-a
      plan: pro
  persist:
    enabled: true
    path: "data/billing/state.json"
    interval: 30s
```

`enabled`, `currency`, `timezone`, and `persist` require a restart. `plans`,
`default_plan`, and `tenants` are hot-reloadable: a reload rebinds tenants,
re-matches live streams against the quota tenant table, and prices subsequent
accrual with the new rate card. Usage already accrued in the period is kept
as-is (a closed period in history is always priced with the current rate card;
persist finalized statements if you need frozen amounts).

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Turn billing on; at least one plan is required when enabled |
| `currency` | `USD` | Three-letter uppercase currency code echoed in statements |
| `timezone` | `UTC` | IANA time zone defining calendar-month period boundaries |
| `default_plan` | empty | Plan for tenants without an explicit binding; empty leaves unbound tenants unmetered |
| `plans` | — | Up to 64 rate cards with unique names matching `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` |
| `tenants` | empty | Up to 1024 tenant to plan bindings; tenant names must be unique |
| `persist.enabled` | `false` | Keep current-period usage and closed period history across restarts |
| `persist.path` | empty | State JSON file (mode 0600); trusted environment references and `~/` expand. Required when enabled |
| `persist.interval` | `30s` | Flush interval (0 selects 30s; otherwise 1s–1h) |

Each plan field is an integer; fees and rates are in micros, allowances in
hours or GiB:

| Field | Default | Meaning |
| --- | --- | --- |
| `base_fee_micros` | `0` | Flat fee charged every period |
| `included_publisher_hours` | `0` | Publisher hours included free each period |
| `included_subscriber_hours` | `0` | Subscriber hours included free each period |
| `included_voice_hours` | `0` | Voice AI call hours included free each period |
| `included_analyze_gib` | `0` | Analyzed media GiB included free each period |
| `included_capture_gib` | `0` | Capture artifact GiB included free each period |
| `publisher_hour_micros` | `0` | Charge per billable publisher hour |
| `subscriber_hour_micros` | `0` | Charge per billable subscriber hour |
| `voice_hour_micros` | `0` | Charge per billable voice AI hour |
| `analyze_gib_micros` | `0` | Charge per billable analyzed GiB |
| `capture_gib_micros` | `0` | Charge per billable capture artifact GiB |

## Metering and pricing

- **Publisher seconds / subscriber seconds**: accrued once per second while at
  least one publisher or subscriber is attached to a stream the tenant owns.
  Sub-second time is carried to the next accrual, so many short intervals add
  up correctly. Cluster relay publishers and relay subscriber legs are never
  billed (they are counted once on the node that originally published).
- **Voice seconds**: `server.RecordVoiceSeconds` broadcasts from the voice AI
  module when a call ends.
- **Analyze bytes / capture bytes**: `server.RecordAnalyzeBytes` and
  `server.RecordCaptureBytes` broadcasts from the analysis and capture
  modules. Non-positive values are ignored.
- **Tenants**: a stream's tenant is its quota tenant, or `default` when no
  quota tenant matches. A tenant with an explicit binding uses that plan; a
  tenant without one uses `default_plan`; with neither it is not metered and
  never appears in statements. Unmetered usage is not retroactively billed if
  the tenant is bound later.
- **Allowances**: for each metric, `included` is the plan allowance converted
  to seconds or bytes, `billable = max(quantity - included, 0)`, and
  `micros = floor(billable * rate / 3600)` for time or
  `floor(billable * rate / 2^30)` for data. An unused metric reports an
  all-zero charge. `usage_micros` is the sum of the five charges and
  `total_micros = base_fee_micros + usage_micros`.
- **Periods**: period boundaries are local midnight on the first of each month
  in `timezone`, so daylight-saving months have the correct number of hours.
  Live usage is split at the boundary: time before it is priced in the closing
  period, time after it accrues into the new period.
- **Statements**: the current period lists every explicitly bound tenant,
  every tenant with metered activity, and — when `default_plan` is set — the
  `default` tenant and every quota tenant (including tenants with zero usage,
  which still owe the base fee). A closed period lists the tenants recorded in
  history plus every explicitly bound tenant with zero usage; periods that
  were never recorded return no statements.
- **History**: the 12 newest closed periods with non-zero usage are kept in
  memory (and in the persist file when enabled). About 13 months of history
  is retained from startup.

## Persistence

With `persist.enabled`, the module writes `{version, saved_at, period, usage,
history}` to `persist.path` with mode 0600 through a temp file and atomic
rename, on `persist.interval` and once more on shutdown. On startup a saved
file is restored: usage from the open period is applied to the current period,
usage from an ended saved period moves into history, history entries for
periods at or after the current period are dropped, and history is trimmed to
12 periods. A missing file starts empty; an unreadable, corrupt, oversized
(over 4 MiB), or unsupported file fails startup so persistence is never
silently disabled. Save failures are reported in `status.persist`
(`healthy: false`, bounded `last_error`) and retried on the next interval.
State validation rejects malformed periods, empty or padded tenant names,
negative usage, and duplicate history periods.

## Limitations

- Statements use the current rate card for every period, including closed
  periods in history and persisted usage. Re-pricing after a plan change is
  expected; keep exported CSV files for frozen records.
- No invoices, payment collection, tax, credits, egress bandwidth metering, or
  per-stream breakdowns.
- Concurrency and live-time accrual happen in process; usage is persisted only
  at the flush interval, so a crash can lose up to one interval of usage.
- Billing does not enforce limits — use the quota module for admission control.

## Verification

```bash
go test ./module/billing/ ./config/ ./core/ ./module/api/
```

Tests cover disabled inertness, publisher/subscriber/voice/analyze/capture
metering, relay exclusion, sub-second carry, unmetered tenants, default plans,
allowance and rate pricing, micros rounding and overflow saturation, period
rollover in non-UTC time zones and across daylight-saving changes, 12-period
history retention, live reload rebinding and quota tenant reconciliation,
persist save/restore/validation/status, route permissions, tenant scoping,
CSV output, and tenant summary integration.
