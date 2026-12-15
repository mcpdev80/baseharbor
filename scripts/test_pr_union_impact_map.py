"""Regression tests for the PR #1894 union impact map (card 0428-356).

The map is the machine-readable, reviewable path -> behavior -> test ->
blocking-check mapping the independent review required for the exact merged
diff. These tests prove its structure, its pinned identity, its fail-closed
self-check and its verifiability against the PR file list and the pinned head.
"""
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location(
    "pr_union_impact_map", ROOT / "pr-union-impact-map.py")
impact = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(impact)

OWNER_POLICY = {
    ".github/actionlint.yaml", ".github/workflows/artifact-gc.yml",
    ".github/workflows/ci.yml", ".github/workflows/pre-release-runtime-suite.yml",
    ".github/workflows/pre-release.yml", ".github/workflows/release.yml",
    ".github/workflows/runtime-image.yml",
    ".github/workflows/targeted-demo-acceptance.yml",
    "scripts/ci-workflow-policy.sh", "scripts/pr-gate-map-v1.json",
    "scripts/pr-gate-plan.py", "scripts/pr-native-gate-plan.py",
    "scripts/pr-required-final.py", "scripts/pr-unit-database.sh",
    "scripts/release-requirements.json", "scripts/validate-pr-gate-coverage.py",
}


def head_object_available() -> bool:
    result = subprocess.run(
        ["git", "-C", str(ROOT), "cat-file", "-e",
         f"{impact.HEAD_SHA}^{{commit}}"], capture_output=True, check=False)
    return result.returncode == 0


class ImpactMapStructureTests(unittest.TestCase):
    def test_map_is_valid_for_the_pinned_52_path_diff(self):
        self.assertEqual([], impact.check_map())
        mapped = impact.build_map()
        self.assertEqual(52, len(mapped["paths"]))
        self.assertEqual(impact.PULL_REQUEST, mapped["pull_request"])
        self.assertEqual(impact.BASE_SHA, mapped["base_sha"])
        self.assertEqual(impact.HEAD_SHA, mapped["head_sha"])
        self.assertEqual(impact.MERGE_SHA, mapped["merge_sha"])
        self.assertEqual("mcpdev80/baseharbor", mapped["repository"])

    def test_every_entry_carries_the_review_required_fields(self):
        for entry in impact.build_map()["paths"]:
            with self.subTest(path=entry["path"]):
                self.assertIn(entry["behavior"], impact.BEHAVIOR_GROUPS)
                self.assertIsInstance(entry["owner_owned"], bool)
                for field in ("affected_tests", "required_checks",
                              "blocking_contexts"):
                    self.assertTrue(entry[field], entry["path"])
                    self.assertTrue(all(isinstance(item, str) and item
                                        for item in entry[field]))
                for field in ("authority", "trigger", "rationale"):
                    self.assertIsInstance(entry[field], str)
                    self.assertTrue(entry[field].strip())

    def test_owner_owned_flags_match_the_owner_policy(self):
        entries = impact.build_map()["paths"]
        flagged = {entry["path"] for entry in entries if entry["owner_owned"]}
        self.assertEqual(OWNER_POLICY, flagged)
        self.assertEqual(16, len(flagged))

    def test_required_checks_and_gates_are_known_ids(self):
        for entry in impact.build_map()["paths"]:
            with self.subTest(path=entry["path"]):
                self.assertTrue(set(entry["required_checks"]) <= impact.REQUIRED_CHECK_IDS)
                self.assertTrue(set(entry["required_gates"]) <= impact.REQUIRED_GATE_IDS)
                for context in entry["blocking_contexts"]:
                    self.assertTrue(context.startswith("PR · Validation · ")
                                    or "gate execution" in context)

    def test_affected_test_suites_exist_in_the_repository(self):
        for entry in impact.build_map()["paths"]:
            for reference in entry["affected_tests"]:
                if reference.startswith("validation:"):
                    with self.subTest(path=entry["path"]):
                        self.assertIn(reference.split(":", 1)[1],
                                      impact.REQUIRED_CHECK_IDS)
                    continue
                suite = reference.split("::", 1)[0]
                with self.subTest(path=entry["path"], reference=reference):
                    self.assertTrue((ROOT.parent / suite).is_file(),
                                    f"referenced suite is missing: {suite}")

    def test_changed_regression_suites_embed_their_full_method_list(self):
        entries = {entry["path"]: entry for entry in impact.build_map()["paths"]}
        suites = [path for path, entry in entries.items()
                  if entry["behavior"] == "ci-regression-suites"]
        self.assertEqual(15, len(suites))
        for suite in suites:
            with self.subTest(suite=suite):
                ids = entries[suite]["affected_tests"]
                self.assertTrue(all(item.startswith(suite + "::") for item in ids))
                self.assertTrue(all("::test" in item or ".test" in item for item in ids))

    def test_diff_file_comparison_rejects_missing_and_extra_paths(self):
        mapped = [entry["path"] for entry in impact.build_map()["paths"]]
        with tempfile.TemporaryDirectory() as temporary:
            listing = Path(temporary) / "paths.txt"
            listing.write_text("\n".join(mapped) + "\n")
            self.assertEqual([], impact.check_map(
                diff_paths=[line for line in listing.read_text().splitlines() if line]))
            listing.write_text("\n".join(mapped[:-1]) + "\n")
            errors = impact.check_map(
                diff_paths=[line for line in listing.read_text().splitlines() if line])
            self.assertTrue(any("path set mismatch" in error for error in errors))
            self.assertTrue(any(mapped[-1] in error for error in errors))
            listing.write_text("\n".join(mapped + ["scripts/unlisted.go"]) + "\n")
            errors = impact.check_map(
                diff_paths=[line for line in listing.read_text().splitlines() if line])
            self.assertTrue(any("scripts/unlisted.go" in error for error in errors))

    def test_self_check_fails_closed_on_corrupted_map_data(self):
        original = impact.PATHS
        try:
            impact.PATHS = original[:-1]
            errors = impact.check_map()
            self.assertTrue(any("expected 52 mapped paths" in error for error in errors))
            impact.PATHS = [dict(entry, required_checks=["invented-check"])
                            for entry in original]
            errors = impact.check_map()
            self.assertTrue(any("unknown required check" in error for error in errors))
            impact.PATHS = [dict(entry, behavior="invented-group")
                            for entry in original]
            errors = impact.check_map()
            self.assertTrue(any("unknown behavior group" in error for error in errors))
        finally:
            impact.PATHS = original

    def test_emit_round_trips_as_json(self):
        emitted = json.loads(subprocess.run(
            ["python3", str(ROOT / "pr-union-impact-map.py"), "--emit"],
            capture_output=True, check=True, text=True).stdout)
        self.assertEqual(impact.SCHEMA, emitted["schema"])
        self.assertEqual(52, len(emitted["paths"]))
        self.assertTrue(emitted["run_level"]["ci_policy_migration"])
        self.assertEqual(impact.HOSTED_RUN_URL, emitted["hosted_run"]["url"])


@unittest.skipUnless(head_object_available(),
                     "pinned head object is not available in this checkout")
class ImpactMapHeadVerificationTests(unittest.TestCase):
    def test_embedded_test_ids_match_the_pinned_head(self):
        self.assertEqual([], impact.check_map(verify_head_tests=True))


if __name__ == "__main__":
    unittest.main()