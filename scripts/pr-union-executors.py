#!/usr/bin/env python3
"""Trusted focused-union executor registry, shared by the stage boundary,
the runtime matrix and scripts/pr-focused-union-gate.sh (card 0428-356).

A PR-focused Area gate is executable only when this registry resolves its
exact ID to a concrete executor descriptor.  Candidate-provided strings are
claims, never executor authority: commands exist only in this trusted registry
and dispatch to fixed scripts, never to evaluated candidate text.

Union membership (Owner correction 2026-11-29): the PR union is exactly 58
trusted focused Area IDs plus 15 trusted focused Native IDs.  The coverage
catalog labels 60 Area rows `selection_scope: focused`, but
`atomic/static/mcp` and `atomic/static/shell-ux` are release-only for PR
selection (their only executor is the release/qualify native runtime,
pre-release.yml static_gates -> pre-release-runtime-suite.yml GATE=<name>),
and `atomic/static/ci-fast-check` already carries `selection_scope:
release-only`.  A PR must never claim any of these three passed.
`integration/static/public-contracts` stays inside the 58-ID union and routes
through the existing trusted `pr_public_contracts` executor: a hardcoded
false or a skipped job is not a pass.  The 15 focused Native IDs remain in
their own Owner-scope planner (`pr-native-gate-plan.py`), never in Area
matrices.
"""
import json
import pathlib
import re

ROOT = pathlib.Path(__file__).resolve().parent

GATE_ID_RE = re.compile(r"^[a-z][a-z0-9._-]*(?:/[a-z0-9][a-z0-9._-]*){1,2}$")

# The three release-only Area IDs, kept outside the 58-member PR union.
RELEASE_ONLY_AREA_GATES = (
    "atomic/static/mcp",
    "atomic/static/shell-ux",
    "atomic/static/ci-fast-check",
)

# Explicitly release-only under the atomic tier (kept for the stage boundary).
ATOMIC_STATIC_DEFERRED_RELEASE_ONLY = (
    "atomic/static/shell-ux",
    "atomic/static/mcp",
)

CORELESS_LIFECYCLE_GATES = {
    "integration/docker/coreless-lifecycle",
    "integration/podman/coreless-lifecycle",
}

PUBLIC_CONTRACTS_GATE = "integration/static/public-contracts"

RUNNER = "scripts/pr-focused-union-gate.sh"

# Trusted executor kinds.  Each descriptor carries: the concrete blocking PR
# job (`executor`), the fixed command path (`command`, with <gate-id>/<runtime>/
# <leaf> placeholders resolved from the trusted gate ID only) and the result
# semantics (`result`).  The `check` field names the concrete existing PR-safe
# focused check (card 0428-314 profile) the job actually runs for this class.
EXECUTORS = {
    "atomic-runtime": {
        "executor": "pr_runtime_selected",
        "dispatch": "embedded",
        "check": "pre-release-runtime-suite.yml (runtime class, demo scripts/acceptance.sh)",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "atomic-runtime", "--gate-id", "<gate-id>"],
        "result": "real terminal exit code of the demo acceptance run",
    },
    "coreless-integration": {
        "executor": "pr_selected_integration",
        "dispatch": "embedded",
        "check": "targeted-integration.yml -> scripts/pre-release-integration.py --gate <gate-id>",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "coreless-integration", "--gate-id", "<gate-id>"],
        "result": "real terminal exit code of the coreless integration run",
    },
    "public-contracts": {
        "executor": "pr_public_contracts",
        "dispatch": "embedded",
        "check": "scripts/pre-release-integration.py --gate integration/static/public-contracts",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "public-contracts", "--gate-id",
                    "integration/static/public-contracts"],
        "result": "real terminal exit code of the public contract validator",
    },
    "adoption": {
        "executor": "pr_focused_union_gate",
        "dispatch": "runner",
        "check": "scripts/adoption-conformance.sh (<leaf>)",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "adoption", "--gate", "<leaf>",
                    "--gate-id", "<gate-id>"],
        "result": "real terminal exit code of scripts/adoption-conformance.sh",
    },
    "ha": {
        "executor": "pr_focused_union_gate",
        "dispatch": "runner",
        "check": "scripts/v0.4.21-ha-acceptance.sh (<leaf>)",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "ha", "--gate", "<leaf>", "--runtime", "<runtime>",
                    "--gate-id", "<gate-id>"],
        "result": "real terminal exit code of scripts/v0.4.21-ha-acceptance.sh",
    },
    "integration-static": {
        "executor": "pr_focused_union_gate",
        "dispatch": "runner",
        "check": "scripts/pre-release-integration.py --gate <gate-id>",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "integration-static", "--gate", "<leaf>",
                    "--gate-id", "<gate-id>"],
        "result": "real terminal exit code of the focused static integration check",
    },
    "integration-core-bootstrap": {
        "executor": "pr_focused_union_gate",
        "dispatch": "runner",
        "check": "scripts/pre-release-integration.py --gate <gate-id>",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "integration-core-bootstrap", "--runtime", "<runtime>",
                    "--gate-id", "<gate-id>"],
        "result": "real terminal exit code of the runtime-neutral bootstrap check",
    },
    "static": {
        "executor": "pr_focused_union_gate",
        "dispatch": "runner",
        "check": "baseharbor-demo tests/<leaf>/run.sh (card 0428-314 PR static profile)",
        "command": ["bash", "scripts/pr-focused-union-gate.sh",
                    "--kind", "static", "--gate", "<leaf>",
                    "--gate-id", "<gate-id>"],
        "result": "real terminal exit code of the focused PR static profile check",
    },
}


# Explicit ID -> kind mapping (Owner rule 2026-11-29): registry completeness,
# never name patterns.  Every trusted focused Area ID must be registered here
# by its exact ID; an unknown ID resolves to None and fails closed before any
# matrix or green plan.  The companion union_executor_ids() check below keeps
# this table and the trusted coverage catalog exact on both directions.
GATE_KIND_BY_ID = {
    PUBLIC_CONTRACTS_GATE: "public-contracts",
    "integration/static/configuration-policy": "integration-static",
    "integration/static/browser-terminal": "integration-static",
    "integration/docker/core-bootstrap": "integration-core-bootstrap",
    "integration/podman/core-bootstrap": "integration-core-bootstrap",
    "adoption/conformance": "adoption",
    "adoption/realworld-compose": "adoption",
    "adoption/realworld-quadlet": "adoption",
    "adoption/realworld-kubernetes": "adoption",
    "atomic/static/config-matrix": "static",
    "atomic/static/init": "static",
    "atomic/static/agent": "static",
}
for _runtime in ("docker", "podman"):
    GATE_KIND_BY_ID[f"integration/{_runtime}/coreless-lifecycle"] = "coreless-integration"
    for _group in ("data", "identity", "observability", "routing"):
        GATE_KIND_BY_ID[f"ha/{_runtime}/{_group}"] = "ha"
for _tier in ("docker", "podman"):
    for _leaf in ("backup-restore", "connectivity", "control-plane-recovery",
                  "data-capabilities", "durable-key-value", "failure",
                  "full-destroy", "guided", "identity", "lifecycle",
                  "loki-runtime", "mongodb-runtime", "observability", "policy",
                  "rabbitmq-runtime", "reconciliation", "security",
                  "tempo-runtime"):
        GATE_KIND_BY_ID[f"atomic/{_tier}/{_leaf}"] = "atomic-runtime"
del _runtime, _tier, _leaf, _group


def union_executor_ids():
    """Every registry-covered trusted focused Area ID (exact IDs, no patterns)."""
    return {gate for gate, kind in GATE_KIND_BY_ID.items()
            if kind is not None and gate not in RELEASE_ONLY_AREA_GATES}


def registry_errors():
    """Fail closed when the trusted registry itself is incomplete or unsafe."""
    errors = []
    for kind, executor in EXECUTORS.items():
        if not isinstance(executor.get("executor"), str) or not executor["executor"]:
            errors.append("executor kind without blocking job ID: " + kind)
        command = executor.get("command")
        if (not isinstance(command, list) or len(command) < 3
                or not all(isinstance(part, str) and part for part in command)
                or command[0] != "bash" or command[1] != RUNNER
                or executor.get("dispatch") not in ("embedded", "runner")):
            errors.append("executor kind without concrete runner command: " + kind)
        if not isinstance(executor.get("result"), str) or not executor["result"]:
            errors.append("executor kind without result semantics: " + kind)
        if not isinstance(executor.get("check"), str) or not executor["check"]:
            errors.append("executor kind without concrete check: " + kind)
    for gate in union_executor_ids():
        if gate in RELEASE_ONLY_AREA_GATES:
            errors.append("release-only gate registered as PR executor: " + gate)
        if gate.split("/")[0] not in ("adoption", "atomic", "ha", "integration"):
            errors.append("registry gate outside Area tiers: " + gate)
    missing = sorted(set(focused_area_gate_ids()) - set(GATE_KIND_BY_ID))
    if missing:
        errors.append("trusted focused catalog IDs without registry entry: "
                      + ", ".join(missing))
    return errors


def focused_area_gate_ids(coverage_path=None):
    """Every trusted focused Area ID, minus the explicit release-only exclusions.

    The set is derived dynamically from the trusted coverage catalog: today it
    holds 58 IDs (60 `selection_scope: focused` rows minus the two focused
    rows that are release-only for PR selection).  Counts are never asserted;
    membership is a set operation so catalog changes flow automatically.
    """
    coverage = json.loads(pathlib.Path(
        coverage_path or ROOT / "pr-gate-coverage.json").read_text())
    focused = {row["id"] for row in coverage.get("gates", [])
               if isinstance(row, dict) and isinstance(row.get("id"), str)
               and not row["id"].startswith("native/")
               and row.get("selection_scope", "focused") == "focused"}
    return sorted(focused - set(RELEASE_ONLY_AREA_GATES))


def native_gate_ids(coverage_path=None):
    """Every trusted focused Native ID (enforced by the Owner-scope planner).

    Derived dynamically; today the catalog lists 15 focused native checks.
    """
    coverage = json.loads(pathlib.Path(
        coverage_path or ROOT / "pr-gate-coverage.json").read_text())
    return sorted(row["id"] for row in coverage.get("native_checks", [])
                  if isinstance(row, dict) and isinstance(row.get("id"), str)
                  and row.get("selection_scope", "focused") == "focused")


def _resolve_command(kind, gate_id):
    parts = gate_id.split("/")
    runtime = parts[1] if len(parts) >= 3 else "static"
    leaf = parts[-1]
    command = []
    for part in EXECUTORS[kind]["command"]:
        command.append({"<gate-id>": gate_id, "<runtime>": runtime, "<leaf>": leaf}
                       .get(part, part))
    if any("<" in part for part in command):
        return None
    return command, runtime, leaf


def executor_for(gate_id):
    """Resolve one trusted Area ID by EXACT ID through the registry table.

    Name patterns never grant an executor: an ID missing from GATE_KIND_BY_ID
    resolves to None, so the stage boundary and both matrix modes fail closed
    before emitting any plan (Owner rule 2026-11-29).
    """
    if not isinstance(gate_id, str) or not GATE_ID_RE.match(gate_id):
        return None
    if gate_id in RELEASE_ONLY_AREA_GATES:
        return None
    kind = GATE_KIND_BY_ID.get(gate_id)
    if kind is None:
        return None
    parts = gate_id.split("/")
    resolved = _resolve_command(kind, gate_id)
    if resolved is None:
        return None
    command, command_runtime, _ = resolved
    return {
        "gate_id": gate_id,
        "kind": kind,
        "runtime": command_runtime,
        "gate": parts[-1],
        "executor": EXECUTORS[kind]["executor"],
        "dispatch": EXECUTORS[kind]["dispatch"],
        "check": EXECUTORS[kind]["check"].replace("<leaf>", parts[-1])
                 .replace("<gate-id>", gate_id),
        "command": command,
        "result": EXECUTORS[kind]["result"],
    }


def matrix_item(executor):
    """Compact blocking matrix row for one resolved executor descriptor."""
    return {"id": executor["gate_id"], "kind": executor["kind"],
            "runtime": executor["runtime"], "gate": executor["gate"],
            "executor": executor["executor"], "command": executor["command"]}
