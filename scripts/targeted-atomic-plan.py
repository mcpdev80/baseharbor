"""Select atomic diagnostics from the release or Demo inventory."""

import argparse
import json
import re
from pathlib import Path


def remaining_plan(requirements, tag):
    if tag not in requirements['releases']:
        raise ValueError('Unsupported release')
    lanes = {'docker': [], 'podman': []}
    for row in requirements['gates']:
        if tag not in row['required_for'] or not row['id'].startswith('atomic/'):
            continue
        family, runtime, gate = row['id'].split('/')
        if family == 'atomic' and runtime in lanes and gate != 'guided':
            lanes[runtime].append({'runtime': runtime, 'gate': gate})
    if not all(lanes.values()):
        raise ValueError('Both native runtime lanes are required')
    # Interleave runtimes so neither takes all initially available runners.
    return [lane[index] for index in range(max(map(len, lanes.values())))
            for lane in lanes.values() if index < len(lane)]


def demo_plan(suites, gates, resources):
    names = [name for suite in suites.values() for name in suite]
    expected = [gate['name'] for gate in gates]
    if not names or len(set(names)) != len(names) or sorted(names) != sorted(expected):
        raise ValueError('Demo suites must cover every registered gate exactly once')
    plan = []
    for name in names:
        if not re.fullmatch(r'[a-z][a-z0-9-]*', name):
            raise ValueError(f'Invalid Demo gate name: {name!r}')
        gate_class = resources.get(name, {}).get('class')
        if gate_class == 'static':
            runtimes = ('static',)
        elif gate_class in ('runtime', 'integration'):
            runtimes = ('docker', 'podman')
        else:
            raise ValueError(f'Demo gate {name!r} has no supported resource class')
        plan.extend({'gate': name, 'runtime': runtime} for runtime in runtimes)
    return plan


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument('--tag')
    source.add_argument('--demo-inputs', type=Path)
    args = parser.parse_args()
    if args.demo_inputs:
        suites, gates, resources = [json.loads((args.demo_inputs / name).read_text()) for name in
                                     ('pre-release-suites.json', 'gates.json', 'gate-resources.json')]
        plan = demo_plan(suites, gates, resources)
    else:
        requirements = json.loads(Path(__file__).with_name('release-requirements.json').read_text())
        plan = remaining_plan(requirements, args.tag)
    print(json.dumps(plan, separators=(',', ':')))
