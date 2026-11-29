#!/usr/bin/env python3
"""Dispatch every selected PR runtime gate as a concurrent matrix job.

Focused-plan mode (default) preserves the historical `include`/
`integration_include` outputs consumed by `.github/workflows/ci.yml` and adds
the executor-class outputs (`area_include`, `adoption_include`, `ha_include`,
`integration_include` additions) for the stage boundary and the Owner-scope
final verifier.

Union mode (`--union`, unknown new trusted source) emits the complete 58-ID
PR-focused Area union as one executor matrix.  Every ID must resolve through
the trusted registry (`scripts/pr-union-executors.py`); a missing or
unresolvable executor fails closed before output.  The three release-only
Area gates (`atomic/static/{mcp,shell-ux,ci-fast-check}`) never appear in a
PR matrix, and the 15 focused Native IDs stay in the Owner-scope native
planner output.  Nothing lands silently in `unsupported`.
"""
import argparse
import importlib.util
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location(
    "pr_union_executors", ROOT / "pr-union-executors.py")
executors = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(executors)

CORELESS_LIFECYCLE_GATES = executors.CORELESS_LIFECYCLE_GATES


def _rows(items):
    return sorted(items, key=lambda item: item["id"])


def select(plan, requirements, *, union=False, coverage_path=None):
    registry_errors = executors.registry_errors()
    if registry_errors:
        raise ValueError("; ".join(registry_errors))
    selected = plan.get("selected_gates")
    if not isinstance(selected, list) or len(selected) != len(set(selected)):
        raise ValueError("invalid selected gate set")
    catalog = {g["id"]: g for g in requirements["gates"] if "v0.4.26" in g.get("required_for", [])}
    if not set(selected) <= set(catalog):
        raise ValueError("unknown selected release gate")
    supported = []
    integration = []
    for gate in selected:
        parts = gate.split("/")
        if len(parts) == 3 and parts[0] == "atomic" and parts[1] in ("docker", "podman"):
            supported.append({"id": gate, "runtime": parts[1], "gate": parts[2]})
        elif gate in CORELESS_LIFECYCLE_GATES:
            integration.append({"id": gate, "runtime": parts[1], "gate": "coreless-lifecycle"})
    included = _rows(supported)
    integration_included = _rows(integration)
    supported_ids = {x["id"] for x in supported} | {x["id"] for x in integration}
    result = {
        "include": included or [{"id": "not-required", "runtime": "static", "gate": "not-required"}],
        "required": bool(supported),
        "integration_include": integration_included or [{"id": "not-required", "runtime": "static", "gate": "not-required"}],
        "integration_required": bool(integration_included),
        # With the trusted registry every focused Area ID is executable, so a
        # legitimately selected gate can never be silently unsupported.
        "unsupported": sorted(set(selected) - supported_ids - set(catalog)),
    }
    # Executor-class outputs for the focused plan (stage/final consumption):
    # exactly the selected focused Area gates without a dedicated embedded
    # job, so the new union runner is never a hidden no-op.  Candidate-
    # specific check IDs stay with the planner; journey/native IDs are
    # planner-validated before they ever reach this mapper.
    embedded = supported_ids | {executors.PUBLIC_CONTRACTS_GATE}
    extra_rows = []
    for gate in sorted(selected):
        if gate in embedded or gate in RELEASE_ONLY_RESULT_SKIP:
            continue
        executor = executors.executor_for(gate)
        if executor is None:
            if gate.startswith(('journey/', 'native/')):
                raise ValueError("gate is outside the PR focused Area union: " + gate)
            raise ValueError("unclassified gate has no trusted PR executor: " + gate)
        extra_rows.append({"id": gate, "runtime": executor["runtime"],
                           "gate": executor["gate"]})
    # Handoff contract (Owner, plan deff8069): `extra_include` carries exactly
    # the additional union-runner jobs as {id, runtime, gate}; no existing
    # matrix ID is duplicated and no field derives from candidate text.  The
    # `executor_include` field keeps the full descriptors for the stage and
    # the final verifier.
    result["extra_include"] = extra_rows
    result["extra_required"] = bool(extra_rows)
    result["executor_include"] = [
        executors.matrix_item(executors.executor_for(gate)) for gate in sorted(selected)
        if gate not in embedded and gate not in RELEASE_ONLY_RESULT_SKIP
        and executors.executor_for(gate) is not None]
    if union:
        area_ids = executors.focused_area_gate_ids(coverage_path)
        # Registry completeness before any matrix output (Owner rule
        # 2026-11-29): exact-ID registration in both set directions, never
        # name patterns.
        unregistered = sorted(set(area_ids) - executors.union_executor_ids())
        if unregistered:
            raise ValueError("trusted focused catalog IDs without registry entry: "
                             + ", ".join(unregistered))
        matrix = []
        for gate in area_ids:
            executor = executors.executor_for(gate)
            if executor is None:
                raise ValueError("unclassified gate has no trusted PR executor: " + gate)
            matrix.append(executors.matrix_item(executor))
        ids = [item["id"] for item in matrix]
        # Exact set equality against the trusted catalog derivation; a fixed
        # count is never asserted (Owner rule 2026-11-29).
        if len(ids) != len(set(ids)) or set(ids) != set(area_ids):
            raise ValueError("trusted focused Area union matrix is not exact")
        if set(ids) & set(executors.RELEASE_ONLY_AREA_GATES):
            raise ValueError("release-only gate inside PR union")
        native = executors.native_gate_ids(coverage_path)
        if not native or set(native) & set(ids):
            raise ValueError("trusted focused Native union overlaps or is empty")
        result["union_include"] = sorted(matrix, key=lambda item: item["id"])
        result["union_area_ids"] = ids
        result["union_native_ids"] = native
        result["union_native_executor"] = "pr_native_selected"
        result["union_required"] = True
        result["union_release_only_excluded"] = sorted(executors.RELEASE_ONLY_AREA_GATES)
        result["unsupported"] = sorted(set(selected) - set(catalog))
    return result


RELEASE_ONLY_RESULT_SKIP = executors.RELEASE_ONLY_AREA_GATES


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--requirements", type=Path, required=True)
    parser.add_argument("--union", action="store_true",
                        help="emit the 58-ID trusted focused Area union matrix")
    parser.add_argument("--coverage", type=Path,
                        help="trusted coverage catalog used for union membership")
    args = parser.parse_args()
    print(json.dumps(select(json.loads(args.plan.read_text()),
                            json.loads(args.requirements.read_text()),
                            union=args.union, coverage_path=args.coverage),
                     separators=(",", ":")))


if __name__ == "__main__":
    main()
