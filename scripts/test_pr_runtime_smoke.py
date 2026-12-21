"""Contract tests for the smallest runtime proof, without requiring an engine."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
SHA = "a" * 40


class RuntimeSmokeTests(unittest.TestCase):
    def run_smoke(self, runtime, *, actual=SHA, return_code=0):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "go").write_text('#!/bin/sh\nexit 0\n')
            stub = root / runtime
            stub.write_text(
                '#!/bin/sh\nprintf "%s\\n" "$*" >> "$SMOKE_LOG"\n'
                'case "$1" in\n'
                'pull) exit 0;;\n'
                'image) printf "%s\\n" "alpine@sha256:' + "b" * 64 + '";;\n'
                'run) printf "%s\\n" "$SMOKE_VERSION"; exit "$SMOKE_EXIT";;\n'
                '*) exit 7;;\nesac\n'
            )
            for p in (root / "go", stub):
                p.chmod(0o700)
            result = subprocess.run(
                ["bash", str(ROOT / "scripts/ci-pr-runtime-smoke.sh"), SHA],
                cwd=ROOT, capture_output=True, text=True, timeout=10,
                env=dict(os.environ, PATH=f'{tmp}:{os.environ["PATH"]}',
                         RUNNER_TEMP=tmp, BASEHARBOR_TEST_RUNTIME=runtime,
                         SMOKE_LOG=str(root / "calls"),
                         SMOKE_VERSION=json.dumps({"commit": actual}),
                         SMOKE_EXIT=str(return_code)),
            )
            calls = (root / "calls").read_text().splitlines() if (root / "calls").exists() else []
            return result, calls

    def test_both_engines_run_one_exact_binary_without_network(self):
        for runtime in ("docker", "podman"):
            with self.subTest(runtime=runtime):
                result, calls = self.run_smoke(runtime)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual([x.split()[0] for x in calls], ["pull", "image", "run"])
                self.assertIn("--rm --network=none --cap-drop=ALL", calls[-1])
                self.assertIn(":/baha:ro", calls[-1])
                self.assertTrue(calls[-1].endswith("/baha system version -o json"))

    def test_wrong_candidate_and_engine_failure_fail_closed(self):
        for kwargs in ({"actual": "b" * 40}, {"return_code": 9}):
            self.assertNotEqual(self.run_smoke("docker", **kwargs)[0].returncode, 0)
        self.assertNotEqual(self.run_smoke("unknown")[0].returncode, 0)

    def test_smoke_jobs_checkout_exact_github_candidate(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        for engine in ("docker", "podman"):
            block = workflow.split(f"\n  candidate_{engine}_runtime_smoke:\n", 1)[1]
            block = block.split("\n  candidate_", 1)[0]
            self.assertIn("ref: " + chr(36) + "{{ github.sha }}", block)
            self.assertIn('bash scripts/ci-pr-runtime-smoke.sh "$GITHUB_SHA"', block)

    def test_fixed_candidate_results_use_same_run_dependencies_and_fail_closed(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        final = workflow.split("\n  pr_selected_final:\n", 1)[1]
        dependency_line = final.splitlines()[1]
        step = final.split("      - name: Require additive candidate checks and affected Go tests", 1)[1]
        step = step.split("      - name:", 1)[0]
        script = "\n".join(line[10:] for line in step.split("        run: |\n", 1)[1].splitlines())
        ids = {
            "candidate_docker_runtime_smoke": "DOCKER_RUNTIME_SMOKE_RESULT",
            "candidate_podman_runtime_smoke": "PODMAN_RUNTIME_SMOKE_RESULT",
            "candidate_same_pr_gate_contract": "SAME_PR_GATE_CONTRACT_RESULT",
        }
        for job, variable in ids.items():
            self.assertIn(job + ",", dependency_line)
            self.assertIn(f"{variable}: " + chr(36) + "{{ needs." + job + ".result }}", step)
            job_block = workflow.split(f"\n  {job}:\n", 1)[1].split("\n  candidate_", 1)[0]
            self.assertIn("- name: Run candidate gate\n", job_block)
            self.assertNotIn("continue-on-error", job_block)
            self.assertNotIn("\n        if:", job_block)
        base = dict(os.environ, GO_REQUIRED="false", GO_RESULT="skipped",
                    DARWIN_UPDATER_REQUIRED="false", DARWIN_UPDATER_RESULT="skipped",
                    DARWIN_HOST_REQUIRED="false", DARWIN_HOST_RESULT="skipped",
                    DARWIN_PODMAN_REQUIRED="false", DARWIN_PODMAN_RESULT="skipped",
                    CANDIDATE_WORKFLOW_RESULT="skipped", LEGACY_CANDIDATE_WORKFLOWS="[]",
                    DOCKER_DATA_CAPABILITIES_RESULT="skipped", PODMAN_LIFECYCLE_RESULT="skipped",
                    PODMAN_DATA_CAPABILITIES_RESULT="skipped")
        def verify(required, selected, **changes):
            env = dict(base, CANDIDATE_REQUIRED="true" if required else "false",
                       CANDIDATE_RESULT="success" if required else "skipped",
                       CANDIDATE_WORKFLOWS=json.dumps(selected))
            env.update({var: "success" if job in selected else "skipped" for job, var in ids.items()})
            env.update(changes)
            return subprocess.run(["bash", "-c", script], env=env, capture_output=True).returncode
        self.assertEqual(0, verify(True, list(ids)))
        self.assertEqual(0, verify(True, []))
        self.assertEqual(0, verify(False, []))
        for job, variable in ids.items():
            self.assertEqual(0, verify(True, [job]))
            for invalid in ("failure", "cancelled", "skipped", ""):
                with self.subTest(job=job, invalid=invalid):
                    self.assertNotEqual(0, verify(True, [job], **{variable: invalid}))
            self.assertNotEqual(0, verify(True, [], **{variable: "success"}))
            self.assertNotEqual(0, verify(False, [], **{variable: "success"}))

    def test_darwin_host_results_are_required_exactly_when_selected_and_fail_closed(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        final = workflow.split("\n  pr_selected_final:\n", 1)[1]
        dependency_line = final.splitlines()[1]
        self.assertIn("darwin_host_tests,", dependency_line)
        step = final.split("      - name: Require additive candidate checks and affected Go tests", 1)[1]
        step = step.split("      - name:", 1)[0]
        # The finalizer must read the trusted plan selection and the exact job
        # result, never the jobs API, and must keep the check explicit.
        self.assertIn(
            "DARWIN_HOST_REQUIRED: " + chr(36) + "{{ needs.pr_plan.outputs.darwin_host_changed }}", step)
        self.assertIn(
            "DARWIN_HOST_RESULT: " + chr(36) + "{{ needs.darwin_host_tests.result }}", step)
        script = "\n".join(line[10:] for line in step.split("        run: |\n", 1)[1].splitlines())
        base = dict(os.environ, GO_REQUIRED="false", GO_RESULT="skipped",
                    DARWIN_UPDATER_REQUIRED="false", DARWIN_UPDATER_RESULT="skipped",
                    DARWIN_PODMAN_REQUIRED="false", DARWIN_PODMAN_RESULT="skipped",
                    CANDIDATE_WORKFLOW_RESULT="skipped", LEGACY_CANDIDATE_WORKFLOWS="[]",
                    CANDIDATE_REQUIRED="false", CANDIDATE_RESULT="skipped",
                    CANDIDATE_WORKFLOWS="[]",
                    DOCKER_DATA_CAPABILITIES_RESULT="skipped", PODMAN_LIFECYCLE_RESULT="skipped",
                    PODMAN_DATA_CAPABILITIES_RESULT="skipped",
                    DOCKER_RUNTIME_SMOKE_RESULT="skipped", PODMAN_RUNTIME_SMOKE_RESULT="skipped",
                    SAME_PR_GATE_CONTRACT_RESULT="skipped")
        def verify(required, result):
            env = dict(base, DARWIN_HOST_REQUIRED=required, DARWIN_HOST_RESULT=result)
            return subprocess.run(["bash", "-c", script], env=env, capture_output=True).returncode
        # Selected: only a successful exact-run dependency passes.
        self.assertEqual(0, verify("true", "success"))
        for invalid in ("failure", "cancelled", "skipped", ""):
            with self.subTest(result=invalid):
                self.assertNotEqual(0, verify("true", invalid))
        # Not selected: the job must have been scoped-skipped.
        self.assertEqual(0, verify("false", "skipped"))
        for invalid in ("failure", "cancelled", "success", ""):
            with self.subTest(result=invalid):
                self.assertNotEqual(0, verify("false", invalid))
        # A missing or invalid plan selection fails closed.
        for required in ("", "TRUE", "yes"):
            with self.subTest(required=required):
                self.assertNotEqual(0, verify(required, "skipped"))

    def test_darwin_updater_results_are_required_exactly_when_selected_and_fail_closed(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        final = workflow.split("\n  pr_selected_final:\n", 1)[1]
        dependency_line = final.splitlines()[1]
        self.assertIn("darwin_updater_tests,", dependency_line)
        step = final.split("      - name: Require additive candidate checks and affected Go tests", 1)[1]
        step = step.split("      - name:", 1)[0]
        # The finalizer must read the trusted plan selection and the exact job
        # result, never the jobs API, and must keep the check explicit.
        self.assertIn(
            "DARWIN_UPDATER_REQUIRED: " + chr(36) + "{{ needs.pr_plan.outputs.darwin_updater_changed }}", step)
        self.assertIn(
            "DARWIN_UPDATER_RESULT: " + chr(36) + "{{ needs.darwin_updater_tests.result }}", step)
        script = "\n".join(line[10:] for line in step.split("        run: |\n", 1)[1].splitlines())
        base = dict(os.environ, GO_REQUIRED="false", GO_RESULT="skipped",
                    CANDIDATE_WORKFLOW_RESULT="skipped", LEGACY_CANDIDATE_WORKFLOWS="[]",
                    CANDIDATE_REQUIRED="false", CANDIDATE_RESULT="skipped",
                    CANDIDATE_WORKFLOWS="[]",
                    DOCKER_DATA_CAPABILITIES_RESULT="skipped", PODMAN_LIFECYCLE_RESULT="skipped",
                    PODMAN_DATA_CAPABILITIES_RESULT="skipped",
                    DOCKER_RUNTIME_SMOKE_RESULT="skipped", PODMAN_RUNTIME_SMOKE_RESULT="skipped",
                    SAME_PR_GATE_CONTRACT_RESULT="skipped",
                    DARWIN_HOST_REQUIRED="false", DARWIN_HOST_RESULT="skipped",
                    DARWIN_PODMAN_REQUIRED="false", DARWIN_PODMAN_RESULT="skipped")
        def verify(required, result):
            env = dict(base, DARWIN_UPDATER_REQUIRED=required, DARWIN_UPDATER_RESULT=result)
            return subprocess.run(["bash", "-c", script], env=env, capture_output=True).returncode
        # Selected: only a successful exact-run dependency passes.
        self.assertEqual(0, verify("true", "success"))
        for invalid in ("failure", "cancelled", "skipped", ""):
            with self.subTest(result=invalid):
                self.assertNotEqual(0, verify("true", invalid))
        # Not selected: the job must have been scoped-skipped.
        self.assertEqual(0, verify("false", "skipped"))
        for invalid in ("failure", "cancelled", "success", ""):
            with self.subTest(result=invalid):
                self.assertNotEqual(0, verify("false", invalid))
        # A missing or invalid plan selection fails closed.
        for required in ("", "TRUE", "yes"):
            with self.subTest(required=required):
                self.assertNotEqual(0, verify(required, "skipped"))

    def test_darwin_podman_results_are_required_exactly_when_selected_and_fail_closed(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        final = workflow.split("\n  pr_selected_final:\n", 1)[1]
        dependency_line = final.splitlines()[1]
        self.assertIn("darwin_podman_tests,", dependency_line)
        step = final.split("      - name: Require additive candidate checks and affected Go tests", 1)[1]
        step = step.split("      - name:", 1)[0]
        # The finalizer must read the trusted plan selection and the exact job
        # result, never the jobs API, and must keep the check explicit.
        self.assertIn(
            "DARWIN_PODMAN_REQUIRED: " + chr(36) + "{{ needs.pr_plan.outputs.darwin_podman_changed }}", step)
        self.assertIn(
            "DARWIN_PODMAN_RESULT: " + chr(36) + "{{ needs.darwin_podman_tests.result }}", step)
        script = "\n".join(line[10:] for line in step.split("        run: |\n", 1)[1].splitlines())
        base = dict(os.environ, GO_REQUIRED="false", GO_RESULT="skipped",
                    DARWIN_UPDATER_REQUIRED="false", DARWIN_UPDATER_RESULT="skipped",
                    DARWIN_HOST_REQUIRED="false", DARWIN_HOST_RESULT="skipped",
                    CANDIDATE_WORKFLOW_RESULT="skipped", LEGACY_CANDIDATE_WORKFLOWS="[]",
                    CANDIDATE_REQUIRED="false", CANDIDATE_RESULT="skipped",
                    CANDIDATE_WORKFLOWS="[]",
                    DOCKER_DATA_CAPABILITIES_RESULT="skipped", PODMAN_LIFECYCLE_RESULT="skipped",
                    PODMAN_DATA_CAPABILITIES_RESULT="skipped",
                    DOCKER_RUNTIME_SMOKE_RESULT="skipped", PODMAN_RUNTIME_SMOKE_RESULT="skipped",
                    SAME_PR_GATE_CONTRACT_RESULT="skipped")
        def verify(required, result):
            env = dict(base, DARWIN_PODMAN_REQUIRED=required, DARWIN_PODMAN_RESULT=result)
            return subprocess.run(["bash", "-c", script], env=env, capture_output=True).returncode
        # Selected: only a successful exact-run dependency passes.
        self.assertEqual(0, verify("true", "success"))
        for invalid in ("failure", "cancelled", "skipped", ""):
            with self.subTest(result=invalid):
                self.assertNotEqual(0, verify("true", invalid))
        # Not selected: the job must have been scoped-skipped.
        self.assertEqual(0, verify("false", "skipped"))
        for invalid in ("failure", "cancelled", "success", ""):
            with self.subTest(result=invalid):
                self.assertNotEqual(0, verify("false", invalid))
        # A missing or invalid plan selection fails closed.
        for required in ("", "TRUE", "yes"):
            with self.subTest(required=required):
                self.assertNotEqual(0, verify(required, "skipped"))

    def test_expensive_jobs_wait_for_successful_native_planning(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        jobs = ("pr_runtime_selected", "pr_selected_integration",
                "candidate_docker_data_capabilities",
                "candidate_podman_lifecycle_gate", "candidate_podman_data_capabilities")
        for job in jobs:
            with self.subTest(job=job):
                block = workflow.split(f"\n  {job}:\n", 1)[1]
                header = block.split("\n    strategy:", 1)[0].split("\n    uses:", 1)[0]
                self.assertIn("needs: [pr_native_impact,", header)
                self.assertIn("needs.pr_native_impact.result == 'success'", header)

    def test_exact_smoke_source_only_selects_smoke(self):
        with tempfile.TemporaryDirectory() as tmp:
            paths = Path(tmp) / "paths"
            paths.write_text("internal/runtime/test_runtime_smoke_probe.go\n")
            coverage = json.loads((ROOT / "scripts/pr-gate-coverage.json").read_text())
            coverage["components"].append({
                "id": "test.smoke-only", "path": paths.read_text().strip(),
                "surfaces": ["gate.docker-runtime-smoke", "gate.podman-runtime-smoke"],
                "runtime_specific": True,
            })
            for check in coverage["native_checks"]:
                if check["id"].endswith("/runtime-smoke"):
                    check["source_components"].append("test.smoke-only")
            catalog = Path(tmp) / "coverage.json"
            catalog.write_text(json.dumps(coverage))
            result = subprocess.check_output(
                ["python3", "-B", "scripts/pr-native-gate-plan.py",
                 "--changed-paths-file", str(paths), "--coverage", str(catalog)], cwd=ROOT, text=True,
            )
        self.assertEqual([r["id"] for r in json.loads(result)["include"]],
                         ["native/docker/runtime-smoke", "native/podman/runtime-smoke"])


if __name__ == "__main__":
    unittest.main()
