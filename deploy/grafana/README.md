# LiveForge Grafana assets

The files in this directory are ready to import into Grafana and Prometheus:

| File | Purpose |
|---|---|
| `liveforge-overview.json` | Grafana dashboard for live viewers, QoE, stream health, AI operations, and API/config health. |
| `liveforge-alerts.yaml` | Prometheus alerting rules for availability, QoE, AI backends, voice latency, and config drift. |

## Requirements

- A Prometheus datasource that scrapes the LiveForge metrics listener
  (`metrics.listen`, default `:9090`, path `/metrics`).
- Grafana 10 or newer. The dashboard uses the `${DS_PROMETHEUS}` datasource
  input so it can be imported into any folder and pointed at any Prometheus.
- Per-stream QoE panels require `metrics.stream_detail: true`. When
  `metrics.stream_detail_allowlist` is set, add the stream keys you want to see.
- The GenAI panels require `metrics.otel_genai: true` and a backend that reports
  `gen_ai` usage in analysis responses.

## Import the dashboard

1. In Grafana open **Dashboards -> New -> Import**.
2. Upload `liveforge-overview.json` or paste its contents.
3. Select the Prometheus datasource and finish the import.

The dashboard refreshes every 30 seconds and defaults to the last six hours. It
contains five sections: Overview, Viewer QoE, Stream health, AI operations, and
API and config. Panels that use per-stream metrics stay empty until
`metrics.stream_detail` is enabled.

## Load the alert rules

For Prometheus, copy or mount `liveforge-alerts.yaml` and reference it from
`rule_files`:

```yaml
rule_files:
  - /etc/prometheus/liveforge-alerts.yaml
```

Restart Prometheus or trigger a configuration reload, then confirm the rules
appear under **Alerts**. Each rule carries `severity` and a `runbook_url`
pointing at `docs/recipes/observability.md`.

For Grafana Alerting, import the same expressions as a Prometheus rule group;
the YAML uses the standard Prometheus rule format.
