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


def changes(path):
    return {'target_base_sha': 'a'*40, 'head_sha': 'b'*40, 'merge_base_sha': 'c'*40,
            'integration_sha': 'd'*40, 'broad_required': False, 'reasons': [],
            'changes': [{'status': 'modified', 'path': path}]}


class ConservativeFallbackTests(unittest.TestCase):
    def test_same_pr_source_uses_additive_candidate_coverage_with_broad_floor(self):
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        candidate = copy.deepcopy(trusted)
        candidate['components'].append({
            'id': 'source.internal_coreupdate_ha_spilo_compose_go',
            'path': 'internal/coreupdate/ha_spilo_compose.go',
            'surfaces': ['source.gate.atomic.docker.data.capabilities',
                         'source.gate.atomic.podman.data.capabilities'],
        })
        result = planner.plan(
            changes('internal/coreupdate/ha_spilo_compose.go'),
            CATALOG, GATE_MAPPING, conservative_fallback=True,
            candidate_coverage=candidate)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('atomic/docker/data-capabilities', result['selected_gates'])
        self.assertTrue({'go-unit-tests', 'go-vet', 'go-build'} <=
                        {row['id'] for row in result['required_validation_checks']})

    def test_candidate_cannot_replace_trusted_gates_or_existing_source_ownership(self):
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        candidate = copy.deepcopy(trusted)
        candidate['gates'] = []
        candidate['packages'] = []
        candidate['components'] = [{
            'id': 'source.internal_coreupdate_ha_spilo_compose_go',
            'path': 'internal/coreupdate/ha_spilo_compose.go',
            'surfaces': ['source.gate.atomic.docker.data.capabilities'],
        }]
        merged = planner.candidate_source_additions(
            trusted, candidate, ['internal/coreupdate/ha_spilo_compose.go'], CATALOG)
        self.assertEqual(trusted['gates'], merged['gates'])
        self.assertEqual(trusted['packages'], merged['packages'])
        self.assertEqual(trusted['components'], merged['components'][:-1])

    def test_mixed_pr_keeps_trusted_existing_gate_when_candidate_removes_it(self):
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        candidate = copy.deepcopy(trusted)
        candidate['components'] = [{
            'id': 'source.internal_coreupdate_ha_spilo_compose_go',
            'path': 'internal/coreupdate/ha_spilo_compose.go',
            'surfaces': ['source.gate.atomic.docker.observability'],
        }]
        candidate['gates'] = []
        diff = changes('cmd/baha/app_broker.go')
        diff['changes'].append({'status': 'added',
                                'path': 'internal/coreupdate/ha_spilo_compose.go'})
        result = planner.plan(diff, CATALOG, GATE_MAPPING,
                              conservative_fallback=True, candidate_coverage=candidate)
        self.assertIn('atomic/docker/data-capabilities', result['selected_gates'])
        self.assertIn('atomic/docker/observability', result['selected_gates'])

    def test_candidate_workflow_is_backward_compatible_and_uses_verified_candidate(self):
        ci = yaml.safe_load((ROOT.parent / '.github/workflows/ci.yml').read_text())
        step = next(step for step in ci['jobs']['pr_plan']['steps']
                    if step.get('id') == 'plan')
        script = step['run']
        self.assertIn('pr-gate-plan.py" --help', script)
        self.assertIn('$INTEGRATION_SHA:scripts/pr-gate-coverage.json', script)
        self.assertIn('--candidate-coverage', script)
        self.assertIn('candidate_args[@]', script)

    def test_focused_static_gates_have_artifact_directory(self):
        ci = yaml.safe_load((ROOT.parent / '.github/workflows/ci.yml').read_text())
        steps = ci['jobs']['pr_focused_union_gate']['steps']
        static = next(step for step in steps
                      if step.get('name') == 'Prepare exact Demo checkout for static gates')
        self.assertIn('mkdir -p "$RUNNER_TEMP/pr-union-artifacts"', static['run'])
        self.assertIn('ARTIFACT_DIR=$RUNNER_TEMP/pr-union-artifacts', static['run'])

    def test_candidate_cannot_remove_trusted_area_floor(self):
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        candidate = copy.deepcopy(trusted)
        path = 'internal/coreupdate/ha_spilo_compose.go'
        candidate['components'].append({
            'id': 'source.internal_coreupdate_ha_spilo_compose_go',
            'path': path, 'surfaces': ['source.gate.atomic.docker.observability'],
        })
        area_gates, native = planner._coverage_module().trusted_new_source_floor(
            [path], trusted)
        release_only = {'atomic/static/shell-ux', 'atomic/static/ci-fast-check',
                        'atomic/static/mcp'}
        expected = {row['id'] for row in trusted['gates']
                    if row.get('selection_scope', 'focused') == 'focused'
                    and row['id'] not in release_only
                    and not row['id'].startswith('journey/')}
        self.assertEqual(expected, set(area_gates))
        self.assertTrue(native)
        result = planner.plan(changes(path), CATALOG, GATE_MAPPING,
                              conservative_fallback=True, candidate_coverage=candidate)
        self.assertTrue(set(area_gates) <= set(result['selected_gates']))

    def test_unknown_source_floor_has_an_executable_pr_stage(self):
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        candidate = copy.deepcopy(trusted)
        path = 'internal/coreupdate/ha_spilo_compose.go'
        candidate['components'].append({
            'id': 'source.internal_coreupdate_ha_spilo_compose_go',
            'path': path,
            'surfaces': ['source.gate.atomic.docker.data.capabilities',
                         'source.gate.atomic.podman.data.capabilities'],
        })
        plan = planner.plan(changes(path), CATALOG, GATE_MAPPING,
                            conservative_fallback=True, candidate_coverage=candidate)
        plan['required_consumer_dependencies'] = []
        stage_spec = importlib.util.spec_from_file_location(
            'stage_boundary', ROOT / 'pr-stage-boundary.py')
        stage = importlib.util.module_from_spec(stage_spec)
        stage_spec.loader.exec_module(stage)
        staged = stage.stage(plan)
        self.assertEqual('resolved', staged['coverage_status'])
        self.assertTrue(staged['selected_gates'])

    def test_candidate_source_rejects_unknown_or_missing_trusted_gate(self):
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        candidate = copy.deepcopy(trusted)
        path = 'internal/coreupdate/ha_spilo_compose.go'
        candidate['components'].append({
            'id': 'source.internal_coreupdate_ha_spilo_compose_go',
            'path': path, 'surfaces': ['candidate.untrusted.surface'],
        })
        with self.assertRaises(ValueError):
            planner.candidate_source_additions(trusted, candidate, [path], CATALOG)
        unchanged = planner.candidate_source_additions(
            trusted, candidate, ['internal/new/missing.go'], CATALOG)
        self.assertEqual(trusted['components'], unchanged['components'])

    def test_missing_candidate_source_row_uses_trusted_floor(self):
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        path = 'internal/new/missing.go'
        result = planner.plan(changes(path), CATALOG, GATE_MAPPING,
                              conservative_fallback=True, candidate_coverage=trusted)
        area, native = planner._coverage_module().trusted_new_source_floor([path], trusted)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertTrue(set(area) <= set(result['selected_gates']))
        self.assertEqual(set(native), set(result['trusted_native_floor']))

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

    def test_candidate_only_gate_without_executable_route_fails(self):
        # card 0428-357: a candidate-only gate with an unsupported runtime or a
        # malformed manifest entry fails closed. The advisory now drives
        # candidate gates blocking through the manifest, so an unsupported gate
        # set with candidate-only gates still fails closed on the manifest.
        diff = changes('scripts/new_ci_check.py')
        base = {'schema': 'baseharbor.pr-gate-plan/v1',
                'target_base_sha': diff['target_base_sha'],
                'head_sha': diff['head_sha'], 'integration_sha': diff['integration_sha'],
                'coverage_status': 'resolved', 'required_validation_checks': [],
                'selected_gates': []}
        candidate = {**base, 'selected_gates': ['atomic/docker/data-capabilities']}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            base_path, diff_path, summary = root/'base.json', root/'diff.json', root/'summary.md'
            base_path.write_text(json.dumps(base))
            diff_path.write_text(json.dumps(diff))
            output = subprocess.CompletedProcess([], 0, json.dumps(candidate))
            # The repository dir is empty: no candidate manifest is present, so
            # the advisory fails closed on the missing required manifest.
            with patch.object(candidate_advisory, 'run', return_value=output):
                rc = candidate_advisory.main([
                    '--base-plan', str(base_path), '--diff', str(diff_path),
                    '--repository', str(root), '--summary', str(summary)])
            self.assertEqual(1, rc)
            self.assertIn('FAIL', summary.read_text())

    def test_failed_candidate_added_validation_blocks(self):
        diff = changes('scripts/new_ci_check.py')
        base = {'schema': 'baseharbor.pr-gate-plan/v1',
                'target_base_sha': diff['target_base_sha'],
                'head_sha': diff['head_sha'], 'integration_sha': diff['integration_sha'],
                'coverage_status': 'resolved', 'required_validation_checks': [],
                'selected_gates': []}
        candidate = {**base, 'required_validation_checks': [
            {'id': 'new-check', 'command': 'exit 17'}]}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            base_path, diff_path, summary = root/'base.json', root/'diff.json', root/'summary.md'
            base_path.write_text(json.dumps(base))
            diff_path.write_text(json.dumps(diff))
            outputs = [subprocess.CompletedProcess([], 0, json.dumps(candidate)),
                       subprocess.CompletedProcess([], 17, 'failed candidate check')]
            with patch.object(candidate_advisory, 'run', side_effect=outputs):
                rc = candidate_advisory.main([
                    '--base-plan', str(base_path), '--diff', str(diff_path),
                    '--repository', str(ROOT.parent), '--summary', str(summary)])
            self.assertEqual(1, rc)
            self.assertIn('FAIL', summary.read_text())

    def test_candidate_advisory_main_replans_exact_diff_and_reports_empty_delta(self):
        # card 0428-357: a docs/scripts-only candidate diff with no candidate
        # manifest bootstrap and no candidate-added validation checks reports
        # that the trusted base plan remains the only merge requirement.
        source_diff = changes('docs/guide.md')
        base_plan = planner.plan(source_diff, CATALOG, GATE_MAPPING,
                                 context_repository='mcpdev80/baseharbor',
                                 context_target_branch='develop')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            base_path = root / 'base-plan.json'
            diff_path = root / 'diff.json'
            summary_path = root / 'summary.md'
            base_path.write_text(json.dumps(base_plan))
            diff_path.write_text(json.dumps(source_diff))
            with patch.dict(os.environ, {
                    'GITHUB_REPOSITORY': 'mcpdev80/baseharbor',
                    'GITHUB_BASE_REF': 'develop'}):
                result = candidate_advisory.main([
                    '--base-plan', str(base_path), '--diff', str(diff_path),
                    '--repository', str(ROOT.parent), '--summary', str(summary_path)])
            self.assertEqual(0, result)
            text = summary_path.read_text()
            self.assertIn('trusted base plan remains', text)

    def test_legacy_base_fallback_passes_broad_checks_when_candidate_adds_new_vocabulary(self):
        # A stacked PR can carry a newer candidate catalog than its lane base.
        # A cataloged CLI source reaches the broad Go fallback (card 0428-242),
        # rather than parsing candidate-only IDs.
        base_plan = planner.plan(
            changes('cmd/baha/app_broker.go'), CATALOG, GATE_MAPPING,
            conservative_fallback=True)
        self.assertEqual('resolved', base_plan['coverage_status'])
        self.assertTrue(base_plan['fallback_used'])
        base_checks = {row['id'] for row in base_plan['required_validation_checks']}
        self.assertTrue({'go-unit-tests', 'go-vet', 'go-build'} <= base_checks)
        self.assertEqual(['atomic/docker/data-capabilities'], base_plan['selected_gates'])

        candidate_plan = {**base_plan,
                          'selected_gates': ['atomic/new-runtime/lifecycle'],
                          'required_validation_checks': [
                              *base_plan['required_validation_checks'],
                              {'id': 'candidate-new-check', 'owner': 'candidate'}]}
        self.assertEqual([{'id': 'candidate-new-check', 'owner': 'candidate'}],
                         candidate_advisory.added_checks(base_plan, candidate_plan))

        # The cataloged CLI source reaches the broad Go fallback and selects its
        # own data-capabilities gate; required_final verifies only the trusted
        # base plan's declared job results.
        needs = {name: {'result': 'success'} for name in required_final.BASE_JOBS}
        needs['pr_unit_shards'] = {'result': 'success'}
        needs.update({
            'pr_candidate': {'result': 'success'},
            'pr_runner_interface': {'result': 'success'},
            'pr_runtime_selected': {'result': 'success'},
            'pr_demo_pin': {'result': 'success'},
        })
        base_plan['required_consumer_dependencies'] = ['core', 'demo']
        self.assertEqual([], required_final.verify(base_plan, needs))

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

    def test_broad_fallback_subsumes_only_identical_small_go_checks(self):
        # A cataloged CLI production source reaches the broad Go fallback, but
        # must not rerun the same CLI tests and build. app_broker.go is a
        # cataloged runtime-impact CLI source, the representative cataloged
        # product source (card 0428-242 fail-loud: cataloged sources resolve).
        result = planner.plan(changes('cmd/baha/app_broker.go'), CATALOG, GATE_MAPPING,
                              conservative_fallback=True)
        ids = [check['id'] for check in result['required_validation_checks']]
        self.assertEqual('resolved', result['coverage_status'])
        self.assertTrue(result['fallback_used'])
        self.assertTrue({'go-unit-tests', 'go-vet', 'go-build'} <= set(ids))
        self.assertFalse({'cli-package-tests', 'cli-guided-tests',
                          'cli-vet', 'cli-build', 'source-contracts',
                          'capability-package-tests', 'cli-gofmt'} & set(ids))
        # The cataloged source selects its own data-capabilities gate.
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])

    def test_broad_fallback_keeps_broad_go_checks_for_cataloged_cli_source(self):
        # A cataloged CLI source reaches the broad Go fallback; the fallback
        # keeps the broad go-unit/vet/build checks for the candidate.
        result = planner.plan(changes('cmd/baha/app_broker.go'), CATALOG, GATE_MAPPING,
                              conservative_fallback=True)
        ids = {check['id'] for check in result['required_validation_checks']}
        self.assertEqual('resolved', result['coverage_status'])
        self.assertTrue(result['fallback_used'])
        self.assertTrue({'go-unit-tests', 'go-vet', 'go-build'} <= ids)
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])

    def test_known_docs_remain_targeted_and_unknown_metadata_does_not_boot_runtimes(self):
        # docs/guide.md is a cataloged docs source and resolves via the docs
        # path; an unknown metadata file (NOTICE) is not source code and stays
        # out of the fail-loud guard, resolving to the broad fallback.
        known = planner.plan(changes('docs/guide.md'), CATALOG, GATE_MAPPING, conservative_fallback=True)
        self.assertNotIn('fallback_used', known)
        unknown = planner.plan(changes('NOTICE'), CATALOG, GATE_MAPPING, conservative_fallback=True)
        self.assertEqual('resolved', unknown['coverage_status'])
        self.assertTrue(unknown['fallback_used'])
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
        self.assertTrue(result['fallback_used'])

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
        diff = {'target_base_sha': 'a'*40, 'head_sha': 'b'*40, 'merge_base_sha': 'c'*40,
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
        # Unknown runner context (no authenticated repository/target branch):
        # rule (b) never fires and the deletion stays uncataloged, so the
        # fail-loud guard aborts - the fixture SHA is never consulted.
        with self.assertRaises(ValueError) as ctx:
            planner.plan(diff, CATALOG, GATE_MAPPING,
                         repository=str(ROOT.parent))
        self.assertIn('uncataloged source change', str(ctx.exception))

    def test_lone_deleted_uncataloged_source_still_fails_loud(self):
        # The deletion exemption is never a deletion blanket: a change set
        # whose ONLY entry is a DELETED uncataloged source (here the dead
        # #1789 file, but with nothing else that proves a deliberate source
        # edit) is still an uncataloged source change. It must abort the
        # planner - fail-closed behavior (card 0428-242) survives this
        # card's fix.
        candidate_diff = {'target_base_sha': 'a'*40, 'head_sha': 'b'*40,
                          'merge_base_sha': 'c'*40, 'integration_sha': 'd'*40,
                          'broad_required': False, 'reasons': [],
                          'changes': [{'status': 'deleted',
                                       'path': 'internal/metrics/perses_dashboards_promql_test.go'}]}
        with self.assertRaises(ValueError) as ctx:
            planner.plan(candidate_diff, CATALOG, GATE_MAPPING,
                         conservative_fallback=True)
        self.assertIn('internal/metrics/perses_dashboards_promql_test.go',
                      str(ctx.exception))
        self.assertIn('scripts/pr-gate-coverage.json', str(ctx.exception))
        # Same for a source that never had a catalog row at all.
        never_cataloged = {**candidate_diff, 'changes': [
            {'status': 'deleted', 'path': 'internal/newarea/a.go'}]}
        with self.assertRaises(ValueError) as ctx:
            planner.plan(never_cataloged, CATALOG, GATE_MAPPING,
                         conservative_fallback=True)
        self.assertIn('internal/newarea/a.go', str(ctx.exception))

    def test_format_checks_changed_files_without_blocking_on_unchanged_debt(self):
        if shutil.which('gofmt') is None:
            self.skipTest('gofmt is not installed in this environment')
        ci = yaml.safe_load((ROOT.parent/'.github/workflows/ci.yml').read_text())
        steps = ci['jobs']['source_format']['steps']
        self.assertEqual(0, steps[0]['with']['fetch-depth'])
        command = steps[-1]['run']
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


if __name__ == '__main__':
    unittest.main()
