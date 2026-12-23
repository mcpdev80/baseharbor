"""Regression tests for dependency-aware, fail-closed Draft Go selection."""
import importlib.util
import io
import json
import os
import sys
import tempfile
from pathlib import Path
import unittest
from unittest.mock import patch, MagicMock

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


class MainFunctionTests(unittest.TestCase):
    """Tests for main() that exercise the full path including module filtering."""

    def setUp(self):
        """Save original state for restoration."""
        self.original_argv = sys.argv
        self.original_cwd = os.getcwd()
        self.original_stdout = sys.stdout
        self.original_stderr = sys.stderr

    def tearDown(self):
        """Restore original state."""
        sys.argv = self.original_argv
        os.chdir(self.original_cwd)
        sys.stdout = self.original_stdout
        sys.stderr = self.original_stderr

    def _create_temp_module(self):
        """Create a temporary directory with go.mod and return its path."""
        tmpdir = tempfile.mkdtemp(prefix="baseharbor-test-")
        with open(os.path.join(tmpdir, "go.mod"), "w") as f:
            f.write(f"module {MODULE}\n\ngo 1.21\n")
        return tmpdir

    @patch.object(draft, "dependency_changes")
    @patch.object(draft.subprocess, "run")
    def test_main_filters_out_non_module_paths(self, mock_run, mock_dep_changes):
        """Test that main() correctly filters out files outside module packages.
        
        The remaining in-module paths select their packages. The external
        workflow .go file is filtered out but, being a Go file, does not force
        dependency selection, so dependency_changes is not called.
        """
        tmpdir = self._create_temp_module()
        os.chdir(tmpdir)

        # Mock go list output with real package directories
        mock_result = MagicMock()
        mock_result.stdout = LISTING
        mock_run.return_value = mock_result

        # Mock dependency_changes to return no changes
        mock_dep_changes.return_value = (set(), False)

        # Set up args with mixed paths: some in module, some outside
        # Include --base to allow dependency selection when paths are filtered
        sys.argv = [
            "pr-draft-go-packages.py",
            "--base", "abc123def456",
            "cmd/baha/main.go",           # In module
            "internal/shared/shared.go",  # In module
            ".github/workflows/run-genuine/main.go",  # Outside module
        ]

        # Capture stdout
        captured_output = io.StringIO()
        sys.stdout = captured_output

        try:
            draft.main()
        finally:
            sys.stdout = self.original_stdout

        output = captured_output.getvalue().strip()

        # Should only include packages from filtered paths (cmd/baha and internal/shared)
        # The .github path should be filtered out
        self.assertIn("./cmd/baha", output)
        self.assertIn("./internal/shared", output)
        # Verify the output doesn't contain unexpected entries
        lines = [line for line in output.split("\n") if line]
        self.assertTrue(all(line.startswith("./") for line in lines))

        # The external workflow .go file is filtered out; remaining in-module
        # paths still select their packages.
        mock_dep_changes.assert_not_called()

    @patch.object(draft, "dependency_changes")
    @patch.object(draft.subprocess, "run")
    def test_main_silently_returns_when_all_paths_filtered_out(self, mock_run, mock_dep_changes):
        """Test that main() silently returns (no error) when all paths are filtered out.
        
        This is correct behavior: if only non-module Go files are changed (e.g.,
        .github/workflows/run-genuine/), there are no affected product packages
        and the job should skip without error. The 'refusing false green' check
        only triggers when paths exist but select() finds nothing.
        """
        tmpdir = self._create_temp_module()
        os.chdir(tmpdir)

        # Mock go list output
        mock_result = MagicMock()
        mock_result.stdout = LISTING
        mock_run.return_value = mock_result

        # Mock dependency_changes to return no changes
        mock_dep_changes.return_value = (set(), False)

        # Set up args with ONLY paths outside the module, with --base
        sys.argv = [
            "pr-draft-go-packages.py",
            "--base", "abc123def456",
            ".github/workflows/run-genuine/main.go",  # Outside module
        ]

        captured_output = io.StringIO()
        sys.stdout = captured_output

        try:
            draft.main()
        finally:
            sys.stdout = self.original_stdout

        # Should produce no output (no affected packages)
        output = captured_output.getvalue().strip()
        self.assertEqual("", output)
        
        # A module-external .go file must not trigger dependency selection.
        mock_dep_changes.assert_not_called()

    @patch.object(draft, "dependency_changes")
    @patch.object(draft.subprocess, "run")
    def test_main_requires_base_for_non_go_paths(self, mock_run, mock_dep_changes):
        """Test that main() still requires --base when a non-Go path is present.
        
        The count-based guard was replaced by an explicit non-Go check so that
        module-external .go files do not demand the base commit. A genuinely
        non-Go path (YAML, a script) cannot be classified as a Go package and
        still forces dependency selection: with --base it reaches
        dependency_changes, and without --base it fails closed.
        """
        tmpdir = self._create_temp_module()
        os.chdir(tmpdir)

        mock_result = MagicMock()
        mock_result.stdout = LISTING
        mock_run.return_value = mock_result
        mock_dep_changes.return_value = (set(), False)

        # With --base and a non-Go path: dependency selection is reached.
        sys.argv = [
            "pr-draft-go-packages.py",
            "--base", "abc123def456",
            ".github/workflows/ci.yml",
        ]

        captured_output = io.StringIO()
        sys.stdout = captured_output

        try:
            draft.main()
        finally:
            sys.stdout = self.original_stdout

        # The non-Go path triggered dependency selection.
        mock_dep_changes.assert_called_once()

    @patch.object(draft.subprocess, "run")
    def test_main_fails_closed_for_non_go_paths_without_base(self, mock_run):
        """A non-Go path without --base must fail closed."""
        tmpdir = self._create_temp_module()
        os.chdir(tmpdir)

        mock_result = MagicMock()
        mock_result.stdout = LISTING
        mock_run.return_value = mock_result

        sys.argv = [
            "pr-draft-go-packages.py",
            ".github/workflows/ci.yml",
        ]

        captured_output = io.StringIO()
        sys.stdout = captured_output

        try:
            with self.assertRaisesRegex(ValueError, "requires the verified comparison commit"):
                draft.main()
        finally:
            sys.stdout = self.original_stdout

    @patch.object(draft.subprocess, "run")
    @patch.object(draft.subprocess, "check_output")
    def test_main_handles_base_flag(self, mock_check_output, mock_run):
        """Test that main() correctly parses --base flag."""
        tmpdir = self._create_temp_module()
        os.chdir(tmpdir)

        # Mock go list output
        mock_result = MagicMock()
        mock_result.stdout = LISTING
        mock_run.return_value = mock_result

        # Mock dependency_changes
        mock_check_output.return_value = b""

        # Set up args with --base flag
        sys.argv = [
            "pr-draft-go-packages.py",
            "--base", "abc123def456",
            "internal/beta/b.go",
        ]

        captured_output = io.StringIO()
        sys.stdout = captured_output

        try:
            draft.main()
        finally:
            sys.stdout = self.original_stdout

        output = captured_output.getvalue().strip()
        self.assertEqual("./internal/beta", output)

    @patch.object(draft.subprocess, "run")
    @patch.object(draft.subprocess, "check_output")
    def test_main_no_args_returns_early(self, mock_check_output, mock_run):
        """Test that main() returns early when no arguments provided."""
        tmpdir = self._create_temp_module()
        os.chdir(tmpdir)

        sys.argv = ["pr-draft-go-packages.py"]

        captured_output = io.StringIO()
        sys.stdout = captured_output

        try:
            draft.main()
        finally:
            sys.stdout = self.original_stdout

        output = captured_output.getvalue().strip()
        self.assertEqual("", output)

        # subprocess.run should not have been called
        mock_run.assert_not_called()

    @patch.object(draft.subprocess, "run")
    def test_main_raises_on_missing_module_declaration(self, mock_run):
        """Test that main() raises ValueError when go.mod has no module line."""
        tmpdir = tempfile.mkdtemp(prefix="baseharbor-test-")
        os.chdir(tmpdir)

        # Create go.mod without module declaration
        with open(os.path.join(tmpdir, "go.mod"), "w") as f:
            f.write("go 1.21\n")

        sys.argv = ["pr-draft-go-packages.py", "internal/beta/b.go"]

        with self.assertRaises(ValueError) as cm:
            draft.main()

        self.assertIn("module declaration missing", str(cm.exception))


if __name__ == "__main__":
    unittest.main()