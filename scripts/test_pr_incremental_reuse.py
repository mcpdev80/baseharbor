"""Focused regression tests for ephemeral, fail-closed PR check reuse."""
from datetime import datetime, timedelta, timezone
import importlib.util
import json
from pathlib import Path
import os
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location(
    "pr_incremental_reuse", Path(__file__).with_name("pr-incremental-reuse.py"))
reuse = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reuse)


def job(name, conclusion="success"):
    return {"name": name, "status": "completed", "conclusion": conclusion}


class EphemeralReuseTests(unittest.TestCase):
    def setUp(self):
        self.current = {"created_at": "2026-11-03T17:00:00Z"}
        self.previous = {"created_at": "2026-11-03T16:00:00Z"}
        self.checks = {"include": [{"check": "go-unit-tests"},
                                   {"check": "go-build"}, {"check": "cli-package-tests"}]}
        self.runtime = {"include": [{"id": "atomic/docker/lifecycle",
                                    "runtime": "docker", "gate": "lifecycle"}]}
        self.jobs = [job("PR · Validation · go-unit-tests"),
                     job("PR · Validation · go-build"),
                     job("PR · Validation · cli-package-tests", "failure"),
                     job("PR · Selected Runtime (atomic/docker/lifecycle, docker, lifecycle) / Executed docker · lifecycle")]

    def decide(self, paths, dependencies=None, demo=False):
        return reuse.filter_selected(
            self.checks, self.runtime, self.jobs, paths, previous_run=1234,
            demo_matches=demo, dependencies=dependencies or {})

    def test_fallback_keeps_the_trusted_demo_source_pin_release(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            plan = root / 'plan.json'
            plan.write_text(json.dumps({'required_validation_checks': [
                {'id': 'demo-source-pin-validation', 'release': 'v0.4.28.1'},
                {'id': 'documentation-audit'},
            ]}))
            runtime = root / 'runtime.json'
            runtime.write_text(json.dumps(self.runtime))
            output = root / 'output'
            args = ['reuse', '--repo', 'owner/repo', '--branch', 'hotfix',
                    '--head', 'a' * 40, '--integration', 'b' * 40, '--run-id', '1',
                    '--pr-number', '2', '--token', '', '--demo-ref', '',
                    '--plan', str(plan), '--runtime-matrix', str(runtime), '--output', str(output)]
            with mock.patch.object(sys, 'argv', args), mock.patch.object(
                    reuse, 'request_json', side_effect=OSError('no earlier run evidence')):
                reuse.main()
            row = next(line for line in output.read_text().splitlines() if line.startswith('matrix='))
            self.assertEqual({'include': [
                {'check': 'demo-source-pin-validation', 'release': 'v0.4.28.1'},
                {'check': 'documentation-audit'},
            ]}, json.loads(row.removeprefix('matrix=')))

    def test_full_fallback_runtime_matrix_is_valid_github_strategy(self):
        source_plan = {
            "include": [
                {"id": "atomic/docker/lifecycle", "runtime": "docker", "gate": "lifecycle"},
                {"id": "atomic/podman/lifecycle", "runtime": "podman", "gate": "lifecycle"},
            ],
            "required": True,
            "unsupported": [],
        }
        matrix = reuse.strategy_runtime_matrix(source_plan)
        self.assertEqual({"include"}, set(matrix))
        self.assertEqual(source_plan["include"], matrix["include"])
        self.assertNotIn("required", matrix)
        self.assertNotIn("unsupported", matrix)

    def test_reused_runtime_row_preserves_reuse_from(self):
        rows = self.decide(["docs/guide.md"], demo=True)["runtime_matrix"]
        matrix = reuse.strategy_runtime_matrix(rows)
        self.assertEqual("1234", matrix["include"][0]["reuse_from"])

    def test_seven_day_window_and_missing_timestamps(self):
        exact = {"created_at": "2026-10-27T17:00:00Z"}
        stale = {"created_at": "2026-10-27T16:59:59Z"}
        self.assertTrue(reuse.within_7_days(exact, self.current))
        self.assertFalse(reuse.within_7_days(stale, self.current))
        self.assertTrue(reuse.within_7_days(self.previous, self.current))
        self.previous.pop("created_at")
        self.assertFalse(reuse.within_7_days(self.previous, self.current))

    def test_previous_only_same_pr_and_workflow(self):
        with mock.patch.object(reuse, "request_json", return_value={"workflow_runs": [
            {"id": 5, "status": "completed", "conclusion": "success",
             "event": "pull_request", "workflow_id": 7, "head_sha": "a" * 40,
             "pull_requests": [{"number": 999}]},
            {"id": 4, "status": "completed", "conclusion": "failure",
             "event": "pull_request", "workflow_id": 7, "head_sha": "b" * 40,
             "pull_requests": [{"number": 12}]}
        ]}):
            self.assertEqual(4, reuse.completed_previous(
                "mcpdev80/baseharbor", 7, "work/branch", 12, 9, "token")["id"])
            self.assertIsNone(reuse.completed_previous(
                "mcpdev80/baseharbor", 7, "work/branch", 14, 9, "token"))

    def test_sensitive_changes_force_full_run(self):
        for path in (".github/workflows/ci.yml", "scripts/pr-gate-plan.py",
                     "go.mod", "go.sum", "deploy/control-plane/Dockerfile.binary",
                     "contracts/application.json", "testdata/fixture.json",
                     "assets/generated.json", "docs/fixtures/scenario.md",
                     "docs/reference/schema.yaml", "docs/_templates/example.go",
                     "internal/inspect/testdata/runtime.go", "mkdocs.yml"):
            with self.subTest(path=path):
                self.assertIsNone(reuse.path_classification([path]))

    def test_unrelated_docs_reuse_success_but_not_failures(self):
        result = self.decide(["docs/guide.md"])
        self.assertEqual(["cli-package-tests"],
                         [row["check"] for row in result["matrix"]["include"]])
        self.assertEqual({"go-build", "go-unit-tests"}, set(result["reused_checks"]))
        self.assertEqual("", result["runtime_matrix"]["include"][0]["reuse_from"])

    def test_changed_go_reruns_full_go_suite_and_affected_cli(self):
        result = self.decide(
            ["internal/deployment/state.go"],
            {("./cmd/baha",): {"cmd/baha", "internal/deployment"}})
        self.assertEqual({"go-unit-tests", "cli-package-tests", "go-build"},
                         {row["check"] for row in result["matrix"]["include"]})
        self.assertNotIn("go-build", result["reused_checks"])
        self.assertEqual("", result["runtime_matrix"]["include"][0]["reuse_from"])

    def test_changed_go_test_only_does_not_invalidate_build(self):
        result = self.decide(["internal/deployment/state_test.go"])
        self.assertIn("go-build", result["reused_checks"])
        self.assertIn("go-unit-tests",
                      {row["check"] for row in result["matrix"]["include"]})

    def test_go_change_invalidates_green_documentation_checks(self):
        self.checks["include"].append({"check": "documentation-audit"})
        result = self.decide(["internal/deployment/state.go"])
        self.assertIn("documentation-audit",
                      {row["check"] for row in result["matrix"]["include"]})

    def test_unknown_dependency_requires_rerun(self):
        result = self.decide(["internal/deployment/state.go"])
        self.assertIn("cli-package-tests",
                      {row["check"] for row in result["matrix"]["include"]})

    def test_reuse_native_only_matching_demo_and_no_go_changes(self):
        result = self.decide(["docs/guide.md"], demo=True)
        self.assertEqual("1234", result["runtime_matrix"]["include"][0]["reuse_from"])
        result = self.decide(["internal/deployment/state.go"], demo=True)
        self.assertEqual("", result["runtime_matrix"]["include"][0]["reuse_from"])

    def test_reused_runtime_job_does_not_extend_original_evidence_lifetime(self):
        self.jobs[-1] = job(self.jobs[-1]["name"].replace("Executed ", "Reused "))
        result = self.decide(["docs/guide.md"], demo=True)
        self.assertEqual("", result["runtime_matrix"]["include"][0]["reuse_from"])

    def test_failed_native_gate_is_never_reused(self):
        self.jobs[-1] = job(self.jobs[-1]["name"], "failure")
        result = self.decide(["docs/guide.md"], demo=True)
        self.assertEqual("", result["runtime_matrix"]["include"][0]["reuse_from"])

    def test_unknown_checks_execute_again(self):
        self.checks["include"].append({"check": "new-unrecognized-check"})
        result = self.decide(["docs/guide.md"])
        self.assertIn("new-unrecognized-check",
                      {row["check"] for row in result["matrix"]["include"]})

    def test_non_ancestor_sha_fails_closed(self):
        old = "a" * 40
        new = "b" * 40
        current = "c" * 40
        with mock.patch.object(reuse.subprocess, "run") as run, \
             mock.patch.object(reuse, "git") as git:
            git.side_effect = [old + " " + "d" * 40 + " " + "e" * 40,
                               new + " " + "d" * 40 + " " + current]
            run.side_effect = [mock.Mock(returncode=0), mock.Mock(returncode=1)]
            self.assertIsNone(reuse.qualified_ancestry(old, new, current))

    def test_changed_base_sha_fails_closed(self):
        old = "a" * 40
        new = "b" * 40
        current = "c" * 40
        with mock.patch.object(reuse.subprocess, "run", return_value=mock.Mock(returncode=0)), \
             mock.patch.object(reuse, "git") as git:
            git.side_effect = [old + " " + "d" * 40 + " " + "e" * 40,
                               new + " " + "f" * 40 + " " + current]
            self.assertIsNone(reuse.qualified_ancestry(old, new, current))

    def test_fake_or_similarly_named_jobs_are_not_green(self):
        self.jobs = [
            job("PR · Validation · go-build-looks-good"),
            job("PR · Validation · go-unit-tests", "failure"),
            job("PR · Selected Runtime (atomic/docker/lifecycle-fake, docker, lifecycle) / Executed docker · lifecycle")
        ]
        result = self.decide(["docs/guide.md"], demo=True)
        self.assertEqual({"go-build", "go-unit-tests", "cli-package-tests"},
                         {item["check"] for item in result["matrix"]["include"]})
        self.assertEqual("", result["runtime_matrix"]["include"][0]["reuse_from"])

    def test_empty_selected_checks_have_inert_matrix_only(self):
        self.checks["include"] = [{"check": "go-build"}]
        result = self.decide(["docs/guide.md"])
        self.assertEqual([{"check": "not-required"}], result["matrix"]["include"])


class RefreshContractTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        old_cwd = Path.cwd()
        os.chdir(tmp.name)
        self.addCleanup(os.chdir, old_cwd)
        self.git("init", "-q")
        self.git("config", "user.name", "CI fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        self.git("config", "commit.gpgsign", "false")
        self.git("remote", "add", "origin", ".")
        self.write("internal/feature/source.go", "old")
        self.write("docs/guide.md", "old")
        self.git("add", ".")
        self.git("commit", "-qm", "base")
        self.base = self.git("rev-parse", "HEAD")
        self.write("internal/feature/source.go", "candidate")
        self.git("add", ".")
        self.git("commit", "-qm", "candidate")
        self.old = self.plan(self.base)

    def git(self, *args):
        return subprocess.check_output(("git", *args), text=True, stderr=subprocess.PIPE).strip()

    def write(self, name, data):
        p = Path(name)
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(data)

    def plan(self, base):
        head = self.git("rev-parse", "HEAD")
        tree = self.git("rev-parse", "HEAD^{tree}")
        integration = self.git("commit-tree", tree, "-p", base, "-p", head, "-m", "integration")
        return {"head_sha": head, "target_base_sha": base, "integration_sha": integration}

    def refresh(self, files=(), candidate="candidate"):
        self.git("checkout", "-q", "--detach", self.base)
        for path, data in files:
            self.write(path, data)
        self.git("add", ".")
        self.git("commit", "--allow-empty", "-qm", "advanced base")
        base = self.git("rev-parse", "HEAD")
        self.write("internal/feature/source.go", candidate)
        self.git("add", ".")
        self.git("commit", "--allow-empty", "-qm", "rebased candidate")
        return self.plan(base)

    def prove(self, new):
        return reuse.qualified_refresh(self.old, new, new["head_sha"], new["integration_sha"])

    def test_disjoint_base_change_reports_actual_integration_delta(self):
        new = self.refresh([("docs/guide.md", "new guide")])
        self.assertEqual(["docs/guide.md"], self.prove(new))

    def test_disjoint_refresh_still_rejects_changed_test_inputs(self):
        for path in ("go.mod", "go.sum", "Makefile", "deploy/control-plane/Dockerfile.binary",
                     "docs/reference/expected.json", "docs/fixtures/expectation.md",
                     "internal/feature/testdata/example.go"):
            with self.subTest(path=path):
                new = self.refresh([(path, "changed input")])
                paths = self.prove(new)
                self.assertEqual([path], paths)
                self.assertIsNone(reuse.path_classification(paths))
                self.assertEqual("", reuse.reusable_unit_run(
                    [{"id": "cli-package-tests"}], [], paths,
                    {"id": 42, "conclusion": "success"}))

    def test_partial_failure_refresh_reuses_only_unambiguous_successes(self):
        new = self.refresh([("docs/guide.md", "new guide")])
        previous = {"id": 42, "status": "completed", "conclusion": "failure"}
        paths = reuse.qualified_completed_refresh(
            previous, self.old, new, new["head_sha"], new["integration_sha"])
        self.assertEqual(["docs/guide.md"], paths)
        matrix = {"include": [{"check": name} for name in
                             ("go-build", "go-vet", "cli-package-tests", "cli-gofmt")]}
        jobs = [job("PR · Validation · go-build"),
                job("PR · Validation · go-vet"),
                job("PR · Validation · go-vet", "failure"),
                job("PR · Validation · cli-package-tests", "failure")]
        result = reuse.filter_selected(
            matrix, {"include": []}, jobs, paths, previous_run=42,
            demo_matches=False, dependencies={})
        self.assertEqual(["go-build"], result["reused_checks"])
        self.assertEqual({"go-vet", "cli-package-tests", "cli-gofmt"},
                         {row["check"] for row in result["matrix"]["include"]})
        for status, conclusion in (("completed", "cancelled"), ("in_progress", None)):
            self.assertIsNone(reuse.qualified_completed_refresh(
                {**previous, "status": status, "conclusion": conclusion},
                self.old, new, new["head_sha"], new["integration_sha"]))
        overlap = self.refresh([("internal/feature/source.go", "upstream")])
        self.assertIsNone(reuse.qualified_completed_refresh(
            previous, self.old, overlap, overlap["head_sha"], overlap["integration_sha"]))

    def test_metadata_only_update_keeps_entire_integration_tree(self):
        new = self.refresh()
        self.assertEqual([], self.prove(new))

    def test_overlap_or_product_edit_must_not_reuse(self):
        self.assertIsNone(self.prove(self.refresh([("internal/feature/source.go", "changed upstream")])))
        self.assertIsNone(self.prove(self.refresh(candidate="different candidate")))

    def test_policy_change_never_reuses_previous_execution(self):
        self.assertIsNone(self.prove(self.refresh([(".github/workflows/ci.yml", "changed workflow")])))

    def test_prior_artifact_must_match_authenticated_head(self):
        run = {"id": 42, "head_sha": "a" * 40}
        rows = {"artifacts": [{"id": 7, "name": "trusted-pr-plan", "expired": False,
                               "workflow_run": {"id": 42, "head_sha": run["head_sha"]}}]}
        forged = b'{"schema":"baseharbor.pr-gate-plan/v1","coverage_status":"resolved","unresolved_coverage":[],"head_sha":"other"}'
        with mock.patch.object(reuse, "request_json", return_value=rows), \
             mock.patch.object(reuse, "artifact_member", return_value=forged):
            with self.assertRaisesRegex(ValueError, "different candidate"):
                reuse.prior_plan("mcpdev80/baseharbor", run, "token")

    def test_duplicate_or_expired_trusted_plan_refuses_reuse(self):
        run = {"id": 42, "head_sha": "a" * 40}
        row = {"id": 7, "name": "trusted-pr-plan", "expired": False,
               "workflow_run": {"id": 42, "head_sha": run["head_sha"]}}
        for artifacts in ([row, {**row, "id": 8}], [{**row, "expired": True}]):
            with self.subTest(artifacts=artifacts), \
                 mock.patch.object(reuse, "request_json", return_value={"artifacts": artifacts}), \
                 mock.patch.object(reuse, "artifact_member") as read:
                with self.assertRaisesRegex(ValueError, "missing authenticated prior plan"):
                    reuse.prior_plan("mcpdev80/baseharbor", run, "token")
                read.assert_not_called()

    def test_shard_reuse_checks_all_expected_jobs_and_exact_tree(self):
        checks = [{"id": "cli-package-tests"}]
        jobs = [job("PR Selected Checks")] + [job("PR · Go unit · cli-" + str(i)) for i in range(4)]
        previous = {"id": 42, "conclusion": "success"}
        self.assertEqual("42", reuse.reusable_unit_run(checks, jobs, [], previous))
        self.assertEqual("", reuse.reusable_unit_run(
            [{"id": "go-unit-tests"}], jobs, [], previous))
        self.assertEqual("", reuse.reusable_unit_run(
            checks, [job("PR Selected Checks"), job("PR · Go unit · reuse")], [], previous))
        self.assertEqual("", reuse.reusable_unit_run(checks, jobs[:-1], [], previous))
        self.assertEqual("", reuse.reusable_unit_run(checks, jobs, ["docs/guide.md"], previous))
        self.assertEqual("", reuse.reusable_unit_run(checks, jobs + jobs[-1:], [], previous))
        self.assertEqual("", reuse.reusable_unit_run(checks, jobs, [], {**previous, "conclusion": "failure"}))


if __name__ == "__main__":
    unittest.main()
