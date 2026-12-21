"""Regression tests for dependency-aware, fail-closed Draft Go selection."""
import importlib.util
import os
import tempfile
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location(
    "pr_draft_go_packages", Path(__file__).with_name("pr-draft-go-packages.py"))
draft = importlib.util.module_from_spec(spec)
spec.loader.exec_module(draft)

MODULE = "github.com/mcpdev80/baseharbor"
LISTING = "\n".join([
    f"{MODULE}/internal/shared||",
    f"{MODULE}/internal/alpha||{MODULE}/internal/shared",
    f"{MODULE}/cmd/baha||{MODULE}/internal/alpha {MODULE}/internal/shared",
    f"{MODULE}/internal/beta||",
    f"{MODULE}/internal/alpha.test|{MODULE}/internal/alpha|{MODULE}/internal/shared",
    "external.test|external|github.com/somewhere/else",
])


class DraftPackageSelectionTests(unittest.TestCase):
    def select(self, paths, listing=LISTING):
        return draft.select(paths, listing, MODULE)

    def test_changed_leaf_only(self):
        self.assertEqual(["./internal/beta"], self.select(["internal/beta/beta.go"]))

    def test_shared_library_also_selects_dependents(self):
        self.assertEqual(
            ["./cmd/baha", "./internal/alpha", "./internal/shared"],
            self.select(["internal/shared/shared.go"]))

    def test_test_only_selects_the_owning_package(self):
        self.assertEqual(["./internal/shared"], self.select(["internal/shared/shared_test.go"]))

    def test_multiple_changed_packages_are_deduplicated(self):
        self.assertEqual(
            ["./cmd/baha", "./internal/alpha", "./internal/beta", "./internal/shared"],
            self.select(["internal/shared/a.go", "internal/beta/b.go", "internal/shared/c.go"]))

    def test_unknown_or_deleted_last_package_fails_closed(self):
        with self.assertRaisesRegex(ValueError, "not discoverable"):
            self.select(["internal/missing/deleted.go"])

    def test_unrelated_external_test_variant_does_not_select_package(self):
        self.assertEqual(["./internal/beta"], self.select(["internal/beta/b.go"]))


class NestedModuleDiscoveryTests(unittest.TestCase):
    """Separate submodules with their own go.mod leave the root discovery.

    0429-037: the PostgreSQL upgrade-and-restore journey fixture carries its
    own go.mod, so the root ``go list ./...`` never discovers it. Its files
    must leave the root selection without turning the selection into a false
    green; every root-module file stays fail-closed.
    """

    def setUp(self):
        self.repository = Path(self.enterContext(tempfile.TemporaryDirectory()))
        (self.repository / "go.mod").write_text("module github.com/mcpdev80/baseharbor\n")
        (self.repository / "main.go").write_text("package main\n")
        beta = self.repository / "internal" / "beta"
        beta.mkdir(parents=True)
        (beta / "beta.go").write_text("package beta\n")
        fixture = self.repository / "testdata" / "postgres-upgrade-restore"
        fixture.mkdir(parents=True)
        (fixture / "go.mod").write_text("module fixtureworkload\n")
        (fixture / "main.go").write_text("package main\n")
        self.original_cwd = Path.cwd()
        os.chdir(self.repository)
        self.addCleanup(os.chdir, self.original_cwd)

    def test_nested_module_files_are_excluded_from_root_selection(self):
        kept = draft.root_module_paths([
            "testdata/postgres-upgrade-restore/main.go",
            "internal/beta/beta.go",
            "main.go",
        ])
        self.assertEqual(["internal/beta/beta.go", "main.go"], kept)

    def test_deep_file_of_a_separate_module_is_excluded(self):
        tool = self.repository / "testdata" / "postgres-upgrade-restore" / "cmd"
        tool.mkdir(parents=True)
        (tool / "tool.go").write_text("package main\n")
        self.assertEqual(
            [], draft.root_module_paths(["testdata/postgres-upgrade-restore/cmd/tool.go"]))

    def test_nested_only_change_selects_no_root_package_and_stays_fail_closed(self):
        kept = draft.root_module_paths(["testdata/postgres-upgrade-restore/main.go"])
        self.assertEqual([], kept)
        self.assertEqual([], draft.select(kept, LISTING, MODULE))
        # A root-module file the root listing cannot discover still fails.
        with self.assertRaisesRegex(ValueError, "not discoverable"):
            draft.select(["internal/missing/deleted.go"], LISTING, MODULE)


if __name__ == "__main__":
    unittest.main()
