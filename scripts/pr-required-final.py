#!/usr/bin/env python3
"""Require normal job results from this workflow's needs context."""
import argparse
import json
import os
from pathlib import Path

BASE_JOBS = ('workflow_policy', 'source_format', 'pr_plan', 'pr_focused', 'pr_validations')
BASE_WORKFLOW_JOBS = (
    'workflow_policy', 'source_format', 'pr_plan', 'pr_focused', 'pr_validations',
    'pr_candidate', 'pr_consumer_pins', 'pr_demo_pin', 'pr_runner_interface',
    'pr_runtime_selected', 'pr_selected_integration', 'pr_public_contracts',
    'pr_owner_node_native', 'pr_native_impact', 'pr_native_selected', 'pr_unit_shards',
    'pr_candidate_advisory', 'pr_focused_union_gate',
)
CORELESS_LIFECYCLE_GATES = {
    'integration/docker/coreless-lifecycle',
    'integration/podman/coreless-lifecycle',
}


def verify(base_plan, needs, *, head=None, integration=None):
    """Verify only the trusted base plan and its declared job results.

    Candidate-added checks augment the trusted plan; they cannot replace it.
    """
    if not isinstance(base_plan, dict) or base_plan.get('schema') != 'baseharbor.pr-gate-plan/v1':
        return ['missing or invalid selected-check plan']
    if not isinstance(needs, dict):
        return ['missing workflow dependency results']
    errors = []
    if base_plan.get('coverage_status') != 'resolved' or base_plan.get('unresolved_coverage') != []:
        errors.append('unresolved check coverage: ' + str(base_plan.get('unresolved_coverage')))
    if head is not None and base_plan.get('head_sha') != head:
        errors.append('plan belongs to another PR head')
    if integration is not None and base_plan.get('integration_sha') != integration:
        errors.append('plan belongs to another integration commit')
    gates = base_plan.get('selected_gates')
    checks = base_plan.get('required_validation_checks')
    if not isinstance(gates, list) or not all(isinstance(x, str) for x in gates):
        return errors + ['invalid selected gates']
    if not isinstance(checks, list) or not all(isinstance(x, dict) and isinstance(x.get('id'), str) for x in checks):
        return errors + ['invalid validation checks']
    if not gates and not checks:
        errors.append('no selected checks')
    native_floor = base_plan.get('trusted_native_floor')
    if native_floor is not None:
        if (not isinstance(native_floor, list) or not native_floor or
                any(not isinstance(item, str) or not item for item in native_floor) or
                len(native_floor) != len(set(native_floor))):
            errors.append('invalid trusted native minimum')
        else:
            try:
                impact = needs['pr_native_impact']
                matrix = json.loads(impact['outputs']['matrix'])
                items = matrix['include']
                if not isinstance(items, list) or any(
                        not isinstance(row, dict) or not isinstance(row.get('id'), str)
                        for row in items):
                    raise ValueError('invalid native matrix')
                actual = [row['id'] for row in items]
                if len(actual) != len(set(actual)) or not set(native_floor) <= set(actual):
                    errors.append('native matrix omits trusted minimum')
                for row in items:
                    parts = row['id'].split('/')
                    if (len(parts) != 3 or parts[0] != 'native' or
                            parts[1] not in ('docker', 'podman') or row.get('runtime') != parts[1]):
                        errors.append('native matrix runtime does not match check ID')
                        break
                if (impact.get('result') != 'success' or
                        needs.get('pr_native_selected', {}).get('result') != 'success'):
                    errors.append('trusted minimum native checks did not succeed')
            except (KeyError, TypeError, ValueError, json.JSONDecodeError):
                errors.append('trusted minimum native matrix unavailable')
    if native_floor is not None:
        runtime_floor = {gate for gate in gates
                         if gate.startswith(('atomic/docker/', 'atomic/podman/'))}
        integration_floor = set(gates) & CORELESS_LIFECYCLE_GATES
        for output, expected in (('runtime_matrix', runtime_floor),
                                 ('integration_matrix', integration_floor)):
            if not expected:
                continue
            try:
                raw = needs['pr_plan']['outputs'][output]
                matrix = json.loads(raw)
                rows = matrix['include']
                if not isinstance(rows, list) or any(
                        not isinstance(row, dict) or not isinstance(row.get('id'), str)
                        for row in rows):
                    raise ValueError('invalid selected matrix')
                actual_rows = [row for row in rows if row['id'] != 'not-required']
                actual = [row['id'] for row in actual_rows]
                if len(actual) != len(set(actual)) or set(actual) != expected:
                    errors.append(output + ' does not match trusted selected gates')
                for row in actual_rows:
                    parts = row['id'].split('/')
                    if (len(parts) != 3 or parts[1] not in ('docker', 'podman') or
                            row.get('runtime') != parts[1] or row.get('gate') != parts[2]):
                        errors.append(output + ' runtime does not match gate ID')
                        break
            except (KeyError, TypeError, ValueError, json.JSONDecodeError):
                errors.append(output + ' unavailable')
    deferred_public = base_plan.get('deferred_integration_gates', [])
    if (isinstance(deferred_public, list) and
            'integration/static/public-contracts' in set(gates) | set(deferred_public)):
        if needs.get('pr_public_contracts', {}).get('result') != 'success':
            errors.append('trusted public contracts check did not succeed')
    executors = base_plan.get('expected_executors')
    if executors is not None:
        allowed = {'pr_runtime_selected', 'pr_selected_integration',
                   'pr_public_contracts', 'pr_focused_union_gate'}
        expected_gates = set(gates)
        deferred = base_plan.get('deferred_integration_gates', [])
        if isinstance(deferred, list) and 'integration/static/public-contracts' in deferred:
            expected_gates.add('integration/static/public-contracts')
        declared = base_plan.get('expected_gate_ids')
        if declared is not None and (not isinstance(declared, list)
                                     or len(declared) != len(set(declared))
                                     or set(declared) != expected_gates):
            errors.append('trusted expected gate IDs do not match selected gates')
        if not isinstance(executors, dict) or set(executors) != expected_gates:
            errors.append('trusted executor set does not match selected gates')
        else:
            extra = {}
            for gate, descriptor in executors.items():
                if (not isinstance(descriptor, dict) or descriptor.get('gate_id') != gate
                        or descriptor.get('executor') not in allowed):
                    errors.append('invalid trusted executor for: ' + gate)
                    continue
                job = descriptor['executor']
                if needs.get(job, {}).get('result') != 'success':
                    errors.append('selected gate executor did not succeed: ' + gate)
                if job == 'pr_focused_union_gate':
                    extra[gate] = descriptor
            if extra:
                try:
                    matrix = json.loads(needs['pr_plan']['outputs']['focused_union_matrix'])
                    rows = matrix['include']
                    if not isinstance(rows, list) or any(
                            not isinstance(row, dict) or not isinstance(row.get('id'), str)
                            for row in rows):
                        raise ValueError('invalid focused union matrix')
                    actual = {row['id']: row for row in rows}
                    if len(actual) != len(rows) or set(actual) != set(extra):
                        errors.append('focused union matrix omits or duplicates selected gates')
                    else:
                        for gate, descriptor in extra.items():
                            if any(actual[gate].get(key) != descriptor.get(key)
                                   for key in ('runtime', 'kind', 'gate', 'executor')):
                                errors.append('focused union matrix differs from trusted executor: ' + gate)
                except (KeyError, TypeError, ValueError, json.JSONDecodeError):
                    errors.append('focused union matrix unavailable')
    required = set(BASE_JOBS)
    if set(gates) & CORELESS_LIFECYCLE_GATES:
        required.update(('pr_selected_integration', 'pr_demo_pin'))
    deferred = base_plan.get('deferred_integration_gates')
    if deferred is not None:
        if not isinstance(deferred, list) or not all(isinstance(gate, str) for gate in deferred):
            errors.append('invalid deferred integration gates')
            deferred = []
        allowed_deferred = {
            'integration/static/public-contracts',
            # Release-only atomic/static gates whose executable check runs only
            # at release/qualify (pre-release.yml:663 static_gates ->
            # pre-release-runtime-suite.yml:267, GATE=shell-ux runs
            # tests/shell-ux/run.sh, GATE=ci-fast-check runs scripts/ci-fast-check.sh),
            # never in a PR. No PR executor exists; the requirement is honoured by
            # deferral, not by a focused-python regression. See pr-stage-boundary.py.
            'atomic/static/shell-ux',
            'atomic/static/ci-fast-check',
            'atomic/static/mcp',
        }
        unknown_deferred = set(deferred) - allowed_deferred
        if unknown_deferred:
            errors.append('unsupported deferred gate: ' + ', '.join(sorted(unknown_deferred)))
    if any(check['id'] in ('go-unit-tests', 'cli-package-tests') for check in checks):
        required.add('pr_unit_shards')
    for gate in gates:
        parts = gate.split('/')
        if len(parts) == 3 and parts[0] == 'atomic' and parts[1] in ('docker', 'podman'):
            required.update(('pr_candidate', 'pr_runner_interface', 'pr_runtime_selected'))
        elif gate == 'integration/static/public-contracts':
            required.add('pr_public_contracts')
        elif gate in CORELESS_LIFECYCLE_GATES:
            pass
        elif (isinstance(executors, dict) and isinstance(executors.get(gate), dict)
              and executors[gate].get('executor') == 'pr_focused_union_gate'):
            required.add('pr_focused_union_gate')
        else:
            errors.append('selected gate has no workflow executor: ' + gate)
    if 'pr_runtime_selected' in required or 'pr_public_contracts' in required:
        dependencies = base_plan.get('required_consumer_dependencies')
        if not isinstance(dependencies, list) or not all(isinstance(x, str) for x in dependencies) or not set(dependencies) <= {'core', 'demo', 'console', 'connector'}:
            errors.append('invalid consumer dependency selection')
        elif set(dependencies) & {'console', 'connector'}:
            required.add('pr_consumer_pins')
        else:
            required.add('pr_demo_pin')
    for name in sorted(required):
        job = needs.get(name)
        if not isinstance(job, dict) or job.get('result') != 'success':
            errors.append('required job did not succeed: ' + name)
    # Preserve the existing failure behavior for the base-defined job graph.
    for name in BASE_WORKFLOW_JOBS:
        if name not in needs:
            continue
        job = needs[name]
        if not isinstance(job, dict) or job.get('result') not in ('success', 'skipped'):
            errors.append('workflow job did not succeed: ' + name)
    return errors


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base-plan', '--plan', dest='base_plan', type=Path, required=True,
                        help='plan produced by the trusted PR base policy')
    args = parser.parse_args()
    try:
        errors = verify(json.loads(args.base_plan.read_text()), json.loads(os.environ['CI_NEEDS']),
                        head=os.environ['EXPECTED_HEAD'], integration=os.environ['EXPECTED_INTEGRATION'])
    except (OSError, ValueError, KeyError) as exc:
        raise SystemExit('PR Selected Checks: missing workflow inputs') from exc
    for error in errors:
        print('BLOCKED: ' + error)
    if errors:
        raise SystemExit(1)
    print('PR Selected Checks: PASS')


if __name__ == '__main__':
    main()
