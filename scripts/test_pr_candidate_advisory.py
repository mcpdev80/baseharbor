"""Focused regression contracts for required same-PR gate declarations."""
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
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

    def test_remote_consent_workflow_targets_are_fixed_and_fail_on_skip(self):
        root = Path(__file__).resolve().parent.parent
        workflow = (root / ".github/workflows/ci.yml").read_text()
        runtime_setup_path = root / "scripts/ci-pr-remote-consent-runtime.sh"
        runtime_setup = runtime_setup_path.read_text()
        syntax = subprocess.run(
            ["bash", "-n", str(runtime_setup_path)], cwd=root,
            text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False)
        self.assertEqual(0, syntax.returncode, syntax.stdout)
        for contract in (
            "set -euo pipefail",
            'case "$runtime" in docker|podman)',
            'test "${BASEHARBOR_TEST_RUNTIME:-}" = "$runtime"',
            "bash scripts/ci-core-rootless-runtime.sh",
            "go build -trimpath -o",
            '"$runtime" pull docker.io/library/alpine:3.23',
            '"$runtime" image inspect docker.io/library/alpine:3.23',
            r"^docker\.io/library/alpine@sha256:[0-9a-f]{64}$",
            'BASEHARBOR_TEST_CONNECTOR_BIN=$binary',
            'BASEHARBOR_CONNECTOR_RUNTIME_IMAGE=$image',
        ):
            self.assertIn(contract, runtime_setup)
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
            self.assertIn(f"runtime: {runtime}", job)
            self.assertIn("BASEHARBOR_REMOTE_APPLY_CONSENT_ACCEPTANCE: \"true\"", job)
        self.assertIn("@sha256:", runtime_setup)
        self.assertIn("remote-consent-created-quadlet-dir", runtime_setup)
        self.assertIn('rmdir "$XDG_RUNTIME_DIR/containers/systemd"', workflow)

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
