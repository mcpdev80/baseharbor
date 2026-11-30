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
        digest = "docker.io/library/alpine@sha256:" + "a" * 64
        with tempfile.TemporaryDirectory(prefix="remote-consent-setup-") as temporary:
            base = Path(temporary)
            tools = base / "tools"
            tools.mkdir()
            scripts = base / "scripts"
            scripts.mkdir()
            (scripts / "ci-pr-remote-consent-runtime.sh").write_text(helper.read_text())
            (scripts / "ci-core-rootless-runtime.sh").write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                'export XDG_RUNTIME_DIR="$RUNNER_TEMP/runtime"\n'
                'export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"\n'
                'if [[ "$BASEHARBOR_TEST_RUNTIME" == docker ]]; then\n'
                '  export DOCKER_HOST="unix://$XDG_RUNTIME_DIR/docker.sock"\n'
                "else\n"
                '  export DOCKER_HOST="unix:///var/run/docker.sock"\n'
                "fi\n"
                'printf "DOCKER_HOST=%s\\nDOCKER_CONTEXT=\\n" "$DOCKER_HOST" >> "$GITHUB_ENV"\n')
            call_log = base / "calls.log"
            (tools / "go").write_text(
                "#!/usr/bin/env python3\n"
                "import os, pathlib, sys\n"
                "with open(os.environ['CALL_LOG'], 'a') as log: log.write('go ' + ' '.join(sys.argv[1:]) + '\\n')\n"
                "out = pathlib.Path(sys.argv[sys.argv.index('-o') + 1])\n"
                "out.write_text('mock connector')\n")
            runtime_tool = (
                "#!/usr/bin/env python3\n"
                "import os, sys\n"
                "with open(os.environ['CALL_LOG'], 'a') as log: log.write(os.path.basename(sys.argv[0]) + ' ' + ' '.join(sys.argv[1:]) + ' XDG=' + os.environ.get('XDG_RUNTIME_DIR', '') + ' DBUS=' + os.environ.get('DBUS_SESSION_BUS_ADDRESS', '') + ' DOCKER_HOST=' + os.environ.get('DOCKER_HOST', '') + ' DOCKER_CONTEXT=' + os.environ.get('DOCKER_CONTEXT', '<unset>') + '\\n')\n"
                "if sys.argv[1:] == ['pull', 'docker.io/library/alpine:3.23']: raise SystemExit(0)\n"
                "if sys.argv[1:] == ['image', 'inspect', 'docker.io/library/alpine:3.23', '--format', '{{index .RepoDigests 0}}']:\n"
                f"    print('{digest}')\n"
                "    raise SystemExit(0)\n"
                "raise SystemExit('unexpected runtime arguments')\n")
            for executable in ("go", "docker", "podman"):
                path = tools / executable
                if executable in ("docker", "podman"):
                    path.write_text(runtime_tool)
                path.chmod(0o755)

            for runtime in ("docker", "podman"):
                run_root = base / runtime
                workspace = run_root / "workspace"
                (workspace / "candidate-consent-connector").mkdir(parents=True)
                runner_temp = run_root / "runner-temp"
                runner_temp.mkdir(parents=True)
                runtime_dir = runner_temp / "runtime"
                runtime_dir.mkdir(parents=True)
                github_env = run_root / "github-env"
                summary = run_root / "summary"
                environment = os.environ.copy()
                environment.update({
                    "PATH": str(tools) + os.pathsep + environment["PATH"],
                    "BASEHARBOR_TEST_RUNTIME": runtime,
                    "GITHUB_WORKSPACE": str(workspace),
                    "RUNNER_TEMP": str(runner_temp),
                    "GITHUB_ENV": str(github_env),
                    "GITHUB_STEP_SUMMARY": str(summary),
                    "CALL_LOG": str(call_log),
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
                expected_host = (f"unix://{runtime_dir}/docker.sock" if runtime == "docker"
                                 else "unix:///var/run/docker.sock")
                calls = call_log.read_text()
                self.assertIn(f" DOCKER_HOST={expected_host} DOCKER_CONTEXT=<unset>", calls)
                self.assertIn(f" XDG={runtime_dir} DBUS=unix:path={runtime_dir}/bus", calls)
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
