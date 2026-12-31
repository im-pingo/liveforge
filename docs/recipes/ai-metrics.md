# AI Latency Metrics

The `metrics` module exposes Prometheus histograms for the AI paths that have
latency targets: analysis round-trips, voice bridge turns and barge-in, voice
recording transcription, and snapshot capture. It can also export optional
OpenTelemetry GenAI semantic-convention histograms when AI backends report
model and token usage.

All histograms are registered through the existing `PrometheusCollectors`
hook, so they appear on the normal `/metrics` endpoint whenever the metrics
module is enabled. They are aggregate series with fixed or bounded label
values; no stream keys or call IDs are used as labels.

## Configuration

```yaml
metrics:
  enabled: true
  otel_genai: false
```

| Field | Default | Reload | Meaning |
| --- | --- | --- | --- |
| `otel_genai` | `false` | restart | Register and observe the `gen_ai_client_*` histograms described below. Requires the metrics module to be enabled. |

`otel_genai` is restart-only. When it is false (the default), the
`gen_ai_client_*` series are not registered and no observation is recorded.

## LiveForge Histograms

| Metric | Labels | Buckets (seconds) | Measures |
| --- | --- | --- | --- |
| `liveforge_analyze_roundtrip_seconds` | `mode` (`jobs` or `stream`), `backend`, `result` (`ok` or `error`) | 0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 30 | `jobs` mode: one HTTP job post until the response is decoded or fails. `stream` mode: one window write until the matching `events` message arrives. |
| `liveforge_voiceai_turn_seconds` | none | 0.05, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.8, 1, 1.2, 1.5, 2, 3, 5 | VAD `speech_end` until the first agent audio frame is queued for playback. |
| `liveforge_voiceai_bargein_seconds` | none | 0.01, 0.02, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75, 1, 2 | Caller speech onset during playback until queued playback is cleared. |
| `liveforge_voiceai_asr_seconds` | `result` (`ok` or `error`) | 0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 30, 60 | One call recording transcription request from send to decoded response or failure. |
| `liveforge_capture_snapshot_seconds` | `result` (`ok` or `error`) | 0.05, 0.1, 0.15, 0.2, 0.3, 0.4, 0.5, 0.75, 1, 2, 5 | One snapshot request after slot admission until the JPEG artifact is ready or fails. Capacity rejections (HTTP 429) are not observed. |

Notes:

- `backend` is the configured analysis backend name, trimmed and bounded to
  64 runes; an empty name is reported as `default`.
- Stream-mode round-trips are observed only when an `events` message matches a
  window sent on that connection. Events for unknown or duplicate `job_id`
  values are ignored, and pending send timestamps are cleared on reconnect.
- A voice turn is observed once per speech end, only when agent audio is
  accepted. Clearing playback cancels an unfinished turn.
- A barge-in is observed only when `vad.barge_in` is enabled and playback was
  active; the interval starts at the first above-threshold VAD frame.
- Analysis failures are also recorded in the `gen_ai_client_*` histograms with
  `error_type="backend_error"` when `otel_genai` is enabled; `liveforge_*`
  histograms keep their own `result` label.

## Acceptance Queries

The 2026-12-09 requirements research set these targets. The queries below
evaluate them from the histograms over a rolling five-minute window.

Subtitle/analysis latency (target: segment P95 < 2s, streaming P95 < 1s):

```promql
histogram_quantile(0.95, sum by (le, mode) (rate(liveforge_analyze_roundtrip_seconds_bucket{result="ok"}[5m])))
```

Moderation results follow the same analysis round-trip; moderation hits are
also counted by the moderation module status (`hits`, `actions`). Kick latency
is bounded by the disconnect path rather than a histogram.

Voice round-trip (target: P50 < 800ms, P95 < 1.2s):

```promql
histogram_quantile(0.50, sum by (le) (rate(liveforge_voiceai_turn_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le) (rate(liveforge_voiceai_turn_seconds_bucket[5m])))
```

Voice barge-in stop (target: < 300ms):

```promql
histogram_quantile(0.95, sum by (le) (rate(liveforge_voiceai_bargein_seconds_bucket[5m])))
```

Snapshot latency (target: 1080p keyframe P95 < 300ms):

```promql
histogram_quantile(0.95, sum by (le) (rate(liveforge_capture_snapshot_seconds_bucket{result="ok"}[5m])))
```

Transcription latency:

```promql
histogram_quantile(0.95, sum by (le) (rate(liveforge_voiceai_asr_seconds_bucket{result="ok"}[5m])))
```

Resource bounds (target: extra analysis CPU < 5% for a 1080p30 2s window,
bounded memory): use the standard Go/process collectors already exported by
the metrics module, for example `rate(process_cpu_seconds_total[5m])` and
`process_resident_memory_bytes`. The server does not attribute CPU to the
analysis path; compare a baseline without analysis sessions against one with
them. Analyze session queue depth and drops are exposed on
`GET /api/v1/analyze/status` (`jobs_dropped`, `stream_windows_dropped`,
`stream_reconnects`).

## Optional GenAI Semantics

When `metrics.otel_genai: true`, the server also exports two histogram
families using the OpenTelemetry GenAI semantic-convention names:

| Metric | Labels | Buckets |
| --- | --- | --- |
| `gen_ai_client_operation_duration_seconds` | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `gen_ai_response_model`, `error_type` | 0.01, 0.02, 0.04, 0.08, 0.16, 0.32, 0.64, 1.28, 2.56, 5.12, 10.24, 20.48, 40.96, 81.92 |
| `gen_ai_client_token_usage` | the same five labels plus `gen_ai_token_type` (`input` or `output`) | 1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 16777216, 67108864 |

`gen_ai_client_token_usage` is observed only when the backend reports a
positive token count for that direction. `error_type` is empty on success and
`backend_error` when the backend call fails.

### Backend `gen_ai` block

Backends opt in by including an optional `gen_ai` object in their response.
All fields are optional:

```json
{
  "gen_ai": {
    "operation": "chat",
    "provider": "openai",
    "request_model": "gpt-4o",
    "response_model": "gpt-4o-2024-08-06",
    "input_tokens": 120,
    "output_tokens": 30
  }
}
```

Where the block is accepted:

- `analyze` jobs mode: top level of the job response alongside `events`.
- `analyze` stream mode: top level of an `events` message alongside `job_id`
  and `events`.
- `voiceai` transcription: top level of the transcription response alongside
  `segments` or `text`.

Parsing is lenient: a missing, null, malformed, or all-empty `gen_ai` block is
ignored and never fails the parent response. Negative token counts become 0
and counts above 2^30 are clamped. When `operation` is omitted, analysis
observations use `analyze` and transcription observations use `transcribe`.

Label values are sanitized before use: trimmed, control characters replaced
with spaces, repeated spaces collapsed, and values truncated to 64 runes.
Empty values become `unknown`. Each label admits at most 32 distinct values
per process; later values are reported as `other` so a backend cannot grow
cardinality without bound.

Example query for model token usage:

```promql
sum by (gen_ai_provider_name, gen_ai_request_model, gen_ai_token_type) (
  rate(gen_ai_client_token_usage_sum[5m])
)
```

## Viewer QoE Metrics

When the metrics module is enabled, the same `/metrics` endpoint also exports viewer QoE series from the QoE store: tenant-labeled `liveforge_qoe_*_total` counters and 15-minute `liveforge_qoe_window_*` gauges, plus opt-in per-stream `liveforge_stream_qoe_*` gauges gated by `metrics.stream_detail`, `metrics.stream_detail_limit`, and `metrics.stream_detail_allowlist`. The series list, Grafana dashboard and alert rules in `deploy/grafana/`, OTel traces, structured logs, and the console operations overview are documented in [observability.md](observability.md).

## Compliance Metrics

Export, deletion, and retention are managed through the API and are not
Prometheus series: `GET /api/v1/transcripts/export`,
`GET /api/v1/moderation/export`, `GET /api/v1/privacy/consent`,
`DELETE /api/v1/transcripts?confirm=erase_all`,
`DELETE /api/v1/moderation/reviews?confirm=erase_all`, and
`DELETE /api/v1/privacy/consent?confirm=erase_all`. Retention is configured per
module under `persist.retention` or `privacy.consent.retention`; see
[ai-data-persistence.md](ai-data-persistence.md).

## Verification

```bash
CGO_ENABLED=0 go test ./internal/genai ./module/analyze ./module/voiceai ./module/capture ./module/metrics -count=1
CGO_ENABLED=0 go test ./... -count=1
```

With the server running, `curl -fsS http://127.0.0.1:9090/metrics | grep -E
'liveforge_(analyze|voiceai|capture)|gen_ai_client'` shows the series; the
`gen_ai_client_*` families appear only when `metrics.otel_genai` is enabled.

## Limits

- Histograms are process-local and reset on restart; they are not aggregated
  across cluster nodes.
- `liveforge_voiceai_turn_seconds` measures the bridge's queued playback, not
  the time the caller hears audio over the network.
- No metric attributes CPU or memory to an individual analysis session.
- Token usage comes only from backend-reported `gen_ai` blocks; LiveForge does
  not tokenize prompts or responses itself.
