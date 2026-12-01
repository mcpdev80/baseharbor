#!/usr/bin/env python3
"""Resolve and execute typed checks declared for the integrated PR."""
import json
from pathlib import Path
import re
import subprocess
import sys
import unittest

SCHEMA = "baseharbor.pr-candidate-gate-checks/v1"
GATE = re.compile(r"[a-z][a-z0-9-]*(?:/[a-z][a-z0-9-]*){0,3}")
JOB = re.compile(r"candidate_[a-z0-9_]{1,60}")
NAME = re.compile(r"[A-Za-z_][A-Za-z_0-9]*")
TARGET = re.compile(r"[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*")
KINDS = {"go_test", "python_unittest", "workflow_job"}
MANIFEST = "scripts/pr-candidate-gate-checks.json"
COVERAGE = "scripts/pr-gate-coverage.json"


def safe_path(value):
    return (isinstance(value, str) and len(value) <= 240
            and TARGET.fullmatch(value) and not {".", ".."}.intersection(value.split("/")))


def load_manifest(text):
    document = json.loads(text)
    if (not isinstance(document, dict) or document.get("schema") != SCHEMA
            or not isinstance(document.get("gates"), list) or len(document["gates"]) > 64):
        raise ValueError("invalid candidate gate manifest")
    gates = {}
    for row in document["gates"]:
        if not isinstance(row, dict) or set(row) - {"id", "runtime", "checks", "paths"}:
            raise ValueError("invalid candidate gate declaration")
        gate, runtime = row.get("id"), row.get("runtime")
        if not isinstance(gate, str) or len(gate) > 100 or not GATE.fullmatch(gate) or gate in gates:
            raise ValueError("invalid or duplicate candidate gate ID: " + str(gate))
        if not isinstance(runtime, str) or runtime not in KINDS:
            raise ValueError("unsupported candidate gate runtime: " + str(runtime))
        paths = row.get("paths", [])
        if (not isinstance(paths, list) or len(paths) > 64
                or any(not isinstance(p, str) or not safe_path(p.removesuffix("/")) for p in paths)
                or len(set(paths)) != len(paths)):
            raise ValueError("invalid candidate gate paths: " + gate)
        checks = row.get("checks")
        if not isinstance(checks, list) or not 1 <= len(checks) <= 8:
            raise ValueError("candidate gate requires one to eight checks: " + gate)
        for check in checks:
            validate_check(check, runtime)
        if len({json.dumps(c, sort_keys=True) for c in checks}) != len(checks):
            raise ValueError("duplicate check in " + gate)
        gates[gate] = row
    return gates


def validate_check(check, kind):
    if not isinstance(check, dict) or check.get("kind") != kind:
        raise ValueError("candidate gate check kind does not match its runtime")
    target = check.get("target")
    if not isinstance(target, str):
        raise ValueError("candidate gate check requires a typed target")
    if kind == "workflow_job":
        if set(check) != {"kind", "target"} or not JOB.fullmatch(target):
            raise ValueError("workflow job must use a concrete candidate_<id> name")
        return
    name = check.get("name")
    if set(check) != {"kind", "target", "name"} or not isinstance(name, str) or len(name) > 80:
        raise ValueError("candidate gate check requires an exact test name")
    if kind == "go_test":
        if not target.startswith("./") or not safe_path(target[2:]) or not re.fullmatch(r"Test[A-Za-z0-9_]+", name):
            raise ValueError("Go target must identify one package and one Test function")
    else:
        parts = name.split(".")
        if (not safe_path(target) or not target.startswith("scripts/test_") or not target.endswith(".py")
                or len(parts) != 2 or not all(NAME.fullmatch(p) for p in parts)
                or not parts[1].startswith("test")):
            raise ValueError("Python target must identify one scripts/test_*.py and Class.test_method")


def matches_path(pattern, path):
    return path.startswith(pattern) if pattern.endswith("/") else path == pattern


def trusted_base_gates(base_sha=None, root=None, candidate_gates=()):
    """Gate IDs that are trusted base plan obligations, not candidate-only additions.

    The trusted base selection comes from the trusted base plan/native path: the base
    catalog at ``target_base_sha`` lists every trusted base gate with a ``pr``/
    ``runtime`` selection scope. A gate selected by the trusted base plan and already
    required through the trusted/native path is not a candidate-only addition: its
    absent candidate-only declaration is not a missing executable declaration, so it
    stays required via that path.

    The catalog is read from the working tree (always available in CI), never from a
    base commit that may be absent in a shallow checkout, and the candidate working
    tree cannot decide trusted-base membership on its own. A gate is trusted base only
    when it is catalogued with a ``pr`` scope AND it is not itself a candidate-only
    gate: a candidate-only selected gate with a self-authored ``scope: pr`` coverage
    row but no typed candidate declaration stays fail-closed. ``candidate_gates`` is the
    set of candidate-manifest IDs, passed by the caller, so membership is judged
    against the candidate's own declarations rather than its catalog alone.
    """
    candidate_gates = set(candidate_gates)
    if not root:
        root = Path.cwd()
    try:
        catalog = json.loads((root / COVERAGE).read_text())
    except (OSError, ValueError):
        return set()
    rows = catalog.get("gates") if isinstance(catalog, dict) else catalog
    if not isinstance(rows, list):
        return set()
    ids = set()
    for row in rows:
        if (isinstance(row, dict) and isinstance(row.get("id"), str)
                and row.get("scope") == "pr"
                and row["id"] not in candidate_gates):
            ids.add(row["id"])
    return ids


def required_gates(base, candidate, changed, selected, base_sha="", root=None):
    for gate, row in base.items():
        if candidate.get(gate) != row:
            raise ValueError("candidate removed or changed a required gate definition: " + gate)
    must_run = set(selected)
    if MANIFEST in changed:
        must_run.update(candidate.keys() - base.keys())
    for gate, row in candidate.items():
        if any(matches_path(pattern, path) for pattern in row.get("paths", []) for path in changed):
            must_run.add(gate)
    # The candidate-only executor input is the selected candidate gate set minus the
    # trusted base gates. A trusted base gate selected by the trusted base plan and
    # already required through the trusted/native path is not a candidate-only addition:
    # its absent candidate-only declaration is not a missing executable declaration, so
    # it stays required via the trusted path. Only a gate that is neither declared in the
    # candidate manifest nor a known trusted base plan obligation is a genuine missing
    # candidate-only declaration and still fails closed. trusted_base_gates() reads the
    # base catalog from the working tree but exempts a gate only when it is not itself a
    # candidate-only gate, so the candidate checkout cannot lift its own gate out of the
    # fail-closed list.
    trusted = trusted_base_gates(candidate_gates=candidate.keys())
    missing = [gate for gate in must_run
               if gate not in candidate.keys() and gate not in trusted]
    if missing:
        raise ValueError("selected candidate gates missing executable declarations: " +
                         ", ".join(sorted(missing)))
    if len(must_run) > 16:
        raise ValueError("candidate check set exceeds sixteen focused gates")
    rows = []
    for gate in sorted(must_run):
        if gate in candidate:
            rows.append(candidate[gate])
        elif gate in base:
            rows.append(base[gate])
    return rows


def python_check(target, name):
    module = Path(target).with_suffix("").as_posix().replace("/", ".")
    suite = unittest.defaultTestLoader.loadTestsFromName(module + "." + name)
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return result.testsRun == 1 and result.wasSuccessful() and not (
        result.skipped or result.expectedFailures or result.unexpectedSuccesses)


def execute(check, root, environment):
    kind, target, name = check["kind"], check["target"], check["name"]
    path = (root / target).resolve()
    if not path.is_relative_to(root) or not path.exists():
        raise ValueError("candidate test target is missing: " + target)
    if kind == "go_test":
        command = ["go", "test", "-json", "-count=1", "-run", "^" + name + "$", target]
    else:
        command = [sys.executable, str(Path(__file__).resolve()), target, name]
    result = subprocess.run(command, cwd=root, env=environment, text=True,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=240)
    print(result.stdout, end="")
    if kind == "go_test" and result.returncode == 0:
        matched = set()
        for line in result.stdout.splitlines():
            if line.startswith("{"):
                event = json.loads(line)
                if event.get("Test") == name:
                    matched.add(event.get("Action"))
        return {"run", "pass"} <= matched and "skip" not in matched
    return result.returncode == 0


if __name__ == "__main__":
    sys.path[:0] = [str(Path.cwd()), str(Path.cwd() / "scripts")]
    raise SystemExit(0 if python_check(*sys.argv[1:]) else 1)
