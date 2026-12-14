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

    def test_release_source_job_provisions_shells_and_keeps_test_and_vet(self):
        workflow = (ROOT / '.github/workflows/pre-release.yml').read_text()
        job = workflow.split('  source_tests:\n', 1)[1].split('  source_docs:\n', 1)[0]
        self.assertLess(job.index('sudo apt-get install -y zsh fish'),
                        job.index('bash scripts/pr-unit-database.sh changed-paths'))
        fixture = (ROOT / 'scripts/pr-unit-database.sh').read_text()
        release_case = fixture.split('  changed-paths)\n', 1)[1].split('    ;;', 1)[0]
        self.assertIn('go test -p 1 "${packages[@]}" -count=1 -timeout 15m', release_case)
        self.assertIn('go vet "${packages[@]}"', release_case)


if __name__ == "__main__":
    unittest.main()
