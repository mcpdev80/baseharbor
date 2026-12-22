"""Card 0429-026: targeted platform conformance lane selection and routing.

The tests prove four things:
1. Only conformance sources, the lane machinery (including the Go evidence
   validator directory) or the lane definition launch the Mac/Windows
   conformance jobs; unrelated PRs never launch the matrix.
2. The workflow wiring in ci.yml keeps the ten-minute cap, the targeted
   macos-15/windows runners and the fail-closed finalizer requirement.
3. The lane script rejects a foreign platform before running any test, so a
   Linux fixture cannot substitute for native Darwin/Windows evidence.
4. The trusted inline planner in ci.yml carries the same lane machinery
   selection as pr-platform-conformance-plan.py, so a validator-only change
   can never silently skip the conformance lane.
"""
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import textwrap
import unittest


SCRIPTS = Path(__file__).resolve().parent
WORKFLOW = SCRIPTS.parent / '.github' / 'workflows' / 'ci.yml'

spec = importlib.util.spec_from_file_location(
    'platform_conformance_plan', SCRIPTS / 'pr-platform-conformance-plan.py')
plan = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plan)


def changes(*paths):
    return [{'path': path, 'status': 'modified'} for path in paths]


class SelectionTests(unittest.TestCase):
    def test_conformance_sources_launch_both_targeted_lanes(self):
        selection = plan.select(changes(
            'internal/hostplatform/host.go',
            'internal/hostplatform/hostplatformtest/evidence.go'))
        self.assertTrue(selection['required'])
        self.assertEqual(['darwin', 'windows'], selection['lanes'])

    def test_lane_machinery_and_tests_launch_the_lanes(self):
        for path in ('scripts/pr-platform-conformance-lane.sh',
                     'scripts/pr-platform-conformance-plan.py',
                     'scripts/pr-conformance-validate/main.go',
                     'scripts/pr-conformance-validate/main_test.go',
                     'scripts/test_pr_platform_conformance_plan.py'):
            with self.subTest(path=path):
                selection = plan.select(changes(path))
                self.assertTrue(selection['required'], path)
                self.assertEqual(['darwin', 'windows'], selection['lanes'])

    def test_workflow_change_launches_the_lanes(self):
        self.assertTrue(plan.select(changes('.github/workflows/ci.yml'))['required'])

    def test_unrelated_changes_never_launch_the_matrix(self):
        for path in ('README.md', 'cmd/baha/main.go', 'docs/index.md',
                     'internal/hostresource/memory.go', 'scripts/ci-fast-check.sh',
                     'internal/hostplatformx/host.go'):
            with self.subTest(path=path):
                selection = plan.select(changes(path))
                self.assertFalse(selection['required'], path)
                self.assertEqual([], selection['lanes'])

    def test_empty_and_malformed_inputs(self):
        self.assertFalse(plan.select([])['required'])
        with self.assertRaises(ValueError):
            plan.select({'changes': []})
        # Rows without a usable path are ignored, not guessed.
        self.assertFalse(plan.select([{}, None, {'old_path': ''}])['required'])

    def test_selection_is_exact_and_objective(self):
        selection = plan.select(changes(
            'docs/releases/v0.4.29.demo-ref',
            'internal/hostplatform/capability.go',
            'internal/hostplatform/ownership.go'))
        self.assertTrue(selection['required'])
        self.assertEqual(
            ['internal/hostplatform/capability.go', 'internal/hostplatform/ownership.go'],
            selection['reasons'])

    def test_cli_reads_the_verified_diff(self):
        with tempfile.TemporaryDirectory() as tmp:
            diff = Path(tmp) / 'pr-diff.json'
            diff.write_text(json.dumps({'changes': changes('internal/hostplatform/fake.go')}))
            result = subprocess.run(
                ['python3', str(SCRIPTS / 'pr-platform-conformance-plan.py'), '--diff', str(diff)],
                capture_output=True, text=True, check=True)
            self.assertTrue(json.loads(result.stdout)['required'])


class InlinePlannerTests(unittest.TestCase):
    """The trusted inline planner in ci.yml must carry the same lane machinery.

    The pr_plan workflow inlines the selection logic so the trusted planner
    job never executes the candidate's copy of pr-platform-conformance-plan.py.
    Fixing only the module would therefore reopen the same selection gap; these
    tests extract the inline planner and run it against synthetic diffs.
    """

    def setUp(self):
        workflow = WORKFLOW.read_text()
        match = re.search(
            r"id: platform_conformance\n.*?<<'PYTHON'[^\n]*\n(.*?)\n[ \t]*PYTHON\n",
            workflow, re.S)
        self.assertIsNotNone(match, 'ci.yml must inline the lane selection planner')
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.script = Path(self.temp.name) / 'inline-planner.py'
        self.script.write_text(textwrap.dedent(match.group(1)))

    def run_planner(self, document):
        diff = Path(self.temp.name) / 'pr-diff.json'
        diff.write_text(document)
        result = subprocess.run(['python3', str(self.script), str(diff)],
                                capture_output=True, text=True, check=True)
        return json.loads(result.stdout)

    def test_validator_change_launches_the_lanes(self):
        for path in ('scripts/pr-conformance-validate/main.go',
                     'scripts/pr-conformance-validate/main_test.go'):
            with self.subTest(path=path):
                selection = self.run_planner(json.dumps({'changes': changes(path)}))
                self.assertTrue(selection['required'], path)
                self.assertEqual(['darwin', 'windows'], selection['lanes'])
                self.assertIn(path, selection['reasons'])

    def test_conformance_sources_still_launch_and_unrelated_paths_never_do(self):
        self.assertTrue(self.run_planner(
            json.dumps({'changes': changes('internal/hostplatform/host.go')}))['required'])
        unrelated = self.run_planner(
            json.dumps({'changes': changes('README.md', 'cmd/baha/main.go')}))
        self.assertFalse(unrelated['required'])
        self.assertEqual([], unrelated['lanes'])

    def test_broken_diff_fails_closed(self):
        selection = self.run_planner('{not json')
        self.assertTrue(selection['required'])
        self.assertEqual(['darwin', 'windows'], selection['lanes'])
        self.assertTrue(any(reason.startswith('diff_error:') for reason in selection['reasons']))

        selection = self.run_planner(json.dumps({'changes': {'not': 'a list'}}))
        self.assertTrue(selection['required'])
        self.assertIn('invalid_changes_list', selection['reasons'])


class LaneScriptFailClosedTests(unittest.TestCase):
    """The lane must refuse a foreign platform before running any test."""

    def setUp(self):
        if shutil.which('go') is None:
            self.skipTest('the Go toolchain is required for the lane rejection check')

    def test_foreign_platform_is_rejected_before_tests_run(self):
        script = SCRIPTS / 'pr-platform-conformance-lane.sh'
        local_goos = subprocess.run(['go', 'env', 'GOOS'], capture_output=True,
                                    text=True, check=True).stdout.strip()
        for lane in ('darwin', 'windows'):
            if lane == local_goos:
                continue
            with tempfile.TemporaryDirectory() as tmp:
                result = subprocess.run(
                    ['bash', str(script), '--expected-goos', lane],
                    capture_output=True, text=True, check=False,
                    env={**os.environ, 'RUNNER_TEMP': tmp})
                self.assertNotEqual(0, result.returncode, lane)
                self.assertIn('REJECT', result.stderr)
                # No evidence may be produced for a foreign platform.
                self.assertFalse((Path(tmp) / 'platform-conformance-evidence.json').exists())

    def test_missing_or_invalid_arguments_fail_closed(self):
        script = SCRIPTS / 'pr-platform-conformance-lane.sh'
        for args in ([], ['--expected-goos'], ['--expected-goos', 'plan9'], ['--oops']):
            with self.subTest(args=args):
                result = subprocess.run(['bash', str(script)] + args,
                                        capture_output=True, text=True, check=False)
                self.assertNotEqual(0, result.returncode)


class WorkflowRoutingTests(unittest.TestCase):
    def setUp(self):
        self.workflow = WORKFLOW.read_text()

    def test_lane_job_is_targeted_with_ten_minute_cap(self):
        job = re.search(r'^  pr_platform_conformance:.*?(?=^  [a-z_]+:)', self.workflow, re.M | re.S)
        self.assertIsNotNone(job, 'the platform conformance lane job must exist in ci.yml')
        body = job.group(0)
        # The costly platform jobs carry the explicit ten-minute maximum.
        self.assertIn('timeout-minutes: 10', body)
        # Exactly the two targeted native lanes, no full runner matrix.
        self.assertIn('macos-15', body)
        self.assertIn('goos: darwin', body)
        self.assertIn('goos: windows', body)
        self.assertEqual(1, body.count('include:'))
        # Scoped selection: the lane launches only on a verified requirement.
        self.assertIn("needs.pr_plan.outputs.platform_conformance_changed == 'true'", body)
        self.assertIn('github.event.pull_request.draft == false', body)
        self.assertIn('pr-platform-conformance-lane.sh', body)

    def test_plan_job_selects_from_the_verified_diff(self):
        step = re.search(r'id: platform_conformance.*?(?=\n      - name:)', self.workflow, re.S)
        self.assertIsNotNone(step, 'pr_plan must select the platform conformance lane')
        body = step.group(0)
        self.assertIn('pr-platform-conformance-plan.py', body)
        self.assertIn('pr-diff.json', body)
        self.assertIn('platform_conformance_changed=', body)

    def test_every_referenced_pr_plan_output_is_declared(self):
        # actionlint rejects undeclared job outputs; the lane selection output
        # must stay declared in pr_plan's outputs block.
        outputs = re.search(r'^  pr_plan:.*?\n    outputs:\n(.*?)\n    steps:', self.workflow, re.M | re.S)
        self.assertIsNotNone(outputs)
        declared = set(re.findall(r'^      ([a-z_]+):', outputs.group(1), re.M))
        referenced = set(re.findall(r'needs\.pr_plan\.outputs\.([a-z_]+)', self.workflow))
        self.assertIn('platform_conformance_changed', declared)
        self.assertEqual(set(), referenced - declared,
                         'undeclared pr_plan outputs referenced in ci.yml')

    def test_finalizer_requires_lane_evidence_fail_closed(self):
        final = re.search(r'^  pr_selected_final:.*?(?=^  [a-z_]+:|\Z)', self.workflow, re.M | re.S)
        self.assertIsNotNone(final)
        body = final.group(0)
        self.assertIn('pr_platform_conformance', body.split('if:')[0],
                      'the finalizer must depend on the conformance lane')
        step = re.search(r'name: Require targeted platform conformance evidence.*?(?=\n      - name:|\Z)',
                         body, re.S)
        self.assertIsNotNone(step, 'the finalizer must fail closed on the lane result')
        self.assertIn('CONFORMANCE_REQUIRED', step.group(0))
        self.assertIn('CONFORMANCE_RESULT', step.group(0))
        self.assertIn('true) test "$CONFORMANCE_RESULT" = success', step.group(0))
        self.assertIn('false) test "$CONFORMANCE_RESULT" = skipped', step.group(0))
        self.assertIn('*)', step.group(0))


if __name__ == '__main__':
    unittest.main()