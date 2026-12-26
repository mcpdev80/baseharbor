"""Run the same OCI images and authenticated readiness check on isolated Compose."""
import json
import secrets
import subprocess
import sys
import tempfile
from pathlib import Path

from smoke import CHECK, require


def main():
    handoff, cache_image = sys.argv[1:]
    with open(handoff, encoding="utf-8") as file:
        plan = json.load(file)["plans"]["docker"]
    service, = plan["Services"]
    bindings = {binding["Name"]: binding for binding in plan["Bindings"]}
    password = secrets.token_hex(24)
    host = bindings["host"]["PublicValue"]
    web_port = service["Ports"][0]["Container"]
    project = "baha-freeze-" + secrets.token_hex(6)
    with tempfile.TemporaryDirectory() as path:
        config = Path(path) / "compose.json"
        config.write_text(json.dumps({"services": {
            service["Name"]: {
                "image": service["Image"],
                "user": "10001",
                "environment": {"CACHE_HOST": host, "CACHE_PORT": bindings["port"]["PublicValue"],
                                "CACHE_PASSWORD": password},
                "command": ["python", "-m", "http.server", str(web_port), "--directory", "/tmp"],
                "healthcheck": {"test": ["CMD", "python", "-c", CHECK], "interval": "2s",
                                "timeout": "4s", "retries": 15},
            },
            host: {
                "image": cache_image, "user": "10001", "working_dir": "/tmp",
                "entrypoint": ["sh", "-ec"],
                "environment": {"CACHE_PASSWORD": password},
                "command": ['exec valkey-server --requirepass "$$CACHE_PASSWORD" --save "" --appendonly no'],
            },
        }}), encoding="utf-8")
        compose = ["docker", "compose", "-p", project, "-f", str(config)]

        def call(*args):
            return subprocess.check_output(compose + list(args), text=True, timeout=100).strip()

        try:
            call("up", "-d", "--wait", "--wait-timeout", "65")
            cid = call("ps", "-q", service["Name"])
            check = subprocess.check_output(["docker", "inspect", "--format", "{{.State.Health.Status}} {{.Config.Image}}", cid],
                                            text=True, timeout=10).strip()
            require(check == f"healthy {service['Image']}", "OCI reference or authenticated readiness differs")
            print("compose_health=healthy authenticated_cache=PASS configured_image=" + service["Image"], flush=True)
        finally:
            call("down")
            require(not call("ps", "-a", "-q"), "fixture containers remain")
            print("compose_inventory=empty", flush=True)


if __name__ == "__main__":
    main()
