"""Normal release selection preserves every required check and rejects unknown ones."""
import importlib.util
import json
import shutil
import subprocess
import tempfile
from pathlib import Path
import unittest

ROOT = Path(__file__).parent
spec = importlib.util.spec_from_file_location('release_check_plan', ROOT / 'pre-release-check-plan.py')
plan = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plan)


class ReleaseCheckPlanTests(unittest.TestCase):
    def setUp(self):
        self.inventory = json.loads((ROOT / 'release-requirements.json').read_text())

    def test_missing_selection_is_not_a_full_run(self):
        with self.assertRaisesRegex(ValueError, 'explicit gate selection'):
            plan.select(self.inventory, 'v0.4.28')
        self.assertEqual(0, sum(map(len, plan.select(self.inventory, 'v0.4.28', 'none').values())))

    def test_release_docs_change_does_not_select_runtime(self):
        coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        impact = json.loads((ROOT / 'pre-release-runtime-impact.json').read_text())
        self.assertEqual([], plan.affected_gates(
            ['CHANGELOG.md', 'docs/releases/v0.4.28.md'], [], self.inventory,
            'v0.4.28', coverage, impact))

    def test_targeted_selection_runs_only_requested_checks(self):
        result = plan.select(self.inventory, 'v0.4.26', 'atomic/docker/lifecycle,integration/static/live-console')
        self.assertEqual(['lifecycle'], result['light_docker'])
        self.assertEqual(['integration/static/live-console'], result['integration'])
        self.assertEqual(2, sum(map(len, result.values())))

    def test_v0428_adds_only_fast_check_and_moves_no_other_gate(self):
        # card 0428-208 / #1746 (Owner authorization 2026-11-23): the ci-fast-check
        # requirement moves to v0.4.28. Card 0428-249 (Owner authorization
        # recorded in coordinator PROTOCOL, 2026-11-25) additionally marks the
        # fourteen atomic docker/podman lifecycle gates required for v0.4.28
        # only; nothing else gains the tag and no v0.4.27 entry changes.
        self.assertIn('v0.4.28', self.inventory['releases'])
        v0427 = {g['id'] for g in self.inventory['gates'] if 'v0.4.27' in g.get('required_for', [])}
        v0428 = {g['id'] for g in self.inventory['gates'] if 'v0.4.28' in g.get('required_for', [])}
        expected_atomic = set()
        for runtime in ('docker', 'podman'):
            for kind in ('guided', 'lifecycle', 'policy', 'connectivity', 'reconciliation', 'failure', 'full-destroy'):
                expected_atomic.add('atomic/%s/%s' % (runtime, kind))
        self.assertEqual(len(expected_atomic), 14)
        self.assertEqual(v0428, {'atomic/static/ci-fast-check', 'atomic/static/mcp'} | expected_atomic)
        self.assertTrue({'atomic/docker/failure'} & v0427)
        selected = plan.select(self.inventory, 'v0.4.28', 'atomic/static/ci-fast-check')
        self.assertEqual(['ci-fast-check'], selected['static'])
        self.assertEqual(1, sum(map(len, selected.values())))
        workflow = (ROOT.parent / '.github/workflows/pre-release-runtime-suite.yml').read_text()
        self.assertIn('ci-fast-check) bash scripts/ci-fast-check.sh ;;', workflow)

    def test_uncatalogued_static_gate_fails_with_id_and_fix(self):
        with tempfile.TemporaryDirectory() as directory:
            temp = Path(directory)
            shutil.copy(ROOT / 'pre-release-check-plan.py', temp)
            inventory = json.loads((ROOT / 'release-requirements.json').read_text())
            inventory['gates'].append({
                'id': 'atomic/static/test-uncatalogued',
                'required_for': ['v0.4.28'],
                'jobs': ['static_gates'],
            })
            (temp / 'release-requirements.json').write_text(json.dumps(inventory))
            result = subprocess.run(
                ['python3', str(temp / 'pre-release-check-plan.py'), '--tag', 'v0.4.28',
                 '--only-gates', 'atomic/static/test-uncatalogued'],
                text=True, capture_output=True, check=False,
            )
        self.assertNotEqual(0, result.returncode)
        self.assertIn('atomic/static/test-uncatalogued', result.stderr)
        self.assertIn('register each ID in STATIC and the pre-release-runtime-suite dispatch', result.stderr)

    def test_missing_duplicate_or_unknown_selection_cannot_pass(self):
        for request in ['unknown', 'atomic/docker/lifecycle,atomic/docker/lifecycle', ' atomic/docker/lifecycle', ',']:
            with self.subTest(request=request), self.assertRaises(ValueError):
                plan.select(self.inventory, 'v0.4.26', request)
        self.inventory['gates'].append({'id':'atomic/docker/new-unimplemented-check','required_for':['v0.4.26']})
        with self.assertRaisesRegex(ValueError, 'missing release-suite executor'):
            plan.select(self.inventory, 'v0.4.26', 'atomic/docker/new-unimplemented-check')


if __name__ == '__main__':
    unittest.main()
