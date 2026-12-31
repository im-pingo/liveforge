"""Self-tests for examples/kubernetes/operator/liveforge_operator.py.

Run from the repository root:

    python3 -m unittest discover -s examples/kubernetes/tests -v

The tests use only the Python standard library. They start a small fake
Kubernetes API server on localhost that stores objects in memory and records
every request, then drive the operator both in-process and as a subprocess.
"""

from __future__ import annotations

import copy
import json
import pathlib
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TESTS_DIR = pathlib.Path(__file__).resolve().parent
EXAMPLES_DIR = TESTS_DIR.parent
OPERATOR_DIR = EXAMPLES_DIR / "operator"
SCRIPT = OPERATOR_DIR / "liveforge_operator.py"
sys.path.insert(0, str(OPERATOR_DIR))

import liveforge_operator  # noqa: E402

NAMESPACE = "media"
IMAGE = "ghcr.io/im-pingo/liveforge:v0.1.0"


def paths(name="edge", namespace=NAMESPACE):
    base = f"/apis/liveforge.im-pingo.io/v1alpha1/namespaces/{namespace}/liveforgeinstances"
    return {
        "list": base,
        "status": f"{base}/{name}/status",
        "deployment": f"/apis/apps/v1/namespaces/{namespace}/deployments/{name}",
        "deployment_collection": f"/apis/apps/v1/namespaces/{namespace}/deployments",
        "service": f"/api/v1/namespaces/{namespace}/services/{name}",
        "service_collection": f"/api/v1/namespaces/{namespace}/services",
        "pvc": f"/api/v1/namespaces/{namespace}/persistentvolumeclaims/{name}-data",
        "pvc_collection": f"/api/v1/namespaces/{namespace}/persistentvolumeclaims",
        "configmap": f"/api/v1/namespaces/{namespace}/configmaps/liveforge-config",
        "secret": f"/api/v1/namespaces/{namespace}/secrets/liveforge-credentials",
    }


def instance(
    name="edge",
    namespace=NAMESPACE,
    *,
    image=IMAGE,
    replicas=1,
    config_map="liveforge-config",
    secret="liveforge-credentials",
    storage=None,
    service_type=None,
    uid="uid-edge",
    generation=1,
    resource_version="7",
    status=None,
):
    spec = {
        "image": image,
        "replicas": replicas,
        "configMapName": config_map,
        "secretName": secret,
    }
    if storage is not None:
        spec["storage"] = storage
    if service_type is not None:
        spec["serviceType"] = service_type
    obj = {
        "apiVersion": "liveforge.im-pingo.io/v1alpha1",
        "kind": "LiveForgeInstance",
        "metadata": {
            "name": name,
            "namespace": namespace,
            "uid": uid,
            "generation": generation,
            "resourceVersion": resource_version,
        },
        "spec": spec,
    }
    if status is not None:
        obj["status"] = status
    return obj


def default_objects():
    p = paths()
    return {
        p["configmap"]: {
            "apiVersion": "v1",
            "kind": "ConfigMap",
            "metadata": {"name": "liveforge-config", "namespace": NAMESPACE},
            "data": {"liveforge.yaml": "server:\n  name: liveforge\n"},
        },
        p["secret"]: {
            "apiVersion": "v1",
            "kind": "Secret",
            "metadata": {"name": "liveforge-credentials", "namespace": NAMESPACE},
            "type": "Opaque",
        },
    }


class FakeKube:
    """In-memory Kubernetes API subset: list CRs, get/post/put objects, status."""

    def __init__(self, instances=(), objects=None, failures=None, token="test-token"):
        self.instances = {obj["metadata"]["name"]: copy.deepcopy(obj) for obj in instances}
        self.objects = copy.deepcopy(objects) if objects is not None else {}
        self.failures = dict(failures or {})
        self.token = token
        self.requests = []
        self._server = None
        self._thread = None

    @property
    def list_path(self):
        return f"/apis/liveforge.im-pingo.io/v1alpha1/namespaces/{NAMESPACE}/liveforgeinstances"

    @property
    def url(self):
        host, port = self._server.server_address
        return f"http://{host}:{port}"

    def __enter__(self):
        fake = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def _handle(self, method):
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                body = json.loads(raw.decode("utf-8")) if raw else None
                fake.requests.append(
                    {
                        "method": method,
                        "path": self.path,
                        "body": body,
                        "authorization": self.headers.get("Authorization", ""),
                        "content_type": self.headers.get("Content-Type", ""),
                    }
                )
                status, payload = fake.dispatch(method, self.path, body)
                data = json.dumps(payload).encode("utf-8") if payload is not None else b""
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                if data:
                    self.wfile.write(data)

            def do_GET(self):
                self._handle("GET")

            def do_POST(self):
                self._handle("POST")

            def do_PUT(self):
                self._handle("PUT")

        self._server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()
        return self

    def __exit__(self, *exc):
        self._server.shutdown()
        self._server.server_close()
        self._thread.join(timeout=5)
        return False

    def dispatch(self, method, path, body):
        if (method, path) in self.failures:
            code = self.failures[(method, path)]
            return code, {"kind": "Status", "status": "Failure", "message": "injected failure", "code": code}
        if method == "GET" and path == self.list_path:
            return 200, {
                "apiVersion": "liveforge.im-pingo.io/v1alpha1",
                "kind": "LiveForgeInstanceList",
                "metadata": {"resourceVersion": "1"},
                "items": list(self.instances.values()),
            }
        if method == "PUT" and path.startswith(self.list_path + "/") and path.endswith("/status"):
            name = path[len(self.list_path) + 1 : -len("/status")]
            if name not in self.instances:
                return 404, {"kind": "Status", "status": "Failure", "message": "not found", "code": 404}
            self.instances[name]["status"] = copy.deepcopy((body or {}).get("status"))
            return 200, body
        if method == "GET":
            if path in self.objects:
                return 200, copy.deepcopy(self.objects[path])
            return 404, {"kind": "Status", "status": "Failure", "message": "not found", "code": 404}
        if method == "POST":
            name = ((body or {}).get("metadata") or {}).get("name") or ""
            target = f"{path.rstrip('/')}/{name}" if name else path
            if target in self.objects:
                return 409, {"kind": "Status", "status": "Failure", "message": "already exists", "code": 409}
            created = copy.deepcopy(body)
            created.setdefault("metadata", {}).setdefault("resourceVersion", "100")
            self.objects[target] = created
            return 201, created
        if method == "PUT":
            if path not in self.objects:
                return 404, {"kind": "Status", "status": "Failure", "message": "not found", "code": 404}
            self.objects[path] = copy.deepcopy(body)
            return 200, body
        return 405, {"kind": "Status", "status": "Failure", "code": 405}

    def writes(self):
        return [r for r in self.requests if r["method"] in ("POST", "PUT")]


def client_for(fake, tmpdir):
    token_file = pathlib.Path(tmpdir) / "token"
    token_file.write_text("test-token\n")
    return liveforge_operator.KubeClient(fake.url, str(token_file))


def find_condition(conditions, kind):
    for condition in conditions or []:
        if condition.get("type") == kind:
            return condition
    return None


class SpecTests(unittest.TestCase):
    def test_defaults(self):
        spec = liveforge_operator.InstanceSpec.from_object(instance(), NAMESPACE)
        self.assertEqual(spec.replicas, 1)
        self.assertEqual(spec.service_type, "ClusterIP")
        self.assertEqual(spec.storage_size, "")
        self.assertEqual(spec.storage_class, "")
        self.assertEqual(spec.image, IMAGE)

    def test_storage_and_service_type(self):
        obj = instance(
            replicas=3,
            storage={"size": "10Gi", "storageClassName": "fast-ssd"},
            service_type="LoadBalancer",
        )
        spec = liveforge_operator.InstanceSpec.from_object(obj, NAMESPACE)
        self.assertEqual(spec.replicas, 3)
        self.assertEqual(spec.storage_size, "10Gi")
        self.assertEqual(spec.storage_class, "fast-ssd")
        self.assertEqual(spec.service_type, "LoadBalancer")

    def test_rejects_invalid_values(self):
        cases = [
            (instance(image=""), "image"),
            (instance(replicas=0), "replicas"),
            (instance(replicas=17), "replicas"),
            (instance(config_map=""), "configMapName"),
            (instance(secret="bad secret"), "secretName"),
            (instance(storage={}), "storage.size"),
            (instance(storage={"size": "10GB"}), "storage.size"),
            (instance(service_type="External"), "serviceType"),
        ]
        for obj, expected in cases:
            with self.subTest(expected=expected):
                with self.assertRaises(liveforge_operator.SpecError) as raised:
                    liveforge_operator.InstanceSpec.from_object(obj, NAMESPACE)
                self.assertIn(expected, str(raised.exception))


class ReconcileTests(unittest.TestCase):
    def test_creates_deployment_service_and_persistent_volume_claim(self):
        obj = instance(storage={"size": "10Gi"})
        with FakeKube(instances=[obj], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            p = paths()
            self.assertEqual(stats["instances"], 1)
            self.assertEqual(
                sorted(stats["created"]),
                ["Deployment/edge", "PersistentVolumeClaim/edge-data", "Service/edge"],
            )
            self.assertIn(p["deployment"], fake.objects)
            self.assertIn(p["service"], fake.objects)
            self.assertIn(p["pvc"], fake.objects)
            for request in fake.requests:
                self.assertEqual(request["authorization"], "Bearer test-token")
            self.assertEqual(stats["status_updated"], 1)
            self.assertEqual(stats["failed"], 0)

    def test_deployment_matches_hardened_manifest(self):
        with FakeKube(instances=[instance(storage={"size": "10Gi"})], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            dep = fake.objects[paths()["deployment"]]
            self.assertEqual(dep["apiVersion"], "apps/v1")
            self.assertEqual(dep["kind"], "Deployment")
            spec = dep["spec"]
            self.assertEqual(spec["replicas"], 1)
            self.assertEqual(spec["strategy"], {"type": "Recreate"})
            pod = spec["template"]["spec"]
            self.assertEqual(pod["securityContext"], {"fsGroup": 10001})
            self.assertIs(pod["automountServiceAccountToken"], False)
            self.assertNotIn("serviceAccountName", pod)
            container = pod["containers"][0]
            self.assertEqual(container["name"], "liveforge")
            self.assertEqual(container["image"], IMAGE)
            self.assertEqual(container["args"], ["-c", "/etc/liveforge/liveforge.yaml"])
            ports = {port["name"]: port for port in container["ports"]}
            self.assertEqual(ports["api"], {"name": "api", "containerPort": 8090})
            self.assertEqual(ports["srt"], {"name": "srt", "containerPort": 6000, "protocol": "UDP"})
            self.assertEqual(ports["sip"], {"name": "sip", "containerPort": 5060, "protocol": "UDP"})
            self.assertEqual(len(ports), 9)
            env = {entry["name"]: entry["valueFrom"]["secretKeyRef"] for entry in container["env"]}
            self.assertEqual(
                env,
                {
                    "LIVEFORGE_API_TOKEN": {"name": "liveforge-credentials", "key": "api-token"},
                    "LIVEFORGE_CONSOLE_PASSWORD": {"name": "liveforge-credentials", "key": "console-password"},
                    "LIVEFORGE_PUBLISH_SECRET": {"name": "liveforge-credentials", "key": "publish-secret"},
                    "LIVEFORGE_SUBSCRIBE_SECRET": {"name": "liveforge-credentials", "key": "subscribe-secret"},
                },
            )
            self.assertEqual(container["livenessProbe"]["httpGet"], {"path": "/api/v1/server/health", "port": 8090})
            self.assertEqual(container["readinessProbe"]["httpGet"], {"path": "/api/v1/server/health", "port": 8090})
            security = container["securityContext"]
            self.assertTrue(security["runAsNonRoot"])
            self.assertEqual(security["runAsUser"], 10001)
            self.assertEqual(security["runAsGroup"], 10001)
            self.assertFalse(security["allowPrivilegeEscalation"])
            self.assertEqual(security["capabilities"], {"drop": ["ALL"]})
            mounts = {mount["name"]: mount for mount in container["volumeMounts"]}
            self.assertEqual(mounts["config"]["mountPath"], "/etc/liveforge/liveforge.yaml")
            self.assertEqual(mounts["config"]["subPath"], "liveforge.yaml")
            self.assertTrue(mounts["config"]["readOnly"])
            self.assertEqual(mounts["data"]["mountPath"], "/data")
            self.assertEqual(mounts["tmp"]["mountPath"], "/tmp")
            volumes = {volume["name"]: volume for volume in pod["volumes"]}
            self.assertEqual(volumes["config"]["configMap"]["name"], "liveforge-config")
            self.assertEqual(volumes["data"]["persistentVolumeClaim"]["claimName"], "edge-data")
            self.assertEqual(volumes["tmp"], {"name": "tmp", "emptyDir": {}})
            owner = dep["metadata"]["ownerReferences"][0]
            self.assertEqual(
                owner,
                {
                    "apiVersion": "liveforge.im-pingo.io/v1alpha1",
                    "kind": "LiveForgeInstance",
                    "name": "edge",
                    "uid": "uid-edge",
                    "controller": True,
                    "blockOwnerDeletion": True,
                },
            )

    def test_service_and_pvc_specs(self):
        with FakeKube(
            instances=[instance(storage={"size": "20Gi", "storageClassName": "fast-ssd"}, service_type="LoadBalancer")],
            objects=default_objects(),
        ) as fake, tempfile.TemporaryDirectory() as tmp:
            liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            p = paths()
            service = fake.objects[p["service"]]
            self.assertEqual(service["spec"]["type"], "LoadBalancer")
            self.assertEqual(
                service["spec"]["selector"],
                {"app.kubernetes.io/name": "liveforge", "app.kubernetes.io/instance": "edge"},
            )
            ports = {port["name"]: port for port in service["spec"]["ports"]}
            self.assertEqual(ports["srt"], {"name": "srt", "port": 6000, "targetPort": "srt", "protocol": "UDP"})
            self.assertEqual(ports["api"], {"name": "api", "port": 8090, "targetPort": "api"})
            self.assertEqual(len(ports), 9)
            pvc = fake.objects[p["pvc"]]
            self.assertEqual(pvc["spec"]["accessModes"], ["ReadWriteOnce"])
            self.assertEqual(pvc["spec"]["resources"], {"requests": {"storage": "20Gi"}})
            self.assertEqual(pvc["spec"]["storageClassName"], "fast-ssd")
            self.assertEqual(pvc["metadata"]["ownerReferences"][0]["kind"], "LiveForgeInstance")
            self.assertEqual(service["metadata"]["ownerReferences"][0]["uid"], "uid-edge")

    def test_without_storage_uses_empty_dir_and_no_pvc(self):
        with FakeKube(instances=[instance()], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            p = paths()
            self.assertEqual(sorted(stats["created"]), ["Deployment/edge", "Service/edge"])
            self.assertNotIn(p["pvc"], fake.objects)
            pod = fake.objects[p["deployment"]]["spec"]["template"]["spec"]
            volumes = {volume["name"]: volume for volume in pod["volumes"]}
            self.assertEqual(volumes["data"], {"name": "data", "emptyDir": {}})

    def test_status_conditions_after_reconcile(self):
        with FakeKube(instances=[instance(replicas=2)], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            status = fake.instances["edge"]["status"]
            self.assertEqual(status["observedGeneration"], 1)
            self.assertEqual(status["readyReplicas"], 0)
            conditions = status["conditions"]
            self.assertTrue(find_condition(conditions, "ConfigReady")["status"] == "True")
            reconciled = find_condition(conditions, "Reconciled")
            self.assertEqual(reconciled["status"], "True")
            self.assertEqual(reconciled["reason"], "Reconciled")
            available = find_condition(conditions, "Available")
            self.assertEqual(available["status"], "False")
            self.assertEqual(available["reason"], "MinimumReplicasUnavailable")
            self.assertIn("0/2", available["message"])
            for condition in conditions:
                self.assertRegex(condition["lastTransitionTime"], r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$")

    def test_missing_config_map_waits_without_creating_children(self):
        objects = default_objects()
        del objects[paths()["configmap"]]
        with FakeKube(instances=[instance(storage={"size": "10Gi"})], objects=objects) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            p = paths()
            self.assertEqual(stats["pending"], 1)
            self.assertEqual(stats["created"], [])
            self.assertNotIn(p["deployment"], fake.objects)
            self.assertNotIn(p["service"], fake.objects)
            self.assertNotIn(p["pvc"], fake.objects)
            status = fake.instances["edge"]["status"]
            config = find_condition(status["conditions"], "ConfigReady")
            self.assertEqual(config["status"], "False")
            self.assertEqual(config["reason"], "ConfigMapNotFound")
            self.assertIn("liveforge-config", config["message"])
            reconciled = find_condition(status["conditions"], "Reconciled")
            self.assertEqual(reconciled["status"], "False")
            self.assertEqual(reconciled["reason"], "ConfigNotReady")

    def test_missing_secret_waits_with_reason(self):
        objects = default_objects()
        del objects[paths()["secret"]]
        with FakeKube(instances=[instance()], objects=objects) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            self.assertEqual(stats["pending"], 1)
            config = find_condition(fake.instances["edge"]["status"]["conditions"], "ConfigReady")
            self.assertEqual(config["reason"], "SecretNotFound")
            self.assertIn("liveforge-credentials", config["message"])

    def test_second_pass_is_idempotent(self):
        with FakeKube(instances=[instance(storage={"size": "10Gi"})], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            client = client_for(fake, tmp)
            liveforge_operator.reconcile_pass(client, NAMESPACE)
            fake.requests.clear()
            stats = liveforge_operator.reconcile_pass(client, NAMESPACE)
            self.assertEqual(stats["created"], [])
            self.assertEqual(stats["updated"], [])
            self.assertEqual(stats["status_updated"], 0)
            self.assertEqual(stats["unchanged"], 1)
            self.assertEqual(fake.writes(), [])

    def test_changed_image_updates_deployment_only(self):
        with FakeKube(instances=[instance(storage={"size": "10Gi"})], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            client = client_for(fake, tmp)
            liveforge_operator.reconcile_pass(client, NAMESPACE)
            p = paths()
            created_rv = fake.objects[p["deployment"]]["metadata"]["resourceVersion"]
            self.assertTrue(created_rv)
            fake.requests.clear()
            fake.instances["edge"]["spec"]["image"] = "ghcr.io/im-pingo/liveforge:v0.2.0"
            fake.instances["edge"]["metadata"]["generation"] = 2
            stats = liveforge_operator.reconcile_pass(client, NAMESPACE)
            self.assertEqual(stats["updated"], ["Deployment/edge"])
            self.assertEqual(fake.objects[p["deployment"]]["spec"]["template"]["spec"]["containers"][0]["image"], "ghcr.io/im-pingo/liveforge:v0.2.0")
            put_paths = [r["path"] for r in fake.requests if r["method"] == "PUT"]
            self.assertEqual(put_paths, [p["deployment"], p["status"]])
            self.assertEqual(fake.objects[p["deployment"]]["metadata"]["resourceVersion"], created_rv)
            self.assertEqual(fake.instances["edge"]["status"]["observedGeneration"], 2)

    def test_service_update_preserves_allocated_fields(self):
        p = paths()
        existing = {
            "apiVersion": "v1",
            "kind": "Service",
            "metadata": {
                "name": "edge",
                "namespace": NAMESPACE,
                "resourceVersion": "21",
                "labels": {
                    "app.kubernetes.io/name": "liveforge",
                    "app.kubernetes.io/instance": "edge",
                    "app.kubernetes.io/managed-by": "liveforge-operator",
                },
                "annotations": {liveforge_operator.SPEC_HASH_ANNOTATION: "stale"},
            },
            "spec": {
                "type": "NodePort",
                "clusterIP": "10.96.0.50",
                "clusterIPs": ["10.96.0.50"],
                "ipFamilies": ["IPv4"],
                "ipFamilyPolicy": "SingleStack",
                "selector": {"app.kubernetes.io/name": "liveforge", "app.kubernetes.io/instance": "edge"},
                "ports": [
                    {"name": "api", "port": 8090, "targetPort": "api", "nodePort": 30090},
                ],
            },
        }
        objects = default_objects()
        objects[p["service"]] = existing
        with FakeKube(instances=[instance(service_type="NodePort")], objects=objects) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            self.assertEqual(stats["updated"], ["Service/edge"])
            updated = fake.objects[p["service"]]
            self.assertEqual(updated["metadata"]["resourceVersion"], "21")
            self.assertEqual(updated["spec"]["clusterIP"], "10.96.0.50")
            self.assertEqual(updated["spec"]["clusterIPs"], ["10.96.0.50"])
            ports = {port["name"]: port for port in updated["spec"]["ports"]}
            self.assertEqual(ports["api"]["nodePort"], 30090)
            self.assertEqual(len(ports), 9)
            self.assertNotEqual(updated["metadata"]["annotations"][liveforge_operator.SPEC_HASH_ANNOTATION], "stale")

    def test_deployment_ready_replicas_drive_available_condition(self):
        p = paths()
        with FakeKube(instances=[instance(replicas=2)], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            client = client_for(fake, tmp)
            liveforge_operator.reconcile_pass(client, NAMESPACE)
            deployment = fake.objects[p["deployment"]]
            deployment["status"] = {"readyReplicas": 2}
            fake.objects[p["deployment"]] = deployment
            stats = liveforge_operator.reconcile_pass(client, NAMESPACE)
            self.assertEqual(stats["status_updated"], 1)
            status = fake.instances["edge"]["status"]
            self.assertEqual(status["readyReplicas"], 2)
            available = find_condition(status["conditions"], "Available")
            self.assertEqual(available["status"], "True")
            self.assertEqual(available["reason"], "MinimumReplicasAvailable")

    def test_invalid_spec_sets_condition_and_creates_nothing(self):
        with FakeKube(instances=[instance(replicas=0)], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            self.assertEqual(stats["invalid"], 1)
            self.assertEqual(stats["created"], [])
            self.assertEqual(stats["status_updated"], 1)
            reconciled = find_condition(fake.instances["edge"]["status"]["conditions"], "Reconciled")
            self.assertEqual(reconciled["status"], "False")
            self.assertEqual(reconciled["reason"], "SpecInvalid")
            self.assertIn("replicas", reconciled["message"])
            self.assertNotIn(paths()["deployment"], fake.objects)

    def test_instance_api_failure_does_not_stop_other_instances(self):
        first = instance("edge", uid="uid-edge")
        second = instance("backup", uid="uid-backup", config_map="backup-config", secret="backup-credentials")
        objects = default_objects()
        objects["/api/v1/namespaces/media/configmaps/backup-config"] = {"kind": "ConfigMap"}
        objects["/api/v1/namespaces/media/secrets/backup-credentials"] = {"kind": "Secret"}
        with FakeKube(instances=[first, second], objects=objects) as fake, tempfile.TemporaryDirectory() as tmp:
            fake.failures[("GET", paths("edge")["configmap"])] = 500
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            self.assertEqual(stats["failed"], 1)
            self.assertEqual(stats["errors"][0]["name"], "edge")
            self.assertIn("500", stats["errors"][0]["error"])
            self.assertIn(paths("backup")["deployment"], fake.objects)
            self.assertNotIn(paths("edge")["deployment"], fake.objects)

    def test_refuses_to_adopt_unmanaged_object(self):
        p = paths()
        objects = default_objects()
        objects[p["deployment"]] = {
            "apiVersion": "apps/v1",
            "kind": "Deployment",
            "metadata": {"name": "edge", "namespace": NAMESPACE, "resourceVersion": "5", "labels": {"app": "other"}},
            "spec": {"replicas": 7},
        }
        with FakeKube(instances=[instance()], objects=objects) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            self.assertEqual(stats["failed"], 1)
            self.assertIn("not managed", stats["errors"][0]["error"])
            self.assertEqual(stats["created"], [])
            self.assertEqual(fake.objects[p["deployment"]]["spec"], {"replicas": 7})
            self.assertEqual(fake.writes(), [])

    def test_list_failure_raises_kube_error(self):
        with FakeKube(instances=[instance()], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            fake.failures[("GET", fake.list_path)] = 403
            with self.assertRaises(liveforge_operator.KubeError) as raised:
                liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            self.assertEqual(raised.exception.status, 403)

    def test_status_transition_time_is_preserved_while_status_is_unchanged(self):
        with FakeKube(instances=[instance()], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            client = client_for(fake, tmp)
            liveforge_operator.reconcile_pass(client, NAMESPACE)
            first = copy.deepcopy(fake.instances["edge"]["status"]["conditions"])
            fake.requests.clear()
            liveforge_operator.reconcile_pass(client, NAMESPACE)
            second = fake.instances["edge"]["status"]["conditions"]
            self.assertEqual(first, second)

    def test_multiple_instances_in_one_pass(self):
        first = instance("edge", uid="uid-edge")
        second = instance("backup", uid="uid-backup")
        with FakeKube(instances=[first, second], objects=default_objects()) as fake, tempfile.TemporaryDirectory() as tmp:
            stats = liveforge_operator.reconcile_pass(client_for(fake, tmp), NAMESPACE)
            self.assertEqual(stats["instances"], 2)
            self.assertEqual(len(stats["created"]), 4)
            self.assertIn(paths("edge")["deployment"], fake.objects)
            self.assertIn(paths("backup")["deployment"], fake.objects)
            self.assertEqual(fake.objects[paths("backup")["service"]]["metadata"]["ownerReferences"][0]["uid"], "uid-backup")


class CliTests(unittest.TestCase):
    def run_cli(self, args, fake=None, token="test-token", timeout=30):
        with tempfile.TemporaryDirectory() as tmp:
            token_file = pathlib.Path(tmp) / "token"
            if token is not None:
                token_file.write_text(token + "\n")
            argv = [sys.executable, str(SCRIPT)]
            if fake is not None:
                argv += ["--kube-api", fake.url, "--token-file", str(token_file)]
            argv += args
            return subprocess.run(argv, capture_output=True, text=True, timeout=timeout)

    def test_once_prints_stats_and_exits_zero(self):
        with FakeKube(instances=[instance()], objects=default_objects()) as fake:
            result = self.run_cli(["--namespace", NAMESPACE, "--once"], fake)
            self.assertEqual(result.returncode, 0, result.stderr)
            stats = json.loads(result.stdout.strip().splitlines()[-1])
            self.assertEqual(stats["instances"], 1)
            self.assertIn("Deployment/edge", stats["created"])
            self.assertEqual(stats["failed"], 0)
            self.assertIn(paths()["deployment"], fake.objects)

    def test_invalid_options_exit_two(self):
        with tempfile.TemporaryDirectory() as tmp:
            token_file = pathlib.Path(tmp) / "token"
            token_file.write_text("test-token\n")
            good = ["--kube-api", "http://127.0.0.1:1", "--namespace", NAMESPACE, "--token-file", str(token_file)]
            cases = [
                (["--kube-api", "ftp://127.0.0.1", "--namespace", NAMESPACE, "--token-file", str(token_file)], "--kube-api"),
                (["--kube-api", "http://127.0.0.1:1", "--token-file", str(token_file), "--once"], "--namespace"),
                (["--kube-api", "http://127.0.0.1:1", "--namespace", "Bad_NS", "--token-file", str(token_file)], "--namespace"),
                (["--kube-api", "http://127.0.0.1:1", "--namespace", NAMESPACE, "--token-file", "/nonexistent/token"], "--token-file"),
                (good + ["--ca-file", "/nonexistent/ca.crt"], "--ca-file"),
                (good + ["--interval", "0"], "--interval"),
            ]
            for args, expected in cases:
                with self.subTest(expected=expected, args=args):
                    result = subprocess.run(
                        [sys.executable, str(SCRIPT), *args], capture_output=True, text=True, timeout=30
                    )
                    self.assertEqual(result.returncode, 2, result.stderr)
                    self.assertIn(expected, result.stderr)

    def test_list_failure_exits_one(self):
        with FakeKube(instances=[instance()], objects=default_objects()) as fake:
            fake.failures[("GET", fake.list_path)] = 500
            result = self.run_cli(["--namespace", NAMESPACE, "--once"], fake)
            self.assertEqual(result.returncode, 1)
            self.assertIn("500", result.stderr)
            self.assertEqual(result.stdout.strip(), "")

    def test_instance_failure_exits_one_but_invalid_spec_exits_zero(self):
        with FakeKube(instances=[instance()], objects=default_objects()) as fake:
            fake.failures[("GET", paths()["configmap"])] = 503
            result = self.run_cli(["--namespace", NAMESPACE, "--once"], fake)
            self.assertEqual(result.returncode, 1)
            stats = json.loads(result.stdout.strip().splitlines()[-1])
            self.assertEqual(stats["failed"], 1)
        with FakeKube(instances=[instance(replicas=0)], objects=default_objects()) as fake:
            result = self.run_cli(["--namespace", NAMESPACE, "--once"], fake)
            self.assertEqual(result.returncode, 0, result.stderr)
            stats = json.loads(result.stdout.strip().splitlines()[-1])
            self.assertEqual(stats["invalid"], 1)

    def test_in_cluster_environment_defaults(self):
        with tempfile.TemporaryDirectory() as tmp:
            token_file = pathlib.Path(tmp) / "token"
            token_file.write_text("test-token\n")
            env = {
                "KUBERNETES_SERVICE_HOST": "10.96.0.1",
                "KUBERNETES_SERVICE_PORT": "443",
            }
            config = liveforge_operator.config_from_args(
                ["--token-file", str(token_file), "--namespace", NAMESPACE, "--once"], env
            )
            self.assertEqual(config.kube_api, "https://10.96.0.1:443")
            self.assertEqual(config.token_file, str(token_file))
            self.assertEqual(config.namespace, NAMESPACE)
            self.assertEqual(config.interval, liveforge_operator.DEFAULT_INTERVAL)
            self.assertTrue(config.once)
            self.assertIsNone(config.ca_file)

    def test_explicit_ca_file_is_accepted_and_passed_to_client(self):
        with tempfile.TemporaryDirectory() as tmp:
            token_file = pathlib.Path(tmp) / "token"
            token_file.write_text("test-token\n")
            ca_file = pathlib.Path(tmp) / "ca.crt"
            ca_file.write_text("not a real certificate\n")
            config = liveforge_operator.config_from_args(
                [
                    "--kube-api",
                    "https://127.0.0.1:6443",
                    "--token-file",
                    str(token_file),
                    "--ca-file",
                    str(ca_file),
                    "--namespace",
                    NAMESPACE,
                    "--once",
                ],
                {},
            )
            self.assertEqual(config.ca_file, str(ca_file))
            client = liveforge_operator.KubeClient(config.kube_api, config.token_file, config.ca_file)
            self.assertEqual(client.base_url, "https://127.0.0.1:6443")


if __name__ == "__main__":
    unittest.main()
