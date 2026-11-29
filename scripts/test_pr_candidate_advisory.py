"""Candidate-only PR gates execute as blocking checks on the same PR.

Selection, executor mapping, output contract and fail-closed behaviour for the
additive candidate-gate contract. A gate first introduced by the PR has no
base-registry entry; it is bootstrapped by a candidate manifest entry with
``{id, runtime, checks}``. Each check is a bounded, typed Go/Python test target
or a concrete workflow-job ID; the dispatcher never evaluates candidate shell
text.
"""
import copy
import importlib.util
import json
import os
import subprocess
import tempfile
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parent  # scripts/ directory
REPO_ROOT = ROOT.parent  # repository root
dispatch_spec = importlib.util.spec_from_file_location(
    'dispatch', ROOT / 'pr-candidate-gate-dispatch.py')
dispatch = importlib.util.module_from_spec(dispatch_spec)
dispatch_spec.loader.exec_module(dispatch)

advisory_spec = importlib.util.spec_from_file_location(
    'advisory', ROOT / 'pr-candidate-advisory.py')
advisory = importlib.util.module_from_spec(advisory_spec)
advisory_spec.loader.exec_module(advisory)


def base_manifest(gates=None, executed_ids=None):
    return {
        'schema': 'baseharbor.candidate-gate-checks/v1',
        'version': 1,
        'gates': gates or [],
        'de_duplicate_ids': executed_ids or [],
    }


def candidate_manifest(gates=None, de_duplicate_ids=None):
    return {
        'schema': 'baseharbor.candidate-gate-checks/v1',
        'version': 1,
        'gates': gates or [],
        'de_duplicate_ids': de_duplicate_ids or [],
    }


class CandidateGateSelectionTests(unittest.TestCase):
    def test_candidate_gate_absent_from_base_registry_is_executed(self):
        # A gate first introduced by the PR has no base-registry entry by
        # definition; the manifest bootstraps it with {id, runtime, checks}.
        base = base_manifest()
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-advisory-gates',
            'runtime': 'python_unittest',
            'checks': [{
                'kind': 'python_unittest',
                'target': 'scripts/test_pr_candidate_advisory.py',
                'name': 'scripts/test_pr_candidate_advisory.py',
                'type': 'package',
            }],
        }])
        gates = dispatch.build_candidate_gates(candidate, base, repository=ROOT)
        self.assertTrue(gates)
        self.assertEqual(['ci-candidate-advisory-gates'], [g['id'] for g in gates])
        self.assertEqual(['python_unittest'], [g['runtime'] for g in gates])

    def test_base_registered_gate_is_excluded_from_candidate_set(self):
        base = base_manifest(gates=[{
            'id': 'ci-trusted-base-gates',
            'runtime': 'python_unittest',
            'checks': [{
                'kind': 'python_unittest',
                'target': 'scripts/test_pr_required_final.py',
                'name': 'test_pr_required_final',
                'type': 'module',
            }],
        }])
        candidate = candidate_manifest(gates=[
            {'id': 'ci-trusted-base-gates', 'runtime': 'python_unittest',
             'checks': [{'kind': 'python_unittest', 'target': 'scripts/test_pr_required_final.py',
                         'name': 'test_pr_required_final', 'type': 'module'}]},
            {'id': 'ci-candidate-only-gates', 'runtime': 'workflow_job',
             'checks': [{'kind': 'workflow_job', 'target': 'pr_candidate_runtime',
                         'name': 'pr_candidate_runtime', 'type': 'job'}]},
        ])
        gates = dispatch.build_candidate_gates(candidate, base, repository=ROOT)
        self.assertEqual(['ci-candidate-only-gates'], [g['id'] for g in gates])


class ExecutorMappingTests(unittest.TestCase):
    def test_python_unittest_check_is_typed_and_mapped(self):
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-advisory-gates',
            'runtime': 'python_unittest',
            'checks': [{
                'kind': 'python_unittest',
                'target': 'scripts/test_pr_candidate_advisory.py',
                'name': 'scripts/test_pr_candidate_advisory.py',
                'type': 'package',
            }],
        }])
        gates = dispatch.build_candidate_gates(candidate, base_manifest(), repository=ROOT)
        check = gates[0]['checks'][0]
        self.assertEqual('python_unittest', check['kind'])
        self.assertTrue(check['target'].endswith('.py'))
        self.assertIn('kind', check)

    def test_workflow_job_check_is_concrete_and_bounded(self):
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-runtime-gate',
            'runtime': 'workflow_job',
            'checks': [{
                'kind': 'workflow_job',
                'target': 'pr_candidate_runtime_smoke',
                'name': 'pr_candidate_runtime_smoke',
                'type': 'job',
            }],
        }])
        gates = dispatch.build_candidate_gates(candidate, base_manifest(), repository=ROOT)
        check = gates[0]['checks'][0]
        self.assertEqual('workflow_job', check['kind'])
        self.assertEqual('pr_candidate_runtime_smoke', check['target'])

    def test_go_test_check_is_bounded_to_a_package(self):
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-go-gate',
            'runtime': 'go_test',
            'checks': [{
                'kind': 'go_test',
                'target': './internal/coreinstallation',
                'name': 'ci-candidate-go-gate',
                'type': 'package',
            }],
        }])
        gates = dispatch.build_candidate_gates(candidate, base_manifest(), repository=REPO_ROOT)
        check = gates[0]['checks'][0]
        self.assertEqual('go_test', check['kind'])
        self.assertTrue(check['target'].startswith('./'))


class OutputContractTests(unittest.TestCase):
    def test_required_and_include_reflect_nonempty_candidate_set(self):
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-advisory-gates',
            'runtime': 'python_unittest',
            'checks': [{
                'kind': 'python_unittest',
                'target': 'scripts/test_pr_candidate_advisory.py',
                'name': 'scripts/test_pr_candidate_advisory.py',
                'type': 'package',
            }],
        }])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'candidate.json'
            path.write_text(json.dumps(candidate))
            code, output = dispatch.dispatch([
                '--candidate-manifest', str(path),
                '--repository', str(ROOT)])
            self.assertEqual(0, code)
            self.assertTrue(output['candidate_gate_required'])
            self.assertEqual(['ci-candidate-advisory-gates'],
                             [g['id'] for g in output['candidate_gates']])
            self.assertEqual(1, len(output['required_checks']))

    def test_empty_candidate_set_is_not_required(self):
        candidate = candidate_manifest()
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'candidate.json'
            path.write_text(json.dumps(candidate))
            code, output = dispatch.dispatch([
                '--candidate-manifest', str(path),
                '--repository', str(ROOT)])
            self.assertEqual(0, code)
            self.assertFalse(output['candidate_gate_required'])
            self.assertEqual([], output['candidate_gates'])


class FailClosedTests(unittest.TestCase):
    def test_unsupported_runtime_fails_closed(self):
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-shell-gate',
            'runtime': 'shell',
            'checks': [],
        }])
        with self.assertRaises(ValueError):
            dispatch.build_candidate_gates(candidate, base_manifest(), repository=ROOT)

    def test_empty_check_list_fails_closed(self):
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-empty-gate',
            'runtime': 'python_unittest',
            'checks': [],
        }])
        with self.assertRaises(ValueError):
            dispatch.build_candidate_gates(candidate, base_manifest(), repository=ROOT)

    def test_missing_manifest_fails_closed_when_required(self):
        with self.assertRaises(ValueError):
            dispatch.load_manifest(None, required=True)

    def test_manifest_with_invalid_check_kind_fails_closed(self):
        candidate = candidate_manifest(gates=[{
            'id': 'ci-candidate-bad-kind-gate',
            'runtime': 'python_unittest',
            'checks': [{
                'kind': 'shell_run',
                'target': 'echo hello',
                'name': 'ci-candidate-bad-kind-gate',
                'type': 'command',
            }],
        }])
        with self.assertRaises(ValueError):
            dispatch.build_candidate_gates(candidate, base_manifest(), repository=ROOT)


class FinalGateContractTests(unittest.TestCase):
    def test_base_only_plan_needs_no_candidate_gate_job(self):
        base = base_manifest()
        candidate = candidate_manifest()
        with tempfile.TemporaryDirectory() as directory:
            base_path = Path(directory) / 'base.json'
            candidate_path = Path(directory) / 'candidate.json'
            base_path.write_text(json.dumps(base))
            candidate_path.write_text(json.dumps(candidate))
            gates = dispatch.build_candidate_gates(
                json.loads(candidate_path.read_text()),
                json.loads(base_path.read_text()), repository=ROOT)
            self.assertEqual([], gates)

    def test_missing_manifest_at_runtime_blocks(self):
        # With a trusted base manifest required by env but absent, the
        # dispatcher fails closed at bootstrap.
        with self.assertRaises(ValueError):
            dispatch.load_manifest(None, required=True)


class AdvisoryContractTests(unittest.TestCase):
    def test_advisory_exposes_added_checks_and_execute(self):
        self.assertTrue(hasattr(advisory, 'added_checks'))
        self.assertTrue(hasattr(advisory, 'execute_checks'))

    def test_added_checks_reports_new_candidate_ids(self):
        base = {'schema': 'baseharbor.pr-gate-plan/v1',
                'required_validation_checks': [{'id': 'trusted-base'}]}
        candidate = {'schema': 'baseharbor.pr-gate-plan/v1',
                     'required_validation_checks': [
                         {'id': 'trusted-base'}, {'id': 'candidate-only'}]}
        self.assertEqual(['candidate-only'],
                         [row['id'] for row in advisory.added_checks(base, candidate)])


if __name__ == '__main__':
    unittest.main()
