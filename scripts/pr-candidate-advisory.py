#!/usr/bin/env python3
"""Run candidate-added validation checks in addition to the trusted base plan."""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys


def _stage_deferred_gates(candidate_gates):
    """Return candidate-selected gates that the trusted stage boundary defers.

    A cross-repository static gate and the release-only gates are deferred by
    pr-stage-boundary in real PR execution: they keep their plan membership but
    are never reported as passed PR checks and are fulfilled by the trusted
    pre-release/develop acceptance executors instead. The candidate advisory
    must not demand an in-PR executable declaration for a gate that the trusted
    stage boundary records as deferred; doing so would fail a legitimate
    additive candidate whose only selected gate is such a deferred gate.

    This only ever removes the FIXED, non-forgeable deferrable gate identities
    declared by pr-stage-boundary. A candidate cannot invent a new deferrable
    gate, and the native minimum enforcement is independent of this set, so a
    candidate still cannot hide a required native obligation here.
    """
    if not isinstance(candidate_gates, list):
        return set()
    stage_helper = Path(__file__).with_name('pr-stage-boundary.py')
    spec = importlib.util.spec_from_file_location('pr_stage_boundary', stage_helper)
    stage = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(stage)
    deferrable = {stage.CROSS_REPO_STATIC} | set(stage.RELEASE_ONLY_GATES)
    return {gate for gate in candidate_gates if gate in deferrable}


def added_checks(base_plan, candidate_plan):
    """Return candidate validation rows absent or changed in the base plan."""
    if (not isinstance(base_plan, dict) or
            not isinstance(candidate_plan, dict) or
            candidate_plan.get('schema') != 'baseharbor.pr-gate-plan/v1'):
        raise ValueError('candidate and base plans must use the PR gate plan schema')
    rows = candidate_plan.get('required_validation_checks')
    base_rows = base_plan.get('required_validation_checks')
    if not isinstance(rows, list) or not isinstance(base_rows, list):
        raise ValueError('plan validation checks must be lists')
    if any(not isinstance(row, dict) or not isinstance(row.get('id'), str)
           for row in rows + base_rows):
        raise ValueError('plan validation checks must have string IDs')
    base = {row['id']: row for row in base_rows}
    return [row for row in rows
            if row['id'] not in base or base[row['id']].get('command') != row.get('command')]


def run(command, root, env):
    return subprocess.run(command, cwd=root, env=env, text=True,
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)


def execute_checks(checks, root, environment):
    results = []
    for row in checks:
        command = row.get('command')
        if not isinstance(command, str) or not command.strip():
            result = subprocess.CompletedProcess([], 2,
                                                 'candidate check has no executable command')
        else:
            result = run(['bash', '-euo', 'pipefail', '-c', command], root, environment)
        results.append({'id': row['id'], 'command': command,
                        'returncode': result.returncode, 'output': result.stdout})
    return results


def report(path, lines):
    text = '\n'.join(lines) + '\n'
    print(text, end='')
    if path:
        with path.open('a') as summary:
            summary.write('## Candidate-added checks\n\n')
            summary.write(text)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base-plan', type=Path, required=True)
    parser.add_argument('--diff', type=Path, required=True)
    parser.add_argument('--repository', type=Path, default=Path('.'))
    parser.add_argument('--summary', type=Path)
    parser.add_argument('--workflow-jobs', type=Path, required=True)
    args = parser.parse_args(argv)
    root = args.repository.resolve()
    try:
        base_plan = json.loads(args.base_plan.read_text())
        diff = json.loads(args.diff.read_text())
        if not isinstance(base_plan, dict) or not isinstance(diff, dict):
            raise ValueError('base plan and verified diff must be JSON objects')
        for field in ('target_base_sha', 'head_sha', 'integration_sha'):
            if base_plan.get(field) != diff.get(field):
                raise ValueError('candidate/base plan input mismatch for ' + field)
        environment = {name: value for name, value in os.environ.items()
                       if name not in {'GITHUB_OUTPUT', 'GITHUB_ENV', 'GITHUB_PATH',
                                       'GITHUB_STEP_SUMMARY', 'GITHUB_STATE', 'GH_TOKEN', 'GITHUB_TOKEN'}
                       and not name.startswith('ACTIONS_')}
        environment.pop('BASEHARBOR_ADVISORY_TRUSTED_PLAN', None)
        if base_plan.get('approved_native_minima_additions'):
            environment['BASEHARBOR_ADVISORY_TRUSTED_PLAN'] = str(args.base_plan.resolve())
        environment.update({
            'BASE_SHA': base_plan['target_base_sha'],
            'HEAD_SHA': base_plan['head_sha'],
            'INTEGRATION_SHA': base_plan['integration_sha'],
        })
        plan_command = [sys.executable, str(root / 'scripts/pr-gate-plan.py'),
                        '--diff', str(args.diff.resolve()),
                        '--requirements', str(root / 'scripts/release-requirements.json'),
                        '--mapping', str(root / 'scripts/pr-gate-map-v1.json')]
        help_result = run(plan_command[:2] + ['--help'], root, environment)
        if help_result.returncode == 0 and '--candidate-coverage' in help_result.stdout:
            plan_command.extend(['--candidate-coverage', str(root / 'scripts/pr-gate-coverage.json')])
        if base_plan.get('ci_policy_migration') is True:
            plan_command.append('--approved-ci-migration')
        planned = run(plan_command, root, environment)
        if planned.returncode:
            report(args.summary, [
                'Candidate planner: FAIL.',
                'Candidate plan reproduction: `python3 scripts/pr-gate-plan.py --diff pr-diff.json`.',
                '```text', planned.stdout.rstrip(), '```',
            ])
            return 1
        candidate_plan = json.loads(planned.stdout)
        if not isinstance(candidate_plan, dict):
            raise ValueError('candidate planner did not return a JSON object')
        if candidate_plan.get('coverage_status') != 'resolved':
            raise ValueError('candidate planner returned unresolved coverage: ' +
                             str(candidate_plan.get('unresolved_coverage')))
        checks = added_checks(base_plan, candidate_plan)
        if any(candidate_plan.get(field) != base_plan.get(field)
               for field in ('target_base_sha', 'head_sha', 'integration_sha')):
            raise ValueError('candidate planner changed verified PR identities')
        candidate_gates = candidate_plan.get('selected_gates')
        base_gates = base_plan.get('selected_gates')
        if (not isinstance(candidate_gates, list) or
                not all(isinstance(gate, str) for gate in candidate_gates) or
                not isinstance(base_gates, list) or
                not all(isinstance(gate, str) for gate in base_gates)):
            raise ValueError('plan selected gates must be string lists')
        gates = sorted(set(candidate_gates) - set(base_gates)
                       - set(base_plan.get('deferred_integration_gates', []))
                       - _stage_deferred_gates(candidate_gates))
        helper = Path(__file__).with_name('pr-candidate-gate-dispatch.py')
        spec = importlib.util.spec_from_file_location('candidate_gate_dispatch', helper)
        dispatch = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(dispatch)
        base_tree = set(subprocess.check_output(
            ['git', 'ls-tree', '--name-only', base_plan['target_base_sha'], '--', dispatch.MANIFEST],
            cwd=root, text=True).splitlines())
        if dispatch.MANIFEST in base_tree:
            base_manifest = dispatch.load_manifest(subprocess.check_output(
                ['git', 'show', base_plan['target_base_sha'] + ':' + dispatch.MANIFEST],
                cwd=root, text=True))
        else:
            base_manifest = {}
        candidate_manifest = dispatch.load_manifest((root / dispatch.MANIFEST).read_text())
        changed = {row[key] for row in diff['changes']
                   for key in ('path', 'old_path', 'new_path') if key in row}
        selected = dispatch.required_gates(
            base_manifest, candidate_manifest, changed, gates,
            base_sha=base_plan.get("target_base_sha", ""),
            base_selected=base_gates, root=root,
            integration_sha=base_plan.get("integration_sha", ""))
        workflow_jobs = sorted({check['target'] for gate in selected for check in gate['checks']
                                if check['kind'] == 'workflow_job'})
        args.workflow_jobs.write_text(json.dumps(workflow_jobs))
        typed_failed = []
        typed_executed = set()
        for gate in selected:
            for check in gate['checks']:
                key = json.dumps(check, sort_keys=True)
                if check['kind'] == 'workflow_job' or key in typed_executed:
                    continue
                typed_executed.add(key)
                if not dispatch.execute(check, root, environment):
                    typed_failed.append(gate['id'] + ': ' + check['name'])
        if typed_failed:
            raise ValueError('candidate tests absent, skipped or failed: ' + ', '.join(typed_failed))
        if not checks:
            report(args.summary, ['Candidate checks selected: ' +
                                  (', '.join(gate['id'] for gate in selected) or 'none')])
            return 0

        lines = ['The trusted base plan remains mandatory.',
                 'Candidate-added validation checks are required.']
        results = execute_checks(checks, root, environment)
        for result in results:
            status = 'PASS' if result['returncode'] == 0 else 'FAIL'
            command = result['command'] or 'missing command'
            lines.append(f'- `{result["id"]}`: {status}; candidate command: `{command}`')
            if result['output'].strip():
                lines.extend(['', '```text', result['output'].rstrip(), '```'])
        failed = any(result['returncode'] != 0 for result in results)
        report(args.summary, lines)
        return 1 if failed else 0
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        report(args.summary, [
            'Candidate validation setup/planning: FAIL.',
            'Inspect the candidate plan input and reproduce with `scripts/ci-fast-check.sh`.',
            '```text', str(error), '```',
        ])
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
