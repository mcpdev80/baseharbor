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


def trusted_base_gates(candidate_gates=(), base_coverage=(), base_selected=()):
    """Gate IDs that are trusted base plan obligations, not candidate-only additions.

    Membership is STRICT (the r3 bypass fix): a gate is trusted base only when the
    verified base plan selects it (``base_selected``, the base plan's authoritative
    ``selected_gates`` the candidate cannot rewrite) AND the base_sha-pinned verified
    base catalog (``base_coverage``, read with ``git show`` via ``load_base_coverage``,
    never the candidate working tree) confirms it as a base obligation: a gate row the
    base native path carries — a coverage row with a ``pr`` or ``release-only`` scope,
    or a ``native_checks`` entry (rendered as a scopeless ``{"id", "native": True}``
    row).  The base native path's own executor set is catalog-presence-driven, not
    scope-driven: pr-required-final (the trusted final check on the native path)
    verifies each selected gate against its native executor job, and the native
    path routes a trusted gate it does not also list as its own obligation through
    pr_runtime_selected — so every base-plan-selected gate the verified catalog names
    at all (coverage row of any scope, or native check) has a verified native routing
    and executes at its declared stage.  An ID the verified base plan does NOT select
    — and any arbitrary candidate-authored row, in particular a
    self-authored ``scope == "pr"`` row in the candidate working tree — is NOT trusted
    base membership: such a selected, undeclared gate stays in the fail-closed
    missing-declaration set, so a candidate cannot withdraw a selected gate's
    executable declaration by relying on catalog presence alone.  ``candidate_gates`` is
    the set of candidate-manifest IDs, passed by the caller; a candidate copy of a
    trusted gate must repeat the base row verbatim, which ``required_gates`` enforces,
    so an altered copy can never steal its routing.
    """
    catalogued = {row["id"] for row in base_coverage
                  if isinstance(row, dict) and isinstance(row.get("id"), str)
                  and (row.get("native") is True or "scope" in row)}
    return (set(base_selected) & catalogued) - set(candidate_gates)


def load_base_coverage(base_sha, root=None):
    """Verified base obligation rows for trusted-base membership.

    Reads ``scripts/pr-gate-coverage.json`` from the real base commit identified by
    ``base_sha`` via ``git show``: the coverage ``gates`` rows as ``{id, scope}`` with
    the catalog's own scope, plus a scopeless ``{id, native: True}`` row for every
    ``native_checks`` ID that is not also a coverage gate row (the two catalog ID
    families are disjoint; native checks are obligations of the native path itself and
    carry no candidate-forgeable pr scope).  ``git show`` runs in ``root`` when given,
    otherwise in the process working directory, which is the checked-out baseharbor
    repository in CI (the candidate job runs there with ``--repository .``) and the
    baseharbor worktree in local checks. This is the authoritative trusted-base catalog
    and lives on a base commit the candidate working tree cannot tamper with. A shallow
    checkout without that commit yields no rows, so the caller keeps failing closed on a
    selected, unmanifested candidate-only gate rather than trusting the candidate
    working tree.
    """
    if not base_sha or not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", base_sha):
        return []
    repo_root = Path(root) if root is not None else Path.cwd()
    try:
        result = subprocess.run(
            ["git", "show", f"{base_sha}:scripts/pr-gate-coverage.json"],
            cwd=repo_root, text=True, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, check=False)
    except (OSError, ValueError):
        return []
    if result.returncode != 0:
        return []
    try:
        catalog = json.loads(result.stdout)
    except ValueError:
        return []
    if not isinstance(catalog, dict):
        return list(catalog) if isinstance(catalog, list) else []
    rows = [{"id": row["id"], "scope": row.get("scope")}
            for row in catalog.get("gates", [])
            if isinstance(row, dict) and isinstance(row.get("id"), str)] \
        if isinstance(catalog.get("gates"), list) else []
    native = catalog.get("native_checks")
    if isinstance(native, list):
        rows.extend({"id": row["id"], "native": True}
                    for row in native
                    if isinstance(row, dict) and isinstance(row.get("id"), str))
    return rows


def required_gates(base, candidate, changed, selected, base_sha="", base_selected=(),
                   root=None):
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
    # trusted base gates.  Trust is STRICT: BOTH the verified base plan selection AND the
    # base_sha-pinned catalog confirmation are required, so a base-catalog ID the base
    # plan never selected stays fail-closed (the r3 bypass), an unbacked (unreachable)
    # base selection fails closed, and a self-authored candidate coverage row lifts
    # nothing.  trusted_base_gates() is never driven by the candidate working tree.
    base_coverage = load_base_coverage(base_sha, root=root)
    trusted = trusted_base_gates(candidate_gates=candidate.keys(),
                                 base_coverage=base_coverage,
                                 base_selected=set(base_selected))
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
    # A retained trusted base gate without a declaration executes on the native path,
    # not here: this executor is CANDIDATE-ONLY by contract.  The routing witness is
    # independent of the checkout depth: the trusted base plan's selected gates reach
    # their native executor jobs (the base workflow's runtime-stage job
    # pr_runtime_selected, plus pr_native_selected and the matching focused jobs), and
    # the trusted final check pr-required-final makes each of those job results a hard
    # requirement of the merge — so a retained gate is required and executed even where
    # a shallow candidate checkout cannot resolve the base catalog read.
    # Every selected gate must reach exactly one routing: a row here or the verified
    # native obligation set; a gate in neither fails closed instead of vanishing.
    native_retained = must_run - {row["id"] for row in rows}
    if native_retained - trusted:
        raise ValueError("selected gates lost their required execution routing")
    # The exact retained native set — native-required and natively executed by the
    # trusted routing — computed only from the verified inputs, so a candidate manifest
    # row or candidate working-tree coverage row adds or removes nothing.
    required_gates.native_retained = native_retained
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
