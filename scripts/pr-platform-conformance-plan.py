#!/usr/bin/env python3
"""Select the targeted platform conformance lane from a verified PR diff.

Card 0429-026: only the shared host-platform conformance sources, the lane
machinery itself (lane script, planner and evidence validator) or the workflow
that defines the lane launch the Mac/Windows conformance jobs. Unrelated PRs
must never launch the platform matrix, and the selection always covers exactly
the two targeted native lanes (darwin on macos-15 and windows), never a full
runner matrix.

The input is the verified pr-diff.json produced by pr-diff-base.py, so the
selection is objective and cannot be skewed by unverified change lists.
"""
import argparse
import json
import sys

# Paths whose changes make the native conformance evidence stale.
CONFORMANCE_SOURCE_PREFIX = 'internal/hostplatform/'
LANE_MACHINERY_PATHS = frozenset({
    'scripts/pr-platform-conformance-lane.sh',
    'scripts/pr-platform-conformance-plan.py',
    'scripts/pr-conformance-validate/main.go',
})
# The whole validator directory is lane machinery: a weakened fail-closed
# evidence check must never pass the selection unnoticed.
VALIDATOR_SOURCE_PREFIX = 'scripts/pr-conformance-validate/'
LANE_TEST_PREFIX = 'scripts/test_pr_platform_conformance'
LANE_DEFINITION_PATH = '.github/workflows/ci.yml'

# The targeted lanes are fixed; scope selection never widens them.
LANES = ('darwin', 'windows')


def _changed_path(change):
    if not isinstance(change, dict):
        return None
    for key in ('path', 'new_path', 'old_path'):
        value = change.get(key)
        if isinstance(value, str) and value:
            return value
    return None


def select(changes):
    """Return the lane selection for a verified change list."""
    if not isinstance(changes, list):
        raise ValueError('the verified diff must carry a changes list')
    reasons = set()
    for change in changes:
        path = _changed_path(change)
        if path is None:
            continue
        if (path.startswith(CONFORMANCE_SOURCE_PREFIX)
                or path in LANE_MACHINERY_PATHS
                or path.startswith(VALIDATOR_SOURCE_PREFIX)
                or path.startswith(LANE_TEST_PREFIX)
                or path == LANE_DEFINITION_PATH):
            reasons.add(path)
    return {
        'required': bool(reasons),
        'lanes': list(LANES) if reasons else [],
        'reasons': sorted(reasons),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--diff', required=True, type=argparse.FileType('r'),
                        help='verified pr-diff.json from pr-diff-base.py')
    args = parser.parse_args()
    try:
        document = json.load(args.diff)
    except (OSError, ValueError) as exc:
        raise SystemExit('platform conformance plan: unreadable diff: %s' % exc) from exc
    try:
        selection = select(document.get('changes'))
    except ValueError as exc:
        raise SystemExit('platform conformance plan: %s' % exc) from exc
    json.dump(selection, sys.stdout, separators=(',', ':'))
    sys.stdout.write('\n')


if __name__ == '__main__':
    main()