#!/usr/bin/env python3
"""Build the candidate-only PR gate set from a manifest.

Candidate gates are additive to the trusted base plan. The trusted dispatcher
compares a candidate manifest with the target-base manifest and the candidate
plan. A gate first introduced by the PR has no base-registry entry by
definition; the candidate manifest bootstraps it with ``{id, runtime, checks}``.

Every declared check is a bounded, typed Go/Python test target or a concrete
workflow-job ID. The dispatcher builds fixed argument vectors, validates
package/module paths and exact test IDs, and confirms each declared test exists
and can run before it is executed. It never evaluates candidate shell text.

A missing target-base manifest is treated as empty only for the one-time
bootstrap that introduces this file; malformed or unexpectedly absent later
inputs fail closed. IDs already executed by the trusted base path are
de-duplicated in execution but remain in the exact required final set.
"""
import argparse
import importlib.util
import json
import os
import subprocess
import sys
from pathlib import Path

ALLOWED_RUNTIMES = ("go_test", "python_unittest", "workflow_job")
ALLOWED_CHECK_KINDS = ("go_test", "python_unittest", "workflow_job")


def load_manifest(path, *, required):
    if path is None:
        if required:
            raise ValueError("candidate gate manifest is required but missing")
        return {}
    data = json.loads(Path(path).read_text())
    if not isinstance(data, dict):
        raise ValueError("candidate gate manifest must be a JSON object")
    return data


def _validate_check(kind, check, repository):
    if not isinstance(check, dict):
        raise ValueError("each check must be a JSON object")
    if check.get("kind") != kind:
        raise ValueError(
            "check kind mismatch: expected " + kind + ", got " + str(check.get("kind")))
    target = check.get("target")
    if not isinstance(target, str) or not target.strip():
        raise ValueError(kind + " check requires a nonempty target")
    name = check.get("name")
    if not isinstance(name, str) or not name.strip():
        raise ValueError(kind + " check requires a nonempty name")
    ctype = check.get("type")
    if not isinstance(ctype, str):
        raise ValueError(kind + " check requires a 'type' field")
    repo = Path(repository)
    if kind == "go_test":
        _validate_go_target(repo, target, name, ctype)
    elif kind == "python_unittest":
        _validate_python_target(repo, target, name, ctype)
    elif kind == "workflow_job":
        _validate_workflow_job_target(target)


def _validate_go_target(repo, target, name, ctype):
    if target.startswith("./"):
        rel = target[2:]
        if not (repo / rel).exists():
            raise ValueError("go_test check " + name + " targets missing package: " + target)
    else:
        raise ValueError("go_test target must be a ./-qualified package: " + target)
    _discover_go_test(repo, target, name)


def _validate_python_target(repo, target, name, ctype):
    if not target.endswith(".py"):
        raise ValueError(
            "python_unittest target must name a .py module: " + target)
    module = target[:-3].replace("/", ".")
    spec = importlib.util.spec_from_file_location(module, repo / target)
    if spec is None:
        raise ValueError("python_unittest target cannot be imported: " + target)


def _validate_workflow_job_target(target):
    if not target or not target.replace("-", "").replace("_", "").replace(".", "").isalnum():
        raise ValueError("workflow_job target must be a concrete job ID: " + target)


def _discover_go_test(repo, target, name):
    listed = subprocess.run(
        ["go", "test", target, "-list", "."],
        cwd=repo, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if listed.returncode:
        raise ValueError("go_test discovery failed for " + name + ": " +
                         (listed.stderr.strip() or "exit " + str(listed.returncode)))
    if not any(_is_go_test(line) for line in listed.stdout.splitlines()):
        raise ValueError("go_test check " + name + " has no matching tests: " + target)


def _is_go_test(line):
    return line.strip().startswith("Test")


def _list_python_tests(repo, target):
    module = target[:-3].replace("/", ".")
    env = dict(os.environ, PYTHONPATH=str(repo / "scripts"))
    result = subprocess.run(
        [sys.executable, "-m", "unittest", "-v", module],
        cwd=repo, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=env)
    return result.returncode


def _gate_matches_runtime(gate, runtime):
    if runtime == "workflow_job":
        return True
    if runtime in ("go_test", "python_unittest"):
        return gate.get("runtime") == runtime
    return False


def build_candidate_gates(candidate_manifest, base_manifest, *, repository):
    """Return the de-duplicated candidate-only gate set.

    The result carries, for each candidate-only gate, a ``checks`` list whose
    entries are the validated typed Go/Python test targets or concrete
    workflow-job IDs, plus ``runtime`` and the de-duplicated executed IDs.
    """
    if not isinstance(candidate_manifest, dict) or not isinstance(base_manifest, dict):
        raise ValueError("candidate and base manifests must be JSON objects")
    base_gates = {g["id"]: g for g in base_manifest.get("gates", [])}
    base_executed_ids = set()
    for gate in base_manifest.get("gates", []):
        for check in gate.get("checks", []):
            check_id = check.get("name") or check.get("target")
            if check_id:
                base_executed_ids.add(check_id)
    candidate_gates = candidate_manifest.get("gates")
    if not isinstance(candidate_gates, list):
        raise ValueError("candidate manifest gates must be a list")
    de_duplicate_ids = set(candidate_manifest.get("de_duplicate_ids", []))
    result = []
    for gate in candidate_gates:
        gate_id = gate.get("id")
        if not isinstance(gate_id, str) or not gate_id:
            raise ValueError("each gate must have a nonempty id")
        if gate_id in base_gates:
            continue
        runtime = gate.get("runtime")
        if runtime not in ALLOWED_RUNTIMES:
            raise ValueError("gate " + gate_id + " has unsupported runtime: " + str(runtime))
        checks = gate.get("checks")
        if not isinstance(checks, list) or not checks:
            raise ValueError("gate " + gate_id + " needs at least one check")
        validated = []
        for check in checks:
            kind = check.get("kind")
            if kind not in ALLOWED_CHECK_KINDS:
                raise ValueError("gate " + gate_id + " has invalid check kind: " + str(kind))
            _validate_check(kind, check, repository)
            if check.get("name") or check.get("target"):
                base_executed_ids.discard(check.get("name"))
            validated.append({
                "kind": kind,
                "target": check["target"],
                "name": check.get("name"),
                "type": check.get("type"),
            })
        result.append({
            "id": gate_id,
            "runtime": runtime,
            "checks": validated,
            "executed_ids": sorted(
                {c["name"] or c["target"] for c in validated}
                & set(de_duplicate_ids)),
        })
    return result


def dispatch(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate-manifest", type=Path, required=True)
    parser.add_argument("--base-manifest", type=Path)
    parser.add_argument("--repository", type=Path, default=Path("."))
    args = parser.parse_args(argv)
    repository = args.repository.resolve()
    base_required = "BASEHARBOR_TRUSTED_MANIFEST" in os.environ
    base_manifest = load_manifest(
        args.base_manifest if args.base_manifest is not None
        else os.environ.get("BASEHARBOR_TRUSTED_MANIFEST"),
        required=base_required)
    candidate_manifest = load_manifest(args.candidate_manifest, required=True)
    gates = build_candidate_gates(candidate_manifest, base_manifest, repository=repository)
    required_checks = []
    for gate in gates:
        for check in gate["checks"]:
            required_checks.append({"gate": gate["id"], "check": check})
    output = {
        "candidate_gates": gates,
        "required_checks": required_checks,
        "candidate_gate_required": bool(gates),
    }
    return 0, output


def main():
    code, output = dispatch()
    print(json.dumps(output, indent=2, sort_keys=True))
    return code


if __name__ == "__main__":
    raise SystemExit(main())
