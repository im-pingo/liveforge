#!/usr/bin/env python3
"""Reference Kubernetes operator for LiveForgeInstance custom resources.

The operator is a single-file, standard-library-only example that shows how a
LiveForgeInstance (liveforge.im-pingo.io/v1alpha1) maps onto plain Kubernetes
objects:

    Deployment              <name>          one LiveForge replica set (Recreate)
    Service                 <name>          api, http-stream, rtmp, rtsp, webrtc, srt, sip, dvr, metrics
    PersistentVolumeClaim   <name>-data     only when spec.storage.size is set

Every pass lists LiveForgeInstance objects in one namespace, waits until the
referenced ConfigMap and Secret exist, creates or updates the owned objects
(comparing a spec hash annotation), and writes a status with three conditions:
ConfigReady, Reconciled, and Available.

It is a reference implementation, not a production controller: there are no
watch streams, leader election, finalizers, or adoption of unmanaged objects.
Run it with --once from a CronJob or as a single-replica Deployment.

Usage:
    python3 liveforge_operator.py --kube-api https://127.0.0.1:6443 \
        --token-file token --ca-file ca.crt --namespace liveforge --once
"""

from __future__ import annotations

import argparse
import copy
import dataclasses
import datetime
import hashlib
import json
import os
import pathlib
import re
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

GROUP = "liveforge.im-pingo.io"
VERSION = "v1alpha1"
KIND = "LiveForgeInstance"
PLURAL = "liveforgeinstances"
CRD_BASE = f"/apis/{GROUP}/{VERSION}"
SPEC_HASH_ANNOTATION = f"{GROUP}/spec-hash"
MANAGED_BY = "liveforge-operator"
DEFAULT_INTERVAL = 15.0
MIN_REPLICAS = 1
MAX_REPLICAS = 16

SERVICE_ACCOUNT_DIR = "/var/run/secrets/kubernetes.io/serviceaccount"
DEFAULT_TOKEN_FILE = f"{SERVICE_ACCOUNT_DIR}/token"
DEFAULT_NAMESPACE_FILE = f"{SERVICE_ACCOUNT_DIR}/namespace"
DEFAULT_CA_FILE = f"{SERVICE_ACCOUNT_DIR}/ca.crt"

SERVICE_TYPES = ("ClusterIP", "NodePort", "LoadBalancer")

# Container port, Service port, and targetPort share one name each.
PORTS = (
    ("api", 8090, "TCP"),
    ("http-stream", 8080, "TCP"),
    ("rtmp", 1935, "TCP"),
    ("rtsp", 8554, "TCP"),
    ("webrtc", 8443, "TCP"),
    ("srt", 6000, "UDP"),
    ("sip", 5060, "UDP"),
    ("dvr", 8070, "TCP"),
    ("metrics", 9090, "TCP"),
)

SECRET_ENV = (
    ("LIVEFORGE_API_TOKEN", "api-token"),
    ("LIVEFORGE_CONSOLE_PASSWORD", "console-password"),
    ("LIVEFORGE_PUBLISH_SECRET", "publish-secret"),
    ("LIVEFORGE_SUBSCRIBE_SECRET", "subscribe-secret"),
)

# Fields the Kubernetes API server allocates on a Service and rejects when an
# update changes or drops them.
ALLOCATED_SERVICE_FIELDS = ("clusterIP", "clusterIPs", "ipFamilies", "ipFamilyPolicy")

DNS_SUBDOMAIN_RE = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$")
DNS_LABEL_RE = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
STORAGE_QUANTITY_RE = re.compile(r"^[1-9][0-9]*(Mi|Gi|Ti)$")


class OperatorError(Exception):
    """Base class for operator failures."""


class SpecError(ValueError):
    """A LiveForgeInstance spec cannot be translated into Kubernetes objects."""


class KubeError(OperatorError):
    """A Kubernetes API request failed or returned an unexpected status."""

    def __init__(self, message: str, status: int = 0) -> None:
        super().__init__(message)
        self.status = status


@dataclasses.dataclass(frozen=True)
class InstanceSpec:
    """Validated subset of a LiveForgeInstance spec plus its metadata."""

    namespace: str
    name: str
    uid: str
    generation: int
    image: str
    replicas: int = 1
    config_map: str = ""
    secret: str = ""
    storage_size: str = ""
    storage_class: str = ""
    service_type: str = "ClusterIP"

    @classmethod
    def from_object(cls, obj: object, default_namespace: str) -> "InstanceSpec":
        if not isinstance(obj, dict):
            raise SpecError("LiveForgeInstance: object must be a mapping")
        metadata = obj.get("metadata")
        if not isinstance(metadata, dict):
            raise SpecError("metadata: must be an object")
        spec = obj.get("spec")
        if not isinstance(spec, dict):
            raise SpecError("spec: must be an object")

        image = spec.get("image")
        if not isinstance(image, str) or not image.strip() or any(ch.isspace() for ch in image):
            raise SpecError("spec.image: must be a non-empty image reference without whitespace")

        replicas = spec.get("replicas", 1)
        if replicas is None:
            replicas = 1
        if isinstance(replicas, bool) or not isinstance(replicas, int) or not MIN_REPLICAS <= replicas <= MAX_REPLICAS:
            raise SpecError(f"spec.replicas: must be an integer between {MIN_REPLICAS} and {MAX_REPLICAS}")

        config_map = _validated_name(spec.get("configMapName"), "configMapName")
        secret = _validated_name(spec.get("secretName"), "secretName")

        storage_size, storage_class = _validated_storage(spec.get("storage"))

        service_type = spec.get("serviceType") or "ClusterIP"
        if service_type not in SERVICE_TYPES:
            raise SpecError(f"spec.serviceType: must be one of {', '.join(SERVICE_TYPES)}")

        generation = metadata.get("generation")
        if isinstance(generation, bool) or not isinstance(generation, int):
            generation = 0
        return cls(
            namespace=metadata.get("namespace") or default_namespace,
            name=metadata.get("name") or "",
            uid=metadata.get("uid") or "",
            generation=generation,
            image=image,
            replicas=replicas,
            config_map=config_map,
            secret=secret,
            storage_size=storage_size,
            storage_class=storage_class,
            service_type=service_type,
        )


def _validated_name(value: object, field: str) -> str:
    if not isinstance(value, str) or not value:
        raise SpecError(f"spec.{field}: must be a non-empty Kubernetes object name")
    if len(value) > 253 or not DNS_SUBDOMAIN_RE.match(value):
        raise SpecError(f"spec.{field}: {value!r} is not a valid Kubernetes object name")
    return value


def _validated_storage(storage: object) -> tuple[str, str]:
    if storage is None:
        return "", ""
    if not isinstance(storage, dict):
        raise SpecError("spec.storage.size: storage must be an object with a size")
    size = storage.get("size")
    if not isinstance(size, str) or not STORAGE_QUANTITY_RE.match(size):
        raise SpecError("spec.storage.size: must be a positive quantity in Mi, Gi, or Ti, for example 10Gi")
    class_name = storage.get("storageClassName")
    if class_name is None:
        return size, ""
    if not isinstance(class_name, str) or not class_name:
        raise SpecError("spec.storage.storageClassName: must be a non-empty string")
    return size, class_name


def selector_labels_for(name: str) -> dict:
    return {"app.kubernetes.io/name": "liveforge", "app.kubernetes.io/instance": name}


def labels_for(name: str) -> dict:
    return {
        "app.kubernetes.io/name": "liveforge",
        "app.kubernetes.io/instance": name,
        "app.kubernetes.io/managed-by": MANAGED_BY,
    }


def owner_reference(spec: InstanceSpec) -> dict:
    return {
        "apiVersion": f"{GROUP}/{VERSION}",
        "kind": KIND,
        "name": spec.name,
        "uid": spec.uid,
        "controller": True,
        "blockOwnerDeletion": True,
    }


def canonical_hash(value: object) -> str:
    payload = json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True)
    return hashlib.sha256(payload.encode("utf-8")).hexdigest()


def _metadata(spec: InstanceSpec, name: str | None = None) -> dict:
    return {
        "name": name or spec.name,
        "namespace": spec.namespace,
        "labels": labels_for(spec.name),
        "annotations": {SPEC_HASH_ANNOTATION: canonical_hash({})},
        "ownerReferences": [owner_reference(spec)],
    }


def _stamp(obj: dict) -> dict:
    obj["metadata"]["annotations"][SPEC_HASH_ANNOTATION] = canonical_hash(obj["spec"])
    return obj


def _container_ports() -> list:
    ports = []
    for name, port, protocol in PORTS:
        entry = {"name": name, "containerPort": port}
        if protocol != "TCP":
            entry["protocol"] = protocol
        ports.append(entry)
    return ports


def _service_ports() -> list:
    ports = []
    for name, port, protocol in PORTS:
        entry = {"name": name, "port": port, "targetPort": name}
        if protocol != "TCP":
            entry["protocol"] = protocol
        ports.append(entry)
    return ports


def _env_for(secret: str) -> list:
    return [
        {"name": env_name, "valueFrom": {"secretKeyRef": {"name": secret, "key": key}}}
        for env_name, key in SECRET_ENV
    ]


def _data_volume(spec: InstanceSpec) -> dict:
    if spec.storage_size:
        return {"name": "data", "persistentVolumeClaim": {"claimName": f"{spec.name}-data"}}
    return {"name": "data", "emptyDir": {}}


def build_deployment(spec: InstanceSpec) -> dict:
    selector = selector_labels_for(spec.name)
    container = {
        "name": "liveforge",
        "image": spec.image,
        "imagePullPolicy": "IfNotPresent",
        "args": ["-c", "/etc/liveforge/liveforge.yaml"],
        "ports": _container_ports(),
        "env": _env_for(spec.secret),
        "livenessProbe": {
            "httpGet": {"path": "/api/v1/server/health", "port": 8090},
            "initialDelaySeconds": 10,
            "periodSeconds": 20,
        },
        "readinessProbe": {
            "httpGet": {"path": "/api/v1/server/health", "port": 8090},
            "initialDelaySeconds": 5,
            "periodSeconds": 10,
        },
        "securityContext": {
            "runAsNonRoot": True,
            "runAsUser": 10001,
            "runAsGroup": 10001,
            "allowPrivilegeEscalation": False,
            "capabilities": {"drop": ["ALL"]},
        },
        "volumeMounts": [
            {"name": "config", "mountPath": "/etc/liveforge/liveforge.yaml", "subPath": "liveforge.yaml", "readOnly": True},
            {"name": "data", "mountPath": "/data"},
            {"name": "tmp", "mountPath": "/tmp"},
        ],
    }
    pod_spec = {
        # The LiveForge server never calls the Kubernetes API, so the pod does
        # not need a mounted service account token.
        "automountServiceAccountToken": False,
        "securityContext": {"fsGroup": 10001},
        "containers": [container],
        "volumes": [
            {"name": "config", "configMap": {"name": spec.config_map}},
            _data_volume(spec),
            {"name": "tmp", "emptyDir": {}},
        ],
    }
    deployment = {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": _metadata(spec),
        "spec": {
            "replicas": spec.replicas,
            "strategy": {"type": "Recreate"},
            "selector": {"matchLabels": dict(selector)},
            "template": {"metadata": {"labels": dict(selector)}, "spec": pod_spec},
        },
    }
    return _stamp(deployment)


def build_service(spec: InstanceSpec) -> dict:
    service = {
        "apiVersion": "v1",
        "kind": "Service",
        "metadata": _metadata(spec),
        "spec": {
            "type": spec.service_type,
            "selector": selector_labels_for(spec.name),
            "ports": _service_ports(),
        },
    }
    return _stamp(service)


def build_pvc(spec: InstanceSpec) -> dict:
    pvc_spec = {
        "accessModes": ["ReadWriteOnce"],
        "resources": {"requests": {"storage": spec.storage_size}},
    }
    if spec.storage_class:
        pvc_spec["storageClassName"] = spec.storage_class
    pvc = {
        "apiVersion": "v1",
        "kind": "PersistentVolumeClaim",
        "metadata": _metadata(spec, name=f"{spec.name}-data"),
        "spec": pvc_spec,
    }
    return _stamp(pvc)


def _decode(raw: bytes) -> object:
    if not raw:
        return None
    try:
        return json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, ValueError):
        return {"message": raw.decode("utf-8", errors="replace").strip()}


def _http_error(method: str, path: str, status: int, payload: object) -> KubeError:
    message = ""
    if isinstance(payload, dict) and isinstance(payload.get("message"), str):
        message = payload["message"]
    suffix = f": {message}" if message else ""
    return KubeError(f"{method} {path}: HTTP {status}{suffix}", status=status)


class KubeClient:
    """Minimal Kubernetes REST client using a service account bearer token."""

    def __init__(self, base_url: str, token_file: str, ca_file: str | None = None, timeout: float = 10.0) -> None:
        self.base_url = base_url.rstrip("/")
        self.token_file = str(token_file)
        self.ca_file = ca_file
        self.timeout = timeout
        self._ssl_context: ssl.SSLContext | None = None

    def _context(self) -> ssl.SSLContext | None:
        if self.base_url.startswith("https://") and self._ssl_context is None:
            self._ssl_context = ssl.create_default_context(cafile=self.ca_file or None)
        return self._ssl_context

    def _token(self) -> str:
        try:
            return pathlib.Path(self.token_file).read_text(encoding="utf-8").strip()
        except OSError as exc:
            raise KubeError(f"cannot read token file {self.token_file}: {exc}") from exc

    def request(self, method: str, path: str, body: object = None) -> tuple[int, object]:
        headers = {"Authorization": f"Bearer {self._token()}", "Accept": "application/json"}
        data = None
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(self.base_url + path, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(request, timeout=self.timeout, context=self._context()) as response:
                return response.status, _decode(response.read())
        except urllib.error.HTTPError as exc:
            return exc.code, _decode(exc.read())
        except (urllib.error.URLError, OSError, ssl.SSLError) as exc:
            reason = getattr(exc, "reason", exc)
            raise KubeError(f"{method} {path}: {reason}") from exc


def _preserve_service_spec(desired: dict, existing: dict) -> dict:
    spec = copy.deepcopy(desired)
    for field in ALLOCATED_SERVICE_FIELDS:
        if field in existing:
            spec[field] = copy.deepcopy(existing[field])
    allocated = {
        port.get("name"): port["nodePort"]
        for port in existing.get("ports") or []
        if isinstance(port, dict) and "nodePort" in port
    }
    for port in spec.get("ports") or []:
        if port.get("name") in allocated:
            port["nodePort"] = allocated[port["name"]]
    return spec


def _is_managed(existing: dict, desired: dict) -> bool:
    """True when an existing object carries this operator's ownership labels."""
    labels = (existing.get("metadata") or {}).get("labels") or {}
    wanted = desired["metadata"]["labels"]
    return (
        labels.get("app.kubernetes.io/managed-by") == MANAGED_BY
        and labels.get("app.kubernetes.io/instance") == wanted.get("app.kubernetes.io/instance")
    )


def apply_object(kube: KubeClient, collection: str, obj: dict) -> tuple[str, dict]:
    """Create or update one owned object; returns (action, served object)."""
    name = obj["metadata"]["name"]
    path = f"{collection}/{name}"
    status, existing = kube.request("GET", path)
    if status == 404:
        status, created = kube.request("POST", collection, obj)
        if status not in (200, 201, 202):
            raise _http_error("POST", collection, status, created)
        return "created", created if isinstance(created, dict) else obj
    if status != 200 or not isinstance(existing, dict):
        raise _http_error("GET", path, status, existing)
    if not _is_managed(existing, obj):
        instance = obj["metadata"]["labels"].get("app.kubernetes.io/instance", "")
        raise KubeError(
            f'{obj["kind"]}/{name} already exists and is not managed by {MANAGED_BY} for instance "{instance}"; refusing to adopt it',
            status=409,
        )
    annotations = (existing.get("metadata") or {}).get("annotations") or {}
    if annotations.get(SPEC_HASH_ANNOTATION) == obj["metadata"]["annotations"][SPEC_HASH_ANNOTATION]:
        return "unchanged", existing
    updated = copy.deepcopy(obj)
    existing_meta = existing.get("metadata") or {}
    if "resourceVersion" in existing_meta:
        updated["metadata"]["resourceVersion"] = existing_meta["resourceVersion"]
    if obj.get("kind") == "Service":
        updated["spec"] = _preserve_service_spec(updated["spec"], existing.get("spec") or {})
    status, result = kube.request("PUT", path, updated)
    if status != 200:
        raise _http_error("PUT", path, status, result)
    return "updated", result if isinstance(result, dict) else updated


def _now() -> str:
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _find_condition(conditions: object, cond_type: str) -> dict | None:
    for condition in conditions or []:
        if isinstance(condition, dict) and condition.get("type") == cond_type:
            return condition
    return None


def _condition(cond_type: str, status: str, reason: str, message: str, previous: object) -> dict:
    transition = _now()
    prior = _find_condition(previous, cond_type)
    if prior is not None and prior.get("status") == status:
        transition = prior.get("lastTransitionTime") or transition
    return {
        "type": cond_type,
        "status": status,
        "reason": reason,
        "message": message,
        "lastTransitionTime": transition,
    }


def _status_path(namespace: str, name: str) -> str:
    return f"{CRD_BASE}/namespaces/{namespace}/{PLURAL}/{name}/status"


def _put_status(
    kube: KubeClient,
    namespace: str,
    name: str,
    resource_version: str | None,
    previous_status: object,
    new_status: dict,
) -> bool:
    if previous_status == new_status:
        return False
    metadata = {"name": name, "namespace": namespace}
    if resource_version:
        metadata["resourceVersion"] = resource_version
    body = {"apiVersion": f"{GROUP}/{VERSION}", "kind": KIND, "metadata": metadata, "status": new_status}
    path = _status_path(namespace, name)
    status, payload = kube.request("PUT", path, body)
    if status != 200:
        raise _http_error("PUT", path, status, payload)
    return True


@dataclasses.dataclass
class InstanceResult:
    created: list = dataclasses.field(default_factory=list)
    updated: list = dataclasses.field(default_factory=list)
    status_updated: bool = False
    pending: bool = False
    invalid: bool = False


def _record_pending(kube: KubeClient, spec: InstanceSpec, item: dict, reason: str, message: str) -> InstanceResult:
    previous_status = item.get("status")
    previous = (previous_status or {}).get("conditions")
    conditions = [
        _condition("ConfigReady", "False", reason, message, previous),
        _condition("Reconciled", "False", "ConfigNotReady", f"waiting for configuration: {message}", previous),
        _condition("Available", "False", "MinimumReplicasUnavailable", f"0/{spec.replicas} replicas ready", previous),
    ]
    new_status = {"observedGeneration": spec.generation, "readyReplicas": 0, "conditions": conditions}
    result = InstanceResult(pending=True)
    result.status_updated = _put_status(
        kube, spec.namespace, spec.name, _resource_version(item), previous_status, new_status
    )
    return result


def _resource_version(item: dict) -> str | None:
    value = (item.get("metadata") or {}).get("resourceVersion")
    return value if isinstance(value, str) else None


def _apply_child(kube: KubeClient, collection: str, obj: dict, result: InstanceResult) -> dict:
    action, served = apply_object(kube, collection, obj)
    label = f'{obj["kind"]}/{obj["metadata"]["name"]}'
    if action == "created":
        result.created.append(label)
    elif action == "updated":
        result.updated.append(label)
    return served


def _ready_replicas(served: object) -> int:
    if not isinstance(served, dict):
        return 0
    ready = (served.get("status") or {}).get("readyReplicas")
    if isinstance(ready, bool) or not isinstance(ready, int) or ready < 0:
        return 0
    return ready


def _require_object(kube: KubeClient, path: str) -> tuple[bool, object]:
    """GET an object; returns (found, payload). Non-404 errors raise KubeError."""
    status, payload = kube.request("GET", path)
    if status == 200:
        return True, payload
    if status == 404:
        return False, payload
    raise _http_error("GET", path, status, payload)


def _check_config(kube: KubeClient, spec: InstanceSpec) -> tuple[str, str] | None:
    base = f"/api/v1/namespaces/{spec.namespace}"
    found, _ = _require_object(kube, f"{base}/configmaps/{spec.config_map}")
    if not found:
        return "ConfigMapNotFound", f'ConfigMap "{spec.config_map}" not found in namespace "{spec.namespace}"'
    found, _ = _require_object(kube, f"{base}/secrets/{spec.secret}")
    if not found:
        return "SecretNotFound", f'Secret "{spec.secret}" not found in namespace "{spec.namespace}"'
    return None


def _reconcile_children(kube: KubeClient, spec: InstanceSpec, result: InstanceResult) -> int:
    base = f"/api/v1/namespaces/{spec.namespace}"
    deployment = _apply_child(kube, f"/apis/apps/v1/namespaces/{spec.namespace}/deployments", build_deployment(spec), result)
    _apply_child(kube, f"{base}/services", build_service(spec), result)
    if spec.storage_size:
        _apply_child(kube, f"{base}/persistentvolumeclaims", build_pvc(spec), result)
    return _ready_replicas(deployment)


def reconcile_instance(kube: KubeClient, item: object, default_namespace: str) -> InstanceResult:
    if not isinstance(item, dict) or not isinstance(item.get("metadata"), dict):
        return InstanceResult(invalid=True)
    metadata = item["metadata"]
    name = metadata.get("name") if isinstance(metadata.get("name"), str) else ""
    namespace = metadata.get("namespace") or default_namespace
    previous_status = item.get("status")
    generation = metadata.get("generation")
    if isinstance(generation, bool) or not isinstance(generation, int):
        generation = 0

    try:
        spec = InstanceSpec.from_object(item, default_namespace)
    except SpecError as exc:
        conditions = [_condition("Reconciled", "False", "SpecInvalid", str(exc), (previous_status or {}).get("conditions"))]
        new_status = {"observedGeneration": generation, "readyReplicas": 0, "conditions": conditions}
        result = InstanceResult(invalid=True)
        result.status_updated = _put_status(
            kube, namespace, name, _resource_version(item), previous_status, new_status
        )
        return result

    blocked = _check_config(kube, spec)
    if blocked is not None:
        return _record_pending(kube, spec, item, blocked[0], blocked[1])

    result = InstanceResult()
    ready = _reconcile_children(kube, spec, result)
    previous = (previous_status or {}).get("conditions")
    available_status = "True" if ready >= spec.replicas else "False"
    available_reason = "MinimumReplicasAvailable" if ready >= spec.replicas else "MinimumReplicasUnavailable"
    conditions = [
        _condition("ConfigReady", "True", "ConfigFound", f'ConfigMap "{spec.config_map}" and Secret "{spec.secret}" found', previous),
        _condition("Reconciled", "True", "Reconciled", "managed resources are up to date", previous),
        _condition("Available", available_status, available_reason, f"{ready}/{spec.replicas} replicas ready", previous),
    ]
    new_status = {"observedGeneration": spec.generation, "readyReplicas": ready, "conditions": conditions}
    result.status_updated = _put_status(
        kube, spec.namespace, spec.name, _resource_version(item), previous_status, new_status
    )
    return result


def _object_name(item: object) -> str:
    if isinstance(item, dict):
        metadata = item.get("metadata")
        if isinstance(metadata, dict) and isinstance(metadata.get("name"), str):
            return metadata["name"]
    return "<unknown>"


def reconcile_pass(kube: KubeClient, namespace: str) -> dict:
    """Reconcile every LiveForgeInstance in a namespace once."""
    stats = {
        "instances": 0,
        "created": [],
        "updated": [],
        "status_updated": 0,
        "unchanged": 0,
        "pending": 0,
        "invalid": 0,
        "failed": 0,
        "errors": [],
    }
    list_path = f"{CRD_BASE}/namespaces/{namespace}/{PLURAL}"
    status, payload = kube.request("GET", list_path)
    if status != 200:
        raise _http_error("GET", list_path, status, payload)
    items = payload.get("items") if isinstance(payload, dict) else None
    for item in items or []:
        stats["instances"] += 1
        try:
            result = reconcile_instance(kube, item, namespace)
        except KubeError as exc:
            stats["failed"] += 1
            stats["errors"].append({"name": _object_name(item), "namespace": namespace, "error": str(exc)})
            continue
        stats["created"].extend(result.created)
        stats["updated"].extend(result.updated)
        if result.status_updated:
            stats["status_updated"] += 1
        if result.invalid:
            stats["invalid"] += 1
        elif result.pending:
            stats["pending"] += 1
        elif not result.created and not result.updated and not result.status_updated:
            stats["unchanged"] += 1
    return stats


@dataclasses.dataclass(frozen=True)
class Config:
    kube_api: str
    token_file: str
    ca_file: str | None
    namespace: str
    interval: float
    once: bool


def _in_cluster_api(env: object) -> str:
    host = env.get("KUBERNETES_SERVICE_HOST") if hasattr(env, "get") else None
    port = env.get("KUBERNETES_SERVICE_PORT") if hasattr(env, "get") else None
    if not host or not port:
        return ""
    if ":" in host and not host.startswith("["):
        host = f"[{host}]"
    return f"https://{host}:{port}"


def _read_optional(path: str) -> str:
    try:
        return pathlib.Path(path).read_text(encoding="utf-8").strip()
    except OSError:
        return ""


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="liveforge-operator",
        description="Reconcile LiveForgeInstance resources into a Deployment, a Service, and an optional PersistentVolumeClaim.",
    )
    parser.add_argument("--kube-api", help="Kubernetes API server URL; defaults to the in-cluster KUBERNETES_SERVICE_HOST/PORT address.")
    parser.add_argument("--token-file", help=f"Bearer token file; defaults to {DEFAULT_TOKEN_FILE}.")
    parser.add_argument("--ca-file", help=f"CA bundle for the API server; defaults to {DEFAULT_CA_FILE} when it exists.")
    parser.add_argument("--namespace", help="Namespace to reconcile; defaults to the in-cluster service account namespace.")
    parser.add_argument("--interval", type=float, default=DEFAULT_INTERVAL, help=f"Seconds between passes in continuous mode (default {DEFAULT_INTERVAL}).")
    parser.add_argument("--once", action="store_true", help="Run one pass, print the statistics as JSON, and exit.")
    return parser


def config_from_args(argv: list, environ: object = None) -> Config:
    env = os.environ if environ is None else environ
    parser = build_parser()
    args = parser.parse_args(argv)

    kube_api = args.kube_api or _in_cluster_api(env)
    if not kube_api:
        parser.error("--kube-api is required outside a cluster (or set KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT)")
    parsed = urllib.parse.urlparse(kube_api)
    if parsed.scheme not in ("http", "https") or not parsed.netloc:
        parser.error(f"--kube-api must be an http:// or https:// URL, got {kube_api!r}")

    namespace = args.namespace or _read_optional(DEFAULT_NAMESPACE_FILE)
    if not namespace:
        parser.error("--namespace is required (no in-cluster service account namespace file was found)")
    if len(namespace) > 63 or not DNS_LABEL_RE.match(namespace):
        parser.error(f"--namespace must be a valid Kubernetes namespace name, got {namespace!r}")

    token_file = args.token_file or DEFAULT_TOKEN_FILE
    if not pathlib.Path(token_file).is_file():
        parser.error(f"--token-file {token_file} does not exist or is not a readable file")

    ca_file = args.ca_file
    if ca_file is not None:
        if not pathlib.Path(ca_file).is_file():
            parser.error(f"--ca-file {ca_file} does not exist or is not a readable file")
    elif kube_api.startswith("https://") and pathlib.Path(DEFAULT_CA_FILE).is_file():
        ca_file = DEFAULT_CA_FILE

    interval = args.interval
    if not (interval > 0) or interval != interval or interval == float("inf"):
        parser.error(f"--interval must be a positive number of seconds, got {interval!r}")

    return Config(
        kube_api=kube_api.rstrip("/"),
        token_file=str(token_file),
        ca_file=ca_file,
        namespace=namespace,
        interval=interval,
        once=args.once,
    )


def _print_stats(stats: dict) -> None:
    print(json.dumps(stats, sort_keys=True), flush=True)


def _run_once(client: KubeClient, namespace: str) -> int:
    try:
        stats = reconcile_pass(client, namespace)
    except KubeError as exc:
        print(f"error: {exc}", file=sys.stderr, flush=True)
        return 1
    _print_stats(stats)
    return 1 if stats["failed"] else 0


def main(argv: list | None = None) -> int:
    try:
        config = config_from_args(sys.argv[1:] if argv is None else argv)
    except SystemExit as exc:
        return exc.code if isinstance(exc.code, int) else 2
    client = KubeClient(config.kube_api, config.token_file, config.ca_file)
    if config.once:
        return _run_once(client, config.namespace)
    try:
        while True:
            try:
                _print_stats(reconcile_pass(client, config.namespace))
            except KubeError as exc:
                print(f"error: {exc}", file=sys.stderr, flush=True)
            time.sleep(config.interval)
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    sys.exit(main())
