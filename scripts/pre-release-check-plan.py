#!/usr/bin/env python3
"""Select normal release checks from the candidate-owned catalog."""
import argparse
import fnmatch
import importlib.util
import json
import os
import re
import subprocess
import tempfile
from pathlib import Path

RELEASE_WITH_TYPED_OBLIGATIONS = 'v0.4.29'
DEMO_REPORT_PATH = 'scripts/report.sh'
DEMO_ACCEPTANCE = 'scripts/acceptance.sh'
DEMO_CLEANUP_GATES = tuple(
    f'atomic/{runtime}/{name}'
    for runtime in ('docker', 'podman')
    for name in ('failure', 'full-destroy')
)
PERSES_RUNTIME = 'native/docker/perses-runtime-smoke'
HA_OBSERVABILITY = {'ha/docker/observability', 'ha/podman/observability'}

STATIC = ['config-matrix', 'init', 'mcp', 'agent', 'shell-ux', 'ci-fast-check']
LIGHT = ['guided', 'lifecycle', 'policy', 'connectivity', 'reconciliation', 'failure', 'full-destroy']
HEAVY = ['data-capabilities', 'observability', 'identity', 'security', 'backup-restore',
         'rabbitmq-runtime', 'mongodb-runtime', 'durable-key-value', 'control-plane-recovery',
         'loki-runtime', 'tempo-runtime']
ADOPTION = ['conformance', 'realworld-compose', 'realworld-quadlet', 'realworld-kubernetes']
HA = ['data', 'identity', 'observability', 'routing']
INTEGRATION = {'integration/static/public-contracts', 'integration/static/configuration-policy',
               'integration/static/browser-terminal', 'integration/static/live-console',
               *(f'integration/{runtime}/{name}' for runtime in ['docker', 'podman']
                 for name in ['core-bootstrap', 'coreless-lifecycle', 'remote-target'])}


def applicable_releases(inventory, tag):
    active = {tag}
    parents = inventory.get('inherit_affected_gate_coverage', {})
    previous = tag
    while previous in parents:
        previous = parents[previous]
        if previous not in inventory['releases'] or previous in active:
            raise ValueError('invalid inherited release gate coverage for ' + tag)
        active.add(previous)
    return active


def available_gates(inventory, tag):
    active = applicable_releases(inventory, tag)
    return {row['id'] for row in inventory['gates'] if active.intersection(row.get('required_for', []))}


def select(inventory, tag, requested=''):
    if not isinstance(inventory, dict) or tag not in inventory.get('releases', []):
        raise ValueError('release is absent from the candidate check catalog')
    rows = inventory.get('gates')
    if not isinstance(rows, list) or any(not isinstance(row, dict) for row in rows):
        raise ValueError('invalid check catalog')
    active = applicable_releases(inventory, tag)
    required = [row['id'] for row in rows if active.intersection(row.get('required_for', []))]
    if not required or len(required) != len(set(required)):
        raise ValueError('empty or duplicate required checks')
    if not requested:
        raise ValueError('supply an explicit gate selection or derive it from the release diff')
    selected = [] if requested == 'none' else requested.split(',')
    if (any(not key or key.strip() != key for key in selected) or
            len(selected) != len(set(selected)) or not set(selected) <= available_gates(inventory, tag)):
        raise ValueError('selected checks must be unique exact required check IDs')
    keys = set(selected)
    result = {'adoption': [g for g in ADOPTION if 'adoption/' + g in keys],
              'static': [g for g in STATIC if 'atomic/static/' + g in keys],
              'journey': [r for r in ['docker', 'podman'] if 'journey/' + r in keys],
              'integration': [key for key in selected if key in INTEGRATION]}
    handled = set(INTEGRATION)
    handled.update('adoption/' + g for g in ADOPTION)
    handled.update('atomic/static/' + g for g in STATIC)
    handled.update('journey/' + r for r in ['docker', 'podman'])
    for runtime in ['docker', 'podman']:
        for name, gates in [('light', LIGHT), ('heavy', HEAVY), ('ha', HA)]:
            prefix = 'ha' if name == 'ha' else 'atomic'
            result[name + '_' + runtime] = [g for g in gates if f'{prefix}/{runtime}/{g}' in keys]
            handled.update(f'{prefix}/{runtime}/{g}' for g in gates)
    if keys - handled:
        raise ValueError('missing release-suite executor for catalog gate ' + ', '.join(sorted(keys - handled)) + '; register each ID in STATIC and the pre-release-runtime-suite dispatch')
    return result


def git(*args, cwd=None):
    return subprocess.check_output(['git', *args], cwd=cwd)


def changed_paths(base, head, cwd=None):
    return [os.fsdecode(p) for p in git('diff', '--no-renames', '--name-only', '-z',
                                         base, head, cwd=cwd).split(b'\0') if p]


def release_core_routes(path, impact):
    routes = [row['gates'] for row in impact.get('release_core_routes', [])
              if any(fnmatch.fnmatchcase(path, pattern) for pattern in row['paths'])]
    if any(fnmatch.fnmatchcase(path, pattern)
           for patterns in impact.get('ha_observability_inputs', {}).values()
           for pattern in patterns):
        routes.append(HA_OBSERVABILITY)
    return routes


def load_coverage_resolver():
    resolver = Path(__file__).with_name('validate-pr-gate-coverage.py')
    spec = importlib.util.spec_from_file_location('coverage', resolver)
    validator = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(validator)
    return validator


def affected_gates(paths, demo_paths, inventory, tag, coverage, impact, demo_overrides=None,
                   core_exclusions=None, required_core_routes=None):
    validator = load_coverage_resolver()
    allowed = available_gates(inventory, tag)
    demo_overrides = demo_overrides or {}
    core_exclusions = core_exclusions or {}
    gate_ids, unresolved = validator.resolve_covered_gates(
        [path for path in paths if path not in core_exclusions], coverage)
    required_core_routes = required_core_routes or {}
    selected = set(gate_ids)
    unresolved = set(validator.runtime_unowned(unresolved))
    unmapped = set()
    for path in paths:
        routes = release_core_routes(path, impact)
        if path in required_core_routes:
            routes.append(required_core_routes[path])
        targets = {gate for route in routes for gate in route}
        if path in impact['core']:
            targets.update(impact['core'][path])
        elif not routes and path in unresolved and not any(fnmatch.fnmatchcase(path, pattern)
                                                           for pattern in impact['safe_core_paths']):
            unmapped.add(path)
        elif not routes and path.startswith(('deploy/', 'spec/', 'contracts/')) and not (
                path not in unresolved and validator.resolve_covered_gates([path], coverage)[0]):
            if path.startswith(('spec/', 'contracts/')):
                targets.add('integration/static/public-contracts')
            else:
                unmapped.add(path)
        if path in core_exclusions:
            covered, _ = validator.resolve_covered_gates([path], coverage)
            targets.update(covered)
            targets.difference_update(core_exclusions[path])
        if '*' in targets:
            unmapped.add(path)
        else:
            selected.update(targets)
    for path in demo_paths:
        if path in demo_overrides or path in impact['demo']:
            targets = demo_overrides.get(path, impact['demo'].get(path))
            if '*' in targets:
                unmapped.add('Demo:' + path)
            else:
                selected.update(targets)
        elif any(fnmatch.fnmatchcase(path, pattern) for pattern in impact['safe_demo_paths']):
            continue
        elif path.startswith('tests/') and '/' in path.removeprefix('tests/'):
            leaf = path.split('/')[1]
            matches = {g for g in allowed if g.split('/')[-1] == leaf}
            if matches:
                selected.update(matches)
            else:
                unmapped.add('Demo:' + path)
        else:
            unmapped.add('Demo:' + path)
    if unmapped:
        raise ValueError('release impact needs precise routing: ' + ', '.join(sorted(unmapped)))
    return sorted(allowed & selected)


def reviewed_transitions(paths, from_ref, to_ref, routes, cwd=None):
    """Use reviewed routes only when both Git blob identities match."""
    matches = {}
    for path in paths:
        configured = routes.get(path)
        if not configured:
            continue
        try:
            old = git('rev-parse', '--verify', '--quiet', f'{from_ref}:{path}', cwd=cwd).decode().strip()
            new = git('rev-parse', '--verify', '--quiet', f'{to_ref}:{path}', cwd=cwd).decode().strip()
        except subprocess.CalledProcessError:
            continue
        variants = configured if isinstance(configured, list) else [configured]
        matching = [route['gates'] for route in variants
                    if old == route['from_blob']
                    and new in route.get('to_blobs', [route.get('to_blob')])]
        if len(matching) > 1:
            raise ValueError(f'ambiguous reviewed transition: {path}')
        if matching:
            matches[path] = matching[0]
    return matches


def demo_terminal_cleanup_projection(source):
    """Keep every byte except the status predicate for duplicate terminal cleanup."""
    start = b'\n  skip_full_destroy_cleanup=0\n'
    owner = b'\n    && [ "${last_gate_activity:-}" = "${last_executed_gate:-}" ] \\\n'
    if source.count(start) != 1 or source.count(owner) != 1:
        return None
    before, remaining = source.split(start)
    status, boundary, preserved = remaining.partition(owner)
    # Only the existing status variables and a local Boolean assignment can
    # vary here. Reject new commands, expansions or shell control constructs.
    permitted = re.compile(
        rb'(?:(?:  #[^\n]*\n)|(?: +(?:terminal_cleanup_eligible=[01]|fi)\n)|'
        rb'(?: +(?:(?:if|elif) )?\[ (?:"\$status"|"\$\{gate_failure_seen:-0\}"|'
        rb'"\$terminal_cleanup_eligible") -eq [01] \](?: && \[ "\$\{gate_failure_seen:-0\}" -eq [01] \])?'
        rb'(?:; then| \\)?\n)|'
        rb'(?: +&& \[ "\$\{last_executed_gate:-\}" = "full-destroy" \]; then\n))*'
    )
    if not boundary or not status or not permitted.fullmatch(status + b'\n'):
        return None
    old_failure_guard = (
        b'    && [ "${last_executed_gate_status:-}" = "PASS" ] \\\n'
        b'    && [ "${gate_failure_seen:-0}" -eq 0 ] \\\n'
    )
    preserved = preserved.replace(old_failure_guard, old_failure_guard.splitlines(keepends=True)[0], 1)
    return before, preserved


def demo_terminal_cleanup_route(paths, from_ref, to_ref, cwd):
    if DEMO_ACCEPTANCE not in paths:
        return {}
    try:
        old, new = (demo_terminal_cleanup_projection(git('show', f'{ref}:{DEMO_ACCEPTANCE}', cwd=cwd))
                    for ref in (from_ref, to_ref))
    except subprocess.CalledProcessError:
        return {}
    if old is not None and old == new:
        return {DEMO_ACCEPTANCE: list(DEMO_CLEANUP_GATES)}
    return {}


def requires_demo_reporting(demo_paths):
    return DEMO_REPORT_PATH in demo_paths


def requires_perses_runtime(paths, coverage):
    return PERSES_RUNTIME in load_coverage_resolver().resolve_native_checks(paths, coverage)


def requires_workflow_ci(paths):
    return any(path.startswith(('.github/workflows/', 'scripts/')) or
               path == '.github/actionlint.yaml' for path in paths)


def candidate_coverage(validator, coverage, base, head):
    # With renames disabled, only added or modified blobs can inherit.
    paths = git('diff', '--no-renames', '--diff-filter=AM', '--name-only', '-z', base, head)
    return validator.inherit_native_source_families(
        [os.fsdecode(path) for path in paths.split(b'\0') if path], coverage)


def release_obligations(validator, paths, inherited, coverage, policy):
    routes = {}
    gates = set(policy['required_gates'])
    native = set(validator.resolve_native_checks(paths, coverage))
    platform = set(policy['required_platform_checks'])
    for row in policy['core_routes']:
        matched = set(paths).intersection(row['paths'])
        if not matched:
            continue
        row_gates = row.get('gates', [])
        row_native = row.get('native_checks', [])
        row_platform = row.get('platform_checks', [])
        if not (row_gates or row_native or row_platform):
            raise ValueError('empty release route: ' + ', '.join(sorted(matched)))
        for path in matched:
            routes.setdefault(path, set()).update(row_gates)
        gates.update(row_gates)
        native.update(row_native)
        platform.update(row_platform)
    if missing := native - {row['id'] for row in coverage['native_checks']
                            if row.get('selection_scope', 'focused') == 'focused'}:
        raise ValueError('missing release native check definition: ' + ', '.join(sorted(missing)))
    gates.update(validator.resolve_covered_gates(sorted(inherited), coverage)[0])
    return routes, gates, {'native_checks': sorted(native), 'platform_checks': sorted(platform)}


def plan_release(inventory, tag, base_tag, demo_ref, *, head='HEAD'):
    if not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+(?:\.[0-9]+)?', base_tag):
        raise ValueError('prior published release tag is missing or invalid')
    if not re.fullmatch(r'[0-9a-f]{40}', demo_ref):
        raise ValueError('Demo pin is missing or invalid')
    base = git('rev-parse', base_tag + '^{commit}').decode().strip()
    paths = changed_paths(base, head)
    old_demo = git('show', base + ':docs/releases/' + base_tag + '.demo-ref').decode().strip()
    if not re.fullmatch(r'[0-9a-f]{40}', old_demo):
        raise ValueError('prior published release Demo pin is invalid')
    root = Path(__file__).parent
    coverage = json.loads((root / 'pr-gate-coverage.json').read_text())
    impact = json.loads((root / 'pre-release-runtime-impact.json').read_text())
    demo_paths, demo_overrides = [], {}
    if demo_ref != old_demo:
        with tempfile.TemporaryDirectory(prefix='baseharbor-demo-diff-') as folder:
            git('init', '--quiet', cwd=folder)
            git('fetch', '--quiet', '--no-tags',
                'https://github.com/mcpdev80/baseharbor-demo.git', old_demo, demo_ref, cwd=folder)
            demo_paths = changed_paths(old_demo, demo_ref, cwd=folder)
            demo_overrides = reviewed_transitions(
                demo_paths, old_demo, demo_ref, impact.get('reviewed_demo_changes', {}), cwd=folder)
            if DEMO_ACCEPTANCE not in demo_overrides:
                demo_overrides.update(demo_terminal_cleanup_route(demo_paths, old_demo, demo_ref, folder))
    core_exclusions = reviewed_transitions(
        paths, base, head, impact.get('reviewed_core_gate_exclusions', {}))
    routes, required_gates, obligations = {}, set(), {}
    if tag == RELEASE_WITH_TYPED_OBLIGATIONS:
        policy = impact.get('release_impact', {}).get(tag)
        if not policy:
            raise ValueError('release impact policy is missing: ' + tag)
        validator = load_coverage_resolver()
        coverage, inherited = candidate_coverage(validator, coverage, base, head)
        routes, required_gates, obligations = release_obligations(
            validator, paths, inherited - core_exclusions.keys(), coverage, policy)
        if missing := required_gates - available_gates(inventory, tag):
            raise ValueError('required release gates absent from catalog: ' + ', '.join(sorted(missing)))
    gates = affected_gates(paths, demo_paths, inventory, tag, coverage, impact,
                           demo_overrides, core_exclusions, routes)
    gates = sorted(set(gates) | required_gates)
    if any(p.endswith('.consumer-pins.json') for p in paths):
        applicable = {r['id'] for r in inventory['gates'] if tag in r['required_for']}
        mapped = {g for g in applicable if g.startswith('integration/') and
                  g.endswith(('/remote-target', '/live-console'))}
        if not mapped:
            raise ValueError('consumer pin changed without a release integration route')
        gates = sorted(set(gates) | mapped)
    return {
        **obligations,
        'paths': paths,
        'demo_paths': demo_paths,
        'gates': gates,
        'demo_reporting_required': requires_demo_reporting(demo_paths),
        'perses_required': requires_perses_runtime(paths, coverage),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tag', required=True)
    parser.add_argument('--only-gates')
    parser.add_argument('--base-tag')
    parser.add_argument('--demo-ref')
    args = parser.parse_args()
    inventory = json.loads(Path(__file__).with_name('release-requirements.json').read_text())
    try:
        plan = {}
        selection_arg = args.only_gates
        if args.base_tag:
            if args.only_gates is not None:
                raise ValueError('release qualification cannot override the required selection')
            plan = plan_release(inventory, args.tag, args.base_tag, args.demo_ref or '')
            selection_arg = ','.join(plan['gates']) or 'none'
        selection = select(inventory, args.tag, selection_arg)
    except (ValueError, OSError, subprocess.CalledProcessError) as exc:
        parser.exit(2, f'Pre-Release gate selection failed: {exc}\n')
    paths = plan.get('paths', [])
    print('selected_gates=' + selection_arg)
    for name in ('native_checks', 'platform_checks'):
        print(name + '=' + json.dumps(plan.get(name, []), separators=(',', ':')))
    print('demo_changed_paths=' + json.dumps(plan.get('demo_paths', []), separators=(',', ':')))
    print('demo_reporting_required=' + str(plan.get('demo_reporting_required', False)).lower())
    print('perses_required=' + str(plan.get('perses_required', False)).lower())
    print('go_required=' + str(any(p.endswith('.go') or p in ('go.mod', 'go.sum') for p in paths)).lower())
    print('docs_required=' + str(any(p.startswith('docs/') or p.startswith('requirements-docs')
                                     or p.startswith('mkdocs') or p in ('README.md', 'CHANGELOG.md')
                                     for p in paths)).lower())
    print('workflow_required=' + str(requires_workflow_ci(paths)).lower())
    print('changed_paths=' + json.dumps(paths, separators=(',', ':')))
    for name, values in selection.items():
        print(name + '=' + json.dumps(values, separators=(',', ':')))
        print(name + '_count=' + str(len(values)))


if __name__ == '__main__':
    main()
