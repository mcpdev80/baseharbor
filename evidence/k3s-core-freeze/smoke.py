"""Live, single-namespace smoke. The positional prefix must reach the intended cluster."""
import json
import re
import secrets
import subprocess
import sys
import time

# The fixture checks an authenticated cache operation over the application network.
CHECK = r'''import os,socket,urllib.request
s=socket.create_connection((os.environ["CACHE_HOST"],int(os.environ["CACHE_PORT"])),2)
with s, s.makefile("rb") as f:
    s.sendall(("AUTH "+os.environ["CACHE_PASSWORD"]+"\r\n").encode())
    assert f.readline()==b"+OK\r\n"
    s.sendall(b"PING\r\n")
    assert f.readline()==b"+PONG\r\n"
assert urllib.request.urlopen("http://127.0.0.1:8080/", timeout=2).status==200
'''

def require(condition, reason):
    if not condition:
        raise RuntimeError(reason)


def main():
    handoff, cache_image, *kubectl = sys.argv[1:]
    require(kubectl, "an explicit kubectl command prefix is required")
    with open(handoff, encoding="utf-8") as file:
        evidence = json.load(file)
    plan = evidence["plans"]["kubernetes"]
    namespace = plan["Target"]["Scope"]
    require(re.fullmatch(r"baha-freeze-[0-9a-f]{12}", namespace), "invalid fixture scope")
    require(re.fullmatch(r"[^\s]+@sha256:[a-f0-9]{64}", cache_image), "unresolved cache image")
    service, = plan["Services"]
    bindings = {binding["Name"]: binding for binding in plan["Bindings"]}
    require(bindings["password"]["SecretRef"] == "baseharbor://fixture/cache-password", "unknown fixture secret reference")
    port = int(bindings["port"]["PublicValue"])
    cache = bindings["host"]["PublicValue"]
    app = service["Name"]
    owner = {"proof.baseharbor.dev/application": evidence["identity"]["application_id"],
             "proof.baseharbor.dev/deployment": evidence["identity"]["deployment_id"]}
    operator = f"system:serviceaccount:{namespace}:operator"
    denied = f"system:serviceaccount:{namespace}:denied"
    password = secrets.token_hex(24)
    tracked = []

    def call(args, value=None, actor=None, expected=0):
        impersonation = [f"--as={actor}"] if actor else []
        result = subprocess.run(kubectl + impersonation + ["--request-timeout=12s", "-n", namespace] + args,
                                input=None if value is None else json.dumps(value),
                                capture_output=True, text=True, check=False)
        if expected == 403:
            require(result.returncode != 0 and "(Forbidden)" in result.stderr, f"expected Forbidden: {args}")
        elif result.returncode:
            raise RuntimeError(f"kubectl {args} failed: {result.stderr.strip()[:500]}")
        return result.stdout.strip()

    def obj(kind, name, api="v1", **fields):
        return {"apiVersion": api, "kind": kind, "metadata": {"name": name}, **fields}

    def create(value, actor=None):
        call(["create", "-f", "-", "-o", "name"], value, actor)

    def get(kind, name, actor=None):
        return json.loads(call(["get", kind, name, "-o", "json"], actor=actor))

    def delete(path, uid, actor=None):
        call(["delete", "--raw", path, "-f", "-"], {
            "apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": uid},
            "propagationPolicy": "Background",
        }, actor)

    def deployment(name, container, account, labels):
        return obj("Deployment", name, "apps/v1", spec={
            "replicas": 1, "selector": {"matchLabels": labels}, "template": {
                "metadata": {"labels": labels}, "spec": {
                    "serviceAccountName": account, "automountServiceAccountToken": False,
                    "securityContext": {"runAsNonRoot": True, "runAsUser": 10001,
                                        "seccompProfile": {"type": "RuntimeDefault"}},
                    "containers": [dict(container, securityContext={
                        "allowPrivilegeEscalation": False, "capabilities": {"drop": ["ALL"]},
                    })],
                },
            },
        })

    def observe():
        current = get("deployments.apps", app, operator)
        return current["status"].get("observedGeneration") == current["metadata"]["generation"] and (
            current["status"].get("readyReplicas", 0) == 1)

    def service_object(name, labels, service_port):
        return obj("Service", name, spec={"selector": labels, "ports": [{"port": service_port}]})

    password_env = {"name": "CACHE_PASSWORD", "valueFrom": {
        "secretKeyRef": {"name": "platform-cache-binding", "key": "password"}}}
    ns = obj("Namespace", namespace)
    ns["metadata"]["labels"] = {"proof.baseharbor.dev/fixture": namespace,
                               "pod-security.kubernetes.io/enforce": "restricted"}
    create(ns)
    ns_metadata = get("namespaces", namespace)["metadata"]
    base = f"/api/v1/namespaces/{namespace}"
    apps = f"/apis/apps/v1/namespaces/{namespace}"
    try:
        for name in ("operator", "denied", "workload"):
            create(obj("ServiceAccount", name, automountServiceAccountToken=False))
        rbac = "rbac.authorization.k8s.io"
        create(obj("Role", "operator", rbac + "/v1", rules=[
            {"apiGroups": ["apps"], "resources": ["deployments"], "verbs": ["create"]},
            {"apiGroups": ["apps"], "resources": ["deployments"], "resourceNames": [app],
             "verbs": ["get", "delete"]},
            {"apiGroups": [""], "resources": ["services"], "verbs": ["create"]},
            {"apiGroups": [""], "resources": ["services"], "resourceNames": [app],
             "verbs": ["get", "delete"]},
        ]))
        create(obj("RoleBinding", "operator", rbac + "/v1",
                   roleRef={"apiGroup": rbac, "kind": "Role", "name": "operator"},
                   subjects=[{"kind": "ServiceAccount", "name": "operator", "namespace": namespace}]))
        create(obj("Secret", "platform-cache-binding", stringData={"password": password}))
        create(obj("PersistentVolumeClaim", "platform-storage", spec={
            "storageClassName": "", "accessModes": ["ReadWriteOnce"],
            "resources": {"requests": {"storage": "1Mi"}},
        }))
        cache_labels = {"proof.baseharbor.dev/component": "platform-cache"}
        create(deployment(cache, {
            "name": cache, "image": cache_image, "workingDir": "/tmp", "env": [password_env],
            "command": ["sh", "-ec", 'exec valkey-server --requirepass "$CACHE_PASSWORD" --save "" --appendonly no'],
        }, "workload", cache_labels))
        create(service_object(cache, cache_labels, port))
        external_pvc = get("pvc", "platform-storage")["metadata"]["uid"]
        external_service = get("service", cache)["metadata"]["uid"]

        workload = deployment(app, {
            "name": app, "image": service["Image"],
            "env": [{"name": "CACHE_HOST", "value": cache}, {"name": "CACHE_PORT", "value": str(port)}, password_env],
            "command": ["python", "-m", "http.server", str(service["Ports"][0]["Container"]), "--directory", "/tmp"],
            "readinessProbe": {"exec": {"command": ["python", "-c", CHECK]}, "periodSeconds": 2, "timeoutSeconds": 3},
        }, "workload", owner)
        workload["metadata"]["labels"] = owner
        public_port = service["Ports"][0]["Container"]
        endpoint = service_object(app, owner, public_port)
        endpoint["metadata"]["labels"] = owner

        for verb, resource in (("create", "deployments.apps"), ("get", f"deployments.apps/{app}"),
                               ("delete", f"deployments.apps/{app}"), ("create", "services"),
                               ("get", f"services/{app}"), ("delete", f"services/{app}")):
            require(call(["auth", "can-i", verb, resource], actor=operator) == "yes", f"preflight: {verb} {resource}")
        call(["create", "--dry-run=server", "-f", "-", "-o", "name"], workload, denied, expected=403)
        call(["get", "secrets", "platform-cache-binding", "-o", "name"], actor=operator, expected=403)
        call(["get", "nodes", "-o", "name"], actor=operator, expected=403)
        call(["get", "namespaces", namespace, "-o", "name"], actor=operator, expected=403)
        call(["get", "deployments", "-n", "default", "-o", "name"], actor=operator, expected=403)
        require(not call(["get", "deployments.apps", app, "--ignore-not-found", "-o", "name"], actor=operator),
                "denied preflight must not materialize workload")
        print("preflight=allowed denied_dry_run=Forbidden namespace_secret_node_cross_scope=Forbidden", flush=True)

        # Negative ownership control: platform has an object with the expected name.
        create(service_object(app, cache_labels, public_port))
        collision = get("service", app, operator)["metadata"]
        require(collision.get("labels") != owner and evidence["foreign_removal"]["action"] == "blocked",
                "fixture collision did not reach the foreign ownership boundary")
        require(get("service", app, operator)["metadata"]["uid"] == collision["uid"], "foreign collision changed")
        print("same_name_foreign_owner=blocked", flush=True)
        delete(f"{base}/services/{app}", collision["uid"])  # Fixture controller withdraws its own sentinel.

        for value, kind, path in [(workload, "deployments.apps", f"{apps}/deployments/{app}"),
                                  (endpoint, "services", f"{base}/services/{app}")]:
            create(value, operator)
            metadata = get(kind, app, operator)["metadata"]
            require(metadata.get("labels") == owner, "resource did not preserve stable ownership IDs")
            tracked.append((kind, path, metadata["uid"]))

        deadline = time.monotonic() + 85
        while not observe():
            require(time.monotonic() < deadline, "application failed authenticated readiness")
            time.sleep(2)
        pods = json.loads(call(["get", "pods", "-l", ",".join(f"{key}={value}" for key, value in owner.items()), "-o", "json"]))
        pod, = pods["items"]
        observed_image = pod["status"]["containerStatuses"][0]["imageID"]
        require(observed_image == service["Image"], "running image identity differs from resolved OCI image")
        print(f"ready_replicas=1 authenticated_cache=PASS observed_image={observed_image}", flush=True)

        for kind, path, uid in reversed(tracked):
            metadata = get(kind, app, operator)["metadata"]
            require(metadata.get("labels") == owner and metadata["uid"] == uid, "refusing to delete changed instance")
            delete(path, uid, operator)
            deadline = time.monotonic() + 65
            while call(["get", kind, app, "--ignore-not-found", "-o", "name"], actor=operator):
                require(time.monotonic() < deadline, "owned withdrawal did not converge")
                time.sleep(1)
        selector = ",".join(f"{key}={value}" for key, value in owner.items())
        deadline = time.monotonic() + 85
        while call(["get", "pods,replicasets.apps", "-l", selector, "-o", "name"]):
            require(time.monotonic() < deadline, "owned workload descendants did not disappear")
            time.sleep(2)
        require(get("pvc", "platform-storage")["metadata"]["uid"] == external_pvc, "platform PVC changed")
        require(get("service", cache)["metadata"]["uid"] == external_service, "platform Service changed")
        require(get("namespace", namespace)["metadata"]["labels"] == ns_metadata["labels"], "scope labels changed")
        inventory = call(["get", "deployments.apps,services,pvc", "-o", "name"])
        require(set(inventory.splitlines()) == {f"deployment.apps/{cache}", f"service/{cache}",
                                                "persistentvolumeclaim/platform-storage"},
                "unexpected final namespaced inventory")
        print("owned_withdrawal=PASS external_namespace_pvc_service=preserved", flush=True)
    finally:
        # Only the fixture controller can retire the disposable namespace it created.
        delete(base, ns_metadata["uid"])
        deadline = time.monotonic() + 100
        while call(["get", "namespace", namespace, "--ignore-not-found", "-o", "name"]):
            require(time.monotonic() < deadline, "disposable namespace did not terminate")
            time.sleep(1)
        print("fixture_namespace=removed", flush=True)


if __name__ == "__main__":
    main()
