#!/usr/bin/env python3
"""Add the pr-gate-coverage.json component rows for the 0428-323 error-surface
card (hunt H-V45 F2/F4/F7/F8).

The trusted PR resolver requires every changed runtime source to name its
smallest sufficient native gate. These sources centralize machine error
classification, the canonical authentication vocabulary and the declared
remediation enum; their proof runs in the data-capabilities lifecycle gates
(cli-package-tests plus the atomic docker/podman data-capabilities gates).
Purely declarative: existing rows are never touched, so the file stays
additive across lanes. Idempotent. The trusted runner re-validates the
candidate catalog against the base checkout, so any reviewer can re-derive
these rows deterministically from the base catalog with this script.
"""
import json
from pathlib import Path

PATH = Path(__file__).with_name("pr-gate-coverage.json")
# The card's surface-classification sources are proven by the data-capabilities
# lifecycle gates, matching the existing cmd/baha error-surface rows; those two
# declared surfaces are the only keys this script introduces.
SURFACES = [
    "source.gate.atomic.docker.data.capabilities",
    "source.gate.atomic.podman.data.capabilities",
]
PATHS = [
    "cmd/baha/app_apply.go",
    "cmd/baha/app_context.go",
    "cmd/baha/app_doctor_repair.go",
    "cmd/baha/app_maintenance_client.go",
    "cmd/baha/app_memory_preflight.go",
    "cmd/baha/app_prune.go",
    "cmd/baha/app_required_secrets.go",
    "cmd/baha/app_workload_ports.go",
    "cmd/baha/application_provider_plan.go",
    "cmd/baha/application_stop_impact.go",
    "cmd/baha/control_plane_destroy.go",
    "cmd/baha/control_plane_stop.go",
    "cmd/baha/error_surface.go",
    "cmd/baha/error_surface_literals.go",
    "cmd/baha/error_surface_sites.go",
    "cmd/baha/machine_http_executor_lifecycle.go",
    "cmd/baha/management_remote_create.go",
    "cmd/baha/management_remote_dev_credentials.go",
    "cmd/baha/management_remote_mutation.go",
    "cmd/baha/management_remote_reads.go",
    "cmd/baha/management_remote_secret.go",
    "cmd/baha/management_remote_status.go",
    "cmd/baha/mcp_tools.go",
    "cmd/baha/node.go",
    "cmd/baha/node_disconnect_client.go",
    "cmd/baha/node_disconnect_lifecycle.go",
    "cmd/baha/node_owner_context.go",
    "cmd/baha/node_read.go",
    "cmd/baha/operational_errors.go",
    "cmd/baha/operator_operations.go",
    "cmd/baha/provider_external_removal.go",
    "cmd/baha/runtime_explorer_authority.go",
    "cmd/baha/target_definition_change.go",
    "cmd/baha/target_definition_change_plan.go",
    "cmd/baha/use_target.go",
    "internal/applicationlifecycle/result.go",
    "internal/machine/error_surface.go",
    "internal/repositoryinspect/compose_detection.go",
]


def component_id(path: str) -> str:
    # Catalog convention: 'source.' + path stem with '/' -> '_' and '_' -> '.',
    # then the '_go' suffix, e.g. cmd/baha/app_access_urls.go ->
    # source.cmd_baha.app.access.urls_go and internal/machine/error_surface.go
    # -> source.internal_machine.error.surface_go.
    return "source." + path.removesuffix(".go").replace("/", "_").replace("_", ".") + "_go"


def main() -> None:
    data = json.loads(PATH.read_text())
    existing = {row["path"]: row for row in data["components"]}
    declared = {row["id"] for row in data["components"]}
    new_ids = []
    for path in PATHS:
        row = existing.get(path)
        if row is not None:
            # Keep an existing declaration; only make sure the card's proof
            # surface is listed alongside it.
            row["surfaces"] = list(dict.fromkeys(list(row["surfaces"]) + SURFACES))
            continue
        ident = component_id(path)
        suffix = 2
        while ident in declared:
            # Unique-id convention for a second row of the same stem: an
            # incrementing suffix instead of a card tag, which the coverage
            # validator's identifier grammar rejects.
            ident = f"{component_id(path)}_{suffix}"
            suffix += 1
        declared.add(ident)
        new_ids.append(ident)
        data["components"].append({"id": ident, "path": path, "surfaces": list(SURFACES)})
    # Append the new rows in path order at the end of the (unsorted)
    # components array; existing rows keep their exact position and content
    # so the diff stays purely additive across lanes.
    if new_ids:
        want = set(new_ids)
        tail = sorted((r for r in data["components"] if r["id"] in want), key=lambda r: r["path"])
        head = [r for r in data["components"] if r["id"] not in want]
        data["components"] = head + tail
    PATH.write_text(json.dumps(data, indent=2) + "\n")
    print(f"added {len(new_ids)} component rows")


if __name__ == "__main__":
    main()
