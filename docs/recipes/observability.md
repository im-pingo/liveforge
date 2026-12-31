# Observability: QoE, Metrics, Grafana, Traces, and Logs

LiveForge collects viewer-side QoE from player beacons and CMCD requests, exports both server and QoE series to Prometheus, ships ready-to-import Grafana assets and Prometheus alert rules, can export OTLP/HTTP traces for the management API, the event bus, and AI sessions, and can emit structured JSON logs. The console AI Operations workspace shows a read-only operations overview built from the same APIs.

Everything here is emitted by the single server process. Prometheus scraping and OTLP export are push/pull integrations with external systems; LiveForge does not bundle Prometheus, Grafana, or an OpenTelemetry Collector.

## Viewer QoE beacons

The official player (`sdk/liveforge-player.js`) posts `start`, `first_frame`, `rebuffer`, `error`, `ended`, and `sample` beacons to the public `POST /api/v1/qoe` endpoint. The beacon fields, validation rules, and limits are documented in [watch-embed-player.md](watch-embed-player.md#qoe-beacons). The public beacon is exempt from management authentication and is skipped by API tracing.

## CMCD

HTTP streaming requests that succeed subscribe authorization can carry Common Media Client Data (CTA-5004) instead of JSON beacons. LiveForge reads the `CMCD` query parameter and the `CMCD`, `CMCD-Object`, `CMCD-Request`, `CMCD-Session`, and `CMCD-Status` request headers on HLS, LL-HLS, DASH, fMP4, HTTP-FLV, and HTTP-TS playlist/segment/media requests. The official player configures hls.js `cmcd: {sessionId, contentId}`.

| Key | Meaning in LiveForge |
| --- | --- |
| `sid` | Viewer session id. Required for a CMCD report, must be whitespace-free and at most 128 bytes, and shares the session namespace with JSON beacons (a session cannot switch streams). |
| `sf` | Streaming format mapped to the session protocol: `h` → `hls`, `d` → `dash`, `s` → `smooth`, anything else → `cmcd`. |
| `bl` | Buffer length in milliseconds; each report contributes one buffer sample. The first value per session sets the baseline; later values adjust the session's latest buffer length. |
| `mtp` | Measured throughput in kbps; each report contributes one throughput sample. |
| `bs` | Buffer starvation; each request that sets it counts as one stall. |
| `cid`, `ot`, `st`, `v`, `br`, `su` | Parsed and accepted; not stored in aggregates. |

Unknown keys and malformed or out-of-range numeric values are ignored. Each accepted CMCD request counts as one report and one CMCD report. Requests without CMCD, and CMCD requests that fail subscribe authorization, are ignored. A CMCD report with an invalid or missing `sid` or a session bound to another stream is ignored (logged at debug level). See [module/httpstream/cmcd.go](../../module/httpstream/cmcd.go) and [pkg/cmcd/cmcd.go](../../pkg/cmcd/cmcd.go).

## QoE summary queries

`GET /api/v1/qoe/summary` (`server:read`) reads the bounded in-memory QoE store. Without time parameters it returns lifetime aggregates; with a time range it aggregates minute buckets retained for six hours (`core.QoERetention`). Reports are folded into the bucket of their arrival minute.

| Parameter | Rule |
| --- | --- |
| `window` | Positive Go duration (for example `15m`, `1h`) up to `6h`. Cannot be combined with `from` or `to`. |
| `from` | RFC 3339 start timestamp. `to` defaults to now. |
| `to` | Optional RFC 3339 end timestamp; requires `from`, must not be before `from`, and the span must not exceed `6h`. |
| `stream_key` | Exact stream key filter. |
| `tenant` | Exact quota tenant filter, using the tenant mapping from `quota.tenants` (`default` when no tenant matches). |

Invalid time parameters return `400` with a descriptive message (`window must be a positive duration`, `window cannot be combined with from or to`, `to requires from`, `from must be an RFC3339 timestamp`, `to must not be before from`, `window must not exceed 6h0m0s`, or `time range must not exceed 6h0m0s`).

Each stream summary contains:

| Field | Meaning |
| --- | --- |
| `stream_key`, `tenant` | Stream key and resolved quota tenant. |
| `reports`, `cmcd_reports` | Accepted beacon and CMCD reports. |
| `sessions`, `unique_viewers` | Sessions started in the range (lifetime: all sessions seen). For a range, `unique_viewers` counts distinct sessions seen within the range, including sessions that started earlier. |
| `active_sessions` | Sessions that have not sent `ended` and last reported within 60 seconds before the range end. For a lifetime query, non-ended retained sessions. |
| `first_frames`, `first_frame_rate`, `startup_samples`, `startup_ms_total`, `startup_ms_avg` | First-frame counts and startup samples in milliseconds (averages rounded to one decimal). |
| `rebuffer_ms_total`, `stall_count`, `rebuffer_ratio` | Rebuffer time, stall counts, and `rebuffer_ms / (watch_ms + rebuffer_ms)`, rounded to one decimal. |
| `errors` | Playback error reports. |
| `latency_samples`, `latency_ms_total`, `latency_ms_avg` | Playback latency samples and their average. |
| `watch_ms_total`, `buffer_ms_avg`, `throughput_kbps_avg` | Watched time, mean buffer length, and mean measured throughput. |
| `protocols`, `last_update` | Session counts by protocol and the newest report time. |

Ranged responses include `from` and `to`; lifetime responses omit them. `total_reports` sums reports in the returned range (or lifetime reports when no range is given). The store keeps at most 512 streams and 2048 sessions and resets on restart.

```bash
curl -sS 'http://127.0.0.1:8090/api/v1/qoe/summary?window=15m&tenant=default' \
  -H 'Authorization: Bearer <admin-or-viewer-token>'
curl -sS 'http://127.0.0.1:8090/api/v1/qoe/summary?from=2026-12-30T00:00:00Z&to=2026-12-30T01:00:00Z' \
  -H 'Authorization: Bearer <admin-or-viewer-token>'
```

## Prometheus QoE series

When the `metrics` module is enabled, the QoE collector exports these series on `/metrics`. Tenant series are always emitted with a bounded `tenant` label resolved from the quota tenant configuration (`default` when no tenant matches). Values are regenerated on each scrape from the store.

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `liveforge_qoe_reports_total` | counter | `tenant` | Accepted JSON beacons and CMCD requests. |
| `liveforge_qoe_cmcd_reports_total` | counter | `tenant` | CMCD requests folded into aggregates. |
| `liveforge_qoe_sessions_total` | counter | `tenant` | Viewer sessions seen. |
| `liveforge_qoe_first_frames_total` | counter | `tenant` | Sessions that reached first frame. |
| `liveforge_qoe_stalls_total` | counter | `tenant` | Rebuffer stalls (`rebuffer` events and CMCD `bs`). |
| `liveforge_qoe_errors_total` | counter | `tenant` | Playback errors reported. |
| `liveforge_qoe_watch_ms_total` | counter | `tenant` | Watched milliseconds. |
| `liveforge_qoe_rebuffer_ms_total` | counter | `tenant` | Rebuffer milliseconds. |
| `liveforge_qoe_startup_ms_total` | counter | `tenant` | Sum of startup samples, in milliseconds. |
| `liveforge_qoe_startup_samples_total` | counter | `tenant` | Number of startup samples. |
| `liveforge_qoe_window_active_sessions` | gauge | `tenant` | Active sessions in the last 15 minutes. |
| `liveforge_qoe_window_unique_viewers` | gauge | `tenant` | Distinct sessions seen in the last 15 minutes. |
| `liveforge_qoe_window_first_frame_rate` | gauge | `tenant` | First frames divided by sessions in the last 15 minutes. |
| `liveforge_qoe_window_startup_ms_avg` | gauge | `tenant` | Average startup in the last 15 minutes. |
| `liveforge_qoe_window_rebuffer_ratio` | gauge | `tenant` | Rebuffer ratio in the last 15 minutes. |
| `liveforge_qoe_window_latency_ms_avg` | gauge | `tenant` | Average latency in the last 15 minutes. |

Per-stream series are opt-in through the same cardinality controls as the other per-stream metrics: they require `metrics.stream_detail: true` and a positive `metrics.stream_detail_limit`, and `metrics.stream_detail_allowlist` restricts the eligible stream keys.

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `liveforge_stream_qoe_active_sessions` | gauge | `stream_key`, `tenant` | Active viewer sessions in the last 15 minutes. |
| `liveforge_stream_qoe_unique_viewers` | gauge | `stream_key`, `tenant` | Distinct viewers in the last 15 minutes. |
| `liveforge_stream_qoe_rebuffer_ratio` | gauge | `stream_key`, `tenant` | Rebuffer ratio in the last 15 minutes. |
| `liveforge_stream_qoe_startup_ms_avg` | gauge | `stream_key`, `tenant` | Average startup in the last 15 minutes. |
| `liveforge_stream_qoe_errors` | gauge | `stream_key`, `tenant` | Playback errors in the last 15 minutes. |

Server, stream, API, analyze, voice AI, and optional GenAI metrics are described in [ai-metrics.md](ai-metrics.md) and `agent-manifest.json`.

## Grafana dashboard and alert rules

Ready-to-use assets live in [deploy/grafana/](../../deploy/grafana/README.md):

| File | Purpose |
| --- | --- |
| `deploy/grafana/liveforge-overview.json` | Grafana 10+ dashboard (uid `liveforge-overview`, 30-second refresh, default six hours) with rows Overview, Viewer QoE, Stream health, AI operations, and API and config. It uses the `${DS_PROMETHEUS}` datasource input. |
| `deploy/grafana/liveforge-alerts.yaml` | Prometheus alerting rules: `liveforge.availability` (`LiveForgeTargetDown`), `liveforge.qoe` (`LiveForgeQoERebufferHigh`, `LiveForgeQoEFirstFrameLow`, `LiveForgeQoEStartupSlow`, `LiveForgeQoEPlaybackErrors`, `LiveForgeQoERebufferStalls`), `liveforge.ai` (`LiveForgeAnalyzeBackendErrors`, `LiveForgeAnalyzeBackendSlow`, `LiveForgeVoiceTurnSlow`), and `liveforge.config` (`LiveForgeConfigPendingRestart`, `LiveForgeAPIAuthFailureSpike`). |
| `deploy/grafana/README.md` | Import and `rule_files` instructions. |

Requirements: a Prometheus datasource scraping the metrics listener (`metrics.listen`, default `:9090`, path `/metrics`); `metrics.stream_detail: true` for per-stream QoE panels; `metrics.otel_genai: true` and backend `gen_ai` usage for the GenAI panels. Each alert carries `severity` (`critical`, `warning`, or `info`) and a `runbook_url` pointing at this document.

The dashboard and alert expressions are checked against the collector metric allowlist by `config/grafana_assets_test.go`, so a renamed or removed metric fails the test suite.

## OTel traces

Tracing is optional and restart-required:

```yaml
tracing:
  enabled: false
  endpoint: http://localhost:4318/v1/traces
  service_name: liveforge
  sample_ratio: 1
```

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Export sampled spans as OTLP/HTTP JSON to an OpenTelemetry Collector or compatible backend. |
| `endpoint` | `http://localhost:4318/v1/traces` | Full OTLP/HTTP traces URL; must be an absolute `http` or `https` URL. |
| `service_name` | `liveforge` | Resource `service.name`. |
| `sample_ratio` | `1` | Fraction of root traces to record, `0` to `1`. A valid incoming W3C `traceparent` header becomes the parent context and its sampled flag is respected. |

`tracing.*` changes are classified as restart-required; `liveforge` configures the tracer at startup and flushes queued spans for up to five seconds on shutdown. The exporter is dependency-free: spans are buffered in a bounded queue (2048 spans), exported in batches of up to 64 every 2 seconds with a 5-second export timeout, and span names, attributes, and events are bounded (256-byte names, 128 attributes, 16 events, 2 KiB string values, 1 KiB error messages). When tracing is disabled every call is a no-op, and hot paths check `tracing.Enabled()` before allocating attributes.

| Span | Kind | Where | Attributes |
| --- | --- | --- | --- |
| `METHOD /route` (for example `GET /api/v1/streams/{stream_key}`) | server | Management API requests after authentication/authorization and inside the rate limiter, when a route pattern is known. | `http.request.method`, `url.path`, `http.response.status_code`, `http.route`; `error.type` on 5xx; handler panics are recorded and re-panicked. Incoming `traceparent` is honored. |
| `event.dispatch` | internal | Each `EventBus.EmitSync` (and therefore each `Emit`) while a hook is dispatched. | `event.name` (a stable snake_case name such as `publish`, `subscribe`, or `chat_message`), plus `event.stream_key`, `event.protocol`, `event.publisher_id`, and `event.subscriber_id` when set. A rejecting sync hook sets the `event.consumer` attribute and error status. |
| `event.hook` | internal | Each asynchronous event hook execution. | The event attributes plus `event.consumer`; handler errors and panics record an error and set error status. |
| `ai.analyze.session` | internal | One analysis session, from start until it stops, expires, or fails. | `ai.session.id`, `ai.session.backend`, `ai.session.trigger`, `stream.key`; on end `ai.session.windows_sent`, `ai.session.windows_dropped`, `ai.session.events`, and `ai.session.last_error` (with error status when non-empty). |
| `ai.voice.call` | internal | One voice AI bridge call, from setup until hang-up or failure. | `ai.call.id`, `ai.call.direction`, `stream.key`; on end `ai.call.reconnects`, `ai.call.frames_sent`. |

The API middleware skips infrastructure and high-volume traffic: `GET /api/v1/server/health`, the public `POST /api/v1/qoe` beacon, `/console/static/*`, `/sdk/*`, and `/debug/pprof/*`. Traced routes include the stream, QoE summary, timeline, AI operations, and config APIs.

Because the event bus span is created per `EmitSync`, lifecycle hooks and async AI consumers show up as child `event.hook` spans under normal `traceparent` propagation only when callers pass a traced context through `Start`; the event bus starts its spans from a fresh context.

## Structured logs

`server.log_format` selects the default `slog` handler output on stderr: `text` (default, logfmt-style `key=value`) or `json` (one JSON object per line). It is hot-reloadable and takes effect on the next applied config snapshot; `server.log_level` works the same way. Use JSON logs when shipping to an external log pipeline.

```yaml
server:
  log_level: info
  log_format: json
```

Audit entries, security failures, config apply outcomes, and module errors use the same default logger; the audit trail itself is separately exported as NDJSON (`GET /api/v1/audit/export`) and can be persisted with `api.audit.path`.

## Console operations overview

The AI Operations workspace (`/console/ai`) starts with an **Operations overview** section that calls the same read-only APIs; viewers see it read-only too:

- `GET /api/v1/streams` — live streams in the `publishing` state.
- `GET /api/v1/qoe/summary?window=15m` — live viewers (sum of `active_sessions`), unique viewers, first-frame rate, average startup, rebuffer ratio, playback errors and stalls, QoE reports, and a top-10 Stream QoE table sorted by live viewers.
- `GET /api/v1/events/timeline?limit=500` — AI events in the last hour and their event mix (`on_analysis`, `on_moderation`, `on_alarm`, `on_alarm_enriched`, `on_aigc`, `on_capture`, `on_transcript`, `on_highlight`).
- `GET /api/v1/quota/status` — quota rejections (admitted/rejected counters across publishers, subscribers, analyze, voice, capture, and restream) and AI billable usage per tenant: analyze bytes, voice seconds, and capture bytes.

There is no price model in the repository, so the overview reports billable usage units (the cost drivers enforced by tenant quotas) rather than currency amounts. Attach your own pricing to `liveforge_quota_*` and `liveforge_qoe_*` series or to `/api/v1/quota/status` usage fields if you need a monetary view. The panel refreshes with the rest of the AI workspace (every 3 seconds while visible) and uses `apiFetch`; it is not a separate console tab.

## Verification

```bash
go test ./pkg/cmcd ./core -run 'QoE|CMCD' -count=1
go test ./module/httpstream -run 'CMCD' -count=1
go test ./module/api -run 'QoE|Tracing|ConsoleAI' -count=1
go test ./module/metrics -run 'QoE' -count=1
go test ./module/analyze ./module/voiceai -count=1
go test ./pkg/tracing ./config -run 'Tracing|Grafana|LogFormat' -count=1
```

The Grafana JSON and alert YAML are validated by `config/grafana_assets_test.go`; the OTLP exporter, HTTP middleware, event bus, and AI session spans are covered by `pkg/tracing/tracing_test.go`, `module/api/tracing_test.go`, `core/event_bus_tracing_test.go`, `module/analyze/session_test.go`, and `module/voiceai/bridge_test.go`.
