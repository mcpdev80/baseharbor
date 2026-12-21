"""PR Go-unit validation provisions its own DB without affecting other checks."""
from pathlib import Path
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
            "BASEHARBOR_TEST_DATABASE_URL=", "go test ./... -count=1",
            'python3 scripts/pr-go-unit-shard.py --mode "$mode"',
            "cli-0|cli-1|cli-2|cli-3|packages"
        ):
            self.assertIn(required, fixture)

    def test_affected_cli_package_routes_through_fail_closed_shards(self):
        # card 0429-018: the CLI package carries the whole regression
        # inventory; one unsharded go test process exceeded Go's default 10m
        # test timeout (600.029s panic in the PR Affected Go packages job).
        # The affected/changed-paths scope must detect ./cmd/baha, exclude it
        # from the plain go test list, and run it through the proven
        # fail-closed CLI shards instead.
        fixture = (ROOT / 'scripts/pr-unit-database.sh').read_text()
        self.assertIn("""      cli_affected=true
      cli_package="$item"
      continue""", fixture)
        self.assertIn("for shard in cli-0 cli-1 cli-2 cli-3; do", fixture)
        self.assertIn('python3 scripts/pr-go-unit-shard.py --mode "$shard"', fixture)
        # The shard loop runs only outside scope=cli, where the canonical PR
        # Go unit shard jobs already execute ./cmd/baha.
        self.assertIn('[[ "$cli_affected" == true && "$scope" != cli ]]', fixture)
        self.assertIn('[[ "$cli_affected" == true && "$scope" == cli ]]', fixture)
        # changed-paths keeps static analysis coverage for the CLI package.
        self.assertIn('go vet "$cli_package"', fixture)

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


if __name__ == "__main__":
    unittest.main()
