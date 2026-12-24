"""PR Go-unit validation provisions its own DB without affecting other checks."""
from pathlib import Path
import os
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]

SHARD_SCRIPT = ROOT / "scripts" / "pr-go-unit-shard.py"
DRAFT_SCRIPT = ROOT / "scripts" / "pr-draft-go-packages.py"
SHARD_BACKUP = SHARD_SCRIPT.read_text()
DRAFT_BACKUP = DRAFT_SCRIPT.read_text()


class PRUnitDatabaseRouteTests(unittest.TestCase):
    def test_go_unit_check_uses_ephemeral_db_only_in_selected_check(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        self.assertIn("go-unit-tests) bash scripts/pr-unit-database.sh ;;", workflow)
        self.assertEqual(3, workflow.count("bash scripts/pr-unit-database.sh"))
        self.assertIn("pr_unit_shards:", workflow)
        self.assertIn("pr_affected_go:", workflow)
        self.assertIn("unit_scope:", workflow)
        self.assertIn("cli-0', 'cli-1', 'cli-2', 'cli-3", workflow)
        self.assertIn("Require complete selected Go shard coverage", workflow)

    def test_database_script_preserves_real_test_failure_and_cleans_up(self):
        fixture = (ROOT / "scripts/pr-unit-database.sh").read_text()
        for required in (
            "set -euo pipefail", "postgres:18-alpine",
            "--publish 127.0.0.1:5433:5432",
            "POSTGRES_DB=baseharbor_test", "POSTGRES_PASSWORD=postgres",
            'trap cleanup EXIT', 'docker rm -f "$name"',
            'docker exec "$name" pg_isready',
            "BASEHARBOR_TEST_DATABASE_URL=", "go test ./... -count=1",
            'python3 scripts/pr-go-unit-shard.py --mode "$mode"',
            "cli-0|cli-1|cli-2|cli-3|packages"
        ):
            self.assertIn(required, fixture)

    def test_owner_shard_does_not_repeat_cli_shard_tests(self):
        fixture = (ROOT / 'scripts/pr-unit-database.sh').read_text()
        for duplicate in (
            'TestInitialTenantDefaultAndCustomOptions',
            'TestCoreConnectorOIDCUsesConfiguredOperatorRealm',
            'TestNodeAuthorityDefaultsAndCustom',
            'TestNodePublicEndpointFailClosed',
            'TestNodeAuthorityRejectsIndependentCustomCA',
        ):
            self.assertNotIn(duplicate, fixture)


class ShardCommandRecorder:
    """Record the exact commands the PR Go-unit script runs.

    It temporarily replaces the shard runner and the draft package selection
    with recording stubs, stubs git to return a fixed changed-path list and
    stubs docker to skip the ephemeral Postgres fixture. The real go toolchain
    stays untouched so the recorded command matrix reflects production use.
    """

    def __init__(self, changed_paths):
        self.dir = tempfile.mkdtemp()
        self.events_file = os.path.join(self.dir, "events.log")
        open(self.events_file, "w").close()
        self._path = self.dir + os.pathsep + self._original_path
        os.environ["PATH"] = self._path
        self._install("git", changed_paths)
        self._install("docker")
        self._install("go")

    @property
    def _original_path(self):
        return os.environ.get("ORIG_PATH", os.environ.get("PATH", ""))

    def _install(self, name, changed_paths=None):
        path = os.path.join(self.dir, name)
        with open(path, "w") as handle:
            handle.write("#!/bin/bash\n")
            if name == "go":
                # Record go invocations but never run the toolchain; the
                # mixed selection otherwise exercises real go test/vet.
                handle.write(f'echo "$@" >> "{self.events_file}"\n')
                handle.write("exit 0\n")
                os.chmod(path, 0o755)
                return
            if name in ("git", "docker"):
                # Only the shard runner and go command are on the recorded
                # matrix; git and docker calls are observed, not logged.
                handle.write("exit 0\n")
                if name == "git" and changed_paths is not None:
                    for entry in changed_paths:
                        handle.write(f'printf "%s\\0" "{entry}"\n')
                    handle.write("exit 0\n")
                else:
                    handle.write("exit 0\n")
                os.chmod(path, 0o755)
                return
            handle.write(f'SHARD_LOG="{self.events_file}"\n')
            handle.write('echo "$@" >> "$SHARD_LOG"\n')
            if name == "git":
                for entry in changed_paths:
                    handle.write(f'printf "%s\\0" "{entry}"\n')
                handle.write("exit 0\n")
            else:
                handle.write("exit 0\n")
        os.chmod(path, 0o755)

    def _patch(self, selected):
        with open(SHARD_SCRIPT, "w") as handle:
            handle.write("#!/usr/bin/env python3\n")
            handle.write("import sys\n")
            handle.write('args = sys.argv[1:]\n')
            handle.write('mode = args[args.index("--mode") + 1] if "--mode" in args else ""\n')
            handle.write(f'open("{self.events_file}", "a").write(mode + "\\n")\n')
            handle.write("import sys; sys.exit(0)\n")
        os.chmod(SHARD_SCRIPT, 0o755)
        with open(DRAFT_SCRIPT, "w") as handle:
            for entry in selected:
                handle.write(f'print("{entry}")\n')
        os.chmod(DRAFT_SCRIPT, 0o755)

    def _restore(self):
        SHARD_SCRIPT.write_text(SHARD_BACKUP)
        DRAFT_SCRIPT.write_text(DRAFT_BACKUP)

    def clear(self):
        open(self.events_file, "w").close()

    def recorded(self):
        with open(self.events_file) as handle:
            return [line.split() for line in handle.read().splitlines() if line.strip()]

    def run(self, scope, selected, mode="affected"):
        self._patch(selected)
        try:
            env = dict(os.environ, PATH=self._path)
            if mode == "changed-paths":
                # The changed-paths route reads CHANGED_PATHS directly and
                # skips the git diff stub.
                env["CHANGED_PATHS"] = "internal/leaf/leaf.go\n"
            result = subprocess.run(
                ["bash", str(ROOT / "scripts" / "pr-unit-database.sh"),
                 mode, "0" * 40, scope],
                cwd=str(ROOT), env=env,
                check=False, capture_output=True, text=True,
            )
        finally:
            self._restore()
        return result.returncode


class PRUnitDatabaseShardCoverageTests(unittest.TestCase):
    def setUp(self):
        self.recorder = ShardCommandRecorder(["internal/leaf/leaf.go"])
        self.recorder.clear()

    def tearDown(self):
        if "ORIG_PATH" not in os.environ:
            os.environ["ORIG_PATH"] = os.environ.get("PATH", "")
        os.environ["PATH"] = os.environ["ORIG_PATH"]
        shutil.rmtree(self.recorder.dir, ignore_errors=True)

    def shard_names(self):
        # The go stub logs "$@" without the program name ("test ..." /
        # "vet ..."); the shard stub logs the shard name. Keep only the
        # shard names.
        return [c[0] for c in self.recorder.recorded()
                if c and c[0] not in ("go", "test", "vet")]

    def go_commands(self):
        # The go stub logs "$@" without the program name, so a vet line is
        # ["vet", "./cmd/baha"] and a test line is ["test", ...].
        return [c[1:] for c in self.recorder.recorded()
                if c and c[0] in ("test", "vet")]

    def vetted(self):
        return [c[2:] for c in self.recorder.recorded()
                if c and c[0] == "go" and c[1] == "vet"]

    def pkgtests(self):
        return [c[2:] for c in self.recorder.recorded()
                if c and c[0] == "go" and c[1] == "test"]

    def test_affected_cli_only_none_runs_four_fail_closed_shards(self):
        rc = self.recorder.run("none", ["./cmd/baha"])
        self.assertEqual(0, rc)
        # The shard runner is replaced by a recording stub; the recorded
        # entries are the shard names it was invoked with.
        self.assertEqual(
            ["cli-0", "cli-1", "cli-2", "cli-3"],
            self.shard_names(),
        )
        # No empty unsharded go test run is emitted for a CLI-only selection.
        self.assertFalse(
            any(cmd[0] == "test" for cmd in self.go_commands()),
        )
        self.assertEqual([], self.go_commands())

    def test_affected_cli_only_changed_paths_runs_shards_and_vets_cli(self):
        rc = self.recorder.run("none", ["./cmd/baha"], mode="changed-paths")
        self.assertEqual(0, rc)
        self.assertEqual(["cli-0", "cli-1", "cli-2", "cli-3"], self.shard_names())
        self.assertTrue(
            any("./cmd/baha" in cmd for cmd in self.go_commands()),
        )

    def test_affected_cli_and_noncli_runs_shards_and_package_test(self):
        rc = self.recorder.run("none", ["./cmd/baha", "./internal/exposure"])
        self.assertEqual(0, rc)
        self.assertEqual(["cli-0", "cli-1", "cli-2", "cli-3"], self.shard_names())
        self.assertTrue(
            any("./internal/exposure" in cmd for cmd in self.go_commands()),
        )
        # The non-CLI affected package is tested directly, not unsharded.
        self.assertTrue(
            any("-count=1" in cmd for cmd in self.go_commands()),
        )

    def test_affected_cli_only_scope_cli_skips_extra_shards(self):
        rc = self.recorder.run("cli", ["./cmd/baha"])
        self.assertEqual(0, rc)
        # The canonical parallel PR Go unit shards already cover CLI; this
        # route must not run the fail-closed shards a second time.
        self.assertEqual([], self.shard_names())
        self.assertEqual([], self.go_commands())

    def test_affected_no_selection_exits_zero(self):
        rc = self.recorder.run("none", [])
        self.assertEqual(0, rc)
        self.assertEqual([], self.shard_names())
        self.assertEqual([], self.go_commands())


if __name__ == "__main__":
    unittest.main()
