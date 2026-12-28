#!/usr/bin/env python3
"""Resolve exact native PR gates from the trusted coverage catalog."""
from __future__ import annotations

import argparse
import importlib.util
import json
import os
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parent


def load_validator():
    spec = importlib.util.spec_from_file_location(
        'pr_gate_coverage_validator', ROOT / 'validate-pr-gate-coverage.py')
    if spec is None or spec.loader is None:
        raise RuntimeError('cannot load trusted PR gate coverage resolver')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def resolve_matrix(changed_paths: list[str], coverage: dict) -> dict:
    validator = load_validator()
    ids = validator.resolve_native_checks(changed_paths, coverage)
    definitions = {row['id']: row for row in coverage.get('native_checks', [])}
    include = []
    for gate_id in ids:
        row = definitions.get(gate_id)
        if row is None or row.get('runtime') not in {'docker', 'podman'}:
            raise ValueError(f'invalid native gate selected by coverage catalog: {gate_id}')
        include.append({'id': gate_id, 'runtime': row['runtime']})
    return {'include': include}


def trusted_package_fallback_paths(changed_paths: list[str], trusted_plan: dict,
                                  *, target_base_sha: str,
                                  head_sha: str, integration_sha: str,
                                  candidate_coverage: dict | None = None) -> set[str]:
    """Return only paths classified by the exact trusted main planner.

    The native planner must not maintain a second package-source policy. It
    accepts package-only routing only from the same-run trusted plan, bound to
    the target base, PR head and integration commit. An unresolved trusted plan
    is acceptable only when the candidate coverage resolves every unresolved
    source; candidate coverage cannot populate the package-fallback set itself.
    """
    if (not isinstance(trusted_plan, dict) or
            trusted_plan.get('target_base_sha') != target_base_sha or
            trusted_plan.get('head_sha') != head_sha or
            trusted_plan.get('integration_sha') != integration_sha):
        raise ValueError('trusted planner artifact is stale or unresolved')
    if (trusted_plan.get('coverage_status') != 'resolved' or
            trusted_plan.get('broad_required') is not False):
        if candidate_coverage is None:
            raise ValueError('trusted planner artifact is stale or unresolved')
        # Verify that the candidate coverage resolves every source the trusted
        # plan left unresolved.  We use the same validator that the trusted plan
        # uses, so the resolution criteria are identical.
        validator = load_validator()
        unresolved = trusted_plan.get('unresolved_coverage', [])
        # Extract bare paths from "unknown impact for <path>" entries.
        import re as _re
        unresolved_paths = set()
        for entry in unresolved:
            m = _re.match(r'unknown impact for (.+)', entry)
            if m:
                unresolved_paths.add(m.group(1))
            else:
                unresolved_paths.add(entry)
        # An unresolved plan with no listed reasons cannot be resolved by
        # candidate coverage alone — fail closed.
        if not unresolved_paths:
            raise ValueError('trusted planner artifact is unresolved without listed reasons')
        # Check that every unresolved path is now covered by the candidate.
        _, still_unowned = validator.resolve_covered_gates(
            sorted(unresolved_paths), candidate_coverage, {})
        remaining = validator.runtime_unowned(still_unowned)
        if remaining:
            raise ValueError(
                'trusted planner artifact is unresolved and candidate coverage '
                'does not resolve: ' + ', '.join(sorted(remaining)))
    sources = trusted_plan.get('trusted_package_fallback_sources')
    if (not isinstance(sources, list) or
            any(not isinstance(path, str) or not path for path in sources) or
            len(sources) != len(set(sources))):
        raise ValueError('trusted planner artifact has invalid package fallback sources')
    if sources and trusted_plan.get('package_validation_required') is not True:
        raise ValueError('trusted planner package fallback lacks package validation')
    changed = set(changed_paths)
    if any(path not in changed or not path.endswith('.go') or
           not path.startswith(('cmd/', 'internal/')) for path in sources):
        raise ValueError('trusted planner package fallback source is outside the changed Go paths')
    return set(sources)


def plan_native_impact(changed_paths: list[str], coverage: dict,
                       requirements: dict, candidate: dict | None = None,
                       trusted_package_sources: set[str] | None = None,
                       approved_native_additions: dict[str, list[str]] | None = None,
                       trusted_runtime_gates: set[str] | None = None) -> dict:
    """Resolve native gates after the trusted planner's package-only paths."""
    validator = load_validator()
    # Card 0428-429: the qualification signal is verified trusted-base policy
    # only. Resolve it from the trusted coverage BEFORE additive candidate
    # merging, so candidate-only content can neither add, remove nor alter the
    # requested group. Selection depends solely on the trusted base and the
    # changed paths, never on the PR-head branch name; a requested group joins
    # the matrix atomically and an invalid signal fails closed without a
    # partial group.
    qualification_members = validator.resolve_native_qualification_groups(coverage)
    trusted_package_sources = trusted_package_sources or set()
    native_paths = [path for path in changed_paths if path not in trusted_package_sources]
    coverage, inherited_sources = validator.inherit_native_source_families(native_paths, coverage)
    # Card 0429-069: inherited atomic routes are reconciled against the exact
    # same-run trusted planner artifact (its base/head/integration binding is
    # enforced by the trusted planner itself). The native selector never trusts
    # a candidate-added gate list or minima; an inherited route that the
    # trusted plan did not select - a stale artifact, a drifted catalog or a
    # deleted source - fails closed instead of dispatching a divergent runtime
    # route. Family sources without any atomic route (for example the native
    # onboarding family) need no reconciliation beyond this selector.
    inherited_gate_routes = set()
    for path in sorted(inherited_sources):
        routes, _ = validator.resolve_covered_gates([path], coverage)
        inherited_gate_routes.update(routes)
    if inherited_gate_routes and trusted_runtime_gates is None:
        raise ValueError('inherited atomic routes require the exact trusted planner '
                         'artifact: ' + ', '.join(sorted(inherited_gate_routes)))
    if inherited_gate_routes:
        missing = sorted(inherited_gate_routes - trusted_runtime_gates)
        if missing:
            raise ValueError('inherited atomic routes absent from the trusted planner '
                             'selected_gates: ' + ', '.join(missing))
    _, unowned = validator.resolve_covered_gates(native_paths, coverage)
    new_sources = validator.runtime_unowned(unowned)
    if candidate is not None:
        coverage = validator.additive_candidate_coverage(
            coverage, candidate, new_sources, requirements, native_paths,
            approved_native_additions=approved_native_additions)
    elif new_sources:
        raise ValueError(validator.unresolved_source_error(new_sources))
    matrix = resolve_matrix(native_paths, coverage)
    include = {row["id"]: row["runtime"] for row in matrix["include"]}
    for member in qualification_members:
        include[member["id"]] = member["runtime"]
    if qualification_members:
        return {"include": [{"id": gate_id, "runtime": include[gate_id]}
                            for gate_id in sorted(include)]}

    # The Podman lifecycle runner executes this same mock-based test for this
    # source pair. An unrelated source or a standalone native invocation
    # cannot delegate the test to an absent atomic follow-up.
    service_stop_sources = {'internal/runtime/service_stop.go',
                            'internal/runtime/service_stop_test.go'}
    if ('atomic/podman/lifecycle' in (trusted_runtime_gates or set())
            and service_stop_sources.intersection(changed_paths)):
        include.pop('native/podman/service-stop', None)

    onboarding = {"docker": "native/docker/onboarding",
                  "podman": "native/podman/workstation-onboarding"}
    for runtime, gate_id in onboarding.items():
        if gate_id in include:
            include.pop(f"native/{runtime}/guided", None)
    rows = []
    for gate_id, runtime in sorted(include.items()):
        row = {"id": gate_id, "runtime": runtime}
        if (gate_id == f"native/{runtime}/data-capabilities"
                and f"native/{runtime}/coreless-lifecycle" in include):
            row["core_capability_tests_also_selected"] = True
        rows.append(row)
    return {"include": rows}


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument('--changed-paths-file', type=Path, required=True)
    parser.add_argument('--coverage', type=Path, default=ROOT / 'pr-gate-coverage.json')
    parser.add_argument('--requirements', type=Path, default=ROOT / 'release-requirements.json')
    parser.add_argument('--candidate-coverage', type=Path)
    parser.add_argument('--trusted-plan', type=Path,
                        help='same-run artifact emitted by the trusted main PR planner')
    parser.add_argument('--target-base-sha')
    parser.add_argument('--head-sha')
    parser.add_argument('--integration-sha')
    args = parser.parse_args()
    try:
        coverage = json.loads(args.coverage.read_text())
        requirements = json.loads(args.requirements.read_text())
        changed_paths = args.changed_paths_file.read_text().splitlines()
        candidate = json.loads(args.candidate_coverage.read_text()) if args.candidate_coverage else None
        trusted_plan = json.loads(args.trusted_plan.read_text()) if args.trusted_plan else None
    except (OSError, json.JSONDecodeError) as exc:
        print(f'invalid native gate plan input: {exc}', file=sys.stderr)
        return 2
    errors = load_validator().validate(coverage, requirements)
    if errors:
        print('\n'.join(errors), file=sys.stderr)
        return 1
    try:
        trusted_package_sources = set()
        approved_native_additions = {}
        trusted_runtime_gates = None
        if trusted_plan is not None:
            if not all((args.target_base_sha, args.head_sha, args.integration_sha)):
                raise ValueError('trusted planner artifact requires exact base, head and integration SHAs')
            trusted_package_sources = trusted_package_fallback_paths(
                changed_paths, trusted_plan,
                target_base_sha=args.target_base_sha,
                head_sha=args.head_sha,
                integration_sha=args.integration_sha,
                candidate_coverage=candidate)
            selected = trusted_plan.get('selected_gates', [])
            if not isinstance(selected, list) or not all(isinstance(gate, str) for gate in selected):
                raise ValueError('trusted planner artifact has invalid runtime gates')
            trusted_runtime_gates = set(selected)
            approved_native_additions = trusted_plan.get('approved_native_minima_additions', {})
            if (not isinstance(approved_native_additions, dict)
                    or any(path not in changed_paths or not isinstance(surfaces, list)
                           or not surfaces or any(not isinstance(surface, str) or not surface for surface in surfaces)
                           or len(set(surfaces)) != len(surfaces)
                           for path, surfaces in approved_native_additions.items())):
                raise ValueError('trusted planner artifact has invalid approved native minima')
            if approved_native_additions and candidate is None:
                raise ValueError('approved native minima require candidate coverage')
            if (os.environ.get('GITHUB_REPOSITORY') == 'mcpdev80/baseharbor'
                    and os.environ.get('GITHUB_BASE_REF') == 'develop'):
                candidate = load_validator().catalog_for_release_label_change(
                    coverage, candidate, changed_paths)
        elif any((args.target_base_sha, args.head_sha, args.integration_sha)):
            raise ValueError('exact plan SHAs require a trusted planner artifact')
        print(json.dumps(plan_native_impact(
            changed_paths, coverage, requirements, candidate,
            trusted_package_sources, approved_native_additions, trusted_runtime_gates),
            separators=(',', ':')))
    except (KeyError, ValueError, RuntimeError) as exc:
        print(str(exc), file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
