#!/usr/bin/env python3
"""Run candidate-added validation checks as blocking checks on this PR.

Candidate-only gates introduced by a PR run as real blocking checks on that
same PR, in addition to every obligation from the trusted base plan. A missing,
skipped, failed, duplicate, or unsupported candidate-only gate cannot appear as
a passing result.

The trusted dispatcher compares candidate declarations with the target-base
manifest and candidate plan. A gate first introduced in the PR has no
base-registry entry by definition; do not reject it for that reason. Every
check is a bounded, typed Go/Python test target or a concrete workflow-job ID;
the dispatcher never evaluates candidate shell text.
"""
import argparse
import importlib.util
import json
import os
import subprocess
import sys
from pathlib import Path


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


def load_manifest(path, *, required):
    if path is None:
        if required:
            raise ValueError('candidate gate manifest is required but missing')
        return {}
    data = json.loads(Path(path).read_text())
    if not isinstance(data, dict):
        raise ValueError('candidate gate manifest must be a JSON object')
    return data


def build_candidate_gates(candidate_manifest, base_manifest, *, repository):
    spec = importlib.util.spec_from_file_location(
        'dispatch', Path(__file__).with_name('pr-candidate-gate-dispatch.py'))
    dispatch = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(dispatch)
    return dispatch.build_candidate_gates(candidate_manifest, base_manifest,
                                          repository=repository)


def report(path, lines):
    text = '\n'.join(lines) + '\n'
    print(text, end='')
    if path:
        with path.open('a') as summary:
            summary.write('## Candidate-added checks (blocking)\n\n')
            summary.write(text)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base-plan', type=Path, required=True)
    parser.add_argument('--diff', type=Path, required=True)
    parser.add_argument('--repository', type=Path, default=Path('.'))
    parser.add_argument('--summary', type=Path)
    parser.add_argument('--candidate-manifest', type=Path)
    parser.add_argument('--base-manifest', type=Path)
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
        environment = os.environ.copy()
        environment.update({
            'BASE_SHA': base_plan['target_base_sha'],
            'HEAD_SHA': base_plan['head_sha'],
            'INTEGRATION_SHA': base_plan['integration_sha'],
        })
        plan_command = [sys.executable, str(root / 'scripts/pr-gate-plan.py'),
                        '--diff', str(args.diff.resolve()),
                        '--requirements', str(root / 'scripts/release-requirements.json'),
                        '--mapping', str(root / 'scripts/pr-gate-map-v1.json')]
        planned = run(plan_command, root, environment)
        if planned.returncode:
            report(args.summary, [
                'Candidate planner: FAIL (the required base plan is unaffected).',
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

        base_required = 'BASEHARBOR_TRUSTED_MANIFEST' in os.environ
        base_manifest = load_manifest(
            args.base_manifest if args.base_manifest is not None
            else os.environ.get('BASEHARBOR_TRUSTED_MANIFEST'),
            required=base_required)
        candidate_manifest = load_manifest(
            args.candidate_manifest if args.candidate_manifest is not None
            else root / 'scripts/pr-candidate-gate-checks.json', required=True)
        gates = build_candidate_gates(candidate_manifest, base_manifest, repository=root)

        if not checks and not gates:
            lines = ['No candidate-added validation checks or candidate-only gates. '
                     'The trusted base plan remains the only merge requirement.']
            report(args.summary, lines)
            return 0

        lines = ['The trusted base plan remains a merge requirement.',
                 'Candidate-added validation checks run here as blocking checks.']
        results = execute_checks(checks, root, environment)
        for result in results:
            status = 'PASS' if result['returncode'] == 0 else 'FAIL'
            command = result['command'] or 'missing command'
            lines.append(f'- `{result["id"]}`: {status}; candidate command: `{command}`')
            if result['output'].strip():
                lines.extend(['', '```text', result['output'].rstrip(), '```'])

        candidate_gate_ids = ', '.join(g['id'] for g in gates) or 'none'
        lines.extend(['', 'Candidate-added candidate gates are blocking: ' + candidate_gate_ids])
        report(args.summary, lines)
        return 1 if any(result['returncode'] != 0 for result in results) else 0
    except (OSError, ValueError, json.JSONDecodeError) as error:
        report(args.summary, [
            'Candidate advisory setup/planning: FAIL (the required base plan is unaffected).',
            'Inspect the candidate plan input and reproduce with `scripts/ci-fast-check.sh`.',
            '```text', str(error), '```',
        ])
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
