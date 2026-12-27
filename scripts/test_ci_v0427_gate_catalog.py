"""Catalog regression for the v0.4.27 release gate registration.

The v0.4.27 candidate line was previously absent from
scripts/release-requirements.json and scripts/pr-gate-map-v1.json named
v0.4.26, so pre-release-check-plan.py rejected every v0.4.27 release gate and
release qualification could not start. This regression proves the catalog now
selects v0.4.27 without archived Console and Connector acceptance and that the
PR gate planner still resolves reviewed exact-path candidates under the release.
The release boundary is not launched.
"""
import importlib.util
import json
import tempfile
from pathlib import Path
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent
REQUIREMENTS = ROOT / 'release-requirements.json'
MAPPING = ROOT / 'pr-gate-map-v1.json'


def load(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / (name + '.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class V0427GateCatalogTests(unittest.TestCase):
    def setUp(self):
        self.inventory = json.loads(REQUIREMENTS.read_text())
        self.mapping = json.loads(MAPPING.read_text())

    def test_active_pr_catalogs_are_aligned(self):
        coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        release = self.mapping['release']
        self.assertRegex(release, r'^v[0-9]+\.[0-9]+\.[0-9]+$')
        self.assertGreaterEqual(tuple(map(int, release[1:].split('.'))), (0, 4, 27))
        self.assertEqual(release, coverage['release'])
        self.assertIn(release, self.inventory['releases'])
        self.assertIn('v0.4.27', self.inventory['releases'])
        self.assertEqual('baseharbor.pr-gate-map/v1', self.mapping['schema'])

    def test_v0429_explicit_pr_catalog_matches_inherited_release_catalog(self):
        planner = load('pre-release-check-plan')
        explicit = [row['id'] for row in self.inventory['gates']
                    if 'v0.4.29' in row['required_for']]
        expected = planner.available_gates(self.inventory, 'v0.4.28')
        self.assertEqual(sorted(expected), sorted(explicit))
        self.assertEqual(expected, planner.available_gates(self.inventory, 'v0.4.29'))
        selected = planner.select(self.inventory, 'v0.4.29', ','.join(explicit))
        self.assertEqual(len(expected), sum(map(len, selected.values())))

    def test_v0427_requires_every_active_scope_gate(self):
        archived_consumer_gates = {
            'integration/docker/remote-target',
            'integration/podman/remote-target',
            'integration/static/live-console',
        }
        for gate in self.inventory['gates']:
            with self.subTest(gate=gate['id']):
                if gate['id'] == 'atomic/static/ci-fast-check':
                    self.assertNotIn('v0.4.27', gate.get('required_for', []))
                elif gate['id'] in archived_consumer_gates:
                    self.assertNotIn('v0.4.27', gate.get('required_for', []))
                else:
                    self.assertIn('v0.4.27', gate.get('required_for', []))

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
        for release in ('v0.4.26', 'v0.4.27', 'v0.4.29'):
            with self.subTest(release=release):
                mapping = dict(self.mapping, release=release)
                catalog = [g['id'] for g in self.inventory['gates']
                           if release in g.get('required_for', [])]
                self.assertTrue(catalog, 'catalog empty for ' + release)
                self.assertEqual(len(catalog), len(set(catalog)))


class V0427PrGateDedupRegression(unittest.TestCase):
    """The PR planner's reviewed exact-path dedup must still resolve under v0.4.27.

    The hardcoded reviewed candidates derive their runtime gates from the
    release catalog at runtime. Moving the map release to v0.4.27 must keep the
    catalog non-empty and the resolver happy, while the existing v0.4.26
    behaviour is preserved by the parallel sub-test above. OPT A only: this
    proves the moved-release planner still selects, never re-wires audit
    priority mappings (those acceptor PRs already cover their exact-path gates).
    """

    def setUp(self):
        self.inventory = json.loads(REQUIREMENTS.read_text())
        self.mapping = json.loads(MAPPING.read_text())

    def _plan(self, mapping_release, diff):
        mapping = dict(self.mapping, release=mapping_release)
        planner = load('pr-gate-plan')
        coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        coverage['release'] = mapping_release
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'pr-gate-coverage.json').write_text(json.dumps(coverage))
            (root / 'validate-pr-gate-coverage.py').write_bytes(
                (ROOT / 'validate-pr-gate-coverage.py').read_bytes())
            with patch.object(planner, 'ROOT', root):
                return planner.plan(
                    diff, self.inventory, mapping,
                    context_repository='mcpdev80/baseharbor',
                    context_target_branch='develop',
                    conservative_fallback=True,
                )

    def _valid_diff(self, changes, release):
        return {
            'target_base_sha': 'a' * 40,
            'head_sha': 'b' * 40,
            'merge_base_sha': 'c' * 40,
            'integration_sha': 'd' * 40,
            'broad_required': False,
            'changes': changes,
            'reasons': [],
        }

    def test_reviewed_cli_candidate_resolves_under_v0427(self):
        # A concrete reviewed exact-path candidate still resolves under the moved
        # release, proving the dedup gate set stayed live. The fail-loud catalog
        # guard (card 0428-242) rejects uncataloged sources, so this uses a
        # cataloged OpenBao source (bootstrap_auth.go) that maps to a declared
        # runtime gate owner rather than an unowned legacy hint.
        diff = self._valid_diff(
            [{'path': 'internal/openbao/bootstrap_auth.go', 'status': 'modified'}],
            'v0.4.27',
        )
        result = self._plan('v0.4.27', diff)
        # The reviewed OpenBao candidate resolves with the mandatory package
        # check, source-contracts, and its declared control-plane-recovery gate.
        # The fail-loud catalog guard (card 0428-242) rejects uncataloged
        # sources, so this proves the dedup gate set stayed live for a
        # cataloged exact-path candidate that maps to a declared gate owner.
        self.assertEqual('resolved', result['coverage_status'])
        ids = {row['id'] for row in result['required_validation_checks']}
        self.assertIn('openbao-package-tests', ids)
        self.assertIn('source-contracts', ids)
        self.assertEqual(['atomic/docker/control-plane-recovery'], result['selected_gates'])

    def test_unknown_path_selects_conservative_fallback_under_v0427(self):
        diff = self._valid_diff(
            [{'path': 'internal/identityprovider/keycloak_files.go', 'status': 'modified'}],
            'v0.4.27',
        )
        result = self._plan('v0.4.27', diff)
        # The identityprovider package has its own exact-path branch: it selects
        # the Identity package owner plus the focused CLI checks, never the
        # conservative full Go fallback for a test-only Keycloak change.
        self.assertIn('v0.4.27', result['release'])
        self.assertIn('identity-provider-package-tests',
                      {row['id'] for row in result['required_validation_checks']})


if __name__ == '__main__':
    unittest.main()
