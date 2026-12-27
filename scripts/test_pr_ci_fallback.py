"""Unknown valid source receives real checks; invalid source cannot be exempted."""
import copy
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import yaml

ROOT = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('planner', ROOT / 'pr-gate-plan.py')
planner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(planner)
CATALOG = json.loads((ROOT / 'release-requirements.json').read_text())
GATE_MAPPING = json.loads((ROOT / 'pr-gate-map-v1.json').read_text())
advisory_spec = importlib.util.spec_from_file_location(
    'candidate_advisory', ROOT / 'pr-candidate-advisory.py')
candidate_advisory = importlib.util.module_from_spec(advisory_spec)
advisory_spec.loader.exec_module(candidate_advisory)
final_spec = importlib.util.spec_from_file_location(
    'required_final', ROOT / 'pr-required-final.py')
required_final = importlib.util.module_from_spec(final_spec)
final_spec.loader.exec_module(required_final)
native_spec = importlib.util.spec_from_file_location('native_plan', ROOT / 'pr-native-gate-plan.py')
native_plan = importlib.util.module_from_spec(native_spec)
native_spec.loader.exec_module(native_plan)


def changes(path):
    return {'target_base_sha': 'a'*40, 'head_sha': 'b'*40, 'merge_base_sha': 'c'*40,
            'integration_sha': 'd'*40, 'broad_required': False, 'reasons': [],
            'changes': [{'status': 'modified', 'path': path}]}


class ConservativeFallbackTests(unittest.TestCase):
    def test_advisory_delta_runs_new_or_changed_commands_not_owner_text(self):
        base = {'schema': 'baseharbor.pr-gate-plan/v1',
                'required_validation_checks': [
                    {'id': 'existing', 'owner': 'old label', 'command': 'go test ./...'}]}
        candidate = {'schema': 'baseharbor.pr-gate-plan/v1',
                     'required_validation_checks': [
                         {'id': 'existing', 'owner': 'renamed label', 'command': 'go test ./...'},
                         {'id': 'changed', 'owner': 'same ID, new implementation',
                          'command': 'go test ./internal/application'},
                         {'id': 'new', 'owner': 'new validation', 'command': 'go vet ./...'}]}
        self.assertEqual(['changed', 'new'],
                         [row['id'] for row in candidate_advisory.added_checks(base, candidate)])

    def test_candidate_advisory_executes_and_reports_each_candidate_command(self):
        results = candidate_advisory.execute_checks([
            {'id': 'candidate-pass', 'command': 'printf candidate-pass'},
            {'id': 'candidate-fail', 'command': 'printf candidate-fail; exit 3'},
            {'id': 'candidate-setup-error'},
        ], ROOT, os.environ.copy())
        self.assertEqual(['candidate-pass', 'candidate-fail', 'candidate-setup-error'],
                         [row['id'] for row in results])
        self.assertEqual([0, 3, 2], [row['returncode'] for row in results])
        self.assertIn('candidate-pass', results[0]['output'])
        self.assertIn('candidate-fail', results[1]['output'])
        self.assertIn('no executable command', results[2]['output'])

    def test_candidate_advisory_main_replans_exact_diff_and_reports_empty_delta(self):
        source_diff = changes('docs/guide.md')
        source_diff['target_base_sha'] = subprocess.check_output(
            ['git', 'rev-parse', 'HEAD'], cwd=ROOT.parent, text=True).strip()
        base_plan = planner.plan(source_diff, CATALOG, GATE_MAPPING,
                                 context_repository='mcpdev80/baseharbor',
                                 context_target_branch='develop')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            base_path = root / 'base-plan.json'
            diff_path = root / 'diff.json'
            summary_path = root / 'summary.md'
            workflow_jobs = root / 'workflow-jobs.json'
            base_path.write_text(json.dumps(base_plan))
            diff_path.write_text(json.dumps(source_diff))
            with patch.dict(os.environ, {
                    'GITHUB_REPOSITORY': 'mcpdev80/baseharbor',
                    'GITHUB_BASE_REF': 'develop'}):
                result = candidate_advisory.main([
                    '--base-plan', str(base_path), '--diff', str(diff_path),
                    '--repository', str(ROOT.parent), '--summary', str(summary_path),
                    '--workflow-jobs', str(workflow_jobs)])
            self.assertEqual(0, result, summary_path.read_text())
            self.assertIn('Candidate checks selected: none', summary_path.read_text())
            self.assertEqual([], json.loads(workflow_jobs.read_text()))

    def test_cataloged_go_change_uses_its_package_and_runtime_checks(self):
        result = planner.plan(changes('cmd/baha/app_broker.go'), CATALOG, GATE_MAPPING)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertTrue(result['package_validation_required'])
        self.assertNotIn('fallback_used', result)
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])
        self.assertFalse({'go-unit-tests', 'go-vet', 'go-build'} &
                         {row['id'] for row in result['required_validation_checks']})

    def test_remote_consent_helper_uses_focused_plan(self):
        path = 'scripts/ci-pr-remote-consent-runtime.sh'
        result = planner.plan(changes(path), CATALOG, GATE_MAPPING)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        self.assertEqual([], result['selected_gates'])
        self.assertEqual({
            'pr-planner-tests', 'ci-policy', 'ci-executor-tests',
            'receipt-execution-tests',
        }, {row['id'] for row in result['required_validation_checks']})

    def test_unregistered_github_action_remains_fail_closed(self):
        result = planner.plan(
            changes('.github/actions/unregistered/action.yml'), CATALOG, GATE_MAPPING)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['broad_required'])
        self.assertIn('unknown impact for .github/actions/unregistered/action.yml',
                      result['unresolved_coverage'])

    def test_same_pr_coverage_adds_a_precise_source_route(self):
        trusted_catalog = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        source = 'internal/coreupdate/ha_spilo_compose.go'
        # This test models a source with no trusted-base owner. The integrated
        # catalog may already contain the route (for example after #1891), so
        # remove only this exact row from the planner's trusted input too.
        trusted_catalog['components'] = [row for row in trusted_catalog['components']
                                         if row.get('path') != source]
        candidate_catalog = copy.deepcopy(trusted_catalog)
        candidate_catalog['components'].append({
            'id': 'source.internal_coreupdate_ha_spilo_compose_go',
            'path': source,
            'surfaces': ['source.gate.atomic.docker.data.capabilities'],
        })
        # Review finding 0428-356: the additive route requires the Owner
        # trusted native minimum for the new production source, and the
        # candidate must satisfy and bind it.
        candidate_catalog['native_checks'] = [
            {**row, 'source_components': [*row.get('source_components', []),
                                          'source.internal_coreupdate_ha_spilo_compose_go']}
            if row.get('id') == 'native/docker/data-capabilities' else row
            for row in candidate_catalog['native_checks']
        ]
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory)
            (fixture_root / 'pr-gate-coverage.json').write_text(
                json.dumps(trusted_catalog))
            (fixture_root / 'pr-native-source-minima.json').write_text(json.dumps({
                'schema': 'baseharbor.pr-native-source-minima/v1',
                'minima': [{'path': source,
                            'surfaces': ['source.gate.atomic.docker.data.capabilities']}],
            }))
            shutil.copy2(ROOT / 'validate-pr-gate-coverage.py', fixture_root)
            with patch.object(planner, 'ROOT', fixture_root):
                result = planner.plan(changes(source), CATALOG, GATE_MAPPING,
                                      candidate_coverage=candidate_catalog)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])

    def test_spilo_cutover_keeps_trusted_area_and_native_obligations(self):
        source = 'internal/coreupdate/ha_spilo_compose.go'
        source_id = 'source.internal_coreupdate_ha_spilo_compose_go'
        other_source = 'cmd/baha/application_provider_authorization.go'
        product_diff = changes(source)
        product_diff['changes'].extend(changes(other_source)['changes'])
        paths = [source, other_source]
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())

        omitted = copy.deepcopy(trusted)
        omitted['components'] = [row for row in omitted['components'] if row['path'] != source]
        for check in omitted['native_checks']:
            check['source_components'] = [item for item in check['source_components']
                                          if item != source_id]
        narrowed = copy.deepcopy(trusted)
        component = next(row for row in narrowed['components'] if row['path'] == source)
        component['surfaces'] = ['source.gate.atomic.docker.data.capabilities']
        component['runtime_specific'] = False
        for check in narrowed['native_checks']:
            if check['runtime'] == 'podman':
                check['source_components'] = [item for item in check['source_components']
                                              if item != source_id]

        expected_area = [
            'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
            'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle',
        ]
        expected_native = [
            f'native/{runtime}/{name}'
            for runtime in ('docker', 'podman')
            for name in ('core-ha-cutover-rollback', 'coreless-lifecycle', 'environment-destroy')
        ]
        for name, candidate in [('complete', trusted), ('omitted', omitted), ('narrowed', narrowed)]:
            with self.subTest(candidate=name):
                result = planner.plan(product_diff, CATALOG, GATE_MAPPING,
                                      candidate_coverage=candidate)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertEqual(expected_area, result['selected_gates'])
                matrix = native_plan.plan_native_impact(paths, trusted, CATALOG, candidate)
                self.assertEqual(expected_native, [row['id'] for row in matrix['include']])

        workflow = yaml.safe_load((ROOT.parent / '.github/workflows/ci.yml').read_text())
        final = next(step['run'] for step in workflow['jobs']['pr_selected_final']['steps']
                     if step.get('name') == 'Require selected native acceptance before merge')
        for selection, jobs, accepted in (
                ('success', 'success', True), ('success', '', False),
                ('success', 'skipped', False), ('success', 'failure', False),
                ('failure', 'success', False)):
            with self.subTest(selection=selection, jobs=jobs):
                env = dict(os.environ, NATIVE_SELECTION=selection,
                           NATIVE_REQUIRED=str(bool(matrix['include'])).lower(), NATIVE_RESULT=jobs)
                self.assertEqual(accepted, subprocess.run(['bash', '-c', final], env=env).returncode == 0)

    def test_unknown_product_is_rejected_not_falled_back(self):
        # Fail-loud guard (card 0428-242): a changed source with no declared
        # catalog owner must abort with exit != 0, never resolve to a broad
        # false-pass. The conservative fallback never runs for an uncataloged
        # source.
        with self.assertRaises(ValueError) as ctx:
            planner.plan(changes('internal/newarea/feature.go'), CATALOG, GATE_MAPPING,
                         conservative_fallback=True)
        self.assertIn('internal/newarea/feature.go', str(ctx.exception))
        self.assertNotIn('fallback_used', str(ctx.exception))

    def test_unknown_metadata_does_not_trigger_go_or_runtime_tests(self):
        known = planner.plan(changes('docs/guide.md'), CATALOG, GATE_MAPPING)
        self.assertEqual('resolved', known['coverage_status'])
        unknown = planner.plan(changes('NOTICE'), CATALOG, GATE_MAPPING)
        self.assertEqual('unresolved', unknown['coverage_status'])
        self.assertNotIn('fallback_used', unknown)
        self.assertEqual([], unknown['selected_gates'])

    def test_v0427_demo_pin_uses_only_exact_source_validation(self):
        # The v0.4.27 demo-ref pin is a documented release-metadata path handled
        # by the docs/release gating; with the fail-loud guard it must remain a
        # targeted, resolved candidate rather than a broad fallback.
        result = planner.plan(changes('docs/releases/v0.4.27.demo-ref'), CATALOG, GATE_MAPPING,
                              conservative_fallback=True)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertNotIn('fallback_used', result)
        self.assertEqual([], result['selected_gates'])
        self.assertEqual(['demo-source-pin-validation'],
                         [row['id'] for row in result['required_validation_checks']])

    def test_v0427_demo_pin_rename_or_mixed_change_stays_conservative(self):
        source = changes('docs/releases/v0.4.27.demo-ref')
        source['changes'].append({'status': 'modified', 'path': 'docs/guide.md'})
        result = planner.plan(source, CATALOG, GATE_MAPPING, conservative_fallback=True)
        self.assertNotIn('fallback_used', result)

    def test_invalid_source_and_missing_catalog_checks_remain_errors(self):
        for edit in ({'broad_required': True}, {'head_sha': 'bad'},
                     {'changes': [{'status': 'modified', 'path': '../escape.go'}]}):
            result = planner.plan({**changes('cmd/baha/app_broker.go'), **edit}, CATALOG,
                                  GATE_MAPPING, conservative_fallback=True)
            self.assertEqual('unresolved', result['coverage_status'])
        catalog = copy.deepcopy(CATALOG)
        catalog['gates'] = [g for g in catalog['gates'] if g['id'] != 'atomic/podman/lifecycle']
        with self.assertRaisesRegex(ValueError, 'invalid trusted PR gate coverage catalog'):
            planner.plan(changes('cmd/baha/app_broker.go'), catalog, GATE_MAPPING,
                         conservative_fallback=True)

    def test_uncataloged_source_is_rejected_by_the_planner_cli(self):
        # card 0428-242: a real uncataloged source aborts the planner with exit
        # != 0 (no broad false-pass), unlike the former fallback path.
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'diff.json'
            path.write_text(json.dumps(changes('internal/newarea/a.go')))
            result = subprocess.run(['python3', str(ROOT / 'pr-gate-plan.py'),
                                     '--diff', str(path)],
                                    env={**os.environ, 'GITHUB_REPOSITORY': 'mcpdev80/baseharbor',
                                         'GITHUB_BASE_REF': 'develop'},
                                    capture_output=True, text=True)
            self.assertNotEqual(0, result.returncode)
            self.assertIn('internal/newarea/a.go', result.stderr)
            self.assertIn('scripts/pr-gate-coverage.json', result.stderr)

    def test_deleted_source_with_base_cataloged_sibling_resolves_planner_green(self):
        # card 0428-253 (precedent #1789, advisory job 137410039120): replaying
        # the #1789-shaped candidate diff as the trusted pr-diff-base.py emits
        # it. The two #1789 scripts/ edits are identical-to-base file removals
        # (catalog row + native-gate tuple): git diff --name-status reports
        # nothing for them, so they are NOT diff entries. What IS there is the
        # dead build-tagged test file, DELETED, plus the modified cataloged
        # sibling. Deletion classification must resolve it by deletion - the
        # base catalog at target_base_sha still owned the row (3939aa5ea), and
        # the sibling's catalog membership proves the change set is a real
        # source edit - so the candidate-added advisory job replans green
        # while the required base plan stays untouched.
        deleted_source = 'internal/metrics/perses_dashboards_promql_test.go'
        sibling = 'internal/metrics/perses_dashboards_test.go'
        candidate_head = subprocess.run(
            ['git', '-C', str(ROOT.parent), 'rev-parse', 'HEAD'],
            capture_output=True, text=True, check=True).stdout.strip()
        diff = {'target_base_sha': 'a'*40, 'head_sha': candidate_head, 'merge_base_sha': 'c'*40,
                'integration_sha': 'd'*40, 'broad_required': False, 'reasons': [],
                'changes': [{'status': 'deleted', 'path': deleted_source},
                            {'status': 'modified', 'path': sibling}]}
        # Candidate catalog (current checkout): the #1789 removal already
        # landed, so the deleted row is gone and the sibling is cataloged.
        current = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        self.assertIsNone(next((row for row in current['components']
                                if row.get('path') == deleted_source), None))
        self.assertTrue(any(row.get('path') == sibling for row in current['components']))
        # The removed row existed in the base catalog, at the exact #1789
        # merge commit on develop (e8acf7405).
        base_text = subprocess.run(
            ['git', '-C', str(ROOT.parent), 'show',
             'e8acf7405^:scripts/pr-gate-coverage.json'],
            capture_output=True, text=True).stdout
        if not base_text:
            self.skipTest('the #1789 base commit is not in this checkout')
        base = json.loads(base_text)
        self.assertTrue(any(row.get('path') == deleted_source
                            for row in base['components']))
        base_sha = subprocess.run(
            ['git', '-C', str(ROOT.parent), 'rev-parse', 'e8acf7405^'],
            capture_output=True, text=True).stdout.strip()
        # Trusted runner context, exact #1789 base SHA: plan() resolves the
        # exemption through the base catalog at target_base_sha (rule (b)),
        # exactly as the trusted advisory job computes it.
        result = planner.plan(
            {**diff, 'target_base_sha': base_sha},
            CATALOG, GATE_MAPPING, repository=str(ROOT.parent),
            context_repository='mcpdev80/baseharbor',
            context_target_branch='develop', conservative_fallback=True)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        # The deletion itself selects no gates; the cataloged sibling path
        # still selects its observability gates.
        self.assertEqual(['atomic/docker/observability', 'atomic/podman/observability'],
                         result['selected_gates'])
        # An ordinary Go test is package-discovered even when the trusted
        # base catalog cannot be consulted. The uncataloged source guard is
        # reserved for product sources and native/integration tests; it must
        # not reject this ordinary test deletion or lose the sibling gates.
        unknown_context = planner.plan(diff, CATALOG, GATE_MAPPING,
                                       repository=str(ROOT.parent))
        self.assertEqual('resolved', unknown_context['coverage_status'])
        self.assertEqual([], unknown_context['unresolved_coverage'])
        self.assertTrue(unknown_context['package_validation_required'])
        self.assertFalse(unknown_context['broad_required'])
        self.assertEqual(['atomic/docker/observability', 'atomic/podman/observability'],
                         unknown_context['selected_gates'])

    def test_lone_deleted_uncataloged_source_still_fails_loud(self):
        for path in ('internal/newarea/a.go', 'internal/newarea/a_native_test.go'):
            with self.subTest(path=path):
                candidate_diff = changes(path)
                candidate_diff['changes'][0]['status'] = 'deleted'
                with self.assertRaises(ValueError) as ctx:
                    planner.plan(candidate_diff, CATALOG, GATE_MAPPING,
                                 conservative_fallback=True)
                self.assertIn(path, str(ctx.exception))
                self.assertIn('scripts/pr-gate-coverage.json', str(ctx.exception))

    def test_deleted_ordinary_go_test_keeps_package_validation(self):
        candidate_diff = changes('internal/metrics/perses_dashboards_promql_test.go')
        candidate_diff['changes'][0]['status'] = 'deleted'
        result = planner.plan(candidate_diff, CATALOG, GATE_MAPPING)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertTrue(result['package_validation_required'])
        self.assertEqual([], result['selected_gates'])

    def test_format_checks_changed_files_without_blocking_on_unchanged_debt(self):
        if shutil.which('gofmt') is None:
            self.skipTest('gofmt is not installed in this environment')
        ci = yaml.safe_load((ROOT.parent/'.github/workflows/ci.yml').read_text())
        steps = ci['jobs']['source_format']['steps']
        self.assertEqual(0, steps[0]['with']['fetch-depth'])
        # The format check is not necessarily the job's last step: the exact
        # Darwin build/vet selection is appended after it. Select the format
        # step by name so this test never exercises the wrong command.
        format_steps = [step for step in steps
                        if step.get('name') == 'Check source format and readability']
        self.assertEqual(1, len(format_steps))
        command = format_steps[0]['run']
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            def git(*args):
                return subprocess.check_output(['git', '-C', str(repo), *args], text=True).strip()
            git('init', '-q')
            git('config', 'user.email', 'test@example.invalid')
            git('config', 'user.name', 'CI test')
            (repo/'unchanged.go').write_text('package sample;func Bad( ){ }\n')
            (repo/'changed.go').write_text('package sample\n')
            git('add', '.')
            git('commit', '-qm', 'base')
            base = git('rev-parse', 'HEAD')
            (repo/'changed.go').write_text('package sample\n\nfunc Good() {}\n')
            git('add', '.')
            git('commit', '-qm', 'candidate')
            head = git('rev-parse', 'HEAD')
            # The event base can predate newer target commits. Formatting must
            # compare the actual merge parent, excluding new target-only debt.
            git('checkout', '--detach', '-q', base)
            (repo/'target-only.go').write_text('package sample;func TargetBad( ){ }\n')
            git('add', '.')
            git('commit', '-qm', 'advance target')
            target = git('rev-parse', 'HEAD')
            tree = git('merge-tree', '--write-tree', target, head).splitlines()[0]
            candidate = git('commit-tree', tree, '-p', target, '-p', head, '-m', 'PR integration')
            git('checkout', '--detach', '-q', candidate)
            # Readability has its own regression suite; exercise this real Git/gofmt step.
            (repo/'scripts').mkdir()
            (repo/'scripts/source-readability-audit.sh').write_text('exit 0\n')
            env = {**os.environ, 'BASE_SHA': base, 'INTEGRATION_SHA': candidate,
                   'RUNNER_TEMP': directory, 'HEAD_SHA': head}
            result = subprocess.run(['bash', '-euo', 'pipefail', '-c', command], cwd=repo,
                                    env=env, capture_output=True, text=True)
            self.assertEqual(0, result.returncode, result.stdout + result.stderr)
            git('checkout', '--detach', '-q', head)
            env['INTEGRATION_SHA'] = head
            result = subprocess.run(['bash', '-euo', 'pipefail', '-c', command], cwd=repo,
                                    env=env, capture_output=True, text=True)
            self.assertEqual(0, result.returncode, result.stdout + result.stderr)
            git('checkout', '--detach', '-q', candidate)
            env['INTEGRATION_SHA'] = candidate
            (repo/'changed.go').write_text('package sample;func Bad( ){ }\n')
            result = subprocess.run(['bash', '-euo', 'pipefail', '-c', command], cwd=repo,
                                    env=env, capture_output=True, text=True)
            self.assertNotEqual(0, result.returncode)
            self.assertIn('changed.go', result.stdout)
            env['BASE_SHA'] = 'missing-ref'
            result = subprocess.run(['bash', '-euo', 'pipefail', '-c', command], cwd=repo,
                                    env=env, capture_output=True, text=True)
            self.assertNotEqual(0, result.returncode)

    def test_workflow_tests_ready_updates_without_duplicate_develop_push(self):
        ci = yaml.safe_load((ROOT.parent/'.github/workflows/ci.yml').read_text())
        trigger = ci.get('on', ci.get(True))
        self.assertNotIn('develop', trigger['push']['branches'])
        self.assertTrue({'synchronize', 'ready_for_review'} <= set(trigger['pull_request']['types']))
        for name in ('pr_plan', 'pr_validations', 'pr_focused', 'pr_selected_final'):
            self.assertIn('draft == false', ci['jobs'][name]['if'])
        self.assertIn('draft == false', ci['jobs']['source_format']['if'])
        self.assertIn('draft == false', ci['jobs']['pr_native_impact']['if'])
        self.assertIn('draft == false', ci['jobs']['pr_native_selected']['if'])
        self.assertIn('pr_native_impact', ci['jobs']['pr_native_selected']['needs'])
        self.assertIn('fromJSON(needs.pr_native_impact.outputs.matrix)',
                      ci['jobs']['pr_native_selected']['strategy']['matrix'])
        self.assertIn('scripts/ci-native-pr-gate.sh',
                      str(ci['jobs']['pr_native_selected']['steps']))
        self.assertIn('pr_native_selected', ci['jobs']['pr_selected_final']['needs'])
        self.assertIn('source_format', ci['jobs']['pr_selected_final']['needs'])


class ApprovedSamePRAdvisoryContract(unittest.TestCase):
    def test_exact_native_minima_are_replayed_from_committed_snapshots(self):
        source = 'internal/application/provider_preferences.go'
        surfaces = ['source.gate.integration.docker.coreless.lifecycle',
                    'source.gate.integration.podman.coreless.lifecycle']
        with tempfile.TemporaryDirectory() as tmp:
            repository = Path(tmp)
            scripts = repository / 'scripts'
            scripts.mkdir()
            minima = scripts / 'pr-native-source-minima.json'
            schema = json.loads((ROOT / minima.name).read_text())['schema']

            def git(*args):
                return subprocess.check_output(
                    ['git', '-C', tmp, '-c', 'user.name=CI Test',
                     '-c', 'user.email=ci@example.invalid', *args], text=True).strip()

            def commit_minima(entries):
                minima.write_text(json.dumps({'schema': schema, 'minima': entries}))
                git('add', str(minima))
                git('commit', '-qm', 'Native minima fixture')
                return git('rev-parse', 'HEAD')

            git('init', '-q')
            base = commit_minima([])
            head = commit_minima([{'path': source, 'surfaces': surfaces}])
            identities = {'target_base_sha': base, 'head_sha': head, 'integration_sha': head}
            diff = {**identities, 'changes': [{'path': source, 'status': 'modified'}]}
            plan = {**identities, 'schema': 'baseharbor.pr-gate-plan/v1',
                    'coverage_status': 'resolved'}
            path = repository / 'pr-plan.json'

            with patch.dict(os.environ, {'BASE_SHA': base, 'HEAD_SHA': head,
                                         'INTEGRATION_SHA': head}):
                path.write_text(json.dumps({**plan, 'approved_native_minima_additions':
                                            {source: surfaces}}))
                minima.write_text('The uncommitted file must not affect the result.')
                self.assertEqual(({}, {source: surfaces}),
                                 planner.advisory_native_minima(path, diff, {}, repository))
                path.write_text(json.dumps(plan))
                with self.assertRaisesRegex(ValueError, 'lacks exact trusted native minima'):
                    planner.advisory_native_minima(path, diff, {}, repository)
                path.write_text(json.dumps({**plan, 'approved_native_minima_additions':
                                            {source: surfaces[:1]}}))
                with self.assertRaisesRegex(ValueError, 'differ from trusted PR plan'):
                    planner.advisory_native_minima(path, diff, {}, repository)

    def test_advisory_rejects_divergent_trusted_head_before_reading_sources(self):
        fields = {'target_base_sha': 'a' * 40, 'head_sha': 'b' * 40,
                  'integration_sha': 'c' * 40}
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'pr-plan.json'
            path.write_text(json.dumps({**fields, 'head_sha': 'd' * 40,
                                        'schema': 'baseharbor.pr-gate-plan/v1',
                                        'coverage_status': 'resolved'}))
            with self.assertRaisesRegex(ValueError, 'trusted identity mismatch: head_sha'):
                with patch.dict(os.environ, {'BASE_SHA': fields['target_base_sha'],
                                             'HEAD_SHA': fields['head_sha'],
                                             'INTEGRATION_SHA': fields['integration_sha']}):
                    planner.advisory_native_minima(path, fields, {})


if __name__ == '__main__':
    unittest.main()
