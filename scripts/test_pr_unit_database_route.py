"""PR Go-unit validation provisions its own DB without affecting other checks."""
from pathlib import Path
import os
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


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
            "BASEHARBOR_TEST_DATABASE_URL=", "python3 scripts/pr-go-unit-shard.py --mode package-evidence -- ./... -count=1",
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

    It runs the real pr-unit-database.sh from a scratch working directory
    whose scripts/ folder holds recording stubs for the shard runner and the
    draft package selection, stubs git to return a fixed changed-path list
    and stubs docker to skip the ephemeral Postgres fixture. No tracked
    repository file is ever modified, so an interrupted run cannot leave
    stubs behind. The real go toolchain stays untouched so the recorded
    command matrix reflects production use.
    """

    def __init__(self, changed_paths):
        self.dir = tempfile.mkdtemp()
        self.events_file = os.path.join(self.dir, "events.log")
        open(self.events_file, "w").close()
        # Save the pre-mutation environment before touching PATH so
        # teardown always restores the exact original values.
        self._saved_orig_path = os.environ.get("ORIG_PATH")
        self._saved_path = os.environ.get("PATH", "")
        original_path = (self._saved_orig_path if self._saved_orig_path is not None
                         else self._saved_path)
        os.environ["ORIG_PATH"] = original_path
        self._path = self.dir + os.pathsep + original_path
        os.environ["PATH"] = self._path
        self._install("git", changed_paths)
        self._install("docker")
        self._install("go")

    def _install(self, name, changed_paths=None):
        path = os.path.join(self.dir, name)
        with open(path, "w") as handle:
            handle.write("#!/bin/bash\n")
            if name == "go":
                # Record go invocations but never run the toolchain; the
                # mixed selection otherwise exercises real go test/vet.
                # The program name is logged so callers can tell the go
                # lines apart from the shard-stub lines.
                handle.write(f'echo "go $@" >> "{self.events_file}"\n')
                # The existing all/owner route performs one exact mandatory
                # owner JSON check after the full Go command. Stub only that
                # existing output so route tests can verify both invocations.
                handle.write('if [[ " $* " == *" -run "* ]]; then\n')
                for required in ("TestFirstOwnerWizardDefaultCustomAndCancel", "TestOwnerContextRequiresVerifiedAuthorizedScope",
                                 "TestBootstrapInitialOperatorTenantIntegration", "TestManagedOperatorCanonicalBaseURL"):
                    handle.write("printf '%s\\n' '" + '{"Action":"pass","Test":"' + required + '"}' + "'\n")
                handle.write("fi\n")
                handle.write("exit 0\n")
            elif name == "docker":
                # Docker is stubbed to skip the ephemeral Postgres fixture;
                # its calls are observed, not logged.
                handle.write("exit 0\n")
            elif name == "git":
                # Emit the fixed changed-path list NUL-separated, exactly
                # like the 'git diff -z' output the script consumes.
                for entry in changed_paths:
                    handle.write(f'printf "%s\\0" "{entry}"\n')
            else:
                raise ValueError(f"unsupported stub: {name}")
        os.chmod(path, 0o755)

    def _write_stubs(self, selected):
        # The shard runner and the draft package selection are replaced
        # inside the scratch working directory only.
        scripts_dir = os.path.join(self.dir, "scripts")
        os.makedirs(scripts_dir, exist_ok=True)
        with open(os.path.join(scripts_dir, "pr-go-unit-shard.py"), "w") as handle:
            handle.write("#!/usr/bin/env python3\n")
            handle.write("import sys\n")
            handle.write('args = sys.argv[1:]\n')
            handle.write('mode = args[args.index("--mode") + 1] if "--mode" in args else ""\n')
            handle.write('import subprocess\n')
            handle.write('if mode == "package-evidence":\n')
            handle.write('    sys.exit(subprocess.call(["go", "test", "-json", *args[args.index("--")+1:]]))\n')
            handle.write(f'open("{self.events_file}", "a").write(mode + "\\n")\n')
            handle.write("import sys; sys.exit(0)\n")
        with open(os.path.join(scripts_dir, "pr-draft-go-packages.py"), "w") as handle:
            for entry in selected:
                handle.write(f'print("{entry}")\n')

    def clear(self):
        open(self.events_file, "w").close()

    def recorded(self):
        with open(self.events_file) as handle:
            return [line.split() for line in handle.read().splitlines() if line.strip()]

    def run(self, scope, selected, mode="affected",
            changed_paths='["internal/leaf/leaf.go"]'):
        self._write_stubs(selected)
        env = dict(os.environ, PATH=self._path)
        if mode == "changed-paths":
            # The changed-paths route reads CHANGED_PATHS directly and
            # skips the git diff stub; production passes a JSON array.
            env["CHANGED_PATHS"] = changed_paths
        result = subprocess.run(
            ["bash", str(ROOT / "scripts" / "pr-unit-database.sh"),
             mode, "0" * 40, scope],
            cwd=self.dir, env=env,
            check=False, capture_output=True, text=True,
        )
        return result.returncode


class PRUnitDatabaseShardCoverageTests(unittest.TestCase):
    def setUp(self):
        self.recorder = ShardCommandRecorder(["internal/leaf/leaf.go"])
        self.recorder.clear()

    def tearDown(self):
        if self.recorder._saved_orig_path is None:
            os.environ.pop("ORIG_PATH", None)
        else:
            os.environ["ORIG_PATH"] = self.recorder._saved_orig_path
        os.environ["PATH"] = self.recorder._saved_path
        shutil.rmtree(self.recorder.dir, ignore_errors=True)

    def shard_names(self):
        # The go stub logs "go ..." while the shard stub logs the shard
        # name it was invoked with. Keep only the shard names.
        return [c[0] for c in self.recorder.recorded() if c and c[0] != "go"]

    def go_commands(self):
        # The go stub logs "go $@", so a vet line is ["go", "vet", ...]
        # and a test line is ["go", "test", ...].
        return [c[1:] for c in self.recorder.recorded()
                if c and c[0] == "go" and c[1] in ("test", "vet")]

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
        self.assertIn(["./cmd/baha"], self.vetted())

    def test_affected_cli_and_noncli_runs_shards_and_package_test(self):
        rc = self.recorder.run("none", ["./cmd/baha", "./internal/exposure"])
        self.assertEqual(0, rc)
        self.assertEqual(["cli-0", "cli-1", "cli-2", "cli-3"], self.shard_names())
        self.assertTrue(
            any("./internal/exposure" in cmd for cmd in self.go_commands()),
        )
        # The non-CLI affected package is tested directly, not unsharded.
        self.assertEqual([["-json", "-p", "1", "./internal/exposure", "-count=1"]], self.pkgtests())

    def test_all_keeps_existing_full_and_mandatory_owner_invocations(self):
        rc = self.recorder.run("none", [], mode="all")
        self.assertEqual(0, rc)
        self.assertEqual([], self.shard_names())
        tests = self.pkgtests()
        self.assertEqual(2, len(tests))
        self.assertEqual(["-json", "./...", "-count=1"], tests[0])
        self.assertEqual(["-p", "1", "./cmd/baha", "./internal/onboardingwizard", "./internal/targetenrollment",
                          "./internal/database", "./internal/identityprovider"], tests[1][:7])
        self.assertIn("-run", tests[1])
        self.assertEqual(["-count=1", "-json"], tests[1][-2:])

    def test_changed_paths_keeps_package_parallelism_and_vet(self):
        rc = self.recorder.run("none", ["./internal/exposure", "./internal/logs"], mode="changed-paths")
        self.assertEqual(0, rc)
        self.assertEqual([["-json", "-p", "1", "./internal/exposure", "./internal/logs", "-count=1"]], self.pkgtests())
        self.assertEqual([["./internal/exposure", "./internal/logs"]], self.vetted())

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

    def test_changed_paths_route_fails_closed_on_invalid_json(self):
        # Production passes CHANGED_PATHS as a JSON array and jq must
        # actually consume it; a plaintext value is invalid JSON and the
        # route must fail closed instead of reading empty input.
        rc = self.recorder.run("none", ["./cmd/baha"], mode="changed-paths",
                               changed_paths="internal/leaf/leaf.go")
        self.assertNotEqual(0, rc)


if __name__ == "__main__":
    unittest.main()
