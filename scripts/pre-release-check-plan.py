#!/usr/bin/env python3
"""Select normal release checks from the candidate-owned catalog."""
import argparse
import fnmatch
import importlib.util
import os
import re
import subprocess
import json
from pathlib import Path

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


def available_gates(inventory, tag):
    active = {tag}
    parents = inventory.get('inherit_affected_gate_coverage', {})
    previous = tag
    while previous in parents:
        previous = parents[previous]
        if previous not in inventory['releases'] or previous in active:
            raise ValueError('invalid inherited release gate coverage for ' + tag)
        active.add(previous)
    return {row['id'] for row in inventory['gates'] if active.intersection(row.get('required_for', []))}


def select(inventory, tag, requested=''):
    if not isinstance(inventory, dict) or tag not in inventory.get('releases', []):
        raise ValueError('release is absent from the candidate check catalog')
    rows = inventory.get('gates')
    if not isinstance(rows, list) or any(not isinstance(row, dict) for row in rows):
        raise ValueError('invalid check catalog')
    required = [row['id'] for row in rows if tag in row.get('required_for', [])]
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
    return [row['gates'] for row in impact.get('release_core_routes', [])
            if any(fnmatch.fnmatchcase(path, pattern) for pattern in row['paths'])]


def affected_gates(paths, demo_paths, inventory, tag, coverage, impact, demo_overrides=None):
    resolver = Path(__file__).with_name('validate-pr-gate-coverage.py')
    spec = importlib.util.spec_from_file_location('coverage', resolver)
    validator = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(validator)
    allowed = available_gates(inventory, tag)
    gate_ids, unresolved = validator.resolve_covered_gates(paths, coverage)
    selected = set(gate_ids)
    unresolved = set(validator.runtime_unowned(unresolved))
    unmapped = set()
    for path in paths:
        routes = release_core_routes(path, impact)
        for gates in routes:
            selected.update(gates)
        if path in impact['core']:
            targets = impact['core'][path]
            selected.update(allowed if '*' in targets else targets)
        elif not routes and path in unresolved and not any(fnmatch.fnmatchcase(path, pattern)
                                           for pattern in impact['safe_core_paths']):
            unmapped.add(path)
        elif path.startswith(('deploy/', 'spec/', 'contracts/')) and not (
                path in impact['core'] or path not in unresolved and
                validator.resolve_covered_gates([path], coverage)[0]):
            # These surfaces can affect the built image or public contracts.
            if path.startswith(('spec/', 'contracts/')):
                selected.add('integration/static/public-contracts')
            elif path.startswith('deploy/control-plane/'):
                selected.update(g for g in allowed if g.startswith(('atomic/docker/', 'atomic/podman/')))
            else:
                unmapped.add(path)
    for path in demo_paths:
        if path in (demo_overrides or {}):
            selected.update(demo_overrides[path])
        elif path in impact['demo']:
            targets = impact['demo'][path]
            selected.update((g for g in allowed if g.startswith(('atomic/', 'journey/')))
                            if '*' in targets else targets)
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


def plan_release(inventory, tag, base_tag, demo_ref):
    if not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+(?:\.[0-9]+)?', base_tag):
        raise ValueError('prior published release tag is missing or invalid')
    if not re.fullmatch(r'[0-9a-f]{40}', demo_ref):
        raise ValueError('Demo pin is missing or invalid')
    base = git('rev-parse', base_tag + '^{commit}').decode().strip()
    paths = changed_paths(base, 'HEAD')
    old_demo = git('show', base + ':docs/releases/' + base_tag + '.demo-ref').decode().strip()
    if not re.fullmatch(r'[0-9a-f]{40}', old_demo):
        raise ValueError('prior published release Demo pin is invalid')
    root = Path(__file__).parent
    coverage = json.loads((root / 'pr-gate-coverage.json').read_text())
    impact = json.loads((root / 'pre-release-runtime-impact.json').read_text())
    demo_paths, demo_overrides = [], {}
    if demo_ref != old_demo:
        import tempfile
        with tempfile.TemporaryDirectory(prefix='baseharbor-demo-diff-') as folder:
            git('init', '--quiet', cwd=folder)
            git('fetch', '--quiet', '--no-tags',
                'https://github.com/mcpdev80/baseharbor-demo.git', old_demo, demo_ref, cwd=folder)
            demo_paths = changed_paths(old_demo, demo_ref, cwd=folder)
            for path in demo_paths:
                route = impact.get('reviewed_demo_changes', {}).get(path)
                if not route:
                    continue
                old = git('rev-parse', old_demo + ':' + path, cwd=folder).decode().strip()
                new = git('rev-parse', demo_ref + ':' + path, cwd=folder).decode().strip()
                if (old, new) == (route['from_blob'], route['to_blob']):
                    demo_overrides[path] = route['gates']
    gates = affected_gates(paths, demo_paths, inventory, tag, coverage, impact, demo_overrides)
    if any(p.endswith('.consumer-pins.json') for p in paths):
        applicable = {r['id'] for r in inventory['gates'] if tag in r['required_for']}
        mapped = {g for g in applicable if g.startswith('integration/') and
                  g.endswith(('/remote-target', '/live-console'))}
        if not mapped:
            raise ValueError('consumer pin changed without a release integration route')
        gates = sorted(set(gates) | mapped)
    return paths, gates


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tag', required=True)
    parser.add_argument('--only-gates')
    parser.add_argument('--base-tag')
    parser.add_argument('--demo-ref')
    args = parser.parse_args()
    inventory = json.loads(Path(__file__).with_name('release-requirements.json').read_text())
    try:
        paths = []
        selection_arg = args.only_gates
        if args.base_tag:
            if args.only_gates is not None:
                raise ValueError('release qualification cannot override the required selection')
            paths, gates = plan_release(inventory, args.tag, args.base_tag, args.demo_ref or '')
            selection_arg = ','.join(gates) or 'none'
        selection = select(inventory, args.tag, selection_arg)
    except (ValueError, OSError, subprocess.CalledProcessError) as exc:
        parser.exit(2, f'Pre-Release gate selection failed: {exc}\n')
    print('selected_gates=' + selection_arg)
    print('go_required=' + str(any(p.endswith('.go') or p in ('go.mod', 'go.sum') for p in paths)).lower())
    print('docs_required=' + str(any(p.startswith('docs/') or p.startswith('requirements-docs')
                                     or p.startswith('mkdocs') or p in ('README.md', 'CHANGELOG.md')
                                     for p in paths)).lower())
    print('workflow_required=' + str(any(p.startswith(('.github/workflows/', 'scripts/'))
                                         for p in paths)).lower())
    print('changed_paths=' + json.dumps(paths, separators=(',', ':')))
    for name, values in selection.items():
        print(name + '=' + json.dumps(values, separators=(',', ':')))
        print(name + '_count=' + str(len(values)))


if __name__ == '__main__':
    main()
