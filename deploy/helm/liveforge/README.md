# LiveForge Helm Chart

Deploys LiveForge on Kubernetes with a hardened starter configuration:
token auth for publish and subscribe, console login and API bearer token from
a Secret, RTMP/RTSP/HTTP-FLV/HLS/LL-HLS/WebRTC/SRT listeners, Prometheus
metrics, and a data volume at `/data`.

The chart version is independent of the LiveForge release; `appVersion`
selects the default image tag (`ghcr.io/im-pingo/liveforge:<appVersion>`).
Verify that the image tag exists before installing; prefer a versioned release
over `latest`.

## Install

From a checkout of this repository:

```sh
helm install liveforge deploy/helm/liveforge \
  --namespace liveforge --create-namespace \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=liveforge.example.com
```

Read the generated console password and API token:

```sh
kubectl -n liveforge get secret liveforge-credentials \
  -o go-template='console password: {{ index .data "console-password" | base64decode }}{{ "\n" }}api token: {{ index .data "api-token" | base64decode }}{{ "\n" }}'
```

Port-forward the management listener for local access:

```sh
kubectl -n liveforge port-forward svc/liveforge 8090:8090
# Console: http://127.0.0.1:8090/console
```

The rendered configuration is valid for `liveforge doctor -c liveforge.yaml`
(the ports are already bound inside a running pod, so run doctor against a
local copy with `--skip-ports`). Use `helm template` to inspect it:

```sh
helm template liveforge deploy/helm/liveforge --show-only templates/configmap.yaml
```

## Values

| Value | Default | Description |
| --- | --- | --- |
| `image.repository` | `ghcr.io/im-pingo/liveforge` | Image repository. |
| `image.tag` | `""` (uses `.Chart.AppVersion`) | Image tag; pin a release tag. |
| `replicaCount` | `1` | Replicas. Streams are in memory and the data volume is not shared; scale only with cluster relay configured. |
| `strategy.type` | `Recreate` | Deployment strategy; keeps one pod per data volume. |
| `service.type` | `ClusterIP` | Service type. |
| `service.ports.*` | `8090`, `8080`, `1935`, `8554`, `8443`, `6000`, `5060`, `8070`, `9090` | Service and container ports (`api`, `httpStream`, `rtmp`, `rtsp`, `webrtc`, `srt`, `sip`, `dvr`, `metrics`). |
| `service.enabledPorts` | all ports | Ports rendered into the Service and container. Remove media ports you do not use. |
| `ingress.enabled` | `false` | Render an Ingress for the API/Console listener (port `api`). |
| `ingress.hosts`, `ingress.tls`, `ingress.annotations`, `ingress.className` | example host | Standard Ingress settings. |
| `persistence.enabled` | `true` | Mount a PersistentVolumeClaim at `/data`. Disabled uses an `emptyDir`. |
| `persistence.size`, `storageClassName`, `accessModes`, `existingClaim` | `10Gi`, `""`, `[ReadWriteOnce]`, `""` | Storage settings. |
| `secrets.existingSecret` | `""` | Use an existing Secret with keys `api-token`, `console-password`, `publish-secret`, `subscribe-secret`. |
| `secrets.apiToken` etc. | `""` | Explicit credential values. Empty values are generated randomly once and reused on upgrade. |
| `defaultConfig` | hardened starter config | Base LiveForge configuration; `config` is merged over it. |
| `config` | `{}` | LiveForge configuration overrides, for example `config.record.enabled=true`. |
| `metrics.serviceMonitor.enabled` | `false` | Render a Prometheus Operator ServiceMonitor for `/metrics`. |
| `extraEnv`, `extraEnvFrom` | `[]` | Additional container environment, for example S3 credentials (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`) or `${VAR}` references used by `config`. |
| `probes.liveness`, `probes.readiness` | `/api/v1/server/health` | HTTP probes against the API listener. |
| `resources`, `nodeSelector`, `tolerations`, `affinity` | `{}` / `[]` | Scheduling settings. |
| `podSecurityContext`, `securityContext` | non-root UID 10001, dropped capabilities | Pod and container security contexts. |

## Configuration and secrets

`defaultConfig` is merged with `config` using Helm's `mergeOverwrite`, so
nested maps merge and lists replace. The rendered document is written to the
`<release>-config` ConfigMap and mounted at `/etc/liveforge/liveforge.yaml`.
The Deployment carries a checksum annotation, so `helm upgrade` rolls the pod
when the configuration changes.

The default configuration references credentials through environment variable
placeholders that the LiveForge config loader expands:

```yaml
api:
  auth:
    bearer_token: "${LIVEFORGE_API_TOKEN}"
  console:
    username: admin
    password: "${LIVEFORGE_CONSOLE_PASSWORD}"
auth:
  publish:
    token:
      secret: "${LIVEFORGE_PUBLISH_SECRET}"
  subscribe:
    token:
      secret: "${LIVEFORGE_SUBSCRIBE_SECRET}"
```

Those variables come from the chart-managed Secret (`<release>-credentials`)
or `secrets.existingSecret`. To change a credential, either set
`secrets.consolePassword` (or another `secrets.*` value) on upgrade, or update
the existing Secret out of band. Keep secrets out of `config:`; use `${VAR}`
placeholders and `extraEnv`/`extraEnvFrom` instead.

To keep the configuration in Git and apply it from the Console, mount a
writable volume over `/etc/liveforge` and point `runtime.file.path` at it; the
ConfigMap mount is read-only, so Console Apply returns 409 for it.

## Networking notes

- The Service exposes TCP `api`, `http-stream`, `rtmp`, `rtsp`, `webrtc`,
  `dvr`, `metrics` and UDP `srt` and `sip`.
- WebRTC media uses UDP 20000-30000 (`webrtc.udp_port_range`), which is not
  part of the Service. For real WebRTC viewers, run with host networking or a
  LoadBalancer that preserves the pod IP, or set `webrtc.candidates` and port
  forwarding for your environment.
- The Ingress covers the management API and Console only. Expose HTTP-FLV/HLS
  on `http-stream` separately if viewers reach it through a proxy.
- Terminate TLS at the Ingress or set `tls.cert_file`/`tls.key_file` in
  `config`; the default listener is plain HTTP.

## ServiceMonitor

With the Prometheus Operator installed:

```sh
helm upgrade liveforge deploy/helm/liveforge --set metrics.serviceMonitor.enabled=true
```

The ServiceMonitor selects the chart's Service and scrapes the `metrics` port
at `/metrics` (enabled in the default configuration). Set
`metrics.serviceMonitor.labels` to match your Prometheus selector.

## Uninstall

```sh
helm uninstall liveforge --namespace liveforge
```

The PersistentVolumeClaim created by the chart is not deleted automatically;
remove it with `kubectl -n liveforge delete pvc liveforge-data` after backing
up anything you need.
