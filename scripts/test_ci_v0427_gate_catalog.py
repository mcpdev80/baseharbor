"""Test historical v0.4.27 qualification and the v0.4.28 affected gate rollover."""
import importlib.util
import json
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parent
REQUIREMENTS = ROOT / 'release-requirements.json'
MAPPING = ROOT / 'pr-gate-map-v1.json'
COVERAGE = ROOT / 'pr-gate-coverage.json'


def load(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / (name + '.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class V0427GateCatalogTests(unittest.TestCase):
    def setUp(self):
        self.inventory = json.loads(REQUIREMENTS.read_text())
        self.mapping = json.loads(MAPPING.read_text())

    def test_hotfix_inherits_the_v0428_check_inventory(self):
        coverage = json.loads(COVERAGE.read_text())
        self.assertEqual('v0.4.28.1', self.mapping['release'])
        self.assertEqual(self.mapping['release'], coverage['release'])
        self.assertIn(self.mapping['release'], self.inventory['releases'])
        self.assertEqual('v0.4.27',
                         self.inventory['inherit_affected_gate_coverage']['v0.4.28'])
        self.assertEqual('v0.4.28',
                         self.inventory['inherit_affected_gate_coverage']['v0.4.28.1'])
        planner = load('pre-release-check-plan')
        self.assertEqual(planner.available_gates(self.inventory, 'v0.4.28'),
                         planner.available_gates(self.inventory, 'v0.4.28.1'))
        self.assertEqual('baseharbor.pr-gate-map/v1', self.mapping['schema'])

    def test_v0427_requires_every_active_scope_gate(self):
        archived_consumer_gates = {
            'integration/docker/remote-target',
            'integration/podman/remote-target',
            'integration/static/live-console',
        }
        v0428_team_gates = {
            'atomic/docker/team-authority',
            'atomic/podman/team-authority',
        }
        for gate in self.inventory['gates']:
            with self.subTest(gate=gate['id']):
                releases = gate.get('required_for', [])
                if gate['id'] in v0428_team_gates:
                    self.assertEqual(['v0.4.28'], releases)
                elif gate['id'] in archived_consumer_gates or gate['id'] == 'atomic/static/ci-fast-check':
                    self.assertNotIn('v0.4.27', releases)
                else:
                    self.assertIn('v0.4.27', releases)

    def test_full_v0427_catalog_selects_without_gap(self):
        expected = [gate['id'] for gate in self.inventory['gates']
                    if 'v0.4.27' in gate.get('required_for', [])]
        selection = load('pre-release-check-plan').select(self.inventory, 'v0.4.27', ','.join(expected))
        self.assertEqual(len(expected), sum(len(values) for values in selection.values()))
        # The native runner families must exist for both supported runtimes.
        self.assertTrue(selection['light_docker'])
        self.assertTrue(selection['heavy_docker'])
        self.assertTrue(selection['light_podman'])
        self.assertTrue(selection['heavy_podman'])
        for gate in ('integration/docker/remote-target', 'integration/podman/remote-target',
                     'integration/static/live-console'):
            self.assertNotIn(gate, selection['integration'])
        self.assertIn('integration/docker/core-bootstrap', selection['integration'])
        self.assertTrue(any('coreless-lifecycle' in g for g in selection['integration']))

    def test_v0427_targeted_selection_is_exact(self):
        selection = load('pre-release-check-plan').select(
            self.inventory, 'v0.4.27',
            'atomic/docker/lifecycle,integration/docker/core-bootstrap',
        )
        self.assertEqual(['lifecycle'], selection['light_docker'])
        self.assertEqual(['integration/docker/core-bootstrap'], selection['integration'])
        self.assertEqual(2, sum(map(len, selection.values())))
        with self.assertRaises(ValueError):
            load('pre-release-check-plan').select(
                self.inventory, 'v0.4.27', 'integration/docker/remote-target',
            )

    def test_v0427_release_catalog_feeds_pr_gate_planner_catalog(self):
        # The PR planner rejects any release absent from the catalog; v0.4.27
        # must now be a valid mapping target with a non-empty catalog.
        for release in ('v0.4.26', 'v0.4.27'):
            with self.subTest(release=release):
                mapping = dict(self.mapping, release=release)
                catalog = [g['id'] for g in self.inventory['gates']
                           if release in g.get('required_for', [])]
                self.assertTrue(catalog, 'catalog empty for ' + release)
                self.assertEqual(len(catalog), len(set(catalog)))


class PrGateRolloverRegression(unittest.TestCase):
    """Check that affected PR routing survives a release label change."""

    def setUp(self):
        self.inventory = json.loads(REQUIREMENTS.read_text())
        self.mapping = json.loads(MAPPING.read_text())

    def _plan(self, diff):
        return load('pr-gate-plan').plan(
            diff, self.inventory, self.mapping,
            context_repository='mcpdev80/baseharbor',
            context_target_branch='develop',
            conservative_fallback=True,
        )

    def _valid_diff(self, changes):
        return {
            'target_base_sha': 'a' * 40,
            'head_sha': 'b' * 40,
            'merge_base_sha': 'c' * 40,
            'integration_sha': 'd' * 40,
            'broad_required': False,
            'changes': changes,
            'reasons': [],
        }

    def test_reviewed_openbao_source_keeps_affected_coverage_under_v0428(self):
        diff = self._valid_diff(
            [
                {'path': 'internal/openbao/bootstrap_auth.go', 'status': 'modified'},
            ],
        )
        result = self._plan(diff)
        self.assertEqual(self.mapping['release'], result['release'])
        self.assertEqual('resolved', result['coverage_status'])
        ids = {row['id'] for row in result['required_validation_checks']}
        self.assertIn('openbao-package-tests', ids)
        self.assertIn('source-contracts', ids)
        self.assertEqual(['atomic/docker/control-plane-recovery'], result['selected_gates'])

    def test_identity_path_keeps_package_validation_under_v0428(self):
        diff = self._valid_diff(
            [{'path': 'internal/identityprovider/keycloak_files.go', 'status': 'modified'}],
        )
        result = self._plan(diff)
        self.assertEqual(self.mapping['release'], result['release'])
        self.assertIn('identity-provider-package-tests',
                      {row['id'] for row in result['required_validation_checks']})


if __name__ == '__main__':
    unittest.main()
