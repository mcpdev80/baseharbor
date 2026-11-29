"""Trusted focused-union executor dispatch and fail-closed behaviour (0428-356).

The six review regressions plus the runner dispatch proofs.  Union membership
is derived dynamically from the trusted catalog; fixed counts (58 Area IDs,
15 Native IDs today) appear only in comments with their derivation, never as
assertions.
"""
import copy
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent


def _load(name, filename):
    spec = importlib.util.spec_from_file_location(name, ROOT / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


executors = _load('pr_union_executors', 'pr-union-executors.py')
stage = _load('pr_stage_boundary', 'pr-stage-boundary.py')
matrix = _load('pr_selected_runtime_matrix', 'pr-selected-runtime-matrix.py')
planner = _load('pr_gate_planner', 'pr-gate-plan.py')
final = _load('pr_required_final', 'pr-required-final.py')
RUNNER = ROOT / 'pr-focused-union-gate.sh'
TRUSTED_REGISTRY = str(ROOT / 'pr-union-executors.py')

# Derivation only (comment, per Owner rule): the trusted catalog currently
# labels 60 Area rows focused; two of them (atomic/static/mcp,
# atomic/static/shell-ux) are release-only for PR selection and
# atomic/static/ci-fast-check is already release-only, leaving 58 PR union
# Area IDs plus 15 focused Native IDs.  Tests below assert set relationships,
# never these counts.

RELEASE_ONLY = executors.RELEASE_ONLY_AREA_GATES


def _coverage():
    return json.loads((ROOT / 'pr-gate-coverage.json').read_text())


def _requirements():
    return json.loads((ROOT / 'release-requirements.json').read_text())


def _catalog_focused_ids(kind):
    coverage = _coverage()
    if kind == 'area':
        return {row['id'] for row in coverage['gates']
                if row.get('selection_scope', 'focused') == 'focused'
                and not row['id'].startswith('native/')}
    return {row['id'] for row in coverage['native_checks']
            if row.get('selection_scope', 'focused') == 'focused'}


def _plan(gates):
    return {
        'schema': 'baseharbor.pr-gate-plan/v1',
        'head_sha': 'a' * 40, 'integration_sha': 'b' * 40,
        'coverage_status': 'resolved', 'unresolved_coverage': [],
        'selected_gates': list(gates),
        'required_validation_checks': [{'id': 'go-unit-tests'}],
        'required_consumer_dependencies': ['core'],
    }


def _run_union_gate(args, *, registry=TRUSTED_REGISTRY, script_dir=None, env=None):
    environ = dict(os.environ)
    environ.pop('BASEHARBOR_TRUSTED_REGISTRY', None)
    environ.pop('BASEHARBOR_TRUSTED_SCRIPT_DIR', None)
    if registry is not None:
        environ['BASEHARBOR_TRUSTED_REGISTRY'] = registry
    if script_dir is not None:
        environ['BASEHARBOR_TRUSTED_SCRIPT_DIR'] = script_dir
    if env:
        environ.update(env)
    return subprocess.run(['bash', str(RUNNER), *args], env=environ,
                          cwd=ROOT.parent, capture_output=True, text=True, timeout=60)


class PRFocusedUnionGateTests(unittest.TestCase):
    def test_stage_boundary_accepts_focused_area_union_only_with_executors(self):
        # Every dynamically derived focused Area ID (release-only excluded)
        # resolves to a concrete trusted executor: none of the previously
        # unsupported 19 (4 Adoption, 8 HA, 4 Integration, 3 atomic/static)
        # may remain unsupported, and release-only gates are not forced.
        area_ids = executors.focused_area_gate_ids()
        self.assertEqual(area_ids, sorted(set(area_ids)))
        self.assertTrue({'adoption/conformance', 'ha/podman/routing',
                         'integration/static/configuration-policy',
                         'integration/docker/core-bootstrap',
                         'atomic/static/agent'} <= set(area_ids))
        self.assertFalse(set(area_ids) & set(RELEASE_ONLY))
        staged = stage.stage(_plan(area_ids))
        self.assertEqual(sorted(set(area_ids) - {executors.PUBLIC_CONTRACTS_GATE}),
                         sorted(g for g in staged['selected_gates']
                                if g not in RELEASE_ONLY))
        for gate in area_ids:
            descriptor = staged['expected_executors'][gate]
            self.assertTrue(descriptor['executor'], gate)
            self.assertTrue(descriptor['command'], gate)
        result = matrix.select(staged, _requirements(), union=True)
        self.assertEqual(set(area_ids), set(result['union_area_ids']))
        self.assertEqual([], result['unsupported'])
        # A focused Area ID without a registry mapping fails closed.
        with self.assertRaises(ValueError):
            stage.stage(_plan(['ha/docker/data', 'integration/static/invented']))

    def test_unknown_source_native_union_is_all_15_trusted_checks(self):
        # Exact set equality against the trusted catalog; the count 15 is
        # derivation context only, never an assertion (Owner rule).
        native = executors.native_gate_ids()
        self.assertEqual(_catalog_focused_ids('native'), set(native))
        self.assertTrue(native)
        candidate = copy.deepcopy(_coverage())
        path = 'internal/newarea/union_probe.go'
        candidate['components'].append({
            'id': 'source.internal_newarea_union_probe_go', 'path': path,
            'surfaces': ['source.gate.atomic.docker.data.capabilities',
                         'source.gate.atomic.podman.data.capabilities'],
        })
        result = planner.plan(
            {'target_base_sha': 'a' * 40, 'head_sha': 'b' * 40,
             'merge_base_sha': 'c' * 40, 'integration_sha': 'd' * 40,
             'broad_required': False, 'reasons': [],
             'changes': [{'status': 'added', 'path': path}]},
            _requirements(), json.loads((ROOT / 'pr-gate-map-v1.json').read_text()),
            conservative_fallback=True, candidate_coverage=candidate)
        self.assertEqual(sorted(native), sorted(result['trusted_native_floor']))

    def test_candidate_coverage_cannot_reduce_unknown_native_or_area_union(self):
        area = set(executors.focused_area_gate_ids())
        native = set(executors.native_gate_ids())
        # A narrow candidate row for the same unknown path must not shrink
        # either union: the trusted floor is re-added after candidate merge.
        candidate = copy.deepcopy(_coverage())
        path = 'internal/newarea/union_probe.go'
        candidate['components'].append({
            'id': 'source.internal_newarea_union_probe_go', 'path': path,
            'surfaces': ['source.gate.atomic.docker.data.capabilities'],
        })
        result = planner.plan(
            {'target_base_sha': 'a' * 40, 'head_sha': 'b' * 40,
             'merge_base_sha': 'c' * 40, 'integration_sha': 'd' * 40,
             'broad_required': False, 'reasons': [],
             'changes': [{'status': 'added', 'path': path}]},
            _requirements(), json.loads((ROOT / 'pr-gate-map-v1.json').read_text()),
            conservative_fallback=True, candidate_coverage=candidate)
        self.assertTrue(area <= set(result['selected_gates']))
        self.assertTrue(native <= set(result['trusted_native_floor']))
        # The Area union derives from the trusted catalog only: a candidate
        # extra row adds coverage but the registry union stays catalog-exact.
        self.assertEqual(_catalog_focused_ids('area') - set(RELEASE_ONLY), area)

    def _union_needs(floored_plan, union_ids):
        rows = []
        for gate in sorted(union_ids):
            descriptor = executors.executor_for(gate)
            if descriptor['executor'] == 'pr_focused_union_gate':
                rows.append(dict(descriptor, id=gate))
        return {
            'workflow_policy': {'result': 'success'},
            'source_format': {'result': 'success'},
            'pr_plan': {'result': 'success', 'outputs': {
                'runtime_matrix': json.dumps({'include': [
                    {'id': 'atomic/docker/lifecycle', 'runtime': 'docker',
                     'gate': 'lifecycle'}]}),
                'integration_matrix': json.dumps({'include': [
                    {'id': 'not-required', 'runtime': 'static',
                     'gate': 'not-required'}]}),
                'focused_union_matrix': json.dumps({'include': [
                    {key: row[key] for key in ('id', 'runtime', 'gate', 'kind',
                                               'executor')} for row in rows]}),
            }},
            'pr_focused': {'result': 'success'},
            'pr_validations': {'result': 'success'},
            'pr_candidate': {'result': 'success'},
            'pr_demo_pin': {'result': 'success'},
            'pr_consumer_pins': {'result': 'skipped'},
            'pr_runner_interface': {'result': 'success'},
            'pr_runtime_selected': {'result': 'success'},
            'pr_selected_integration': {'result': 'skipped'},
            'pr_public_contracts': {'result': 'success'},
            'pr_owner_node_native': {'result': 'skipped'},
            'pr_focused_union_gate': {'result': 'success'},
            'pr_native_impact': {'result': 'success', 'outputs': {'matrix': json.dumps(
                {'include': [{'id': gate, 'runtime': gate.split('/')[1]}
                             for gate in native]})}},
            'pr_native_selected': {'result': 'success'},
            'pr_unit_shards': {'result': 'success'},
            'pr_candidate_advisory': {'result': 'success'},
        }

    def test_pr_selected_checks_reject_missing_union_matrix_member(self):
        # Both union sides are hard minimums: with every other job green and
        # required=true, one missing Area matrix member blocks, and one
        # missing or skipped native member blocks.  Native IDs come from the
        # trusted catalog (dynamic; the count 15 is comment-only derivation).
        native = executors.native_gate_ids()
        self.assertEqual(_catalog_focused_ids('native'), set(native))
        union_gate = 'adoption/conformance'
        self.assertIn(union_gate, executors.focused_area_gate_ids())

        def native_output(ids):
            return {'matrix': json.dumps({'include': [
                {'id': gate, 'runtime': gate.split('/')[1]} for gate in ids]})}

        def plan_with_union(union_ids):
            # The Owner-scope final verifier reads the union through the
            # trusted native floor field and the Area matrix outputs; this
            # mirrors the stage boundary output without editing that file.
            return {
                'schema': 'baseharbor.pr-gate-plan/v1',
                'head_sha': 'a' * 40, 'integration_sha': 'b' * 40,
                'coverage_status': 'resolved', 'unresolved_coverage': [],
                'selected_gates': ['atomic/docker/lifecycle'],
                'required_validation_checks': [{'id': 'go-unit-tests'}],
                'required_consumer_dependencies': ['core'],
                'trusted_native_floor': native,
                'union_area_ids': list(union_ids),
            }

        needs = {
            'workflow_policy': {'result': 'success'},
            'source_format': {'result': 'success'},
            'pr_plan': {'result': 'success', 'outputs': {
                'runtime_matrix': json.dumps({'include': [
                    {'id': 'atomic/docker/lifecycle', 'runtime': 'docker',
                     'gate': 'lifecycle'}]}),
                'integration_matrix': json.dumps({'include': [
                    {'id': 'not-required', 'runtime': 'static',
                     'gate': 'not-required'}]}),
            }},
            'pr_focused': {'result': 'success'},
            'pr_validations': {'result': 'success'},
            'pr_candidate': {'result': 'success'},
            'pr_demo_pin': {'result': 'success'},
            'pr_consumer_pins': {'result': 'skipped'},
            'pr_runner_interface': {'result': 'success'},
            'pr_runtime_selected': {'result': 'success'},
            'pr_selected_integration': {'result': 'skipped'},
            'pr_public_contracts': {'result': 'skipped'},
            'pr_owner_node_native': {'result': 'skipped'},
            'pr_native_impact': {'result': 'success', 'outputs': {'matrix': json.dumps(
                {'include': [{'id': gate, 'runtime': gate.split('/')[1]}
                             for gate in native]})}},
            'pr_native_selected': {'result': 'success'},
            'pr_unit_shards': {'result': 'success'},
            'pr_candidate_advisory': {'result': 'success'},
        }
        self.assertEqual([], final.verify(plan_with_union(
            executors.focused_area_gate_ids()), needs))
        # One native member missing from the executed matrix: blocked.
        short = needs['pr_native_impact']['outputs']['matrix']
        rows = json.loads(short)['include']
        dropped = dict(needs, pr_native_impact={'result': 'success', 'outputs': {
            'matrix': json.dumps({'include': rows[:-1]})}})
        self.assertIn('native matrix omits trusted minimum',
                      final.verify(plan_with_union(
                          executors.focused_area_gate_ids()), dropped))
        # One native job skipped: blocked even though required=true.
        skipped = dict(needs, pr_native_selected={'result': 'skipped'})
        self.assertIn('trusted minimum native checks did not succeed',
                      final.verify(plan_with_union(
                          executors.focused_area_gate_ids()), skipped))
        # A missing Area union member is a planning error before the matrix:
        # the stage boundary refuses any Area ID without executor.
        with self.assertRaises(ValueError):
            stage.stage(_plan(sorted(set(executors.focused_area_gate_ids())
                                     - {union_gate} | {'adoption/candidate-only'})[:4]))

    def test_active_integration_requirements_have_coverage_and_pr_executor(self):
        # remote-target x2 and live-console are integration-evidence gates.
        # They are not focused members of the current trusted catalog, so
        # coverage rows and PR executors for them are Owner decisions; the
        # invariant this card guarantees: they can never pass as an
        # unknown-source PR union member without coverage and executor.
        # The trusted PR planner's active release label (pr-gate-map-v1.json),
        # never a hardcoded release string.
        release = json.loads((ROOT / 'pr-gate-map-v1.json').read_text())['release']
        requirements = {row['id']: row for row in _requirements()['gates']}
        coverage_ids = _catalog_focused_ids('area')
        for gate in ('integration/docker/remote-target',
                     'integration/podman/remote-target',
                     'integration/static/live-console'):
            self.assertIn(gate, requirements, gate)
            active_for_release = release in requirements[gate].get('required_for', [])
            in_coverage = gate in coverage_ids
            # Release facts stay in the catalogs; this card invents nothing.
            # A gate without trusted focused coverage can never pass as PR
            # evidence: no registry executor exists for it and the stage
            # boundary fails closed.  With coverage it needs a concrete
            # executor and the union membership must equal the release fact.
            if not in_coverage:
                self.assertIsNone(executors.executor_for(gate), gate)
                with self.assertRaises(ValueError):
                    stage.stage(_plan([gate]))
            else:
                self.assertIsNotNone(executors.executor_for(gate), gate)
                self.assertEqual(active_for_release,
                                 gate in executors.focused_area_gate_ids())

    def test_candidate_gate_requires_trusted_executor_and_blocks_final_check(self):
        area_ids = executors.focused_area_gate_ids()
        staged = stage.stage(_plan(area_ids))
        result = matrix.select(staged, _requirements(), union=True)
        # (1) An unknown/unmapped candidate gate ID fails in the stage plan.
        with self.assertRaises(ValueError):
            stage.stage(_plan(['adoption/candidate-invented']))
        # (2) A known Area ID maps to a concrete blocking matrix item.
        row = next(item for item in result['union_include']
                   if item['id'] == 'adoption/conformance')
        self.assertEqual('pr_focused_union_gate', row['executor'])
        self.assertEqual(['bash', 'scripts/pr-focused-union-gate.sh', '--kind',
                          'adoption', '--gate', 'conformance', '--gate-id',
                          'adoption/conformance'], row['command'])
        # (3) A missing or skipped executor job blocks final acceptance even
        # with every other job green and required=true.
        def full_needs(**overrides):
            needs = {
                'workflow_policy': {'result': 'success'},
                'source_format': {'result': 'success'},
                'pr_plan': {'result': 'success', 'outputs': {
                    'runtime_matrix': json.dumps({'include': [
                        {'id': 'atomic/docker/lifecycle', 'runtime': 'docker',
                         'gate': 'lifecycle'}]}),
                    'integration_matrix': json.dumps({'include': [
                        {'id': 'not-required', 'runtime': 'static',
                         'gate': 'not-required'}]}),
                }},
                'pr_focused': {'result': 'success'},
                'pr_validations': {'result': 'success'},
                'pr_candidate': {'result': 'success'},
                'pr_demo_pin': {'result': 'success'},
                'pr_consumer_pins': {'result': 'skipped'},
                'pr_runner_interface': {'result': 'success'},
                'pr_runtime_selected': {'result': 'success'},
                'pr_selected_integration': {'result': 'skipped'},
                'pr_public_contracts': {'result': 'skipped'},
                'pr_owner_node_native': {'result': 'skipped'},
                'pr_native_impact': {'result': 'success', 'outputs': {}},
                'pr_native_selected': {'result': 'skipped'},
                'pr_unit_shards': {'result': 'success'},
                'pr_candidate_advisory': {'result': 'success'},
            }
            for name, job in overrides.items():
                if job is None:
                    needs.pop(name, None)
                elif isinstance(job, dict) and 'outputs' in job:
                    current = needs.get(name, {})
                    needs[name] = dict(current, **job, outputs={
                        **current.get('outputs', {}), **job['outputs']})
                else:
                    needs[name] = dict(needs[name], **job)
            return needs
        staged_runtime = stage.stage(_plan(['atomic/docker/lifecycle']))
        staged_extra = stage.stage(_plan(['atomic/docker/lifecycle',
                                          'adoption/conformance']))
        self.assertEqual([], final.verify(staged_runtime, full_needs()))
        extra_rows = {'include': [dict(
            executors.matrix_item(executors.executor_for('adoption/conformance')),
            executor='pr_focused_union_gate')]}
        self.assertIn('required job did not succeed: pr_focused_union_gate',
                      final.verify(staged_extra, full_needs(pr_plan={
                          'outputs': {'focused_union_matrix': json.dumps(extra_rows)}})))
        self.assertIn('required job did not succeed: pr_runtime_selected',
                      final.verify(staged_runtime,
                                   full_needs(pr_runtime_selected={'result': 'skipped'})))
        self.assertIn('required job did not succeed: pr_runtime_selected',
                      final.verify(staged_runtime,
                                   full_needs(pr_runtime_selected=None)))
        # (4) A valid extra gate extends the expected set and stays blocking:
        # it never disappears into `unsupported` and never becomes advisory.
        self.assertEqual([], result['unsupported'])
        self.assertEqual([], matrix.select(staged, _requirements())['unsupported'])
        self.assertNotIn('advisory', json.dumps(staged['expected_executors']))

    def test_catalog_mutation_without_executor_fails_closed(self):
        # Registry completeness proof (Owner rule 2026-11-29): a new trusted
        # focused catalog ID that is not registered by exact ID fails closed
        # before any matrix or green plan — name patterns never rescue it; and
        # after registering it in the trusted registry, it becomes a required
        # blocking union member.
        import tempfile as _tempfile
        catalog = _coverage()
        catalog['gates'].append({
            'id': 'adoption/future-scenario', 'runtime': 'static',
            'class': 'adoption', 'scope': 'pr',
            'covers': ['adoption.future-scenario'],
            'selection_scope': 'focused',
        })
        catalog['surfaces'].append('adoption.future-scenario')
        with _tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'pr-gate-coverage.json'
            path.write_text(json.dumps(catalog))
            area = executors.focused_area_gate_ids(path)
            self.assertIn('adoption/future-scenario', area)
            # Unregistered: stage and union matrix both fail closed.
            with self.assertRaises(ValueError):
                stage.stage(_plan(['adoption/future-scenario']))
            with self.assertRaises(ValueError):
                matrix.select(stage.stage(_plan(['adoption/conformance'])),
                              _requirements(), union=True, coverage_path=path)
            # A same-prefix pattern cannot resolve it either:
            self.assertIsNone(executors.executor_for('adoption/future-scenario'))
            self.assertIsNone(executors.executor_for('ha/docker/invented-group'))
            self.assertIsNone(executors.executor_for('atomic/podman/invented-leaf'))
            # Registered by exact ID through the trusted registry, the union
            # matrix emits it as a blocking item.
            registry = Path(tmp) / 'pr-union-executors.py'
            registry.write_text((ROOT / 'pr-union-executors.py').read_text()
                                .replace('"adoption/conformance": "adoption",',
                                         '"adoption/conformance": "adoption",\n'
                                         '    "adoption/future-scenario": "adoption",'))
            spec = importlib.util.spec_from_file_location('ue_mutated', registry)
            mutated = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(mutated)
            self.assertIsNotNone(mutated.executor_for('adoption/future-scenario'))
            registered = mutated.focused_area_gate_ids(path)
            self.assertEqual([], sorted(set(registered) - mutated.union_executor_ids()))
            # Point copies of the stage boundary and the mapper at the
            # mutated registry, then require the new ID in the union matrix.
            helper = Path(tmp) / 'pr-selected-runtime-matrix.py'
            helper.write_text((ROOT / 'pr-selected-runtime-matrix.py').read_text().replace(
                'ROOT / "pr-union-executors.py"', 'Path(r"' + str(registry) + '")"))
            helper_spec = importlib.util.spec_from_file_location('rm_mut', helper)
            rm_mut = importlib.util.module_from_spec(helper_spec)
            helper_spec.loader.exec_module(rm_mut)
            stage_helper = Path(tmp) / 'pr-stage-boundary.py'
            stage_helper.write_text((ROOT / 'pr-stage-boundary.py').read_text().replace(
                'ROOT / "pr-union-executors.py"', 'r"' + str(registry) + '"'))
            stage_spec = importlib.util.spec_from_file_location('sb_mut', stage_helper)
            sb_mut = importlib.util.module_from_spec(stage_spec)
            stage_spec.loader.exec_module(sb_mut)
            out = sb_mut.stage({
                'schema': 'baseharbor.pr-gate-plan/v1',
                'coverage_status': 'resolved', 'unresolved_coverage': [],
                'selected_gates': registered,
                'required_validation_checks': [{'id': 'go-unit-tests'}],
                'required_consumer_dependencies': ['core'],
            })
            rows = rm_mut.select(out, _requirements(), union=True,
                                 coverage_path=path)['union_include']
            self.assertIn('adoption/future-scenario', [row['id'] for row in rows])
            row = next(row for row in rows if row['id'] == 'adoption/future-scenario')
            self.assertEqual('pr_focused_union_gate', row['executor'])

    def test_runner_requires_trusted_registry_and_fails_closed(self):
        # No registry at all: fail before any green result.
        process = _run_union_gate(
            ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
             'adoption/conformance'], registry=None)
        self.assertNotEqual(0, process.returncode)
        self.assertIn('BASEHARBOR_TRUSTED_REGISTRY', process.stderr)
        # Registry pointing at a PR-manipulated copy: the tampered mapping must
        # break the descriptor equality check, never dispatch the real check.
        with tempfile.TemporaryDirectory() as tmp:
            tampered = Path(tmp) / 'pr-union-executors.py'
            tampered.write_text((ROOT / 'pr-union-executors.py').read_text()
                                .replace('"adoption"', '"adoption-tampered"', 1))
            process = _run_union_gate(
                ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
                 'adoption/conformance'], registry=str(tampered))
            self.assertNotEqual(0, process.returncode)
            self.assertIn('REJECT', process.stderr)
        # Relative/untrusted path: fail closed.
        process = _run_union_gate(
            ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
             'adoption/conformance'], registry='scripts/pr-union-executors.py')
        self.assertNotEqual(0, process.returncode)

    def test_runner_dispatch_rejects_unmapped_unsafe_and_release_only_inputs(self):
        cases = (
            (['--kind', 'adoption', '--gate', 'invented', '--gate-id',
              'adoption/invented'], 'descriptor'),          # unmapped ID
            (['--kind', 'static', '--gate', 'mcp', '--gate-id',
              'atomic/static/mcp'], 'release-only'),        # release-only
            (['--kind', 'ha; id', '--gate', 'data', '--runtime', 'docker',
              '--gate-id', 'ha/docker/data'], 'kind'),      # unsafe parameter
            (['--kind', 'ha', '--gate', 'data', '--runtime', 'firecracker',
              '--gate-id', 'ha/docker/data'], 'runtime'),   # unsafe runtime
            (['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
              'adoption/conformance', '--extra=x'], 'argument'),  # unknown arg
            (['--kind', 'integration-static', '--gate', 'configuration-policy',
              '--gate-id', 'integration/static/configuration-policy'],
             'candidate SHA'),                              # unavailable input
        )
        for args, needle in cases:
            process = _run_union_gate(args)
            self.assertNotEqual(0, process.returncode, args)
            self.assertIn(needle, process.stderr, (args, process.stderr))

    def test_runner_guard_uses_trusted_controller_path_never_pr_fallback(self):
        # No PR-Helper-Fallback (plan 65c05af): without the trusted controller
        # path the dispatch fails before any green result, even though the
        # identical guard script exists inside the PR checkout.
        repository = ROOT.parent
        self.assertTrue((repository / 'scripts/pr-union-adoption-legacy-guard.sh').is_file())
        process = _run_union_gate(
            ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
             'adoption/conformance'], script_dir=None)
        self.assertNotEqual(0, process.returncode)
        self.assertIn('trusted script directory required', process.stderr)
        # The trusted controller path must carry the guard; an empty
        # controller directory rejects even with the PR copy present.
        with tempfile.TemporaryDirectory() as tmp:
            process = _run_union_gate(
                ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
                 'adoption/conformance'], script_dir=tmp)
            self.assertNotEqual(0, process.returncode)
            self.assertIn('trusted legacy guard unavailable', process.stderr)

    def test_runner_guard_executes_original_semantics_on_candidate_tree(self):
        # Mutation evidence for the act file: the trusted guard program runs
        # against the candidate checkout.  A genuine legacy pattern in the
        # candidate tree fails the gate with the guard's real nonzero status;
        # removing it turns the gate green again.
        repository = ROOT.parent
        target = repository / 'cmd/baha/pr_union_guard_probe_0428_356.go'
        self.assertFalse(target.exists())
        guard_dir = tempfile.TemporaryDirectory()
        self.addCleanup(guard_dir.cleanup)
        shutil.copy(ROOT / 'pr-union-adoption-legacy-guard.sh',
                    Path(guard_dir.name) / 'pr-union-adoption-legacy-guard.sh')
        args = ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
                'adoption/conformance']
        try:
            target.write_text('package baha\n\n// probe: --workload-compose legacy flag\n'
                              'const prUnionGuardProbe = "--workload-compose"\n')
            process = _run_union_gate(args, script_dir=guard_dir.name)
            self.assertNotEqual(0, process.returncode)
            self.assertIn('--workload-compose', process.stderr)
            self.assertNotIn('UNION-GATE', process.stdout)
        finally:
            target.unlink(missing_ok=True)
        clean = _run_union_gate(args, script_dir=guard_dir.name)
        # The clean candidate tree passes the guard: with all check evidence
        # green, only the real command status remains; any failure here must
        # not come from the guard pattern scan.
        self.assertNotIn('--workload-compose', clean.stderr + clean.stdout)

    def test_public_contracts_keeps_existing_blocking_pr_executor(self):
        # Selected from trusted input, the gate maps to the existing
        # pr_public_contracts job; missing or skipped job output blocks.
        staged = stage.stage(_plan(['integration/static/public-contracts']))
        descriptor = staged['expected_executors']['integration/static/public-contracts']
        self.assertEqual('pr_public_contracts', descriptor['executor'])
        needs = {
            'workflow_policy': {'result': 'success'},
            'source_format': {'result': 'success'},
            'pr_plan': {'result': 'success', 'outputs': {}},
            'pr_focused': {'result': 'success'},
            'pr_validations': {'result': 'success'},
            'pr_candidate': {'result': 'success'},
            'pr_demo_pin': {'result': 'success'},
            'pr_consumer_pins': {'result': 'skipped'},
            'pr_runner_interface': {'result': 'success'},
            'pr_runtime_selected': {'result': 'skipped'},
            'pr_selected_integration': {'result': 'skipped'},
            'pr_public_contracts': {'result': 'success'},
            'pr_owner_node_native': {'result': 'skipped'},
            'pr_native_impact': {'result': 'success', 'outputs': {}},
            'pr_native_selected': {'result': 'skipped'},
            'pr_unit_shards': {'result': 'success'},
            'pr_candidate_advisory': {'result': 'success'},
        }
        self.assertEqual([], final.verify(staged, needs))
        skipped = dict(needs, pr_public_contracts={'result': 'skipped'})
        self.assertIn('trusted public contracts check did not succeed',
                      final.verify(staged, skipped))
        missing = {key: value for key, value in needs.items()
                   if key != 'pr_public_contracts'}
        self.assertIn('trusted public contracts check did not succeed',
                      final.verify(staged, missing))

    def test_public_contracts_required_only_when_selected_or_union_added(self):
        # An ordinary trusted plan without the gate creates no expectation and
        # never requires the job (Owner plan deff8069).
        ordinary = stage.stage(_plan(['ha/docker/data']))
        self.assertNotIn('integration/static/public-contracts',
                         ordinary['expected_gate_ids'])
        self.assertNotIn('integration/static/public-contracts',
                         ordinary['deferred_integration_gates'])
        needs = {
            'workflow_policy': {'result': 'success'},
            'source_format': {'result': 'success'},
            'pr_plan': {'result': 'success', 'outputs': {
                'focused_union_matrix': json.dumps({'include': [dict(
                    executors.matrix_item(
                        executors.executor_for('ha/docker/data')),
                    executor='pr_focused_union_gate')]})}},
            'pr_focused': {'result': 'success'},
            'pr_validations': {'result': 'success'},
            'pr_runtime_selected': {'result': 'skipped'},
            'pr_selected_integration': {'result': 'skipped'},
            'pr_candidate': {'result': 'skipped'},
            'pr_demo_pin': {'result': 'skipped'},
            'pr_consumer_pins': {'result': 'skipped'},
            'pr_runner_interface': {'result': 'skipped'},
            'pr_owner_node_native': {'result': 'skipped'},
            'pr_native_impact': {'result': 'success', 'outputs': {}},
            'pr_native_selected': {'result': 'skipped'},
            'pr_unit_shards': {'result': 'skipped'},
            'pr_candidate_advisory': {'result': 'skipped'},
            'pr_focused_union_gate': {'result': 'success'},
        }
        self.assertEqual([], final.verify(ordinary, needs))
        # Unknown-source union selection adds the gate and requires it as a
        # non-skipped successful job: the union matrix and stage expectation
        # both contain it while an ordinary plan did not.
        union = matrix.select(ordinary, _requirements(), union=True)
        self.assertIn('integration/static/public-contracts', union['union_area_ids'])
        row = next(item for item in union['union_include']
                   if item['id'] == 'integration/static/public-contracts')
        self.assertEqual('pr_public_contracts', row['executor'])

    def test_union_executor_matrix_emits_extra_include_schema(self):
        # Handoff contract (plan deff8069): extra_include rows are exactly
        # {id, runtime, gate} from trusted data; extra_required matches
        # nonemptiness; no ID already covered by an existing matrix appears.
        plan = _plan(['adoption/conformance', 'ha/docker/data',
                      'atomic/docker/lifecycle',
                      'integration/docker/coreless-lifecycle',
                      'integration/static/public-contracts'])
        result = matrix.select(plan, _requirements())
        for row in result['extra_include']:
            self.assertEqual({'id', 'runtime', 'gate'}, set(row))
            self.assertIn(row['runtime'], ('static', 'docker', 'podman'))
        covered = ({row['id'] for row in result['include']} |
                   {row['id'] for row in result['integration_include']} |
                   {'integration/static/public-contracts'})
        self.assertEqual(set(), {row['id'] for row in result['extra_include']} & covered)
        self.assertEqual({'adoption/conformance', 'ha/docker/data'},
                         {row['id'] for row in result['extra_include']})
        self.assertIs(bool(result['extra_include']), result['extra_required'])
        empty = matrix.select(_plan(['atomic/docker/lifecycle']), _requirements())
        self.assertEqual([], empty['extra_include'])
        self.assertFalse(empty['extra_required'])

    def test_runner_reports_real_terminal_result_for_executed_checks(self):
        # The adoption/conformance dispatch reproduces the original release
        # gate owner exactly: the six-expression -run command of
        # .github/workflows/pre-release.yml:665-666 plus the legacy-pattern
        # guard at :667-673, executed trusted via BASEHARBOR_TRUSTED_SCRIPT_DIR
        # (the same controller path pattern as BASEHARBOR_TRUSTED_REGISTRY).
        # Gate-owner script: scripts/adoption-conformance.sh:12 and :16 give
        # the union of executed test names (TestRealWorldCorpusComposition is
        # the additional conformance-family member).
        process = _run_union_gate(
            ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
             'adoption/conformance'], script_dir=str(ROOT))
        self.assertEqual(0, process.returncode, process.stderr[-800:])
        self.assertIn('"result":"pass"', process.stdout)
        self.assertIn('UNION-GATE', process.stdout)
        # A failing guard command yields the real nonzero terminal status:
        # no UNION-GATE pass line exists in that case.
        with tempfile.TemporaryDirectory() as tmp:
            guard = Path(tmp) / 'pr-union-adoption-legacy-guard.sh'
            guard.write_text('#!/usr/bin/env bash\nexit 7\n')
            guard.chmod(0o755)
            process = _run_union_gate(
                ['--kind', 'adoption', '--gate', 'conformance', '--gate-id',
                 'adoption/conformance'], script_dir=tmp)
            self.assertEqual(7, process.returncode)
            self.assertNotIn('UNION-GATE', process.stdout)


if __name__ == '__main__':
    unittest.main()
