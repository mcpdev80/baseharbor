#!/usr/bin/env python3
"""Plan the exact native cases inside affected Pre-Release gate families."""
import argparse
import fnmatch
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess


def adjacent_module(name):
    source = Path(__file__).with_name(name + ".py")
    spec = importlib.util.spec_from_file_location(name, source)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


INTEGRATION = adjacent_module("pre-release-integration")
REUSE = adjacent_module("pre-release-runtime-reuse")
RUNTIMES = ("docker", "podman")

SECRETS_LIFECYCLE_INPUTS = (
    "cmd/baha/app_secrets_selective_runtime_test.go",
    "cmd/baha/application_broker_observation.go",
    "cmd/baha/application_management_dependency.go",
    "cmd/baha/app_core_requirement.go",
    "cmd/baha/core_installation.go",
    "cmd/baha/repository_up.go",
    "cmd/baha/target.go",
    "internal/identityprovider/core.go",
)
CORELESS_INPUTS = {
    "TestCorelessFreshWorkloadRuntimeLifecycle": ("cmd/baha/app_coreless_runtime_test.go", "cmd/baha/app_core_requirement.go",
                                                "internal/application/manifest*", "internal/deployment/runtime*"),
    "TestCorelessLocalProdRuntimeLifecycle": ("cmd/baha/app_local_prod_runtime_test.go", "cmd/baha/app_coreless_runtime_test.go",
                                             "internal/application/manifest*", "internal/deployment/runtime*"),
    "TestRenovateVolumeRecoveryRuntimeAcceptance": ("internal/runtime/*", "internal/providers/runtime/*", "deploy/renovate/*"),
    "TestSelectiveIdentityRuntimeAddRemoveReAdd": ("cmd/baha/app_identity_selective_runtime_test.go", "internal/identityprovider/*",
                                                  "internal/application/runtime_identity_workload.go"),
    "TestSelectiveBackendRuntimeAddRemoveReAdd": ("cmd/baha/app_backend_selective_runtime_test.go",
                                                 "cmd/baha/app_backend_shared_runtime_test.go",
                                                 "internal/application/application_backend*", "internal/application/provider_change_*",
                                                 "internal/openbao/*", "internal/database/*"),
    "TestSelectiveBackendCleanupPreservesRuntimeBaseline": ("cmd/baha/app_backend_selective_runtime_test.go",
                                                           "cmd/baha/app_backend_shared_runtime_test.go",
                                                           "internal/application/application_backend*",
                                                           "internal/application/provider_change_*"),
    "TestSelectiveApplicationBackendRuntimeAddRemoveReAdd": ("cmd/baha/app_application_backend_runtime_test.go",
                                                            "cmd/baha/app_backend_shared_runtime_test.go",
                                                            "internal/application/application_backend*",
                                                            "internal/application/provider_change_*"),
    "TestSelectiveHTTPSRuntimeAddRemoveReAdd": ("cmd/baha/app_https_selective_runtime_test.go", "internal/application/*https*",
                                              "internal/devgateway/*", "internal/serviceaccess/pki.go"),
    "TestSelectiveSecretsRuntimeAddRemoveReAdd": SECRETS_LIFECYCLE_INPUTS,
    "TestSharedSecretsRuntimePreservesSiblingAndRetiresLastConsumer": (
        *SECRETS_LIFECYCLE_INPUTS, "cmd/baha/app_secrets_shared_runtime_test.go"),
    "TestManagedRegisteredOTLPNativeConsumerHandoff": ("cmd/baha/application_otlp_handoff_runtime_test.go",
                                                     "internal/application/*otlp*", "internal/telemetry/realization*",
                                                     "internal/telemetry/registration*"),
    "TestEnvironmentDestroyNativeLifecycle": ("cmd/baha/env_destroy*.go", "internal/deployment/environment_destroy*",
                                             "internal/deployment/environment_locat*"),
    "TestApplicationCapabilityLifecycleExistingCore": ("cmd/baha/app_capability_runtime_test.go", "internal/capability/reference.go",
                                                      "internal/application/manifest*", "internal/application/provider_change_*"),
    "TestApplicationCapabilityLifecycleFootprintShowDigestConsent": (
        "cmd/baha/app_capability_runtime_test.go", "cmd/baha/app_footprint*", "cmd/baha/app_candidate_consent*",
        "internal/application/provider_change_*", "internal/application/provider_consent_*"),
}
CORELESS_COMMON = ("cmd/baha/runtime_integration_test_support_test.go", "cmd/baha/operator_auth_boundary.go",
                   "internal/operatorauth/*", "internal/deployment/operator_auth*")
BOOTSTRAP_INPUTS = {
    "installation": ("cmd/baha/core_installation*.go", "cmd/baha/core_network_binding*.go",
                     "cmd/baha/application_management_dependency_native_test.go",
                     "cmd/baha/operator_core_network_binding_native_test.go", "cmd/baha/app_commands.go",
                     "cmd/baha/app_registration_921.go", "cmd/baha/client_commands_core_integration_test.go",
                     "cmd/baha/connectivity_integration_test.go", "cmd/baha/node_disconnect_client.go",
                     "internal/coreinstallation/*", "internal/application/remote_runtime_projection.go",
                     "internal/serviceaccess/pki.go", "internal/targetenrollment/authority.go",
                     "internal/testsupport/serviceissuer/issuer.go", *CORELESS_COMMON),
    "templates": ("internal/development/adapters/*", "internal/development/*template*",
                  "internal/development/*scaffold*", "internal/development/adapter.go",
                  "internal/development/*registry*", "internal/development/*generate*",
                  "internal/development/*create*", "internal/workload/*", "templates/*"),
}
TOOLCHAIN_INPUTS = ("go.mod", "go.sum", "go.work", "go.work.sum", "vendor/*")
CORE_RUNTIME_INPUTS = ("deploy/control-plane/*", "internal/runtime/*.go", "internal/testsupport/runtimeprovider/*",
                       "internal/testsupport/containersecurity/*")
SETUP_INPUTS = ("scripts/ci-core-rootless-runtime.sh", "scripts/ci-runtime-reset.sh", "scripts/ci-install-oras.sh",
                "scripts/ci-local-oci-registry.sh", "scripts/pre-release-runtime-impact.json",
                "scripts/pre-release-test-scope.py")
WORKFLOW = ".github/workflows/pre-release.yml"


def matches(path, patterns):
    return any(fnmatch.fnmatchcase(path, pattern) for pattern in patterns)


def runtime_inputs(runtime):
    return (f"internal/providers/runtime/{runtime}/*", f"internal/runtime/{runtime}/*")


def exact_tests(commands):
    return [command[command.index("-run") + 1][1:-1] for command in commands]


def select_scopes(gates, paths, qualified, ha_inputs):
    """Return each actual runner and the precise cases that must execute on it."""
    selected = []
    for runtime in RUNTIMES:
        shared = TOOLCHAIN_INPUTS + CORE_RUNTIME_INPUTS + runtime_inputs(runtime)
        bootstrap = f"integration/{runtime}/core-bootstrap"
        if bootstrap in gates:
            rows = []
            for case, (scope, command) in enumerate(zip(BOOTSTRAP_INPUTS, INTEGRATION.CHECKS[bootstrap], strict=True)):
                inputs = BOOTSTRAP_INPUTS[scope] + TOOLCHAIN_INPUTS + runtime_inputs(runtime)
                if case == 0:
                    inputs += CORE_RUNTIME_INPUTS
                if not qualified or any(matches(path, inputs) for path in paths):
                    rows.append((f"bootstrap_{runtime}", scope, exact_tests([command]), inputs))
            require_scopes(selected, rows, bootstrap)

        coreless = f"integration/{runtime}/coreless-lifecycle"
        if coreless in gates:
            INTEGRATION.validate_coreless_shard_partition(coreless)
            rows = []
            for shard in INTEGRATION.CORELESS_SHARD_NAMES:
                defined = exact_tests(INTEGRATION.coreless_shard_checks(coreless, shard))
                tests, scope_inputs = [], set()
                for test in defined:
                    inputs = CORELESS_INPUTS[test] + shared
                    if test != "TestRenovateVolumeRecoveryRuntimeAcceptance":
                        inputs += CORELESS_COMMON
                    if not qualified or any(matches(path, inputs) for path in paths):
                        tests.append(test)
                        scope_inputs.update(inputs)
                if tests:
                    rows.append((f"coreless_{runtime}", shard, tests, tuple(sorted(scope_inputs))))
            require_scopes(selected, rows, coreless)

        ha = f"ha/{runtime}/observability"
        if qualified and ha in gates:
            if not isinstance(ha_inputs, dict):
                raise ValueError("observability provider inputs must be a mapping")
            rows = []
            for provider in ("otel", "prometheus", "loki", "tempo"):
                provider_inputs = ha_inputs.get(provider, ())
                if (not isinstance(provider_inputs, (list, tuple))
                        or any(not isinstance(path, str) for path in provider_inputs)):
                    raise ValueError(f"invalid observability inputs for {provider}")
                inputs = tuple(provider_inputs) + shared
                if any(matches(path, inputs) for path in paths):
                    rows.append((f"ha_{runtime}", f"observability-{provider}", [], inputs))
            require_scopes(selected, rows, ha)
    return selected


def require_scopes(selected, rows, gate):
    if not rows:
        raise ValueError(f"selected gate {gate} has no affected test profile")
    selected.extend(rows)


def workflow_section(workflow, job):
    pattern = rf"(?ms)^  {re.escape(job)}:\n.*?(?=^  [a-z0-9_]+:\n|^[^\s]|\Z)"
    section = re.search(pattern, workflow)
    if section is None:
        raise ValueError(f"no workflow recipe for {job}")
    return section[0]


def job_identity(matrix, scope):
    kind, runtime = matrix.split("_", 1)
    if kind == "bootstrap":
        return f"integration_core_{runtime}", f"Integration · integration/{runtime}/core-bootstrap · {scope}"
    if kind == "coreless":
        return f"integration_coreless_{runtime}_shards", f"Integration · {runtime.title()} Coreless · {scope}"
    return f"ha_groups_{runtime}", f"HA · {scope} · {runtime}"


def cacheable_row(matrix, scope, tests, inputs, tree, workflow):
    recipe, title = job_identity(matrix, scope)
    runner = "scripts/v0.4.21-ha-acceptance.sh" if matrix.startswith("ha_") else "scripts/pre-release-integration.py"
    tracked = [(path, tree[path]) for path in sorted(tree) if matches(path, inputs + SETUP_INPUTS + (runner,))]
    key = json.dumps([title, tests, sorted(inputs), tracked, workflow_section(workflow, recipe)],
                     separators=(",", ":"))
    digest = hashlib.sha256(key.encode()).hexdigest()
    return {"scope": scope, "tests": ",".join(tests), "job": f"{title} · {digest}",
            "runtime": matrix.split("_", 1)[1], "group": scope}


def same_release_run(run, current, event, tag):
    pull = event["pull_request"]
    return (run.get("id") != current.get("id")
            and run.get("status") == "completed"
            and REUSE.within_7_days(run.get("created_at"), current.get("created_at"))
            and REUSE.run_event_eligible(run, tag, qualification_branch=pull["head"]["ref"])
            and any(item.get("number") == event["number"]
                    and (item.get("base") or {}).get("ref") == pull["base"]["ref"]
                    for item in run.get("pull_requests", [])))


def previous_profiles(repo, run_id, tag, token, rows):
    """Accept only a real successful job for the exact tested scope on this release PR."""
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    current = REUSE.request_json(repo, "actions/runs/" + run_id, token)
    previous = REUSE.list_runs(repo, current["workflow_id"], token, event["pull_request"]["head"]["ref"])
    unresolved, green = {row["job"]: row["job"].rsplit(" · ", 1)[0] for row in rows}, set()
    for run in sorted(previous, key=lambda item: (item.get("created_at", ""), item.get("id", 0)), reverse=True):
        if not unresolved:
            break
        if not same_release_run(run, current, event, tag):
            continue
        jobs = REUSE.list_jobs(repo, run["id"], token)
        for title, prefix in list(unresolved.items()):
            prefix += " · "
            outcomes = []
            for job in jobs:
                name = job.get("name", "").rsplit(" / ", 1)[-1]
                conclusion = job.get("conclusion")
                if name.startswith(prefix) and conclusion not in (None, "skipped"):
                    outcomes.append((name, conclusion))
            if outcomes:
                if outcomes == [(title, "success")]:
                    green.add(title)
                del unresolved[title]
    return green


def git_tree():
    entries = subprocess.check_output(("git", "ls-tree", "-r", "-z", "HEAD"))
    tree = {}
    for entry in entries.split(b"\0"):
        if entry:
            metadata, path = entry.split(b"\t", 1)
            tree[os.fsdecode(path)] = metadata.decode()
    return tree


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--only-gates", required=True)
    parser.add_argument("--changed-paths", required=True)
    parser.add_argument("--qualification", choices=("true", "false", ""), required=True)
    parser.add_argument("--repo", required=True)
    parser.add_argument("--run-id", required=True)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--ha-docker", required=True)
    parser.add_argument("--ha-podman", required=True)
    args = parser.parse_args()
    qualified = args.qualification == "true"
    gates = set() if args.only_gates == "none" else set(args.only_gates.split(","))
    paths = json.loads(args.changed_paths)
    if not isinstance(paths, list) or any(not isinstance(path, str) for path in paths):
        raise ValueError("invalid changed path set for test profiles")
    impact = json.loads(Path("scripts/pre-release-runtime-impact.json").read_text())
    scopes = select_scopes(gates, paths, qualified, impact.get("ha_observability_inputs", {}))
    workflow = Path(WORKFLOW).read_text()
    tree = git_tree() if scopes else {}
    rows = [(matrix, cacheable_row(matrix, scope, tests, inputs, tree, workflow))
            for matrix, scope, tests, inputs in scopes]
    green = set()
    token = os.environ.get("GH_TOKEN", "")
    if qualified and args.tag != "v0.4.29" and rows and token:
        try:
            green = previous_profiles(args.repo, args.run_id, args.tag, token, [row for _, row in rows])
        except (ValueError, KeyError, OSError, TypeError, subprocess.SubprocessError) as error:
            print(f"Previous profile results are unverified: {error}")
    grouped = {f"{kind}_{runtime}": [] for kind in ("ha", "bootstrap", "coreless") for runtime in RUNTIMES}
    for runtime in RUNTIMES:
        for group in json.loads(getattr(args, "ha_" + runtime)):
            if qualified and group == "observability":
                raise ValueError("whole observability group must not duplicate scoped qualification")
            grouped["ha_" + runtime].append({"runtime": runtime, "group": group, "job": f"HA · {group} · {runtime}"})
    for matrix, row in rows:
        if row["job"] in green:
            print("Preserved unchanged successful profile: " + row["job"])
        else:
            grouped[matrix].append(row)
    with args.output.open("a") as stream:
        for matrix, pending in grouped.items():
            stream.write(f"{matrix}={json.dumps(pending, separators=(',', ':'))}\n{matrix}_count={len(pending)}\n")


if __name__ == "__main__":
    main()
