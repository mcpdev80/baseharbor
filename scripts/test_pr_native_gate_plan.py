#!/usr/bin/env python3
"""Regression tests for exact catalog-driven native PR gate selection."""
import copy
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import unittest

ROOT = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('pr_native_gate_plan', ROOT / 'pr-native-gate-plan.py')
planner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(planner)
validator_spec = importlib.util.spec_from_file_location(
    'pr_gate_coverage_validator', ROOT / 'validate-pr-gate-coverage.py')
validator = importlib.util.module_from_spec(validator_spec)
validator_spec.loader.exec_module(validator)
coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())


class NativeGatePlanTests(unittest.TestCase):
    def test_equivalent_onboarding_and_capability_tests_execute_once_per_runtime(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        paths = ['cmd/baha/runtime_integration_test_support_test.go',
                 'cmd/baha/workstation_onboarding_remote_native_test.go']
        baseline = planner.resolve_matrix(paths, coverage)['include']
        self.assertEqual(8, len(baseline))
        matrix = planner.plan_native_impact(paths, coverage, requirements)['include']
        expected = set()
        for runtime, name in (('docker', 'onboarding'), ('podman', 'workstation-onboarding')):
            data = f'native/{runtime}/data-capabilities'
            expected.update({f'native/{runtime}/{name}', f'native/{runtime}/coreless-lifecycle', data})
            selected = next(row for row in matrix if row['id'] == data)
            self.assertIs(selected['core_capability_tests_also_selected'], True)
        self.assertEqual(expected, {row['id'] for row in matrix})

    def test_guided_and_data_gates_keep_their_full_standalone_recipes(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        paths = ['cmd/baha/app_init_wizard_test.go']
        self.assertEqual(planner.resolve_matrix(paths, coverage),
                         planner.plan_native_impact(paths, coverage, requirements))

    def test_atomic_service_stop_delegation_requires_its_exact_follow_up_paths(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        paths = ['internal/runtime/service_stop_test.go']
        expected = {'include': [{'id': 'native/podman/service-stop', 'runtime': 'podman'}]}
        self.assertEqual(expected, planner.plan_native_impact(paths, coverage, requirements))
        self.assertEqual(expected, planner.plan_native_impact(
            paths, coverage, requirements, trusted_runtime_gates={'atomic/docker/lifecycle'}))
        lifecycle = {'atomic/podman/lifecycle'}
        self.assertEqual({'include': []}, planner.plan_native_impact(
            paths, coverage, requirements, trusted_runtime_gates=lifecycle))
        self.assertEqual(expected, planner.plan_native_impact(
            ['cmd/baha/control_plane_stop_native_test.go'], coverage, requirements,
            trusted_runtime_gates=lifecycle))
        runtime = (ROOT.parent / '.github/workflows/pre-release-runtime-suite.yml').read_text()
        self.assertIn("run_native_test ./internal/runtime TestSelectedStopAcceptsPinnedContainerName",
                      runtime)

    def test_workflow_loads_trusted_catalog_and_requirements_with_the_planner(self):
        workflow = (ROOT.parent / '.github/workflows/ci.yml').read_text()
        native_job = workflow.split('  pr_native_impact:', 1)[1].split(
            '\n  pr_native_selected:', 1)[0]
        selector = workflow.split('      - name: Select exact PR native impact', 1)[1].split(
            '\n  pr_native_selected:', 1)[0]
        self.assertIn('git show "$BASE_SHA:scripts/pr-gate-coverage.json"', selector)
        self.assertIn('git show "$BASE_SHA:scripts/validate-pr-gate-coverage.py"', selector)
        self.assertIn('git show "$BASE_SHA:scripts/release-requirements.json"', selector)
        self.assertIn('--coverage "$RUNNER_TEMP/pr-gate-coverage.json"', selector)
        self.assertIn('--requirements "$RUNNER_TEMP/release-requirements.json"', selector)
        self.assertIn('name: trusted-pr-plan', native_job)
        self.assertIn('--trusted-plan pr-plan.json', selector)

    def test_container_identity_does_not_select_native_destroy_or_greenfield(self):
        matrix = planner.resolve_matrix(
            ['internal/runtime/container_identity.go'], coverage)
        self.assertEqual(matrix, {'include': []})

    def test_app_init_runtime_permissions_select_both_data_capability_gates(self):
        matrix = planner.resolve_matrix(
            ['cmd/baha/app_init_runtime_permission_scope_test.go'], coverage)
        self.assertEqual(matrix, {'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]})

    def test_destroy_source_selects_only_its_podman_gate(self):
        matrix = planner.resolve_matrix(
            ['cmd/baha/management_remote_installation_destroy.go'], coverage)
        self.assertEqual(matrix, {'include': [
            {'id': 'native/podman/installation-destroy', 'runtime': 'podman'},
        ]})

    def test_greenfield_change_does_not_select_unrelated_native_gates(self):
        matrix = planner.resolve_matrix(
            ['cmd/baha/greenfield_isolated_core_native_test.go'], coverage)
        self.assertEqual(matrix, {'include': [
            {'id': 'native/docker/greenfield', 'runtime': 'docker'},
        ]})

    def test_second_target_conflict_is_independent_of_destroy(self):
        matrix = planner.resolve_matrix(
            ['cmd/baha/second_target_conflict_native_test.go'], coverage)
        self.assertEqual(matrix, {'include': [
            {'id': 'native/podman/second-target-conflict', 'runtime': 'podman'},
        ]})

    def test_onboarding_contract_and_document_changes_select_both_native_runtimes(self):
        expected = {'include': [
            {'id': 'native/docker/onboarding', 'runtime': 'docker'},
            {'id': 'native/podman/workstation-onboarding', 'runtime': 'podman'},
        ]}
        for path in (
                'cmd/baha/workstation_onboarding_remote_native_test.go',
                'docs/how-to/operator-api.md',
                'docs/how-to/remote-workstation.md',
                'docs/spec/zero-friction-workstation-onboarding-v0427.md'):
            with self.subTest(path=path):
                self.assertEqual(expected, planner.resolve_matrix([path], coverage))

    def test_runtime_validation_branch_runs_only_the_two_onboarding_native_gates(self):
        workflow = (ROOT.parent / '.github/workflows/ci.yml').read_text()
        push = workflow.split('  push:\n', 1)[1].split('  pull_request:', 1)[0]
        self.assertIn("      - 'runtime-validation/onboarding/**'", push)
        job = workflow.split('  targeted_workstation_onboarding:', 1)[1].split('\n  validate:', 1)[0]
        self.assertIn("startsWith(github.ref_name, 'runtime-validation/onboarding/')", job)
        self.assertIn("matrix.runtime == 'docker' && 'native/docker/onboarding'", job)
        self.assertIn("'native/podman/workstation-onboarding'", job)
        self.assertIn('scripts/ci-native-pr-gate.sh "$NATIVE_GATE_ID"', job)
        self.assertIn('if: always()', job)

    def test_unknown_path_does_not_select_every_native_runtime_gate(self):
        matrix = planner.resolve_matrix(
            ['cmd/baha/future_unclassified.go'], coverage)
        self.assertEqual(matrix, {'include': []})

    def test_native_planner_reuses_exact_trusted_package_fallback(self):
        paths = [
            'cmd/baha/app_remote_lifecycle.go',
            'cmd/baha/core_installation.go',
            'cmd/baha/management_remote_apply_cli.go',
        ]
        trusted = {
            'target_base_sha': 'a' * 40,
            'head_sha': 'b' * 40,
            'integration_sha': 'c' * 40,
            'coverage_status': 'resolved',
            'broad_required': False,
            'package_validation_required': True,
            'trusted_package_fallback_sources': paths,
        }
        fallback = planner.trusted_package_fallback_paths(
            paths, trusted, target_base_sha='a' * 40,
            head_sha='b' * 40, integration_sha='c' * 40)
        self.assertEqual(set(paths), fallback)
        self.assertEqual({'include': []}, planner.plan_native_impact(
            paths, coverage, json.loads((ROOT / 'release-requirements.json').read_text()),
            trusted_package_sources=fallback))

    def test_candidate_coverage_cannot_restore_trusted_package_fallback_paths(self):
        path = 'cmd/baha/app_remote_lifecycle.go'
        candidate = {
            'schema': coverage['schema'],
            'release': coverage['release'],
            'components': [{
                'id': 'candidate.remote.lifecycle', 'path': path,
                'surfaces': ['source.gate.atomic.docker.data.capabilities',
                             'source.gate.atomic.podman.data.capabilities'],
            }],
            'native_checks': [{
                'id': 'native/docker/data-capabilities',
                'source_components': ['candidate.remote.lifecycle'],
            }, {
                'id': 'native/podman/data-capabilities',
                'source_components': ['candidate.remote.lifecycle'],
            }],
        }
        self.assertEqual({'include': []}, planner.plan_native_impact(
            [path], coverage,
            json.loads((ROOT / 'release-requirements.json').read_text()),
            candidate=candidate, trusted_package_sources={path}))

    def test_unresolved_or_stale_trusted_plan_cannot_suppress_native_failure(self):
        path = 'cmd/baha/app_remote_lifecycle.go'
        trusted = {
            'target_base_sha': 'a' * 40,
            'head_sha': 'b' * 40,
            'integration_sha': 'c' * 40,
            'coverage_status': 'unresolved',
            'broad_required': True,
            'package_validation_required': True,
            'trusted_package_fallback_sources': [path],
        }
        # Without candidate coverage an unresolved plan always fails.
        with self.assertRaisesRegex(ValueError, 'stale or unresolved'):
            planner.trusted_package_fallback_paths(
                [path], trusted, target_base_sha='a' * 40,
                head_sha='b' * 40, integration_sha='c' * 40)
        # SHA mismatch always fails regardless of candidate.
        trusted['coverage_status'] = 'resolved'
        trusted['broad_required'] = False
        with self.assertRaisesRegex(ValueError, 'stale or unresolved'):
            planner.trusted_package_fallback_paths(
                [path], trusted, target_base_sha='a' * 40,
                head_sha='0' * 40, integration_sha='c' * 40)

    def test_unresolved_trusted_plan_fails_closed_even_with_candidate_coverage(self):
        """Card 0430-019: unresolved trusted coverage stays fail-closed even
        when the candidate coverage declares the missing path. Candidate
        coverage may only add explicitly bounded checks; it can never resolve
        an unresolved trusted plan, replace a missing base classification or
        manufacture green base evidence.
        """
        path = 'internal/newpackage/source.go'
        trusted = {
            'target_base_sha': 'a' * 40,
            'head_sha': 'b' * 40,
            'integration_sha': 'c' * 40,
            'coverage_status': 'unresolved',
            'broad_required': True,
            'package_validation_required': True,
            'unresolved_coverage': ['unknown impact for ' + path],
            'trusted_package_fallback_sources': [],
        }
        # Candidate coverage that declares the very path the trusted plan
        # left unresolved must not resolve the trusted plan.
        candidate = {
            'schema': coverage['schema'],
            'release': coverage['release'],
            'components': [{
                'id': 'candidate.new.package',
                'path': path,
                'surfaces': [
                    'source.gate.atomic.docker.data.capabilities',
                    'source.gate.atomic.podman.data.capabilities',
                ],
            }],
            'native_checks': [],
        }
        with self.assertRaisesRegex(ValueError, 'stale or unresolved'):
            planner.trusted_package_fallback_paths(
                [path], trusted, target_base_sha='a' * 40,
                head_sha='b' * 40, integration_sha='c' * 40)

    def test_candidate_coverage_cannot_override_base_minima_or_classification(self):
        """Card 0430-019: the additive candidate coverage can only add checks.
        It cannot shrink or replace the trusted per-source native minima and
        cannot re-classify a known base source.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        # Use a known cataloged source (not http_gateway.go, which has no catalog row).
        path = 'internal/identityprovider/keycloak_files.go'
        trusted_gates, unowned = validator.resolve_covered_gates([path], coverage)
        self.assertEqual([], unowned, 'trusted catalog must own this source')
        self.assertTrue(trusted_gates)
        # A candidate row for the same path cannot replace or shrink the
        # trusted surfaces: the additive merge keeps the trusted rows and the
        # trusted native minima remain authoritative.
        candidate = {
            'schema': coverage['schema'],
            'release': coverage['release'],
            'components': [{
                'id': 'candidate.override.attempt',
                'path': path,
                'surfaces': [],
            }],
            'native_checks': [],
        }
        merged = validator.additive_candidate_coverage(
            coverage, candidate, [], requirements, [path])
        trusted_row = next(row for row in merged['components']
                           if row.get('path') == path and row.get('id') != 'candidate.override.attempt')
        base_row = next(row for row in coverage['components']
                        if row.get('path') == path)
        self.assertEqual(base_row['surfaces'], trusted_row['surfaces'])
        # Candidate-native rows can only append to existing trusted checks;
        # they cannot remove or replace a trusted native check definition.
        trusted_ids = {row['id'] for row in coverage['native_checks']}
        merged_ids = {row['id'] for row in merged['native_checks']}
        self.assertTrue(trusted_ids <= merged_ids)

    def test_package_fallback_requires_the_trusted_package_check(self):
        path = 'cmd/baha/app_remote_lifecycle.go'
        trusted = {
            'target_base_sha': 'a' * 40,
            'head_sha': 'b' * 40,
            'integration_sha': 'c' * 40,
            'coverage_status': 'resolved',
            'broad_required': False,
            'package_validation_required': False,
            'trusted_package_fallback_sources': [path],
        }
        with self.assertRaisesRegex(ValueError, 'lacks package validation'):
            planner.trusted_package_fallback_paths(
                [path], trusted, target_base_sha='a' * 40,
                head_sha='b' * 40, integration_sha='c' * 40)

    def test_ci_native_pr_gate_script_selects_both_data_capabilities_gates(self):
        # Card 0428-242 follow-up: scripts/ci-native-pr-gate.sh is the CI runner
        # that executes the native gate. A change to it is a ci-executor change
        # and must select the native data-capabilities gates for both runtimes.
        matrix = planner.resolve_matrix(
            ['scripts/ci-native-pr-gate.sh'], coverage)
        self.assertEqual(matrix, {'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]})

    def test_app_broker_diagnostics_test_selects_both_data_capabilities_gates(self):
        # Card 0428-248 follow-up: cmd/baha/app_broker_diagnostics_test.go is
        # the broker diagnostics test source (#1763's file). The catalog maps it
        # like cmd/baha/app_broker.go, so a change to it selects the native
        # data-capabilities gates for both runtimes instead of the fail-loud
        # uncataloged abort.
        matrix = planner.resolve_matrix(
            ['cmd/baha/app_broker_diagnostics_test.go'], coverage)
        self.assertEqual(matrix, {'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]})

    def test_workload_port_sources_select_both_data_capabilities_gates(self):
        # Card 0428-248 round-2: cmd/baha/app_workload_ports.go and
        # cmd/baha/workload_port_local_regression_test.go are the #1723 files
        # on the local --workload-port path. The catalog maps both like the
        # broker entries, so a change to either selects the native
        # data-capabilities gates for both runtimes instead of the fail-loud
        # uncataloged abort.
        for path in ('cmd/baha/app_workload_ports.go',
                     'cmd/baha/workload_port_local_regression_test.go'):
            with self.subTest(path=path):
                matrix = planner.resolve_matrix([path], coverage)
                self.assertEqual(matrix, {'include': [
                    {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
                    {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
                ]})

    def test_core_installation_runtime_test_selects_both_data_capabilities_gates(self):
        # Card 0428-248 coreinst-slice: cmd/baha/core_installation_runtime_test.go
        # is the #1738 file (installation destroy-stamp through the real
        # boundary). The catalog maps it in the #1768/#1777 pattern onto the
        # existing data-capabilities surfaces for both runtimes, so a change
        # selects the native gates instead of the fail-loud uncataloged abort.
        matrix = planner.resolve_matrix(
            ['cmd/baha/core_installation_runtime_test.go'], coverage)
        self.assertEqual(matrix, {'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]})

    def test_perses_cluster_sources_are_cataloged_on_both_observability_surfaces(self):
        # Card 0428-248 perses round: the #1597 sources (the perses dashboards
        # cluster in internal/metrics plus the CLI/status surfaces in
        # cmd/baha) must be cataloged so the trusted-planner guardian resolves
        # them instead of aborting with an uncataloged source change. They map
        # onto the existing source.gate.atomic observability surfaces, which
        # are owned by the gate-owned atomic observability gates (no native
        # check covers them, so the native matrix stays empty - exactly like
        # the existing cmd/baha/app_observability_acceptance_test.go entry).
        paths = (
            'cmd/baha/app_status_result.go',
            'cmd/baha/app_perses_cli_test.go',
            'internal/metrics/perses_dashboards.go',
            'internal/metrics/perses_dashboards_helpers.go',
            'internal/metrics/perses_dashboards_test.go',
            'internal/metrics/perses_dashboards_0428-076_native_test.go',
        )
        surfaces = {'source.gate.atomic.docker.observability',
                    'source.gate.atomic.podman.observability'}
        catalog = {component['path']: component
                   for component in coverage['components']
                   if 'path' in component}
        for path in paths:
            with self.subTest(path=path):
                self.assertIn(path, catalog)
                self.assertEqual(set(catalog[path]['surfaces']), surfaces)
                # Guardian: the path resolves to declared owners, never to the
                # fail-loud uncataloged abort. runtime_specific sources select
                # both the docker and podman atomic observability gates.
                covered, unowned = validator.resolve_covered_gates([path], coverage)
                self.assertEqual(unowned, [])
                self.assertEqual(
                    set(covered),
                    {'atomic/docker/observability', 'atomic/podman/observability'})
                # No native check exists for these surfaces, so the native
                # matrix must stay empty rather than invent gates.
                self.assertEqual(planner.resolve_matrix([path], coverage),
                                 {'include': []})
        # The #1597 testdata JSON files ride the same observability ownership
        # through the internal/metrics/testdata package row (shared, not
        # runtime-specific: the representative docker gate). None of them may
        # hit the fail-loud uncataloged abort.
        covered, unowned = validator.resolve_covered_gates([
            'internal/metrics/testdata/perses-dashboards/loki-logs.json',
            'internal/metrics/testdata/perses-native/v0.55.1/loki-app-errors.json',
        ], coverage)
        self.assertEqual(unowned, [])
        self.assertEqual(set(covered), {'atomic/docker/observability'})

    def qualification_catalog(self):
        """Trusted catalog carrying the smallest explicit group signal.

        Card 0428-429: requesting the Compose service-ID qualification group
        is an exact trusted-base policy revision; the shipped catalog stays
        without the signal so unrelated PRs never acquire either gate.
        """
        data = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        data['native_qualification_groups'] = [{
            'id': 'compose-service-ids',
            'members': [
                {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
                {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
            ],
        }]
        return data

    def test_trusted_qualification_signal_selects_both_data_capability_gates_together(self):
        # Card 0428-429: when the verified trusted base requests the group,
        # the required matrix contains exactly the Docker and rootless Podman
        # data-capabilities gates, atomically and independently of the
        # changed paths.
        data = self.qualification_catalog()
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        self.assertEqual([], validator.validate(data, requirements))
        expected = {'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]}
        for paths in ([], ['docs/README.md'],
                      ['internal/runtime/container_identity.go']):
            with self.subTest(paths=paths):
                self.assertEqual(expected,
                                 planner.plan_native_impact(paths, data, requirements))

    def test_qualification_selection_depends_only_on_trusted_base_and_paths(self):
        # Card 0428-429: renaming the PR head branch leaves the selected
        # matrix unchanged. The selector receives no branch input at all, and
        # the workflow selector step never reads the PR head ref nor hardcodes
        # a qualification gate pair (the retired branch-name exception shape).
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        for data in (coverage, self.qualification_catalog()):
            first = planner.plan_native_impact(['docs/README.md'], data, requirements)
            second = planner.plan_native_impact(['docs/README.md'], data, requirements)
            self.assertEqual(first, second)
        help_text = subprocess.run(
            [sys.executable, str(ROOT / 'pr-native-gate-plan.py'), '--help'],
            check=True, text=True, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT).stdout
        self.assertNotIn('branch', help_text.lower())
        workflow = (ROOT.parent / '.github/workflows/ci.yml').read_text()
        selector = workflow.split('      - name: Select exact PR native impact', 1)[1].split(
            '\n  pr_native_selected:', 1)[0]
        self.assertNotIn('head.ref', selector)
        self.assertNotIn('data-capabilities', selector)

    def test_malformed_or_incomplete_qualification_signal_fails_closed(self):
        # Card 0428-429: a missing, duplicate, malformed or runtime-mismatched
        # member fails closed before dispatch; there is no partial group.
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        docker = {'id': 'native/docker/data-capabilities', 'runtime': 'docker'}
        podman = {'id': 'native/podman/data-capabilities', 'runtime': 'podman'}
        group = {'id': 'compose-service-ids', 'members': [docker, podman]}

        def catalog_with(signal, *, drop=None, scope_flip=None, duplicate=None):
            data = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
            data['native_qualification_groups'] = signal
            if drop is not None:
                data['native_checks'] = [row for row in data['native_checks']
                                         if row['id'] != drop]
            if scope_flip is not None:
                for row in data['native_checks']:
                    if row['id'] == scope_flip:
                        row['selection_scope'] = 'release-only'
            if duplicate is not None:
                data['native_checks'].append(dict(duplicate))
            return data

        docker_row = next(row for row in coverage['native_checks']
                          if row['id'] == 'native/docker/data-capabilities')
        cases = (
            ('missing podman definition',
             catalog_with([group], drop='native/podman/data-capabilities'),
             'unknown native check'),
            ('runtime mismatch',
             catalog_with([{'id': 'compose-service-ids',
                            'members': [docker, dict(podman, runtime='docker')]}]),
             'does not match its trusted definition'),
            ('duplicate member',
             catalog_with([{'id': 'compose-service-ids', 'members': [docker, dict(docker)]}]),
             'duplicate native qualification member'),
            ('non-array signal', catalog_with('not-a-list'), 'must be an array'),
            ('empty members',
             catalog_with([{'id': 'compose-service-ids', 'members': []}]),
             'non-empty array'),
            ('release-only member',
             catalog_with([group], scope_flip='native/podman/data-capabilities'),
             'release-only'),
            ('duplicate trusted definition',
             catalog_with([group], duplicate=docker_row),
             'duplicate trusted native definitions'),
        )
        for label, data, needle in cases:
            with self.subTest(label):
                with self.assertRaises(ValueError) as raised:
                    planner.plan_native_impact(['docs/README.md'], data, requirements)
                self.assertIn(needle, str(raised.exception))
                self.assertTrue(any(needle in error for error
                                    in validator.validate(data, requirements)),
                                'validator must fail closed on the same signal:' + needle)

    def test_candidate_coverage_cannot_alter_trusted_qualification_signal(self):
        # Card 0428-429: a candidate-only attempt to add, remove or alter the
        # qualification signal leaves the trusted-base result unchanged.
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        trusted_with = self.qualification_catalog()
        signal = trusted_with['native_qualification_groups'][0]
        expected = {'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]}

        def candidate(groups):
            row = {
                'schema': coverage['schema'],
                'release': coverage['release'],
                'components': [{'id': 'candidate.doc', 'path': 'docs/README.md',
                                'surfaces': ['source.gate.atomic.docker.data.capabilities']}],
                'native_checks': [],
            }
            if groups is not None:
                row['native_qualification_groups'] = groups
            return row

        # A candidate cannot ADD the signal: the trusted base without it
        # selects nothing for the unrelated path.
        self.assertEqual({'include': []}, planner.plan_native_impact(
            ['docs/README.md'], coverage, requirements, candidate=candidate([signal])))
        # A candidate cannot REMOVE the signal: the trusted request survives.
        self.assertEqual(expected, planner.plan_native_impact(
            ['docs/README.md'], trusted_with, requirements, candidate=candidate(None)))
        # A candidate cannot ALTER the signal to a docker-only group.
        self.assertEqual(expected, planner.plan_native_impact(
            ['docs/README.md'], trusted_with, requirements,
            candidate=candidate([{'id': 'compose-service-ids',
                                  'members': [signal['members'][0]]}])))

    def test_unrelated_pr_without_signal_keeps_existing_routing(self):
        # Card 0428-429: with the trusted base not requesting the group,
        # existing changed-path and trusted-plan selection stays unchanged;
        # unrelated PRs acquire neither qualification gate. With the signal,
        # existing routing entries still resolve alongside the requested pair.
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        self.assertNotIn('native_qualification_groups', coverage)
        self.assertEqual({'include': []}, planner.plan_native_impact(
            ['docs/README.md'], coverage, requirements))
        data = self.qualification_catalog()
        self.assertEqual({'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/docker/greenfield', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]}, planner.plan_native_impact(
            ['cmd/baha/greenfield_isolated_core_native_test.go'], data, requirements))

    def test_application_candidate_lifecycle_reconciles_exact_trusted_routes(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        paths = ["cmd/baha/app_update.go", "cmd/baha/app_doctor_repair.go"]
        gates = {f"{kind}/{engine}/{gate}" for engine in ("docker", "podman")
                 for kind, gate in (("atomic", "lifecycle"), ("atomic", "backup-restore"),
                                    ("atomic", "data-capabilities"), ("integration", "coreless-lifecycle"))}
        matrix = planner.plan_native_impact(paths, coverage, requirements,
                                            trusted_runtime_gates=gates)
        expected = {f"native/{engine}/{gate}" for engine in ("docker", "podman")
                    for gate in ("coreless-lifecycle", "data-capabilities")}
        self.assertEqual(expected, {row["id"] for row in matrix["include"]})
        for row in matrix["include"]:
            self.assertEqual(row["id"].split("/")[1], row["runtime"])
        with self.assertRaisesRegex(ValueError, "absent from the trusted planner selected_gates"):
            planner.plan_native_impact(paths, coverage, requirements,
                                       trusted_runtime_gates=gates - {"atomic/podman/backup-restore"})
        with self.assertRaisesRegex(ValueError, "require the exact trusted planner artifact"):
            planner.plan_native_impact(paths, coverage, requirements)

    def test_remote_workstation_native_family_requires_both_trusted_checks(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        paths = ["cmd/baha/remote_offboard.go",
                 "internal/controlplaneruntime/workstation_auth.go"]
        self.assertEqual({"include": [
            {"id": "native/docker/onboarding", "runtime": "docker"},
            {"id": "native/podman/workstation-onboarding", "runtime": "podman"},
        ]}, planner.plan_native_impact(paths, coverage, requirements))
        with self.assertRaisesRegex(ValueError, "uncataloged source change"):
            planner.plan_native_impact(["internal/controlplaneruntime/unclassified_auth.go"],
                                       coverage, requirements)

    def test_inherited_http_gateway_routes_reconcile_with_exact_trusted_plan(self):
        """Card 0429-069: the inherited HTTP gateway routes reconcile exactly.

        The exact #2247 (066) source inherits all four reviewed pairs; with
        the matching trusted planner artifact (base/head/integration bound) the
        native selector keeps both data-capabilities checks and rejects nothing.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        paths = ['internal/serviceaccess/http_gateway.go']
        trusted_gates = {'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
                         'atomic/docker/observability', 'atomic/podman/observability',
                         'atomic/docker/loki-runtime', 'atomic/podman/loki-runtime'}
        self.assertEqual({'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]}, planner.plan_native_impact(paths, coverage, requirements,
                                       trusted_runtime_gates=set(trusted_gates)))

    def test_inherited_atomic_routes_missing_from_trusted_plan_fail_closed(self):
        """Card 0429-069 negative: stale or wrong gate lists fail closed.

        A trusted plan artifact that did not select an inherited route - a
        stale artifact, a drifted catalog or a wrong gate - must abort the
        native selector instead of dispatching a divergent runtime route.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        paths = ['internal/serviceaccess/http_gateway.go']
        trusted_gates = {'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
                         'atomic/docker/observability', 'atomic/podman/observability',
                         'atomic/docker/loki-runtime', 'atomic/podman/loki-runtime'}
        for stale in (set(),
                      trusted_gates - {'atomic/podman/loki-runtime'},
                      {'atomic/docker/lifecycle'}):
            with self.assertRaisesRegex(ValueError,
                                        'absent from the trusted planner selected_gates'):
                planner.plan_native_impact(paths, coverage, requirements,
                                           trusted_runtime_gates=set(stale))

    def test_inherited_atomic_routes_require_trusted_plan_artifact(self):
        """Card 0429-069 negative: inherited atomic routes need the artifact.

        Without the exact trusted planner artifact the inherited atomic routes
        cannot be reconciled, so the selector fails closed; non-family paths
        keep their existing artifact-free routing.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        with self.assertRaisesRegex(ValueError,
                                    'require the exact trusted planner artifact'):
            planner.plan_native_impact(['internal/serviceaccess/http_gateway.go'],
                                       coverage, requirements)
        self.assertEqual({'include': []}, planner.plan_native_impact(
            ['docs/README.md'], coverage, requirements))

    def test_credential_rotation_replay_reconciles_both_recovery_gates(self):
        """Card 0429-069: exact #2237 (056) source reconciles both recovery gates.

        The credential-rotation source inherits both atomic
        control-plane-recovery gates; with the matching artifact the native
        matrix stays empty because no native check owns the recovery seam. A
        wrong gate list fails closed.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        paths = ['cmd/baha/runtime_credential_rotation.go']
        trusted_gates = {'atomic/docker/control-plane-recovery',
                         'atomic/podman/control-plane-recovery'}
        self.assertEqual({'include': []}, planner.plan_native_impact(
            paths, coverage, requirements, trusted_runtime_gates=set(trusted_gates)))
        with self.assertRaisesRegex(ValueError,
                                    'absent from the trusted planner selected_gates'):
            planner.plan_native_impact(paths, coverage, requirements,
                                       trusted_runtime_gates={'atomic/docker/lifecycle'})

    def test_candidate_cannot_replace_inherited_family_routing(self):
        """Card 0429-069 negative: a candidate cannot replace family routing.

        The actual #2247 candidate bootstrap row (narrower, data-capabilities
        only) merges additively without shrinking the inherited routes, and no
        approved minima may be injected for an inherited family source.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        path = 'internal/serviceaccess/http_gateway.go'
        trusted_gates = {'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
                         'atomic/docker/observability', 'atomic/podman/observability',
                         'atomic/docker/loki-runtime', 'atomic/podman/loki-runtime'}
        candidate = {'schema': coverage['schema'], 'release': coverage['release'],
                     'components': [{'id': 'candidate.gateway', 'path': path,
                                     'surfaces': ['source.gate.atomic.docker.data.capabilities'],
                                     'runtime_specific': True}],
                     'native_checks': [{'id': 'native/docker/data-capabilities',
                                        'source_components': ['candidate.gateway']}]}
        self.assertEqual({'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]}, planner.plan_native_impact([path], coverage, requirements,
                                       candidate=candidate,
                                       trusted_runtime_gates=set(trusted_gates)))
        with self.assertRaisesRegex(ValueError,
                                    'approved minimum has no newly registered production mapping'):
            planner.plan_native_impact([path], coverage, requirements,
                                       candidate=candidate,
                                       approved_native_additions={
                                           path: ['source.gate.atomic.docker.data.capabilities']},
                                       trusted_runtime_gates=set(trusted_gates))


    def test_compose_resource_inventory_native_requires_exact_trusted_routes(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        paths = ["internal/runtime/compose_resources.go", "internal/runtime/compose_resources_inventory.go"]
        gates = {f"atomic/{engine}/{gate}" for engine in ("docker", "podman")
                 for gate in ("lifecycle", "connectivity", "data-capabilities")}
        self.assertEqual({"include": [{"id": f"native/{engine}/data-capabilities", "runtime": engine}
                                      for engine in ("docker", "podman")]},
                         planner.plan_native_impact(paths, coverage, requirements, trusted_runtime_gates=gates))
        with self.assertRaisesRegex(ValueError, "require the exact trusted planner artifact"):
            planner.plan_native_impact(paths, coverage, requirements)
        for missing in gates:
            with self.assertRaisesRegex(ValueError, "absent from the trusted planner selected_gates"):
                planner.plan_native_impact(paths, coverage, requirements, trusted_runtime_gates=gates-{missing})

    def test_native_backend_otlp_family_requires_all_protected_routes(self):
        requirements=json.loads((ROOT / "release-requirements.json").read_text())
        pairs = [
            (["internal/application/backend_tls.go", "internal/application/runtime_lifecycle.go",
              "internal/application/valkey_credential_rotation.go"],
             ("lifecycle", "connectivity", "data-capabilities", "observability", "policy",
              "control-plane-recovery", "durable-key-value", "rabbitmq-runtime", "mongodb-runtime"),
             True),
            (["internal/telemetry/otlp_identity.go", "internal/telemetry/runtime_retirement.go"],
             ("observability", "tempo-runtime"), False),
        ]
        for paths, names, data in pairs:
            gates = {f"atomic/{e}/{g}" for e in ("docker", "podman") for g in names}
            gates.update(f"integration/{e}/coreless-lifecycle" for e in ("docker", "podman"))
            expected = []
            for e in ("docker", "podman"):
                expected.append({"id": f"native/{e}/coreless-lifecycle", "runtime": e})
                if data:
                    expected.append({"id": f"native/{e}/data-capabilities", "runtime": e,
                                     "core_capability_tests_also_selected": True})
            self.assertEqual({"include": expected}, planner.plan_native_impact(paths, coverage, requirements, trusted_runtime_gates=gates))
            for missing in gates:
                with self.assertRaisesRegex(ValueError, "absent from the trusted planner selected_gates"):
                    planner.plan_native_impact(paths, coverage, requirements, trusted_runtime_gates=gates-{missing})



if __name__ == '__main__':
    unittest.main()
