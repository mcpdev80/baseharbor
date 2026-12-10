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

# These candidate executors are wrappers around native gates already defined by
# the trusted PR-gate catalog. Keep their first declaration out of the workflow
# bootstrap: the workflow jobs must first land in trusted Base. A later manifest
# row is eligible only when it names the fixed trusted executor and the base
# catalog/workflow already contains that executor. Product paths then select it
# from the trusted manifest on subsequent PRs.
TRUSTED_RUNTIME_CANDIDATE_ROUTES = {
    "atomic/docker/data-capabilities": {
        "target": "candidate_docker_data_capabilities",
        "runtime": "docker",
        "gate": "data-capabilities",
        "paths": [
            "cmd/baha/app_workload.go",
            "cmd/baha/app_workload_runtime_identity_fallback_test.go",
            "internal/machinehttp/source_transfer_test.go",
        ],
    },
    "atomic/podman/data-capabilities": {
        "target": "candidate_podman_data_capabilities",
        "runtime": "podman",
        "gate": "data-capabilities",
        "paths": [
            "internal/cli/cli.go",
            "internal/cli/help_surface_test.go",
            "internal/machinehttp/source_transfer_test.go",
        ],
    },
    "atomic/podman/lifecycle": {
        "target": "candidate_podman_lifecycle_gate",
        "runtime": "podman",
        "gate": "lifecycle",
        "paths": ["internal/runtimeresourceapi/handler.go"],
    },
}

# The reusable runtime workflow executes these Core-owned helpers from the
# candidate checkout. Bind that small execution boundary to the verified base;
# acceptance.sh itself is checked out from the separately verified Demo SHA.
TRUSTED_RUNTIME_EXECUTABLES = (
    ".github/workflows/pre-release-runtime-suite.yml",
    "scripts/ci-core-rootless-runtime.sh",
    "scripts/ci-public-image-cache.py",
    "scripts/ci-install-oras.sh",
    "scripts/ci-runtime-reset.sh",
    "scripts/ci-local-oci-registry.sh",
    "scripts/ci-failure-diagnostics.sh",
    "scripts/ci-assertion-summary.py",
)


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

    The trusted base selection comes from the trusted base plan/native path: the
    verified base plan's ``selected_gates`` (``base_selected``, authoritative and
    candidate-immune — the native selection the candidate cannot rewrite) plus the
    base native path's own obligations, which the VERIFIED base catalog marks: every
    ``native_checks`` entry (``load_base_coverage`` renders those rows with a
    ``native: true`` marker; they carry no coverage scope a candidate could forge).
    A gate selected or required through that trusted path is not a candidate-only
    addition: its absent candidate-only declaration is not a missing executable
    declaration here — ``required_gates`` routes it to its concrete native executor
    witness instead, so it stays required AND executed.

    Membership stays STRICT (the r3 bypass fix): plain coverage rows — of any scope —
    are NOT witnesses on their own.  A base-catalog ID neither selected by the
    verified plan nor marked native by the verified catalog, and in particular any
    arbitrary candidate-authored row such as a self-authored ``scope == "pr"`` row in
    the candidate working tree, is not trusted base membership: a selected,
    undeclared gate like that stays in the fail-closed missing-declaration set.  The
    reader's ``git show`` is SHA-pinned and resolves nothing in a foreign root (see
    ``load_base_coverage``), so the candidate working tree can never feed the
    witnesses.  ``candidate_gates`` is the set of candidate-manifest IDs, passed by
    the caller; a candidate copy of a trusted gate must repeat the base row verbatim,
    which ``required_gates`` enforces, so an altered copy can never steal its routing.
    """
    native_obligations = {row["id"] for row in base_coverage
                          if isinstance(row, dict) and isinstance(row.get("id"), str)
                          and row.get("native") is True}
    # Candidate-immune trusted membership: subtract only candidate IDs that are NOT
    # themselves trusted-base-selected, so a candidate copy of a trusted gate adds
    # routing but never withdraws its native retention (the r5 retention fix).
    candidate_only = set(candidate_gates) - (set(base_selected) | native_obligations)
    return (set(base_selected) | native_obligations) - candidate_only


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


def load_base_workflow(base_sha, root=None):
    """Read the trusted CI workflow from the verified target-base commit."""
    if not base_sha or not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", base_sha):
        return ""
    repo_root = Path(root) if root is not None else Path.cwd()
    try:
        result = subprocess.run(
            ["git", "show", f"{base_sha}:.github/workflows/ci.yml"],
            cwd=repo_root, text=True, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, check=False)
    except (OSError, ValueError):
        return ""
    return result.stdout if result.returncode == 0 else ""


def load_base_file(base_sha, path, root=None):
    """Read an executable file from the exact trusted target-base commit."""
    if (not base_sha or not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", base_sha)
            or not safe_path(path)):
        return None
    repo_root = Path(root) if root is not None else Path.cwd()
    try:
        result = subprocess.run(
            ["git", "show", f"{base_sha}:{path}"], cwd=repo_root,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    except (OSError, ValueError):
        return None
    return result.stdout if result.returncode == 0 else None


def workflow_job_block(workflow, target):
    match = re.search(
        rf"(?ms)^  {re.escape(target)}:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
        workflow)
    return match.group(0) if match else ""


def runner_interface_contract(workflow):
    """Return the complete trusted job contract used by candidate runtime routes."""
    job = workflow_job_block(workflow, "pr_runner_interface")
    if (not job or "Verify integrated #896 isolation interface from trusted base" not in job
            or "ref: ${{ needs.pr_plan.outputs.trusted_base_sha }}" not in job):
        return None
    return job


def validate_trusted_runtime_candidate_routes(base, candidate, base_sha, root=None,
                                              active_routes=()):
    """Validate declarations; bind executable bytes only for routes that will run."""
    declared = set(candidate) & set(TRUSTED_RUNTIME_CANDIDATE_ROUTES)
    active = declared & set(active_routes)
    if not declared:
        return
    coverage = load_base_coverage(base_sha, root=root)
    coverage_ids = {row.get("id") for row in coverage if isinstance(row, dict)}
    trusted_workflow = load_base_workflow(base_sha, root=root)
    candidate_workflow_path = (Path(root) if root is not None else Path.cwd()) / ".github/workflows/ci.yml"
    try:
        candidate_workflow = candidate_workflow_path.read_text()
    except OSError:
        candidate_workflow = ""
    repo_root = Path(root) if root is not None else Path.cwd()
    for gate in sorted(declared):
        expected = TRUSTED_RUNTIME_CANDIDATE_ROUTES[gate]
        row = candidate[gate]
        checks = row.get("checks", [])
        expected_check = {"kind": "workflow_job", "target": expected["target"]}
        # A legacy trusted declaration remains governed by its existing
        # executor. The new candidate wrapper is recognized only by its exact
        # typed target; a first-time declaration with any other target fails.
        if gate in base and row == base[gate] and checks != [expected_check]:
            continue
        if (row.get("runtime") != "workflow_job"
                or row.get("paths") != expected["paths"] or len(checks) != 1
                or checks[0] != expected_check):
            raise ValueError("candidate runtime route does not match trusted executor: " + gate)
        if gate not in coverage_ids:
            raise ValueError("candidate runtime route has no trusted base gate definitions: " + gate)
        base_job = workflow_job_block(trusted_workflow, expected["target"])
        candidate_job = workflow_job_block(candidate_workflow, expected["target"])
        required = (
            f"    name: Candidate gate · {expected['target']}",
            "    uses: ./.github/workflows/pre-release-runtime-suite.yml",
            f"      runtime: {expected['runtime']}",
            f"      gate: {expected['gate']}",
        )
        if not base_job or any(item not in base_job for item in required):
            raise ValueError("candidate runtime executor is absent or differs from trusted Base: "
                             + gate)
        if gate not in active:
            continue
        if candidate_job != base_job:
            raise ValueError("selected candidate runtime executor differs from trusted Base: " + gate)

    if not active:
        return
    # These prerequisites create the exact candidate artifact, verify the Demo
    # source pin, and prove the runner interface from trusted Base. Their output
    # status is meaningful only while their executable job contract is unchanged.
    for job_name in ("pr_candidate", "pr_demo_pin"):
        if workflow_job_block(candidate_workflow, job_name) != workflow_job_block(
                trusted_workflow, job_name):
            raise ValueError("selected candidate route prerequisite differs from trusted Base: "
                             + job_name)
    if runner_interface_contract(candidate_workflow) != runner_interface_contract(trusted_workflow):
        raise ValueError("selected candidate route runner interface differs from trusted Base")
    for path in TRUSTED_RUNTIME_EXECUTABLES:
        trusted = load_base_file(base_sha, path, root=root)
        try:
            current = (repo_root / path).read_bytes()
        except OSError:
            current = None
        if trusted is None or current != trusted:
            raise ValueError("candidate runtime executable differs from trusted Base: " + path)


def _exact_test_blob(root, revision, check):
    """Recognize the same test by bytes, never by a candidate assertion."""
    kind, name = check["kind"], check["name"]
    target = check["target"].removeprefix("./")
    if kind == "go_test":
        prefix = target + "/"
        raw = subprocess.check_output(
            ["git", "-C", str(root), "ls-tree", "-r", "-z", "--name-only",
             revision, "--", target], timeout=15)
        paths = [name.decode() for name in raw.split(b"\0") if name]
        paths = [path for path in paths if path.startswith(prefix)
                 and "/" not in path[len(prefix):] and path.endswith("_test.go")]
        pattern = re.compile(rb"(?m)^[ \t]*func[ \t]+" + re.escape(name.encode()) + rb"[ \t]*\(")
    elif kind == "python_unittest":
        paths = [target]
        class_name, method = name.split(".")
        pattern = (re.compile(rb"(?m)^[ \t]*class[ \t]+" + re.escape(class_name.encode()) + rb"[ \t(:]"),
                   re.compile(rb"(?m)^[ \t]+def[ \t]+" + re.escape(method.encode()) + rb"[ \t]*\("))
    else:
        return None
    if len(paths) > 256:
        raise ValueError("too many files to verify candidate test relocation")
    matches = []
    for path in paths:
        entry = subprocess.check_output(
            ["git", "-C", str(root), "ls-tree", revision, "--", path], timeout=15)
        if not entry.startswith((b"100644 blob ", b"100755 blob ")):
            continue
        blob = entry.split()[2].decode()
        size = int(subprocess.check_output(
            ["git", "-C", str(root), "cat-file", "-s", blob], timeout=15))
        if size > 1_048_576:
            continue
        data = subprocess.check_output(
            ["git", "-C", str(root), "cat-file", "blob", blob], timeout=15)
        patterns = pattern if isinstance(pattern, tuple) else (pattern,)
        if all(regex.search(data) for regex in patterns):
            matches.append(blob)
    if len(matches) > 1:
        raise ValueError("ambiguous candidate test relocation")
    return matches[0] if matches else None


def compatible_gate_repair(previous, proposed, base_sha, integration_sha, root):
    """Allow additive wiring or an unchanged, exactly verified typed-test move."""
    if not isinstance(proposed, dict) or previous.get("runtime") != proposed.get("runtime"):
        return False
    if previous["id"] in TRUSTED_RUNTIME_CANDIDATE_ROUTES:
        return False
    if not set(previous.get("paths", [])) <= set(proposed.get("paths", [])):
        return False
    tracks = proposed["checks"]
    if all(check in tracks for check in previous["checks"]):
        return True
    if (previous["runtime"] not in {"go_test", "python_unittest"} or root is None
            or not all(isinstance(s, str) and re.fullmatch(r"[a-f0-9]{40}", s)
                       for s in (base_sha, integration_sha))):
        return False
    for old in previous["checks"]:
        if old in tracks:
            continue
        replacements = [new for new in tracks if new["kind"] == old["kind"]
                        and new["name"] == old["name"] and new["target"] != old["target"]]
        if len(replacements) != 1:
            return False
        source = _exact_test_blob(root, base_sha, old)
        if not source or _exact_test_blob(root, integration_sha, replacements[0]) != source:
            return False
        if _exact_test_blob(root, integration_sha, old):
            return False
    return True


def required_gates(base, candidate, changed, selected, base_sha="", base_selected=(),
                   root=None, integration_sha=""):
    repaired = set()
    for gate, row in base.items():
        incoming = candidate.get(gate)
        if incoming != row:
            if (MANIFEST not in changed or not compatible_gate_repair(
                    row, incoming, base_sha, integration_sha, root)):
                raise ValueError("candidate removed or changed a required gate definition: " + gate)
            repaired.add(gate)
    # A corrected declaration must execute in this same PR, even if its own
    # paths are absent from this diff; verified native routes keep precedence.
    must_run = set(selected) | repaired
    if MANIFEST in changed:
        # Preserve the historical bootstrap for ordinary candidate declarations.
        # These three wrappers are staged separately: their workflow executors
        # first land in trusted Base; manifest-only addition runs the existing
        # same-PR contract, while verified gate selection or later trusted source
        # paths select the wrapper.
        must_run.update((candidate.keys() - base.keys())
                        - set(TRUSTED_RUNTIME_CANDIDATE_ROUTES))
    for gate, row in candidate.items():
        if (gate in TRUSTED_RUNTIME_CANDIDATE_ROUTES and gate not in base
                and gate not in selected):
            continue
        if any(matches_path(pattern, path) for pattern in row.get("paths", []) for path in changed):
            must_run.add(gate)
    # The candidate-only executor input is the selected candidate gate set minus the
    # trusted base gates: BOTH the verified base plan selection AND the verified,
    # base_sha-pinned catalog witness are required (trusted_base_gates), so a
    # base-catalog coverage ID the base plan never selected stays fail-closed (the r3
    # bypass) and a self-authored candidate coverage row lifts nothing.
    base_coverage = load_base_coverage(base_sha, root=root)
    trusted = trusted_base_gates(candidate_gates=candidate.keys(),
                                 base_coverage=base_coverage,
                                 base_selected=set(base_selected))
    active_candidate_routes = must_run & set(TRUSTED_RUNTIME_CANDIDATE_ROUTES) - trusted
    validate_trusted_runtime_candidate_routes(
        base, candidate, base_sha, root=root, active_routes=active_candidate_routes)
    missing = [gate for gate in must_run
               if gate not in candidate.keys() and gate not in trusted]
    if missing:
        raise ValueError("selected candidate gates missing executable declarations: " +
                         ", ".join(sorted(missing)))
    if len(must_run) > 16:
        raise ValueError("candidate check set exceeds sixteen focused gates")
    # Every retained trusted gate reaches a concrete native executor routing row:
    # the trusted base plan routes its selected gates to the base workflow's executor
    # jobs (pr_runtime_selected for the runtime/focused stages, pr_native_selected for
    # the native path's own checks), verified by the trusted final check
    # pr-required-final.  The selection is a verified plan input, so this routing is
    # independent of the checkout depth — a shallow candidate checkout that cannot
    # resolve the base object keeps every trusted gate required AND executed instead
    # of erasing it, and never reads candidate-side data.  These rows execute nothing
    # a second time here: the advisory skips workflow_job checks.
    native_obligations = {row["id"] for row in base_coverage
                          if isinstance(row, dict) and isinstance(row.get("id"), str)
                          and row.get("native") is True}
    rows = []
    for gate in sorted(must_run):
        if gate in trusted:
            # The r6 fix (r5 verdict, dispatch.py:205-209): the NATIVE route wins
            # ALWAYS for trusted-base-selected IDs. A candidate re-declaration of a
            # base-selected ID is additive only — it may add routing for genuinely
            # candidate-only IDs, but it can never steal or divert the native executor
            # row of a trusted gate. The pre-fix loop returned the candidate row
            # verbatim, so a valid candidate_* workflow job could replace the native
            # routing; here the verified selection forces the concrete native row and
            # the candidate target is ignored. This holds regardless of checkout depth
            # (native_obligations is computed from the verified base inputs alone).
            checks = [{"kind": "workflow_job",
                       "target": ("pr_native_selected" if gate in native_obligations
                                  else "pr_runtime_selected")}]
            if gate in repaired:
                old_checks = base[gate]["checks"]
                checks.extend(c for c in candidate[gate]["checks"] if c not in old_checks)
            rows.append({"id": gate, "runtime": "workflow_job", "paths": [],
                         "checks": checks})
        elif gate in candidate:
            # Genuinely candidate-only now: the verified base selection never carried
            # this ID, so the candidate declaration keeps its exact routing.
            rows.append(candidate[gate])
        elif gate in base:
            rows.append(base[gate])
    # The trusted-first routing above never erases a retained gate; additionally, a
    # selected gate that is neither trusted nor declared fails closed instead of
    # vanishing between the two routings.
    if must_run - {row["id"] for row in rows}:
        raise ValueError("selected gates lost their required execution routing")
    # The exact set routed to native executors: native-required (verified plan
    # selection or verified native-path obligation) and native-routed above, computed
    # only from the verified inputs, so a candidate manifest row or candidate
    # working-tree coverage row adds or removes nothing.
    required_gates.native_retained = (must_run & trusted) - set(candidate) - set(base)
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
