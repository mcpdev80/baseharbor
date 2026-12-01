"""Focused regression contracts for required same-PR gate declarations."""
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "dispatch", Path(__file__).with_name("pr-candidate-gate-dispatch.py"))
dispatch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dispatch)


def descriptor():
    return {"id": "new-regression", "runtime": "go_test",
            "paths": ["internal/example/"],
            "checks": [{"kind": "go_test", "target": "./internal/example", "name": "TestExact"}]}


class CandidateGateTests(unittest.TestCase):
    def load(self, *rows):
        return dispatch.load_manifest(json.dumps({"schema": dispatch.SCHEMA, "gates": rows}))

    def test_bootstrap_and_later_source_change_select_the_gate(self):
        row = descriptor()
        manifest = self.load(row)
        self.assertEqual([row], dispatch.required_gates({}, manifest, [dispatch.MANIFEST], []))
        self.assertEqual([row], dispatch.required_gates(
            manifest, manifest, ["internal/example/example.go"], []))
        self.assertEqual([], dispatch.required_gates(manifest, manifest, ["README.md"], []))

    def test_cannot_remove_trusted_requirement_or_skip_new_gate(self):
        manifest = self.load(descriptor())
        with self.assertRaisesRegex(ValueError, "removed or changed"):
            dispatch.required_gates(manifest, {}, [], [])
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates({}, {}, [], ["new-regression"])

    def test_trusted_base_gate_absent_from_candidate_manifest_stays_required(self):
        trusted = {"id": "atomic/docker/data-capabilities", "runtime": "workflow_job",
                   "paths": ["internal/data/", "cmd/baha/"],
                   "checks": [{"kind": "workflow_job", "target": "candidate_atomic_docker_data_cap"}]}
        # No candidate-only declaration for the trusted base gate: it is required through
        # the trusted/native path, not a candidate addition. The base catalog at the
        # verified base SHA lists this gate with a pr scope, so the dispatcher must not
        # fail closed on the absent candidate declaration. The base_sha pins the trusted
        # base selection to the real base catalog, never the candidate working tree.
        candidate = self.load()  # empty candidate-only manifest
        selected = dispatch.required_gates(
            {}, candidate, ["cmd/baha/app_broker.go"], [trusted["id"]],
            base_sha="96f18baafd6cf25705a6c6c13324ca5de06324a9",
            base_selected=[trusted["id"]])
        # The gate is not routed through this candidate-only executor: its executable
        # obligation stays required on the verified native routing, witnessed exactly.
        self.assertEqual([], selected)
        self.assertEqual({trusted["id"]}, dispatch.required_gates.native_retained)

    def test_candidate_coverage_row_does_not_grant_trusted_base_exemption(self):
        # Regression for the r1 finding: a genuine candidate-only selected gate that is
        # NOT a trusted base obligation (not present in the trusted base catalog) must
        # still fail closed when it has no typed candidate declaration. The trusted-base
        # selection comes from the trusted base plan/native path, so the candidate
        # working tree cannot lift such a gate out of the missing-declaration fail via a
        # self-authored coverage row. required_gates is driven with the gate in `selected`,
        # no candidate declaration, and the gate is absent from the base catalog, so it
        # must raise the missing executable declaration.
        candidate = self.load()  # empty candidate-only manifest
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates({}, candidate, ["cmd/baha/app_broker.go"],
                                    ["atomic/docker/candidate-only-bypass"])

    def test_candidate_cannot_self_authorize_catalog_row_to_skip_selected_gate(self):
        # Regression for the r2 finding: the candidate working tree must not be able to
        # lift a selected candidate-only gate out of the missing-declaration fail via a
        # self-authored ``scope == "pr"`` coverage row in its own working tree. The
        # trusted-base membership is read from the verified base catalog
        # (base_sha-pinned via ``git show``, run in the caller's root), never the
        # candidate working tree, so a self-authored row there lifts nothing.
        candidate = self.load()  # empty candidate-only manifest
        base_sha = "96f18baafd6cf25705a6c6c13324ca5de06324a9"
        gate = "atomic/docker/candidate-only-bypass"
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], [gate], base_sha=base_sha)
        # With a self-authored row visible only in a tampered working-tree root, the
        # verified reader resolves nothing there and the gate still fails closed.
        with tempfile.TemporaryDirectory(prefix="self-authored-") as temporary:
            root = Path(temporary)
            (root / "scripts").mkdir()
            (root / "scripts" / "pr-gate-coverage.json").write_text(
                json.dumps({"schema": "baseharbor.pr-gate-coverage/v1",
                            "gates": [{"id": gate, "scope": "pr"}]}))
            # Precondition: the base commit is unresolvable from this foreign root, so
            # the verified reader yields nothing there and only base-pinned data can
            # grant trust.
            self.assertEqual([], dispatch.load_base_coverage(base_sha, root=root))
            with self.assertRaisesRegex(ValueError, "missing executable"):
                dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                    base_sha=base_sha, base_selected=[gate], root=root)
            # The identical self-authored row on the verified reader path (no root: the
            # checkout's real base catalog, where the ID is absent) fails closed too.
            with self.assertRaisesRegex(ValueError, "missing executable"):
                dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                    base_sha=base_sha, base_selected=[gate])

    def test_candidate_coverage_row_does_not_suppress_trusted_base_gate(self):
        # Befund 1 (r4): trusted-base membership is STRICT.  A selected, undeclared gate
        # is trusted only when the verified base plan selects it AND the base_sha-pinned
        # catalog read via ``git show`` confirms it.  Candidate working-tree coverage
        # rows never feed the decision: the reader runs its ``git show`` in the caller's
        # root, where a tampered tree resolves no base commit, so trust can only come
        # from the verified base data.  Retention itself is Befund 2's job: the exact
        # native-retained witness set, asserted concretely below.
        candidate = self.load()  # empty candidate-only manifest, base gate absent here
        base_sha = "96f18baafd6cf25705a6c6c13324ca5de06324a9"
        gate = "atomic/docker/data-capabilities"
        suppression = "atomic/docker/candidate-suppression-attempt"
        # Precondition: the gate is a genuine pr-scoped obligation of the verified base
        # catalog, read with git show at the base SHA — never candidate working-tree data.
        catalog_rows = dispatch.load_base_coverage(base_sha)
        self.assertIn({"id": gate, "scope": "pr"}, catalog_rows)
        with tempfile.TemporaryDirectory(prefix="trusted-base-root-") as temporary:
            root = Path(temporary)
            (root / "scripts").mkdir()
            tampered_rows = [{"id": gate, "scope": "pr"},
                             {"id": suppression, "scope": "pr"}]
            (root / "scripts" / "pr-gate-coverage.json").write_text(
                json.dumps({"schema": "baseharbor.pr-gate-coverage/v1",
                            "gates": tampered_rows}))
            # The tampered root is not the verified base commit: the reader's git show
            # runs in ``root`` and resolves nothing there, so it yields no rows and the
            # candidate working tree can never feed trusted_base_gates() by itself.
            self.assertEqual([], dispatch.load_base_coverage(base_sha, root=root))
            # Even a reader driven with the tampered rows: the trusted gate keeps its
            # verified native routing (retained, exact witness below), while the
            # self-authored suppression row the base plan never selects fails closed
            # next to it — catalog presence alone exempts nothing.
            with patch.object(dispatch, "load_base_coverage",
                              return_value=tampered_rows) as reader:
                selected = dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                    base_sha=base_sha, base_selected=[gate], root=root)
                self.assertEqual([], selected)
                self.assertEqual({gate}, dispatch.required_gates.native_retained)
                with self.assertRaisesRegex(ValueError, "missing executable"):
                    dispatch.required_gates(
                        {}, candidate, ["cmd/baha/app_broker.go"], [gate, suppression],
                        base_sha=base_sha, base_selected=[gate], root=root)
                # The reader is genuinely driven with the verified base SHA and the
                # caller's root, so trust is pinned to base data end to end.
                reader.assert_called_with(base_sha, root=root)
        # Exact membership semantics, independent of any reader: selection AND a catalog
        # obligation row are both required; either side alone grants nothing.
        self.assertEqual({gate}, dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "pr"}], base_selected=[gate]))
        self.assertEqual(set(), dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "pr"}], base_selected=set()))
        self.assertEqual(set(), dispatch.trusted_base_gates(
            base_coverage=[], base_selected=[gate]))
        # A release-only row of a SELECTED gate is a native obligation too (its
        # executable runs at its declared stage; pr-required-final records the
        # deferral), while an UNSELECTED catalog ID of any shape grants nothing.
        self.assertEqual({gate}, dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "release-only"}], base_selected=[gate]))
        self.assertEqual(set(), dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "release-only"}], base_selected=set()))
        native_row = next(row for row in dispatch.load_base_coverage(base_sha)
                          if row.get("native") is True)
        self.assertEqual({native_row["id"]}, dispatch.trusted_base_gates(
            base_coverage=[native_row], base_selected=[native_row["id"]]))
        # Membership never unions the two verified sources across gates: each trusted ID
        # needs its own selection-and-catalog confirmation.
        self.assertEqual({gate}, dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "pr"}, native_row],
            base_selected=[gate, "native/unselected-attempt"]))
        # A catalog ID the verified base plan never selects is not trusted and stays
        # fail-closed, whatever shape its catalog row carries.
        release_only = next(row["id"] for row in dispatch.load_base_coverage(base_sha)
                            if row.get("scope") == "release-only")
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], [release_only],
                base_sha=base_sha, base_selected=[])
        # A trusted gate's declaration may never be diverted: a candidate copy of a
        # base-manifest row must repeat it verbatim, selected or not.
        native_row = {"id": release_only, "runtime": "go_test", "paths": ["internal/x/"],
                      "checks": [{"kind": "go_test", "target": "./internal/x",
                                  "name": "TestAltered"}]}
        with self.assertRaisesRegex(ValueError, "removed or changed"):
            dispatch.required_gates(
                {release_only: {"id": release_only, "runtime": "go_test",
                                "paths": ["internal/y/"],
                                "checks": [{"kind": "go_test", "target": "./internal/y",
                                            "name": "TestOriginal"}]}},
                dispatch.load_manifest(json.dumps(
                    {"schema": dispatch.SCHEMA, "gates": [native_row]})),
                [], [], base_sha=base_sha, base_selected=[release_only])

    def test_unbacked_base_selection_fails_closed(self):
        # Befund 2 (r4) part one: a base-plan selection the base_sha-pinned catalog does
        # not confirm (an unreachable or manipulated base read) is not trusted base
        # membership: the gate stays in the fail-closed missing-declaration set instead
        # of silently routing through an unverifiable native claim.
        candidate = self.load()
        base_sha = "96f18baafd6cf25705a6c6c13324ca5de06324a9"
        gate = "atomic/docker/data-capabilities"
        with patch.object(dispatch, "load_base_coverage", return_value=[]):
            with self.assertRaisesRegex(ValueError, "missing executable"):
                dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                    base_sha=base_sha, base_selected=[gate])
        # The verified reader is genuinely driven with the base SHA and caller root.
        with tempfile.TemporaryDirectory(prefix="reader-routing-") as temporary:
            root = Path(temporary)
            with patch.object(dispatch, "load_base_coverage",
                              return_value=[{"id": gate, "scope": "pr"}]) as reader:
                retained = dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                    base_sha=base_sha, base_selected=[gate], root=root)
                reader.assert_called_once_with(base_sha, root=root)
        self.assertEqual([], retained)
        self.assertEqual({gate}, dispatch.required_gates.native_retained)
        # A retained trusted gate never vanishes: routing rows plus the exact retained
        # witness set cover every selected gate, asserted as concrete sets.
        native_row = {"id": gate, "runtime": "workflow_job", "paths": ["internal/data/"],
                      "checks": [{"kind": "workflow_job",
                                  "target": "candidate_atomic_docker_data_cap"}]}
        rows = dispatch.required_gates({gate: native_row}, dispatch.load_manifest(
            json.dumps({"schema": dispatch.SCHEMA, "gates": [native_row]})),
            ["cmd/baha/app_broker.go"], [gate], base_sha=base_sha, base_selected=[gate])
        self.assertEqual([native_row], rows)
        self.assertEqual(set(), dispatch.required_gates.native_retained)

    def test_real_candidate_only_gate_still_selects_from_valid_declaration(self):
        row = {"id": "atomic/podman/data-capabilities", "runtime": "workflow_job",
               "paths": ["internal/data/"],
               "checks": [{"kind": "workflow_job", "target": "candidate_atomic_podman_data_cap"}]}
        candidate = self.load(row)
        selected = dispatch.required_gates({}, candidate, ["internal/data/x.go"], ["atomic/podman/data-capabilities"])
        self.assertEqual([row], selected)

    def test_new_gate_declaration_is_executed_on_manifest_change(self):
        row = {"id": "new-runtime-regression", "runtime": "workflow_job",
               "paths": ["cmd/baha/remote.go"],
               "checks": [{"kind": "workflow_job",
                           "target": "candidate_remote_consent_docker"}]}
        candidate = self.load(row)
        selected = dispatch.required_gates({}, candidate, [dispatch.MANIFEST], [])
        self.assertEqual([row], selected)
        self.assertEqual("candidate_remote_consent_docker",
                         selected[0]["checks"][0]["target"])

    def test_trusted_broker_gate_runs_on_bootstrap_and_its_exact_source_paths(self):
        path = Path(__file__).resolve().parent / "pr-candidate-gate-checks.json"
        manifest = self.load(*json.loads(path.read_text())["gates"])
        row = manifest["cli/broker-build-identity-focused"]
        names = {check["name"] for check in row["checks"]}
        self.assertEqual({
            "TestVerifyRuntimeBrokerBuildIdentity",
            "TestRuntimeBrokerBuildIdentityMismatchReportsTrueRuntimeVersion",
        }, names)
        bootstrap = dispatch.required_gates({}, manifest, [dispatch.MANIFEST], [])
        self.assertIn(row, bootstrap)
        changed = dispatch.required_gates(
            manifest, manifest, ["cmd/baha/app_broker.go"], [])
        self.assertEqual([row], changed)

    def test_remote_consent_jobs_execute_setup_contract(self):
        root = Path(__file__).resolve().parent.parent
        workflow = (root / ".github/workflows/ci.yml").read_text()
        runtime_setup_path = root / "scripts/ci-pr-remote-consent-runtime.sh"
        runtime_setup = runtime_setup_path.read_text()
        core_runtime_setup = (root / "scripts/ci-core-rootless-runtime.sh").read_text()
        syntax = subprocess.run(
            ["bash", "-n", str(runtime_setup_path)], cwd=root,
            text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False)
        self.assertEqual(0, syntax.returncode, syntax.stdout)
        for contract in (
            "set -euo pipefail",
            'case "$runtime" in docker|podman)',
            'test "${BASEHARBOR_TEST_RUNTIME:-}" = "$runtime"',
            "source scripts/ci-core-rootless-runtime.sh",
            '"${XDG_RUNTIME_DIR:?rootless setup did not export XDG_RUNTIME_DIR}"',
            '"${DBUS_SESSION_BUS_ADDRESS:?rootless setup did not export DBUS_SESSION_BUS_ADDRESS}"',
            '"${DOCKER_HOST:?rootless setup did not export DOCKER_HOST}"',
            "unset DOCKER_CONTEXT",
            "go build -trimpath -o",
            '"$runtime" pull docker.io/library/alpine:3.23',
            '"$runtime" image inspect docker.io/library/alpine:3.23',
            r"^docker\.io/library/alpine@sha256:[0-9a-f]{64}$",
            'BASEHARBOR_TEST_CONNECTOR_BIN=$binary',
            'BASEHARBOR_CONNECTOR_RUNTIME_IMAGE=$image',
        ):
            self.assertIn(contract, runtime_setup)
        self.assertIn('export DOCKER_HOST="unix:///var/run/docker.sock"', core_runtime_setup)
        self.assertIn('printf \'DOCKER_HOST=%s\\nDOCKER_CONTEXT=\\n\' "$DOCKER_HOST"',
                      core_runtime_setup)
        manifest = dispatch.load_manifest(
            (root / "scripts/pr-candidate-gate-checks.json").read_text())
        self.assertIn("scripts/ci-core-rootless-runtime.sh",
                      manifest["ci/remote-consent-runtime-setup-contract"]["paths"])
        for runtime in ("docker", "podman"):
            target = f"candidate_remote_consent_{runtime}"
            match = re.search(
                rf"(?ms)^  {re.escape(target)}:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
                workflow)
            self.assertIsNotNone(match, f"missing fixed workflow job {target}")
            job = match.group(1)
            self.assertIn(f"Candidate gate · {target}", job)
            self.assertIn("needs: pr_candidate_advisory", job)
            self.assertIn(f"'{target}'", job)
            self.assertIn("workflow_jobs || '[]'", job)
            self.assertIn("ref: ${{ github.sha }}", job)
            self.assertIn("repository: mcpdev80/baseharbor-node-connector", job)
            self.assertIn("ref: 365094890c091fbf627c9d71c94e44751018e6e9", job)
            self.assertIn("name: Run candidate gate", job)
            self.assertIn("TestRemoteApplyCandidateConsentConnectorRuntime", job)
            self.assertIn('"run", "pass"', job)
            self.assertIn('"skip" in actions', job)
            self.assertIn("if: always()", job)
            self.assertIn(f"bash scripts/ci-runtime-reset.sh {runtime}", job)
            self.assertIn(f"BASEHARBOR_TEST_RUNTIME: {runtime}", job)
            self.assertIn(f"BASEHARBOR_CONNECTOR_RUNTIME_KIND: {runtime}", job)
            self.assertIn(f"run: bash scripts/ci-pr-remote-consent-runtime.sh {runtime}", job)
            self.assertIn("BASEHARBOR_REMOTE_APPLY_CONSENT_ACCEPTANCE: \"true\"", job)
        self.assertIn("@sha256:", runtime_setup)
        self.assertIn("remote-consent-created-quadlet-dir", runtime_setup)
        self.assertIn('rmdir "$XDG_RUNTIME_DIR/containers/systemd"', workflow)

    def test_remote_consent_setup_executes_with_pinned_inputs(self):
        root = Path(__file__).resolve().parent.parent
        helper = root / "scripts/ci-pr-remote-consent-runtime.sh"
        core_setup = root / "scripts/ci-core-rootless-runtime.sh"
        image_cache = root / "scripts/ci-public-image-cache.py"
        digest = "docker.io/library/alpine@sha256:" + "a" * 64
        with tempfile.TemporaryDirectory(prefix="remote-consent-setup-") as temporary:
            base = Path(temporary)
            tools = base / "tools"
            tools.mkdir()
            scripts = base / "scripts"
            scripts.mkdir()
            (scripts / "ci-pr-remote-consent-runtime.sh").write_text(helper.read_text())
            (scripts / "ci-core-rootless-runtime.sh").write_text(core_setup.read_text())
            (scripts / "ci-public-image-cache.py").write_text(image_cache.read_text())
            call_log = base / "calls.log"
            fake_tool = (
                "#!/bin/bash\n"
                "set -euo pipefail\n"
                "tool=${0##*/}\n"
                "printf '%s %s XDG=%s DBUS=%s DOCKER_HOST=%s DOCKER_CONTEXT=%s\\n' "
                '"$tool" "$*" "${XDG_RUNTIME_DIR-}" "${DBUS_SESSION_BUS_ADDRESS-}" '
                '"${DOCKER_HOST-}" "${DOCKER_CONTEXT-<unset>}" >> "$CALL_LOG"\n'
                'case "$tool" in\n'
                "  id)\n"
                '    if [[ "${1-}" == -u ]]; then echo "$MOCK_UID"; else echo runner; fi\n'
                "    ;;\n"
                "  getent) echo 'systemd-journal:x:999:runner' ;;\n"
                "  python3)\n"
                '    if [[ "${1-}" == *ci-public-image-cache.py ]]; then\n'
                '      while (($#)); do if [[ "$1" == --endpoint-file ]]; then shift; printf "http://127.0.0.1:12345\\n" > "$1"; break; fi; shift; done\n'
                "    else cat >/dev/null; fi\n"
                "    ;;\n"
                "  go)\n"
                '    while (($#)); do if [[ "$1" == -o ]]; then shift; : > "$1"; exit 0; fi; shift; done\n'
                "    echo 'go invocation lacked output path' >&2; exit 2\n"
                "    ;;\n"
                "  docker|podman) : ;;\n"
                "  sudo|apt-get|loginctl|sysctl|dockerd-rootless-setuptool.sh) : ;;\n"
                "  *) echo \"unexpected command: $tool\" >&2; exit 127 ;;\n"
                "esac\n")
            for executable in ("id", "getent", "python3", "go", "docker", "podman",
                               "sudo", "apt-get", "loginctl", "sysctl",
                               "dockerd-rootless-setuptool.sh"):
                path = tools / executable
                path.write_text(fake_tool)
                path.chmod(0o755)
            runtime_tool = (
                "#!/bin/bash\n"
                "set -euo pipefail\n"
                'printf "%s %s XDG=%s DBUS=%s DOCKER_HOST=%s DOCKER_CONTEXT=%s\\n" '
                '"${0##*/}" "$*" "${XDG_RUNTIME_DIR-}" "${DBUS_SESSION_BUS_ADDRESS-}" '
                '"${DOCKER_HOST-}" "${DOCKER_CONTEXT-<unset>}" >> "$CALL_LOG"\n'
                'if [[ "${1-}" == pull && "${2-}" == docker.io/library/alpine:3.23 ]]; then exit 0; fi\n'
                'if [[ "${1-}" == image && "${2-}" == inspect ]]; then\n'
                f"  echo '{digest}'; exit 0;\n"
                "fi\n"
                'if [[ "${1-}" == context && "${2-}" == use && "${3-}" == default ]]; then exit 0; fi\n'
                'if [[ "${1-}" == info ]]; then echo true; exit 0; fi\n'
                'echo "unexpected runtime arguments: ${0##*/} $*" >&2; exit 2\n')
            for executable in ("docker", "podman"):
                (tools / executable).write_text(runtime_tool)
                (tools / executable).chmod(0o755)
            (tools / "dockerd-rootless-setuptool.sh").write_text(
                "#!/bin/bash\nexit 0\n")
            (tools / "dockerd-rootless-setuptool.sh").chmod(0o755)

            for runtime in ("docker", "podman"):
                run_root = base / runtime
                workspace = run_root / "workspace"
                (workspace / "candidate-consent-connector").mkdir(parents=True)
                runner_temp = run_root / "runner-temp"
                runner_temp.mkdir(parents=True)
                github_env = run_root / "github-env"
                summary = run_root / "summary"
                home = run_root / "home"
                home.mkdir()
                mock_uid = 50000 + os.getpid() % 10000
                while Path(f"/run/user/{mock_uid}/containers/systemd").exists():
                    mock_uid += 1
                environment = os.environ.copy()
                environment.update({
                    "PATH": str(tools) + os.pathsep + environment["PATH"],
                    "BASEHARBOR_TEST_RUNTIME": runtime,
                    "GITHUB_WORKSPACE": str(workspace),
                    "RUNNER_TEMP": str(runner_temp),
                    "GITHUB_ENV": str(github_env),
                    "GITHUB_STEP_SUMMARY": str(summary),
                    "CALL_LOG": str(call_log),
                    "HOME": str(home),
                    "MOCK_UID": str(mock_uid),
                })
                for name in ("XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "DOCKER_HOST"):
                    environment.pop(name, None)
                environment["DOCKER_CONTEXT"] = "unexpected-context"
                result = subprocess.run(
                    ["/bin/bash", str(scripts / "ci-pr-remote-consent-runtime.sh"), runtime], cwd=base, env=environment,
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                    check=False, timeout=30)
                self.assertEqual(0, result.returncode, result.stdout)
                self.assertTrue((runner_temp / "baseharbor-node-connector").is_file())
                exported = github_env.read_text()
                self.assertIn(f"BASEHARBOR_TEST_CONNECTOR_BIN={runner_temp}/baseharbor-node-connector", exported)
                self.assertIn(f"BASEHARBOR_CONNECTOR_RUNTIME_IMAGE={digest}", exported)
                self.assertIn(digest, summary.read_text())
                expected_host = (f"unix:///run/user/{mock_uid}/docker.sock" if runtime == "docker"
                                 else "unix:///var/run/docker.sock")
                calls = call_log.read_text()
                self.assertIn(f" DOCKER_HOST={expected_host} DOCKER_CONTEXT=<unset>", calls)
                self.assertIn(f" XDG=/run/user/{mock_uid} DBUS=unix:path=/run/user/{mock_uid}/bus", calls)
                self.assertRegex(calls, rf"(?m)^{runtime} pull docker.io/library/alpine:3\.23 XDG=/run/user/{mock_uid} DBUS=unix:path=/run/user/{mock_uid}/bus DOCKER_HOST={re.escape(expected_host)} DOCKER_CONTEXT=<unset>$")
                marker = runner_temp / "remote-consent-created-quadlet-dir"
                self.assertEqual(runtime == "podman", marker.exists())
            calls = call_log.read_text()
            self.assertEqual(2, calls.count("go build -trimpath -o"))
            self.assertEqual(4, calls.count("docker.io/library/alpine:3.23"))
            self.assertEqual(2, calls.count("image inspect docker.io/library/alpine:3.23"))

    def test_candidate_workflow_finalizer_is_fail_closed_for_exact_head(self):
        workflow = (Path(__file__).resolve().parent.parent /
                    ".github/workflows/ci.yml").read_text()
        match = re.search(
            r"(?ms)^  pr_candidate_workflows:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
            workflow)
        self.assertIsNotNone(match)
        finalizer = match.group(1)
        self.assertIn("timeout-minutes: 30", finalizer)
        self.assertIn("EXPECTED_HEAD: ${{ github.event.pull_request.head.sha }}", finalizer)
        self.assertIn('select(.name == ("Candidate gate · " + $id))', finalizer)
        self.assertIn('select(.name == "Run candidate gate")', finalizer)
        self.assertIn("for _ in $(seq 1 150)", finalizer)
        self.assertIn("exit 1", finalizer)
        self.assertIn("if: needs.pr_candidate_advisory.outputs.workflow_jobs != '[]'", finalizer)
        self.assertIn('if [[ "$CANDIDATE_WORKFLOWS" == \'[]\' ]]; then', workflow)
        self.assertIn('test "$CANDIDATE_WORKFLOW_RESULT" = skipped', workflow)

    def test_duplicate_or_shell_expression_is_rejected(self):
        row = descriptor()
        with self.assertRaisesRegex(ValueError, "duplicate"):
            self.load(row, row)
        row["checks"][0]["target"] = "./internal/example; echo pass"
        with self.assertRaisesRegex(ValueError, "one package"):
            self.load(row)

    def test_go_success_requires_the_exact_pass_event(self):
        check = descriptor()["checks"][0]
        check["target"] = "./internal"
        root = Path(__file__).resolve().parent.parent
        for events, passed in [([], False), (["run", "skip"], False), (["run", "pass"], True)]:
            with self.subTest(events=events):
                output = "\n".join(json.dumps({"Test": "TestExact", "Action": action})
                                   for action in events)
                with patch.object(dispatch.subprocess, "run",
                                  return_value=subprocess.CompletedProcess([], 0, stdout=output)):
                    self.assertEqual(passed, dispatch.execute(check, root, {}))

    def test_python_executor_requires_one_real_passing_test(self):
        root = Path(__file__).resolve().parent.parent
        check = {"kind": "python_unittest", "target": "scripts/test_pr_candidate_advisory.py",
                 "name": "CandidateGateTests.test_bootstrap_and_later_source_change_select_the_gate"}
        self.assertTrue(dispatch.execute(check, root, os.environ.copy()))
        check["name"] = "CandidateGateTests.test_missing"
        self.assertFalse(dispatch.execute(check, root, os.environ.copy()))


if __name__ == "__main__":
    unittest.main()
