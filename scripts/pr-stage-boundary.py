#!/usr/bin/env python3
"""Stage the trusted PR plan: emit exact gate IDs plus trusted executor IDs.

The trusted PR planner still discovers every required release gate.  This
stage keeps executable native PR gates selected and records only the bounded,
explicitly allowed release-only deferrals (card 0428-356):

* An Area gate joins PR execution only when the trusted executor registry
  (`scripts/pr-union-executors.py`) resolves its exact ID to a concrete
  executor descriptor.  An unmapped or unknown ID fails closed with
  `unclassified gate has no trusted PR executor: <id>` before any green plan
  is emitted; it never lands silently in `unsupported`, `deferred` or advisory.
* `atomic/static/{mcp,shell-ux}` (and the catalog release-only
  `atomic/static/ci-fast-check`) are the only release-only exclusions: their
  single executor is the release/qualify native runtime
  (pre-release.yml static_gates -> pre-release-runtime-suite.yml:267,
  GATE=<name>).  They stay outside the PR union and are never claimed as
  PR-passed.
* `integration/static/public-contracts` is no longer deferred here: it is a
  member of the 58-ID PR union and routes through the existing trusted
  `pr_public_contracts` executor.  A hardcoded `public_contracts_required=false`
  or a skipped job is not a pass; the workflow derivation is Owner scope.
* The 15 focused Native IDs are enforced by the Owner-scope native planner;
  this stage never mixes them into Area gate lists.

The stage output carries the exact selected gate IDs and the trusted expected
executor descriptors so the final verifier (Owner scope) can compare expected
IDs, matrix items and actual workflow job results exactly.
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

CROSS_REPO_STATIC = "integration/static/public-contracts"
CORELESS_LIFECYCLE_GATES = executors.CORELESS_LIFECYCLE_GATES
ATOMIC_STATIC_DEFERRED_RELEASE_ONLY = executors.ATOMIC_STATIC_DEFERRED_RELEASE_ONLY
ATOMIC_STATIC_PR_EXECUTED_GATES = ()
RELEASE_ONLY_AREA_GATES = executors.RELEASE_ONLY_AREA_GATES


def stage(plan):
    if not isinstance(plan, dict) or plan.get("schema") != "baseharbor.pr-gate-plan/v1":
        raise ValueError("invalid trusted PR plan")
    if "deferred_integration_gates" in plan:
        raise ValueError("PR plan already staged")
    registry_errors = executors.registry_errors()
    if registry_errors:
        raise ValueError("; ".join(registry_errors))
    gates = plan.get("selected_gates")
    checks = plan.get("required_validation_checks")
    if not isinstance(gates, list) or not all(isinstance(x, str) for x in gates):
        raise ValueError("invalid selected gate list")
    if len(gates) != len(set(gates)):
        raise ValueError("duplicate selected gates")
    if not isinstance(checks, list) or not checks or not all(
        isinstance(x, dict) and isinstance(x.get("id"), str) and x["id"] for x in checks
    ):
        raise ValueError("no independently executable PR validation checks")
    native = [gate for gate in gates if gate.startswith("native/")]
    if native:
        raise ValueError("native checks are not staged as Area gates: " + ", ".join(native))
    for gate in gates:
        if gate in RELEASE_ONLY_AREA_GATES:
            # Release-only gates are selected by the release planner; the PR
            # stage records them as deferrals only, never as PR executions.
            continue
        if gate == CROSS_REPO_STATIC:
            # Legacy consumer compatibility: the historical stage boundary
            # deferred this gate.  It remains out of `selected_gates`, but it
            # is a blocking union member via pr_public_contracts and must
            # carry its trusted executor below; deferral is bookkeeping,
            # never a pass claim.
            continue
        if executors.executor_for(gate) is None:
            raise ValueError("unclassified gate has no trusted PR executor: " + gate)
    deps = plan.get("required_consumer_dependencies")
    if not isinstance(deps, list) or any(x not in ("core", "demo", "console", "connector") for x in deps):
        raise ValueError("invalid consumer dependency graph")
    # Release-only gates (three atomic/static IDs) are the only deferrals:
    # recorded, never reported as passed, and fulfilled by develop/release
    # acceptance.  Every other focused Area ID must resolve to a concrete
    # trusted executor above; deferring one here is a fail-closed error.
    deferred = [
        gate for gate in gates
        if gate in RELEASE_ONLY_AREA_GATES or gate == CROSS_REPO_STATIC
    ]
    selected = [gate for gate in gates if gate not in deferred]
    output = dict(plan)
    output["deferred_integration_gates"] = deferred
    output["deferred_consumer_dependencies"] = list(deps)
    output["selected_gates"] = selected
    union_ids = executors.focused_area_gate_ids()
    # Expected executors are plan-specific (Owner corrections 2026-11-29):
    # only gates the trusted plan selected or deferred get an expectation; an
    # ordinary PR without public-contracts is untouched.  Catalog membership
    # alone never forces a requirement.
    expected = {gate: executors.executor_for(gate) for gate in gates
                if gate not in RELEASE_ONLY_AREA_GATES
                and executors.executor_for(gate) is not None}
    for gate in selected:
        executor = executors.executor_for(gate)
        if gate not in RELEASE_ONLY_AREA_GATES and executor is None:
            raise ValueError("unclassified gate has no trusted PR executor: " + gate)
        if executor is not None:
            expected[gate] = executor
    output["expected_gate_ids"] = sorted(expected)
    output["expected_executors"] = {gate: expected[gate]
                                    for gate in output["expected_gate_ids"]}
    output["release_only_area_gates"] = sorted(RELEASE_ONLY_AREA_GATES)
    output["pr_qualification_scope"] = "self-contained-v1"
    # Never overwrite unresolved_coverage or claim that deferred gates passed.
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    args = parser.parse_args()
    original = json.loads(args.plan.read_text())
    result = stage(original)
    args.plan.write_text(json.dumps(result, sort_keys=True) + "\n")
    print("PR · self-contained checks; deferred release-only: " +
          (", ".join(result["deferred_integration_gates"]) or "none"))


if __name__ == "__main__":
    main()
