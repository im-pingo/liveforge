# Kubernetes Operator: LiveForgeInstance Custom Resources

The Helm chart in `deploy/helm/liveforge` is the recommended way to run one
LiveForge server, and `deploy/k8s/liveforge.yaml` is a single-file manifest for
clusters without Helm. When a platform team wants to manage several LiveForge
servers declaratively, the repository also ships a reference operator that
reconciles a `LiveForgeInstance` custom resource
(`liveforge.im-pingo.io/v1alpha1`) into a Deployment, a Service, and an
optional PersistentVolumeClaim.

The operator lives in `examples/kubernetes/operator/liveforge_operator.py` and
uses only the Python standard library. It is a reference implementation, not a
production controller: it polls on an interval, runs as one replica without
leader election, and has no finalizers. The manifests are in
`deploy/k8s/operator/` (`install.yaml` and `example-instance.yaml`).

## What a LiveForgeInstance owns

| Custom resource field | Owned object | Name |
| --- | --- | --- |
| `spec.image`, `spec.replicas`, `spec.configMapName`, `spec.secretName` | Deployment (`apps/v1`, `Recreate` strategy) | `<name>` |
| `spec.serviceType` | Service | `<name>` |
| `spec.storage.size`, `spec.storage.storageClassName` (optional) | PersistentVolumeClaim (`ReadWriteOnce`) | `<name>-data` |

Every child carries the labels `app.kubernetes.io/name=liveforge`,
`app.kubernetes.io/instance=<name>`, and
`app.kubernetes.io/managed-by=liveforge-operator`, plus a controller
ownerReference back to the `LiveForgeInstance`. When the custom resource is
deleted, Kubernetes garbage collection removes the children; the operator
itself never sends a DELETE.

The generated Deployment repeats the hardened pod from
`deploy/k8s/liveforge.yaml`:

- Container `liveforge` runs the instance image with
  `-c /etc/liveforge/liveforge.yaml` and `imagePullPolicy: IfNotPresent`.
- Ports: `api` 8090, `http-stream` 8080, `rtmp` 1935, `rtsp` 8554, `webrtc`
  8443, `srt` 6000/UDP, `sip` 5060/UDP, `dvr` 8070, `metrics` 9090.
- Environment variables `LIVEFORGE_API_TOKEN`, `LIVEFORGE_CONSOLE_PASSWORD`,
  `LIVEFORGE_PUBLISH_SECRET`, and `LIVEFORGE_SUBSCRIBE_SECRET` come from
  `secretKeyRef` entries in `spec.secretName` with keys `api-token`,
  `console-password`, `publish-secret`, and `subscribe-secret`.
- Liveness and readiness probes call `/api/v1/server/health` on port 8090
  (initial delays 10s and 5s, periods 20s and 10s).
- The container runs as uid/gid 10001 with `runAsNonRoot`,
  `allowPrivilegeEscalation: false`, and all capabilities dropped; the pod uses
  `fsGroup: 10001` and sets `automountServiceAccountToken: false` because the
  LiveForge server never calls the Kubernetes API.
- The ConfigMap key `liveforge.yaml` is mounted read-only at
  `/etc/liveforge/liveforge.yaml` through `subPath`; `/data` is the
  `<name>-data` PVC when `spec.storage.size` is set and an `emptyDir` otherwise;
  `/tmp` is an `emptyDir`.

The generated Service uses the selector `app.kubernetes.io/name=liveforge` and
`app.kubernetes.io/instance=<name>` and exposes the same nine ports by name.
`srt` and `sip` keep `protocol: UDP`. On update the operator preserves the
fields the API server allocates: `clusterIP`, `clusterIPs`, `ipFamilies`,
`ipFamilyPolicy`, and every existing `nodePort`.

## Custom resource

```yaml
apiVersion: liveforge.im-pingo.io/v1alpha1
kind: LiveForgeInstance
metadata:
  name: liveforge
  namespace: liveforge
spec:
  image: ghcr.io/im-pingo/liveforge:v0.1.0
  replicas: 1
  serviceType: ClusterIP
  configMapName: liveforge-config
  secretName: liveforge-credentials
  storage:
    size: 10Gi
```

| Field | Required | Rule | Meaning |
| --- | --- | --- | --- |
| `image` | yes | Non-empty string without whitespace | LiveForge container image, preferably a versioned tag |
| `replicas` | no | Integer 1–16, default 1 | Pod count of the owned Deployment |
| `configMapName` | yes | Kubernetes object name | ConfigMap in the same namespace with the `liveforge.yaml` key |
| `secretName` | yes | Kubernetes object name | Secret in the same namespace with the four credential keys |
| `serviceType` | no | `ClusterIP`, `NodePort`, or `LoadBalancer`, default `ClusterIP` | Type of the owned Service |
| `storage.size` | no | `Mi`, `Gi`, or `Ti` quantity such as `10Gi` | Adds the `<name>-data` PVC mounted at `/data` |
| `storage.storageClassName` | no | Non-empty string | StorageClass for the data PVC |

The ConfigMap and Secret are referenced, not copied. The operator checks that
both exist in the same namespace before touching any child object. A spec
that fails validation is reported on the object itself and creates nothing.

`replicas` above 1 does not create a shared stream state: LiveForge keeps
publishers, viewers, and recordings in memory per process, so multiple pods
only help behind an external router that pins each stream to one pod. A
`ReadWriteOnce` data volume can also be mounted by pods on only one node; use
a storage class with shared access or omit `storage` when scaling out.

## Status

The CRD enables the `status` subresource. After each pass the operator writes:

| Status field | Meaning |
| --- | --- |
| `observedGeneration` | `metadata.generation` that was reconciled |
| `readyReplicas` | `status.readyReplicas` reported by the owned Deployment |
| `conditions` | `ConfigReady`, `Reconciled`, and `Available` |

| Condition | Status | Reason | When |
| --- | --- | --- | --- |
| `ConfigReady` | `True` | `ConfigFound` | The referenced ConfigMap and Secret exist |
| `ConfigReady` | `False` | `ConfigMapNotFound` | `spec.configMapName` is missing in the namespace |
| `ConfigReady` | `False` | `SecretNotFound` | `spec.secretName` is missing in the namespace |
| `Reconciled` | `True` | `Reconciled` | All owned objects match the desired spec |
| `Reconciled` | `False` | `ConfigNotReady` | Waiting for the ConfigMap or Secret; no child was created |
| `Reconciled` | `False` | `SpecInvalid` | The spec failed validation; the message names the field |
| `Available` | `True` | `MinimumReplicasAvailable` | Ready replicas are at least `spec.replicas` |
| `Available` | `False` | `MinimumReplicasUnavailable` | Fewer ready replicas than `spec.replicas` |

The `Available` message is `<ready>/<replicas> replicas ready`.
`lastTransitionTime` changes only when a condition's status changes, and the
status is written with `PUT .../status` only when it differs from the stored
status, so steady-state passes issue no writes. The printer columns show the
`Available` status, ready replicas, and age.

## Install

1. Build and push the operator image from the example Dockerfile, then set it
   in `deploy/k8s/operator/install.yaml` in place of
   `REPLACE_WITH_OPERATOR_IMAGE`:

   ```sh
   docker build -t registry.example.com/liveforge-operator:v0.1.0 examples/kubernetes/operator
   docker push registry.example.com/liveforge-operator:v0.1.0
   ```

2. Apply the CRD, namespace, service account, RBAC, and operator Deployment:

   ```sh
   kubectl apply -f deploy/k8s/operator/install.yaml
   kubectl -n liveforge rollout status deployment/liveforge-operator
   ```

3. Replace every `REPLACE_WITH_*` value in
   `deploy/k8s/operator/example-instance.yaml` (or create the Secret with
   `kubectl create secret`), then apply the example Secret, ConfigMap, and
   `LiveForgeInstance`:

   ```sh
   kubectl apply -f deploy/k8s/operator/example-instance.yaml
   kubectl -n liveforge get liveforgeinstances
   kubectl -n liveforge describe liveforgeinstance liveforge
   kubectl -n liveforge get lfi liveforge -o jsonpath='{.status.conditions}'
   ```

The example Secret uses placeholders only; never commit real credentials. The
example ConfigMap is the same hardened starter configuration as
`deploy/k8s/liveforge.yaml`, and like the base manifest it mounts the
ConfigMap read-only, so Console Apply returns 409. The bundled image tag
`ghcr.io/im-pingo/liveforge:v0.1.0` must exist in the registry; change it to
another published release tag if needed.

The operator Deployment runs in namespace `liveforge` with service account
`liveforge-operator`, passes only `--interval 15`, and relies on the
in-cluster defaults for the API server address, token, CA, and namespace.

## Run one pass locally

```sh
python3 examples/kubernetes/operator/liveforge_operator.py \
  --kube-api https://127.0.0.1:6443 \
  --token-file /path/to/token \
  --ca-file /path/to/ca.crt \
  --namespace liveforge \
  --once
```

| Flag | Default |
| --- | --- |
| `--kube-api` | `https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT` |
| `--token-file` | `/var/run/secrets/kubernetes.io/serviceaccount/token` |
| `--ca-file` | `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt` when it exists |
| `--namespace` | Contents of `/var/run/secrets/kubernetes.io/serviceaccount/namespace` |
| `--interval` | `15` seconds between passes in continuous mode |
| `--once` | Run a single pass and exit |

Each pass prints one JSON line to standard output:

```json
{"created": ["Deployment/liveforge", "Service/liveforge", "PersistentVolumeClaim/liveforge-data"], "errors": [], "failed": 0, "instances": 1, "invalid": 0, "pending": 0, "status_updated": 1, "unchanged": 0, "updated": []}
```

| Key | Meaning |
| --- | --- |
| `instances` | LiveForgeInstance objects listed in the namespace |
| `created`, `updated` | Child objects created or updated this pass, as `Kind/name` |
| `status_updated` | Instances whose status was written |
| `unchanged` | Instances with no created, updated, or changed status |
| `pending` | Instances waiting for the ConfigMap or Secret |
| `invalid` | Instances whose spec failed validation |
| `failed` | Instances where a Kubernetes API call failed |
| `errors` | `{"name", "namespace", "error"}` for each failed instance |

Exit codes for `--once` are 0 when the pass completed (even with pending,
invalid, or unchanged instances), 1 when the list call failed or at least one
instance hit an API error, 2 for invalid options, and 130 when continuous mode
is interrupted. In continuous mode a failed list call is printed to standard
error as `error: ...` and retried on the next interval.

## How updates are detected

Each child stores a `liveforge.im-pingo.io/spec-hash` annotation: the SHA-256
of the canonical JSON of the desired object's `spec`. A pass reads the
existing child, compares the annotation, and issues a `PUT` only when the hash
differs, copying the existing `resourceVersion` into the updated object. A
changed `image`, `replicas`, `configMapName`, `secretName`, `serviceType`, or
`storage` therefore updates only the objects it affects, and a repeated pass
with no changes performs no writes.

The operator refuses to modify an existing object of the same name unless it
already carries `app.kubernetes.io/managed-by=liveforge-operator` and
`app.kubernetes.io/instance=<name>`. In that case the instance is counted
under `failed` with an error ending in `refusing to adopt it`, and nothing is
written. Choose instance names that do not collide with unmanaged Deployments,
Services, or PVCs in the namespace.

## RBAC

`deploy/k8s/operator/install.yaml` grants the operator's ClusterRole only the
verbs it uses, with no wildcards and no delete verbs:

| API group | Resource | Verbs |
| --- | --- | --- |
| `liveforge.im-pingo.io` | `liveforgeinstances` | `get`, `list` |
| `liveforge.im-pingo.io` | `liveforgeinstances/status` | `update` |
| `apps` | `deployments` | `get`, `create`, `update` |
| core | `services`, `persistentvolumeclaims` | `get`, `create`, `update` |
| core | `configmaps`, `secrets` | `get` |

The Secret permission reads only the Secret's existence, never its data: the
operator checks the Secret exists and the kubelet injects the credential keys
into the pod.

## Errors

| Symptom | Cause |
| --- | --- |
| `Reconciled=False`, reason `SpecInvalid` | The status message names the invalid field, for example `spec.replicas: must be an integer between 1 and 16` |
| `Reconciled=False`, reason `ConfigNotReady` | The ConfigMap or Secret named in the spec does not exist yet; create it and the next pass proceeds |
| Instance listed under `failed` with `HTTP 409` and `refusing to adopt it` | A Deployment, Service, or PVC with the same name exists without the operator's ownership labels |
| Exit code 2 with `--namespace` | No `--namespace` was given and no service account namespace file exists outside a cluster |
| Exit code 1 with `HTTP 401` or `HTTP 403` | The bearer token is missing, expired, or the RBAC rules from `install.yaml` are not applied |
| Deployment rolled out but status still `MinimumReplicasUnavailable` | Pods are not ready yet, for example because the image cannot be pulled or the ConfigMap has invalid YAML; check `kubectl -n liveforge describe pod` |

## Limitations

- Polling only: there is no watch stream, so changes are picked up on the next
  `--interval` pass.
- One operator replica without leader election; do not raise its `replicas`.
- No finalizers, validation webhooks, or defaulting beyond the CRD schema
  defaults.
- No adoption of pre-existing unmanaged objects and no deletion.
- The pod template is fixed; configuration changes go through the referenced
  ConfigMap and Secret. The ConfigMap is mounted through `subPath`, so edits to
  it are not picked up by running pods until they restart.
- No PodDisruptionBudget, Ingress, or ServiceMonitor; add those separately, or
  use the Helm chart for a full single-instance deployment.

## Tests

```sh
python3 -m unittest discover -s examples/kubernetes/tests -v
CGO_ENABLED=0 go test ./config -run TestDeployKubernetesOperator -count=1
```

The Python suite uses a fake Kubernetes API server on localhost and covers
creation, idempotent re-runs, updates that preserve allocated Service fields,
pending and invalid specs, per-instance failures, adoption refusal, and the
CLI exit codes. The Go test decodes the operator manifests and checks the CRD
schema, RBAC verbs, Deployment hardening, and the example ConfigMap.

## Related

- [Kubernetes manifests](../../deploy/k8s/README.md)
- [Helm chart](../../deploy/helm/liveforge/README.md)
- [Operator example and files](../../examples/kubernetes/README.md)
- [Deployment guide (Chinese)](../zh-CN/deployment.md)
