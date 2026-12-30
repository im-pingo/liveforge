# Kubernetes manifests (no Helm)

`liveforge.yaml` is a self-contained example that deploys one LiveForge pod
with a hardened starter configuration:

- Namespace `liveforge`, Secret `liveforge-credentials` with placeholder values
  (replace every `REPLACE_WITH_*` value before applying; never commit real
  credentials), ConfigMap `liveforge-config`, PVC `liveforge-data` mounted at
  `/data`, Deployment, ServiceAccount, and Service.
- Token auth for publish/subscribe, console login and API bearer token from the
  Secret through `${VAR}` placeholders, RTMP/RTSP/HTTP/WebRTC/SRT listeners,
  and Prometheus metrics.
- Non-root UID 10001 with dropped capabilities and probes against
  `/api/v1/server/health`.

The Helm chart in `deploy/helm/liveforge` is the recommended path: it adds
Ingress, ServiceMonitor, values-driven config merging, and credential
generation.

`operator/` holds an optional reference operator for managing several
instances through `LiveForgeInstance` custom resources: `install.yaml` has the
CRD, RBAC, and operator Deployment, and `example-instance.yaml` has an example
Secret, ConfigMap, and instance. See
[docs/recipes/kubernetes-operator.md](../../docs/recipes/kubernetes-operator.md).

## Apply

```sh
kubectl apply -f deploy/k8s/liveforge.yaml
kubectl -n liveforge rollout status deployment/liveforge
kubectl -n liveforge port-forward svc/liveforge 8090:8090
# Console: http://127.0.0.1:8090/console (user admin, password from the Secret)
```

Before exposing the listener publicly, terminate TLS at an Ingress or set
`tls.cert_file`/`tls.key_file` in the ConfigMap; the default listener is plain
HTTP. The image tag `ghcr.io/im-pingo/liveforge:v0.1.0` must exist in the
registry; change it to another published release tag if needed.

The ConfigMap is read-only inside the pod, so Console Apply returns 409 for
it. Edit the ConfigMap and roll the Deployment (or switch to the Helm chart
with a writable volume) to change configuration.

WebRTC media uses UDP 20000-30000 outside the Service; run with host
networking or a LoadBalancer that preserves the pod IP, or configure
`webrtc.candidates`, before relying on WebRTC playback in-cluster.
