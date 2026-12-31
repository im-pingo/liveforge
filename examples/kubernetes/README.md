# Kubernetes operator example

`operator/liveforge_operator.py` is a standard-library-only reference
Kubernetes operator for the `LiveForgeInstance` custom resource
(`liveforge.im-pingo.io/v1alpha1`). It shows how a declarative LiveForge
instance maps onto plain Kubernetes objects without pulling in a controller
framework:

| LiveForgeInstance | Owned object | Name |
| --- | --- | --- |
| `spec.image`, `spec.replicas`, `spec.configMapName`, `spec.secretName` | Deployment (`apps/v1`, `Recreate` strategy) | `<name>` |
| `spec.serviceType` | Service | `<name>` |
| `spec.storage.size` (optional) | PersistentVolumeClaim (`ReadWriteOnce`) | `<name>-data` |

All three carry `app.kubernetes.io/managed-by=liveforge-operator`,
`app.kubernetes.io/instance=<name>`, and a controller ownerReference. The
Deployment repeats the hardened pod from `deploy/k8s/liveforge.yaml`: uid/gid
10001, dropped capabilities, read-only config mount from the ConfigMap's
`liveforge.yaml` key, credential environment variables from the Secret
(`api-token`, `console-password`, `publish-secret`, `subscribe-secret`),
`/api/v1/server/health` probes on port 8090, and `/data` on the PVC or an
`emptyDir` when no storage is requested. The server pod does not mount a
service account token.

Each pass lists the `LiveForgeInstance` objects in one namespace, waits for
the referenced ConfigMap and Secret, creates or updates the owned objects when
a spec hash annotation changes, and writes status conditions `ConfigReady`,
`Reconciled`, and `Available`.

## Files

| Path | Purpose |
| --- | --- |
| `operator/liveforge_operator.py` | Operator: Kubernetes REST client, spec validation, object builders, reconcile loop, CLI |
| `operator/Dockerfile` | Container image running as uid 10001 |
| `tests/test_liveforge_operator.py` | Standard-library `unittest` suite against a fake Kubernetes API server |
| `../../deploy/k8s/operator/install.yaml` | CRD, namespace, service account, least-privilege RBAC, operator Deployment |
| `../../deploy/k8s/operator/example-instance.yaml` | Example Secret, ConfigMap, and LiveForgeInstance |
| `../../docs/recipes/kubernetes-operator.md` | Walkthrough, spec and status reference, limitations |

## Quick start

```sh
docker build -t registry.example.com/liveforge-operator:v0.1.0 examples/kubernetes/operator
docker push registry.example.com/liveforge-operator:v0.1.0
# Replace REPLACE_WITH_OPERATOR_IMAGE in deploy/k8s/operator/install.yaml first.
kubectl apply -f deploy/k8s/operator/install.yaml
# Replace every REPLACE_WITH_* value in deploy/k8s/operator/example-instance.yaml first.
kubectl apply -f deploy/k8s/operator/example-instance.yaml
kubectl -n liveforge get liveforgeinstances
kubectl -n liveforge get lfi liveforge -o jsonpath='{.status.conditions}' | jq .
```

## Run one pass locally

```sh
python3 examples/kubernetes/operator/liveforge_operator.py \
  --kube-api https://127.0.0.1:6443 \
  --token-file /path/to/token \
  --ca-file /path/to/ca.crt \
  --namespace liveforge \
  --once
```

The command prints one JSON statistics line (`instances`, `created`,
`updated`, `status_updated`, `unchanged`, `pending`, `invalid`, `failed`,
`errors`) and exits 0 on success, 1 when the list call or any instance API call
failed, 2 on invalid options, or 130 when interrupted. Inside a pod the
operator reads `KUBERNETES_SERVICE_HOST`/`KUBERNETES_SERVICE_PORT` and the
service account token, namespace, and CA files, so only `--interval` is passed
in `deploy/k8s/operator/install.yaml`.

## Tests

```sh
python3 -m unittest discover -s examples/kubernetes/tests -v
CGO_ENABLED=0 go test ./config -run TestDeployKubernetesOperator -count=1
```

The Python suite starts a fake Kubernetes API server on localhost and covers
object creation, idempotent re-runs, updates that preserve allocated Service
fields, pending and invalid specs, per-instance failures, adoption refusal,
and the CLI exit codes. The Go test decodes the manifests in
`deploy/k8s/operator/` and checks the CRD schema, RBAC verbs, Deployment
hardening, and that the example ConfigMap loads as a hardened LiveForge
configuration.

## Limitations

This is a reference implementation, not a production controller. It polls
instead of watching, runs as a single replica without leader election, has no
finalizers, and refuses to modify a child object of the same name unless the
object already carries this operator's ownership labels. It never deletes
children; garbage collection removes them through ownerReferences when the
LiveForgeInstance is deleted. LiveForge stream state is in memory, so
`replicas` above 1 only makes sense behind an external stream router, and a
`ReadWriteOnce` data volume is mounted by pods on a single node.

See [docs/recipes/kubernetes-operator.md](../../docs/recipes/kubernetes-operator.md)
for the full walkthrough.
