"""Normal release selection preserves every required check and rejects unknown ones."""
import fnmatch
import importlib.util
import json
import shutil
import subprocess
import tempfile
from pathlib import Path
import unittest
from unittest.mock import patch

ROOT = Path(__file__).parent
spec = importlib.util.spec_from_file_location('release_check_plan', ROOT / 'pre-release-check-plan.py')
plan = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plan)


class ReleaseCheckPlanTests(unittest.TestCase):
    def setUp(self):
        self.inventory = json.loads((ROOT / 'release-requirements.json').read_text())
        self.coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        self.impact = json.loads((ROOT / 'pre-release-runtime-impact.json').read_text())

    def affected(self, paths=(), demo_paths=(), **routes):
        return plan.affected_gates(paths, demo_paths, self.inventory, 'v0.4.28',
                                   self.coverage, self.impact, **routes)

    def test_missing_selection_is_not_a_full_run(self):
        with self.assertRaisesRegex(ValueError, 'explicit gate selection'):
            plan.select(self.inventory, 'v0.4.28')
        self.assertEqual(0, sum(map(len, plan.select(self.inventory, 'v0.4.28', 'none').values())))

    def test_new_release_can_inherit_affected_gate_catalog_without_own_gates(self):
        inventory = json.loads((ROOT / 'release-requirements.json').read_text())
        inventory['releases'].append('v0.4.29')
        inventory.setdefault('inherit_affected_gate_coverage', {})['v0.4.29'] = 'v0.4.28'
        self.assertFalse(any('v0.4.29' in row.get('required_for', [])
                             for row in inventory['gates']))
        selected = plan.select(inventory, 'v0.4.29', 'atomic/docker/failure')
        self.assertEqual(['failure'], selected['light_docker'])

    def test_release_docs_change_does_not_select_runtime(self):
        coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        impact = json.loads((ROOT / 'pre-release-runtime-impact.json').read_text())
        self.assertEqual([], plan.affected_gates(
            ['CHANGELOG.md', 'docs/releases/v0.4.28.md'], [], self.inventory,
            'v0.4.28', coverage, impact))

    def test_local_artifact_resolution_keeps_both_runtime_lifecycle_gates(self):
        self.assertEqual(
            ['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
            self.affected(['cmd/baha/application_artifact_resolution.go']))

    def test_browser_and_ha_follow_concrete_inputs(self):
        self.assertNotIn('integration/static/browser-terminal',
                         self.affected(['internal/application/perses_management_ui.go']))
        self.assertIn('integration/static/browser-terminal',
                      self.affected(['internal/machinehttp/terminal.go']))
        self.assertNotIn('ha/docker/observability',
                         self.affected(['internal/telemetry/otlp_interaction_trace.go']))
        self.assertIn('ha/docker/observability', self.affected(['internal/logs/realization.go']))
        self.assertIn('ha/podman/observability', self.affected(['internal/traces/tempo_ha.go']))

    def test_ha_observability_provider_inputs_are_exact(self):
        ha = {'ha/docker/observability', 'ha/podman/observability'}
        provider_paths = {
            'prometheus': 'internal/metrics/prometheus_ha_runtime_integration_test.go',
            'loki': 'internal/logs/loki_ha_runtime_integration_test.go',
            'tempo': 'internal/traces/tempo_ha.go',
            'otel': 'internal/telemetry/otlp_ha_runtime_integration_test.go',
        }
        for provider, path in provider_paths.items():
            with self.subTest(provider=provider):
                patterns = self.impact['ha_observability_inputs'][provider]
                self.assertTrue(any(fnmatch.fnmatchcase(path, pattern) for pattern in patterns))
                self.assertEqual(ha, set(self.affected([path])) & ha)
        self.assertEqual(set(), set(self.affected(
            ['internal/telemetry/otlp_interaction_trace.go'])) & ha)

    def test_keycloak_management_network_selects_both_identity_topologies(self):
        self.assertEqual({
            'atomic/docker/identity', 'atomic/podman/identity',
            'ha/docker/identity', 'ha/podman/identity',
        }, set(self.affected(['internal/identityprovider/keycloak_files.go'])))

    def test_perses_smoke_replacement_uses_its_declared_native_source(self):
        sources = ['internal/application/perses_runtime.go',
                   'internal/application/perses_runtime_test.go']
        self.assertEqual(['native/docker/perses-runtime-smoke'],
                         plan.load_coverage_resolver().resolve_native_checks(sources, self.coverage))
        self.assertTrue(plan.requires_perses_runtime(sources, self.coverage))
        self.assertFalse(plan.requires_perses_runtime(
            ['internal/telemetry/otlp_interaction_trace.go'], self.coverage))

    def test_demo_reporting_requires_affected_reporting_or_cleanup_inputs(self):
        self.assertFalse(plan.requires_demo_reporting(['tests/lib.sh']))
        for path in ('scripts/report.sh', 'scripts/acceptance.sh', 'scripts/redact-runtime-diagnostics.py',
                     'scripts/failure-runtime-diagnostics.sh', 'scripts/test_owned_runtime_diagnostics.py'):
            with self.subTest(path=path):
                self.assertTrue(plan.requires_demo_reporting([path]))

    def test_demo_core_pin_and_mcp_fixture_select_the_static_contracts(self):
        self.assertEqual(['atomic/static/config-matrix', 'atomic/static/mcp'],
                         self.affected(demo_paths=['baseharbor-core.ref']))
        self.assertEqual(['atomic/static/mcp'], self.affected(demo_paths=['tests/mcp/run.sh']))

    def test_team_authority_fixture_selects_both_runtime_executors(self):
        affected = self.affected(demo_paths=['tests/team-authority/scenario.py'])
        self.assertEqual(['atomic/docker/team-authority', 'atomic/podman/team-authority'], affected)
        selected = plan.select(self.inventory, 'v0.4.28', ','.join(affected))
        for runtime in ('docker', 'podman'):
            self.assertEqual(['team-authority'], selected['light_' + runtime])
        self.assertFalse(set(affected) & plan.available_gates(self.inventory, 'v0.4.27'))

    def test_unknown_runtime_source_fails_closed_without_runtime_fallback(self):
        with self.assertRaisesRegex(ValueError, 'precise routing'):
            self.affected(['internal/unowned/release_behavior.go'])

    def test_v0428_release_routes_keep_existing_gate_owners(self):
        routes = {
            'cmd/baha/app_doctor_collect.go': {
                'integration/docker/coreless-lifecycle',
                'integration/podman/coreless-lifecycle',
            },
            'cmd/baha/application_lifecycle_lock.go': {
                'atomic/docker/full-destroy', 'atomic/podman/full-destroy',
                'atomic/docker/reconciliation', 'atomic/podman/reconciliation',
            },
            'cmd/baha/dev_hosts.go': {'atomic/docker/guided', 'atomic/podman/guided'},
            'cmd/baha/app_repository_identity.go': {
                'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
                'integration/docker/core-bootstrap', 'integration/podman/core-bootstrap',
                'integration/static/public-contracts',
            },
            'cmd/baha/mcp_adoption_tools.go': {
                'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
                'atomic/static/mcp', 'integration/static/public-contracts',
            },
            'cmd/baha/management_remote_status.go': {'integration/static/public-contracts'},
            'cmd/baha/update_mutation.go': {'integration/static/public-contracts'},
            'internal/machine/error_surface.go': {'integration/static/public-contracts'},
        }
        for path, gates in routes.items():
            with self.subTest(path=path):
                self.assertEqual(gates, set(self.affected([path])))
        with self.assertRaisesRegex(ValueError, 'precise routing'):
            self.affected(['cmd/baha/unmapped_release_mutation.go'])

    def test_hotfix_routes_the_affected_cli_and_managed_owner_surfaces(self):
        both = ('docker', 'podman')
        bootstrap = {f'integration/{runtime}/core-bootstrap' for runtime in both}
        lifecycle = {f'atomic/{runtime}/lifecycle' for runtime in both}
        policy = {f'atomic/{runtime}/policy' for runtime in both}
        guided = {f'atomic/{runtime}/guided' for runtime in both}
        recovery = {f'atomic/{runtime}/control-plane-recovery' for runtime in both}
        authority = {f'atomic/{runtime}/team-authority' for runtime in both}
        routes = {
            'cmd/baha/openbao_operations.go': bootstrap | recovery,
            'cmd/baha/operator_membership_provider.go': bootstrap | lifecycle | policy,
            'cmd/baha/operator_tenant_bootstrap.go': bootstrap | lifecycle | policy,
            'internal/operatorauth/login.go': bootstrap | lifecycle | policy,
            'internal/operatorauth/session.go': bootstrap | guided | lifecycle | policy | authority,
            'internal/operatorauth/trust.go': bootstrap | guided | lifecycle | policy | authority,
            'cmd/baha/stack_operations.go': guided,
        }
        for path, gates in routes.items():
            with self.subTest(path=path):
                self.assertEqual(gates, set(self.affected([path])))

        fixture = 'tests/policy/reference-managed-owner.py'
        fixture_gates = guided | lifecycle | policy | {'atomic/static/config-matrix'}
        self.assertEqual(fixture_gates, set(self.affected(demo_paths=[fixture])))
        shared = 'tests/lib.sh'
        git_blobs = [b'a8037bcb5e37a6dcfeff98e39eabd431d8098cbd',
                     b'a6314ab61ffc94b72b573a3e912b236d27f34c82']
        with patch.object(plan, 'git', side_effect=git_blobs):
            overrides = plan.reviewed_transitions(
                [shared], 'v0.4.28', 'head', self.impact['reviewed_demo_changes'])
        self.assertEqual(fixture_gates | bootstrap, set(self.affected(
            demo_paths=[shared, fixture], demo_overrides=overrides)))
        with patch.object(plan, 'git', side_effect=(
            git_blobs[0], b'03af36b8e736f38b08a0fa86172ba20bba363493'
        )):
            overrides = plan.reviewed_transitions(
                [shared], 'v0.4.28', 'head', self.impact['reviewed_demo_changes'])
        self.assertEqual(fixture_gates | bootstrap, set(self.affected(
            demo_paths=[shared, fixture], demo_overrides=overrides)))
        with patch.object(plan, 'git', side_effect=[git_blobs[0], b'unreviewed']):
            overrides = plan.reviewed_transitions(
                [shared], 'v0.4.28', 'head', self.impact['reviewed_demo_changes'])
        with self.assertRaisesRegex(ValueError, 'Demo:tests/lib.sh'):
            self.affected(demo_paths=[shared, fixture], demo_overrides=overrides)

    def test_actionlint_config_requires_workflow_ci(self):
        self.assertTrue(plan.requires_workflow_ci(['.github/actionlint.yaml']))
        self.assertFalse(plan.requires_workflow_ci(['docs/releases/v0.4.28.md']))

    def test_unchanged_provider_tests_are_not_added_to_other_provider_checks(self):
        self.assertEqual(['atomic/docker/mongodb-runtime', 'atomic/podman/mongodb-runtime'],
                         self.affected(['internal/application/mongodb_management_ui_integration_test.go']))

    def test_core_bootstrap_runtime_test_selects_its_own_workflow_both_engines(self):
        self.assertTrue({'integration/docker/core-bootstrap', 'integration/podman/core-bootstrap'}
                        .issubset(self.affected(['cmd/baha/core_installation_runtime_test.go'])))

    def test_workstation_changes_select_core_bootstrap_without_archived_consumers(self):
        bootstrap = {'integration/docker/core-bootstrap', 'integration/podman/core-bootstrap'}
        for path in self.impact['workstation_onboarding_inputs']:
            with self.subTest(path=path):
                gates = set(self.affected([path]))
                self.assertTrue(bootstrap <= gates)
                self.assertFalse(any(gate.endswith('/remote-target') for gate in gates))
        self.assertTrue({'atomic/docker/team-authority', 'atomic/podman/team-authority'} <=
                        set(self.affected(['cmd/baha/onboarding_import_command.go'])))
        self.assertIn('integration/static/public-contracts', self.affected(['cmd/baha/machine_http_operations.go']))
        self.assertEqual({'atomic/docker/observability', 'atomic/podman/observability'},
                         set(self.affected(['cmd/baha/status_command.go'])))

    def test_reviewed_workflow_transition_matches_real_release_blobs(self):
        path = '.github/workflows/pre-release-runtime-suite.yml'
        routes = self.impact['reviewed_core_gate_exclusions']
        with patch.object(plan, 'git', side_effect=[
                b'fe72c7fd763d154079c873fae588a5726fe98e61',
                b'bf9e16a0f2da0f45be978d387e18bed18007c11a']):
            self.assertEqual({path: routes[path]['gates']},
                             plan.reviewed_transitions([path], 'v0.4.27', 'HEAD', routes))

    def test_core_review_excludes_the_workflow_source_only(self):
        workflow = '.github/workflows/pre-release-runtime-suite.yml'
        cases = self.impact['reviewed_core_gate_exclusions'][workflow]['gates']
        self.assertIn('atomic/docker/failure', self.affected([workflow]))
        self.assertNotIn('atomic/docker/failure', self.affected(
            [workflow], core_exclusions={workflow: cases}))
        self.assertIn('atomic/docker/failure', self.affected(
            [workflow], ['tests/failure/run.sh'], core_exclusions={workflow: cases}))

    def test_reviewed_demo_reporting_transition_does_not_select_runtime(self):
        path = 'tests/lib.sh'
        route = self.impact['reviewed_demo_changes'][path][0]
        with patch.object(plan, 'git', side_effect=[route['from_blob'].encode(), route['to_blob'].encode()]):
            overrides = plan.reviewed_transitions(
                [path], 'old', 'new', self.impact['reviewed_demo_changes'])
        self.assertEqual({path: []}, overrides)
        self.assertFalse(plan.requires_demo_reporting([path]))
        self.assertEqual([], self.affected(demo_paths=[path, 'scripts/report.sh'], demo_overrides=overrides))
        with patch.object(plan, 'git', side_effect=[route['from_blob'].encode(), b'unreviewed']):
            self.assertEqual({}, plan.reviewed_transitions(
                [path], 'old', 'new', self.impact['reviewed_demo_changes']))
        with self.assertRaisesRegex(ValueError, 'Demo:tests/lib.sh'):
            self.affected(demo_paths=[path])

    def test_demo_cleanup_changes_select_failure_and_full_destroy_on_both_runtimes(self):
        wrapper = 'scripts/acceptance.sh'
        diagnostics = 'scripts/failure-runtime-diagnostics.sh'
        fixture = 'scripts/test_owned_runtime_diagnostics.py'
        reviewed = self.impact['reviewed_demo_changes']
        gates = sorted(f'atomic/{runtime}/{check}' for runtime in ('docker', 'podman')
                       for check in ('failure', 'full-destroy'))
        transitions = {
            wrapper: reviewed[wrapper][1],
            diagnostics: reviewed[diagnostics],
            fixture: reviewed[fixture][-1],
        }
        for path, route in transitions.items():
            previous = route['from_blob'].encode()
            candidates = route.get('to_blobs', [route.get('to_blob')])
            for blob in candidates:
                with self.subTest(path=path, candidate=blob):
                    current = blob.encode()
                    with patch.object(plan, 'git', side_effect=[previous, current]):
                        overrides = plan.reviewed_transitions([path], 'old', 'new', reviewed)
                    self.assertEqual(gates, self.affected(demo_paths=[path], demo_overrides=overrides))
                    for unreviewed in ((b'other-base', current), (previous, b'other-candidate')):
                        with patch.object(plan, 'git', side_effect=unreviewed):
                            overrides = plan.reviewed_transitions([path], 'old', 'new', reviewed)
                        if path in (diagnostics, fixture):
                            self.assertEqual(gates, self.affected(demo_paths=[path], demo_overrides=overrides))
                        else:
                            with self.assertRaisesRegex(ValueError, 'release impact needs precise routing'):
                                self.affected(demo_paths=[path], demo_overrides=overrides)

        self.assertEqual(gates, self.affected(demo_paths=[diagnostics]))

        historical = reviewed[wrapper][0]
        blobs = [historical['from_blob'].encode(), historical['to_blob'].encode()]
        with patch.object(plan, 'git', side_effect=blobs):
            overrides = plan.reviewed_transitions([wrapper], 'old', 'new', reviewed)
        self.assertEqual([], self.affected(demo_paths=[wrapper], demo_overrides=overrides))
        with patch.object(plan, 'git', side_effect=blobs):
            with self.assertRaisesRegex(ValueError, 'ambiguous reviewed transition'):
                plan.reviewed_transitions([wrapper], 'old', 'new', {wrapper: [historical, historical]})

    def test_demo_terminal_cleanup_status_routes_without_blob_bindings(self):
        path = 'scripts/acceptance.sh'
        original = b'''cleanup() {
  skip_full_destroy_cleanup=0
  if [ "$status" -eq 0 ] \\
    && [ "${last_gate_activity:-}" = "${last_executed_gate:-}" ] \\
    && [ "${last_executed_gate_status:-}" = "PASS" ] \\
    && [ "${gate_failure_seen:-0}" -eq 0 ] \\
    && [ ! -e "$state_root" ]; then
    skip_full_destroy_cleanup=1
  fi
}
trap cleanup EXIT
'''
        status = b'''  terminal_cleanup_eligible=0
  if [ "$status" -eq 0 ] && [ "${gate_failure_seen:-0}" -eq 0 ]; then
    terminal_cleanup_eligible=1
  elif [ "$status" -eq 1 ] && [ "${gate_failure_seen:-0}" -eq 1 ] \\
    && [ "${last_executed_gate:-}" = "full-destroy" ]; then
    terminal_cleanup_eligible=1
  fi
  if [ "$terminal_cleanup_eligible" -eq 1 ] \\
'''
        candidate = original.replace(b'  if [ "$status" -eq 0 ] \\\n', status).replace(
            b'    && [ "${gate_failure_seen:-0}" -eq 0 ] \\\n', b'')
        with patch.object(plan, 'git', side_effect=[original, candidate]):
            overrides = plan.demo_terminal_cleanup_route([path], 'old', 'new', None)
        self.assertEqual(set(plan.DEMO_CLEANUP_GATES), set(self.affected(demo_paths=[path], demo_overrides=overrides)))
        for unsafe in (
            candidate.replace(b'&& [ ! -e "$state_root" ]', b'&& [ true ]'),
            candidate.replace(b'terminal_cleanup_eligible=0', b'source other-script'),
            candidate + b'echo later-change\n',
        ):
            with self.subTest(unsafe=unsafe), patch.object(plan, 'git', side_effect=[original, unsafe]):
                overrides = plan.demo_terminal_cleanup_route([path], 'old', 'new', None)
                self.assertEqual({}, overrides)
                with self.assertRaisesRegex(ValueError, 'release impact needs precise routing'):
                    self.affected(demo_paths=[path], demo_overrides=overrides)

    def test_ci_sources_do_not_select_duplicate_runtime_gate(self):
        self.assertNotIn('atomic/static/ci-fast-check',
                         self.affected(['scripts/ci-fast-check.sh', 'scripts/test_pre_release_check_plan.py']))

    def test_targeted_selection_runs_only_requested_checks(self):
        result = plan.select(self.inventory, 'v0.4.26', 'atomic/docker/lifecycle,integration/static/live-console')
        self.assertEqual(['lifecycle'], result['light_docker'])
        self.assertEqual(['integration/static/live-console'], result['integration'])
        self.assertEqual(2, sum(map(len, result.values())))

    def test_v0428_declares_only_its_documented_atomic_and_static_gates(self):
        # Keep the existing lifecycle gates and add a separate team check for
        # each runtime without changing required gates for the prior release.
        self.assertIn('v0.4.28', self.inventory['releases'])
        v0427 = {g['id'] for g in self.inventory['gates'] if 'v0.4.27' in g.get('required_for', [])}
        v0428 = {g['id'] for g in self.inventory['gates'] if 'v0.4.28' in g.get('required_for', [])}
        expected_atomic = {f'atomic/{runtime}/{name}'
                           for runtime in ('docker', 'podman')
                           for name in ('guided', 'lifecycle', 'policy', 'connectivity', 'reconciliation',
                                        'failure', 'full-destroy', 'team-authority')}
        self.assertEqual(v0428, {'atomic/static/ci-fast-check', 'atomic/static/mcp'} | expected_atomic)
        self.assertTrue({'atomic/docker/failure'} & v0427)
        selected = plan.select(self.inventory, 'v0.4.28', 'atomic/static/ci-fast-check')
        self.assertEqual(['ci-fast-check'], selected['static'])
        self.assertEqual(1, sum(map(len, selected.values())))
        workflow = (ROOT.parent / '.github/workflows/pre-release-runtime-suite.yml').read_text()
        self.assertIn('ci-fast-check) bash scripts/ci-fast-check.sh ;;', workflow)

    def test_uncatalogued_static_gate_fails_with_id_and_fix(self):
        with tempfile.TemporaryDirectory() as directory:
            temp = Path(directory)
            shutil.copy(ROOT / 'pre-release-check-plan.py', temp)
            inventory = json.loads((ROOT / 'release-requirements.json').read_text())
            inventory['gates'].append({
                'id': 'atomic/static/test-uncatalogued',
                'required_for': ['v0.4.28'],
                'jobs': ['static_gates'],
            })
            (temp / 'release-requirements.json').write_text(json.dumps(inventory))
            result = subprocess.run(
                ['python3', str(temp / 'pre-release-check-plan.py'), '--tag', 'v0.4.28',
                 '--only-gates', 'atomic/static/test-uncatalogued'],
                text=True, capture_output=True, check=False,
            )
        self.assertNotEqual(0, result.returncode)
        self.assertIn('atomic/static/test-uncatalogued', result.stderr)
        self.assertIn('register each ID in STATIC and the pre-release-runtime-suite dispatch', result.stderr)

    def test_missing_duplicate_or_unknown_selection_cannot_pass(self):
        for request in ['unknown', 'atomic/docker/lifecycle,atomic/docker/lifecycle', ' atomic/docker/lifecycle', ',']:
            with self.subTest(request=request), self.assertRaises(ValueError):
                plan.select(self.inventory, 'v0.4.26', request)
        self.inventory['gates'].append({'id':'atomic/docker/new-unimplemented-check','required_for':['v0.4.26']})
        with self.assertRaisesRegex(ValueError, 'missing release-suite executor'):
            plan.select(self.inventory, 'v0.4.26', 'atomic/docker/new-unimplemented-check')


if __name__ == '__main__':
    unittest.main()
