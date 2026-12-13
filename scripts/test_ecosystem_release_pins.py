import copy
import importlib.util
import json
import os
import pathlib
import re
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock

import yaml

from ecosystem_release_pins import resolve_pins, validate_ecosystem_graph
from consumer_source_pins import load_source_pins


GREENFIELD_APPLY_PATH = pathlib.Path(__file__).resolve().with_name('ci-greenfield-apply.py')
GREENFIELD_APPLY_SPEC = importlib.util.spec_from_file_location('ci_greenfield_apply', GREENFIELD_APPLY_PATH)
GREENFIELD_APPLY = importlib.util.module_from_spec(GREENFIELD_APPLY_SPEC)
GREENFIELD_APPLY_SPEC.loader.exec_module(GREENFIELD_APPLY)


class EcosystemPinsTests(unittest.TestCase):
    def setUp(self):
        self.core, self.connector, self.console, self.demo = (letter * 40 for letter in 'abcd')
        self.candidate = {'schema': 'baseharbor.ecosystem-candidate/v1', 'release': '0.4.24',
                          'core': self.core, 'console': self.console, 'demo': self.demo}
        self.console_candidate = {key: self.candidate[key] for key in ['schema', 'release', 'core', 'demo']}

    def resolve(self, candidate=None, console=None, demo_core=None, requested=''):
        return resolve_pins(self.core, self.connector, candidate or self.candidate,
                            console or self.console_candidate, demo_core or self.core, requested)

    def test_one_candidate_binds_all_consumers_and_reuses_the_complete_browser_origin(self):
        pins = self.resolve()
        self.assertEqual(len(pins['gates']), 3)
        joint = pins['gates']['integration/static/live-console']
        self.assertEqual(joint['console']['commit'], self.console)
        self.assertEqual(joint['connector']['commit'], self.connector)
        self.assertEqual(joint['console']['origin'], joint['connector']['origin'])
        self.assertEqual(joint['console']['origin']['gate'], 'integration/docker/remote-target')

    def test_v0425_requires_matching_consumer_release_and_exact_core(self):
        candidate = {**self.candidate, 'release': '0.4.25'}
        console = {**self.console_candidate, 'release': '0.4.25'}
        pins = resolve_pins(self.core, self.connector, candidate, console,
                            self.core, release='0.4.25')
        self.assertEqual(len(pins['gates']), 3)
        with self.assertRaises(ValueError):
            resolve_pins(self.core, self.connector, candidate,
                         self.console_candidate, self.core, release='0.4.25')
        with self.assertRaises(ValueError):
            resolve_pins(self.core, self.connector, candidate, console,
                         self.core, release='0.4.26')

    def test_mixed_core_demo_console_or_release_cannot_generate_source_pins(self):
        for field in ['core', 'console', 'demo', 'release', 'schema']:
            candidate = copy.deepcopy(self.candidate)
            candidate[field] = 'work/mutable-branch' if field == 'console' else 'e' * 40
            with self.subTest(candidate_field=field), self.assertRaises(ValueError):
                self.resolve(candidate=candidate)
        for field in ['core', 'demo', 'release', 'schema']:
            console = copy.deepcopy(self.console_candidate)
            console[field] = 'e' * 40
            with self.subTest(console_field=field), self.assertRaises(ValueError):
                self.resolve(console=console)
        with self.assertRaises(ValueError):
            self.resolve(demo_core='e' * 40)
        with self.assertRaises(ValueError):
            self.resolve(requested='e' * 40)

    def test_v0426_complete_immutable_consumer_graph(self):
        candidate = {**self.candidate, 'release': '0.4.26'}
        console = {**self.console_candidate, 'release': '0.4.26'}
        pins = resolve_pins(self.core, self.connector, candidate, console,
                            self.core, release='0.4.26')
        graph = pins['ecosystem']
        self.assertEqual(set(graph), {'core', 'demo', 'console', 'connector'})
        for role, sha in [('core', self.core), ('demo', self.demo),
                          ('console', self.console), ('connector', self.connector)]:
            self.assertEqual(graph[role]['commit'], sha)
        self.assertEqual(graph['connector']['consumes'],
                         {'core': self.core, 'demo': self.demo, 'console': self.console})
        self.assertEqual(graph['console']['consumes'],
                         {'core': self.core, 'demo': self.demo})
        self.assertEqual(graph['demo']['consumes'], {'core': self.core})
        self.assertEqual(graph['core']['consumes'], {})
        self.assertEqual(pins['gates']['integration/static/live-console']['console']['commit'],
                         self.console)

    def test_v0426_rejects_mutable_missing_mismatched_and_cyclic_consumer_pins(self):
        candidate = {**self.candidate, 'release': '0.4.26'}
        console = {**self.console_candidate, 'release': '0.4.26'}
        valid = resolve_pins(self.core, self.connector, candidate, console,
                             self.core, release='0.4.26')['ecosystem']
        for role in valid:
            for field in ('commit', 'repository'):
                corrupted = copy.deepcopy(valid)
                corrupted[role][field] = '' if field == 'commit' else 'wrong/repo'
                with self.subTest(role=role, field=field), self.assertRaises(ValueError):
                    validate_ecosystem_graph(corrupted)
        for role, dependency in [('demo', 'core'), ('console', 'demo'),
                                 ('connector', 'console')]:
            for broken in ('main', 'f' * 40, ''):
                corrupted = copy.deepcopy(valid)
                corrupted[role]['consumes'][dependency] = broken
                with self.subTest(role=role, dependency=dependency, broken=broken), self.assertRaises(ValueError):
                    validate_ecosystem_graph(corrupted)
        cyclic = copy.deepcopy(valid)
        cyclic['core']['consumes'] = {'connector': self.connector}
        with self.assertRaises(ValueError):
            validate_ecosystem_graph(cyclic)
        for broken in ({**candidate, 'demo': 'main'}, {**candidate, 'console': ''},
                       {**candidate, 'core': 'f' * 40}, {**candidate, 'release': '0.4.25'}):
            with self.assertRaises(ValueError):
                resolve_pins(self.core, self.connector, broken, console,
                             self.core, release='0.4.26')
        with self.assertRaises(ValueError):
            resolve_pins(self.core, 'main', candidate, console, self.core, release='0.4.26')
        with self.assertRaises(ValueError):
            resolve_pins(self.core, self.connector, candidate, console,
                         'f' * 40, release='0.4.26')

    def test_historical_release_output_is_unchanged(self):
        self.assertNotIn('ecosystem', self.resolve())
        candidate = {**self.candidate, 'release': '0.4.25'}
        console = {**self.console_candidate, 'release': '0.4.25'}
        self.assertNotIn('ecosystem', resolve_pins(self.core, self.connector, candidate,
                                                   console, self.core, release='0.4.25'))


class ReleaseWorkflowPinsTests(unittest.TestCase):
    def setUp(self):
        self.source = pathlib.Path(__file__).resolve().parents[1]
        self.jobs = yaml.safe_load((self.source / '.github/workflows/pre-release.yml').read_text())['jobs']

    def test_final_check_waits_for_every_required_test_job(self):
        requirements = json.loads((self.source / 'scripts/release-requirements.json').read_text())['gates']
        producers = {job for gate in requirements if 'v0.4.26' in gate['required_for'] for job in gate['jobs']}
        pending, ancestors = list(self.jobs['checks']['needs']), set()
        while pending:
            job = pending.pop()
            if job in ancestors:
                continue
            ancestors.add(job)
            needs = self.jobs[job].get('needs', [])
            pending.extend([needs] if isinstance(needs, str) else needs)
        self.assertTrue(producers <= ancestors, sorted(producers - ancestors))

    def test_current_scheduler_results_fail_on_missing_failed_or_skipped_required_job(self):
        finalizer = self.jobs['checks']['steps'][0]['run']
        outputs = {key: '0' for key in ['adoption_count', 'static_count', 'light_docker_count',
                   'light_podman_count', 'heavy_docker_count', 'heavy_podman_count',
                   'ha_docker_count', 'ha_podman_count', 'journey_count',
                   'light_docker_execute_count', 'light_podman_execute_count',
                   'heavy_docker_execute_count', 'heavy_podman_execute_count']}
        outputs['light_docker_count'] = '1'
        outputs['light_docker_execute_count'] = '1'
        outputs['tag'] = 'v0.4.26'
        outputs.update({
            'bootstrap_docker_count': '0', 'bootstrap_podman_count': '0',
            'coreless_docker_count': '0', 'coreless_podman_count': '0',
            'integration_count': '0', 'format_required': 'false', 'tests_required': 'false',
            'docs_execute': 'false', 'workflow_execute': 'false',
            'demo_reporting_required': 'false', 'perses_required': 'false',
        })
        outputs['integration'] = '[]'
        required = {'source', 'runtime_candidate', 'runtime_light_gates', 'runtime_heavy_gates',
                    'ha_groups', 'runtime_light_gates_docker'}
        jobs = {key: {'result': 'success' if key in required else 'skipped'}
                for key in self.jobs['checks']['needs']}
        jobs['source']['outputs'] = outputs
        for result in ['success', 'failure', 'cancelled', 'skipped', None]:
            candidate = copy.deepcopy(jobs)
            if result is None:
                candidate.pop('runtime_light_gates_docker')
            else:
                candidate['runtime_light_gates_docker']['result'] = result
            completed = subprocess.run(['bash', '-euo', 'pipefail', '-c', finalizer],
                env={**os.environ, 'JOB_RESULTS':json.dumps(candidate)}, capture_output=True, text=True)
            self.assertEqual(completed.returncode == 0, result == 'success', completed.stderr)

        for missing in ['format_required', 'tests_required', 'docs_execute', 'workflow_execute',
                        'demo_reporting_required', 'perses_required']:
            candidate = copy.deepcopy(jobs)
            candidate['source']['outputs'].pop(missing)
            completed = subprocess.run(['bash', '-euo', 'pipefail', '-c', finalizer],
                env={**os.environ, 'JOB_RESULTS':json.dumps(candidate)}, capture_output=True, text=True)
            self.assertNotEqual(completed.returncode, 0, missing)

    def test_standalone_greenfield_workflow_has_eight_real_cli_cells(self):
        workflow = yaml.safe_load((self.source / '.github/workflows/nextjs-greenfield-e2e.yml').read_text())
        matrix = workflow['jobs']['greenfield-native']['strategy']['matrix']
        self.assertEqual(set(matrix['runtime']), {'docker', 'podman'})
        self.assertEqual(set(matrix['stack']), {'go', 'nextjs', 'python', 'quarkus'})
        self.assertEqual(len(matrix['runtime']) * len(matrix['stack']), 8)
        commands = '\n'.join(step.get('run', '') for step in workflow['jobs']['greenfield-native']['steps'])
        for command in ('app new ', 'ci-greenfield-apply.py', ' app status -o json',
                        ' app doctor', 'test -s baseharbor.yaml',
                        "status.get('ready') is not True", "check.get('name') == 'workload'"):
            self.assertIn(command, commands)
        apply_script = (self.source / 'scripts/ci-greenfield-apply.py').read_text()
        for guard in ('"impact-confirmation-required"', '"destructive"', '"confirmations_required"',
                      '"plan_id"', '"--confirm-candidate"', '"up", "--yes"'):
            self.assertIn(guard, apply_script)
        self.assertNotIn('greenfield_native', self.jobs['checks']['needs'])

    def test_greenfield_apply_requests_typed_plan_and_binds_consent(self):
        target = 'gf-podman-python'
        plan = {
            'version': 'baseharbor.provider-impact/v1',
            'target': target,
            'destructive': False,
            'confirmations_required': 2,
            'plan_id': 'a' * 64,
            'impacts': [{'operation': 'add'}],
        }
        expected_consent = GREENFIELD_APPLY.scoped_approval(json.dumps(plan), target)
        calls = []

        def run(args, env, text, capture_output, check):
            calls.append((args, dict(env)))
            if len(calls) == 1:
                # Match the CLI contract: default output summarizes the plan;
                # verbose output includes the typed plan consumed by the guard.
                output = json.dumps(plan, indent=2) if '--verbose' in args else (
                    f'Installation on {target}\n  Set up SQL\n\n'
                    'Some existing resources could not be fully checked.\n'
                    'Details: --verbose\n'
                )
                output += '\nError: impact-confirmation-required\n'
                return subprocess.CompletedProcess(args, 1, '', output)
            self.assertEqual(env['BASEHARBOR_PROVIDER_CHANGE_CONSENT'], expected_consent)
            return subprocess.CompletedProcess(args, 0, 'ready', '')

        with mock.patch.object(GREENFIELD_APPLY.subprocess, 'run', side_effect=run):
            with mock.patch.dict(os.environ, {'BASEHARBOR_TARGET': target}, clear=False):
                GREENFIELD_APPLY.apply('/tmp/baha', target)

        self.assertEqual([call[0] for call in calls], [
            ['/tmp/baha', 'up', '--yes', '--verbose'],
            ['/tmp/baha', 'up', '--yes', '--verbose'],
        ])
        self.assertNotIn('BASEHARBOR_PROVIDER_CHANGE_CONSENT', calls[0][1])
        self.assertEqual(calls[1][1]['BASEHARBOR_PROVIDER_CHANGE_CONSENT'], expected_consent)

    def test_release_does_not_make_standalone_greenfield_a_required_job(self):
        self.assertIn('greenfield-native', yaml.safe_load(
            (self.source / '.github/workflows/nextjs-greenfield-e2e.yml').read_text())['jobs'])
        self.assertNotIn('greenfield_native', self.jobs['checks']['needs'])

    def test_release_reuses_only_exact_qualified_artifacts(self):
        release = yaml.safe_load((self.source / '.github/workflows/release.yml').read_text())
        jobs = release['jobs']
        qualified_job = jobs['checks']
        self.assertEqual(qualified_job['name'], 'Resolve the qualified Pre-Release')
        self.assertNotIn('uses', qualified_job)
        qualify = next(step for step in qualified_job['steps'] if step.get('id') == 'qualified')
        run = qualify['run']
        for marker in ('actions/workflows/ci.yml/runs', 'qualified-release-$TAG',
                       'git rev-parse "$SHA^{tree}"', '.candidate == $head',
                       '.tree == $tree', '.demo == $demo', '.pr == $pr',
                       '.target == $target', 'PR · Main release checks',
                       'PR · Maintenance release checks',
                       'expected one merged release promotion PR',
                       'No successful Pre-Release qualification'):
            self.assertIn(marker, run)
        for digest in ('archives', 'runtime'):
            self.assertIn(f'(.{digest} | test("^[0-9a-f]{{64}}$"))', run)
            self.assertIn(digest, qualified_job['outputs'])
        publish = jobs['release']
        self.assertEqual(publish['needs'], ['tag', 'checks'])
        self.assertEqual(publish['name'], 'Publish the qualified artifacts')
        download = next(step for step in publish['steps']
                        if step.get('name') == 'Download the verified Pre-Release artifacts')
        self.assertIn('needs.checks.outputs.run_id', str(download['env']))
        self.assertIn('needs.checks.outputs.archives', str(download['env']))
        self.assertIn('needs.checks.outputs.runtime', str(download['env']))
        self.assertIn('sha256sum --strict -c -', download['run'])
        self.assertNotIn('./.github/workflows/pre-release.yml', str(qualified_job))
        tag_sha_expr = '$' + '{{ steps.tag.outputs.tag_sha }}'
        self.assertEqual(jobs['tag']['outputs']['tag_sha'], tag_sha_expr)
        events = release.get('on', release.get(True))
        self.assertEqual(events['push'], {'tags': ['v*']})
        self.assertNotIn('pre_release_run_id', events['workflow_dispatch']['inputs'])

    def step(self, job, name):
        found = [step for step in self.jobs[job]['steps'] if step.get('name') == name]
        self.assertEqual(1, len(found), 'exactly one step named ' + name)
        return found[0]

    def test_qualification_binds_packaged_source_to_the_qualified_candidate(self):
        # card 0428-433: the runtime image build must verify that the checked-out
        # source is exactly the qualified candidate before it is packaged.
        checkout = self.step('runtime_candidate', 'Checkout exact candidate')
        self.assertEqual('checkout', checkout['id'])
        identity = self.step('runtime_candidate', 'Verify the packaged source identity')
        self.assertEqual('${{ steps.checkout.outputs.commit }}', identity['env']['CHECKOUT_SHA'])
        self.assertEqual('${{ needs.source.outputs.candidate_sha }}', identity['env']['CANDIDATE_SHA'])
        run = identity['run']
        for marker in ('test "$CHECKOUT_SHA" = "$CANDIDATE_SHA"',
                       'git fetch --no-tags origin "$CANDIDATE_SHA"',
                       'git merge-base --is-ancestor "$CANDIDATE_SHA" FETCH_HEAD'):
            self.assertIn(marker, run)
        build = self.step('runtime_candidate', 'Build the release runtime archive')
        self.assertEqual('${{ needs.source.outputs.candidate_sha }}',
                         build['with']['build-args'].split('COMMIT=')[1].split('\n')[0].strip())
        self.assertIn('org.opencontainers.image.revision=${{ needs.source.outputs.candidate_sha }}',
                      build['with']['labels'])

    def test_qualification_verifies_archive_platforms_labels_and_embedded_commit(self):
        # card 0428-433: the qualified OCI archive must resolve exactly
        # linux/amd64 and linux/arm64 and every platform must carry the
        # candidate-bound revision label and embedded baha commit.
        verify = self.step('runtime_candidate', 'Verify the runtime archive source identity')
        self.assertEqual('oci', verify['id'])
        run = verify['run']
        for marker in ('test "$platforms" = "amd64,arm64"',
                       'org.opencontainers.image.revision',
                       'test "$revision" = "$CANDIDATE_SHA"',
                       'test "$version" = "$EXPECTED_VERSION"',
                       'version --json',
                       'test "$commit" = "$CANDIDATE_SHA"',
                       'is missing from the archive',
                       'printf \'archive_sha256=%s\\n\' "$index"'):
            self.assertIn(marker, run)
        self.assertEqual('${{ steps.oci.outputs.archive_sha256 }}',
                         self.jobs['runtime_candidate']['outputs']['archive_sha256'])

    def test_publication_preserves_and_verifies_the_qualified_identity(self):
        # card 0428-433: the regular promotion path must preserve the qualified
        # index digest and verify the published image per platform, then verify
        # the signed attestation against the qualified candidate source.
        release = yaml.safe_load((self.source / '.github/workflows/release.yml').read_text())
        publish = release['jobs']['release']
        promote = next(step for step in publish['steps']
                       if step.get('name') == 'Promote the qualified runtime image')
        run = promote['run']
        for marker in ('skopeo copy --all --preserve-digests "$archive" "docker://$image:$version"',
                       'Published runtime index digest does not preserve the qualified digest.',
                       'sort == ["amd64", "arm64"]',
                       'org.opencontainers.image.revision',
                       'test "$revision" = "$CANDIDATE"',
                       'Published image must resolve exactly linux/amd64 and linux/arm64.'):
            self.assertIn(marker, run)
        attestation = next(step for step in publish['steps']
                           if step.get('name') == 'Verify the signed runtime attestation identity')
        self.assertIn('gh attestation verify', attestation['run'])
        self.assertIn('--signer-workflow "$GITHUB_REPOSITORY/.github/workflows/release.yml"',
                      attestation['run'])
        self.assertIn('--digest "$DIGEST"', attestation['run'])
        self.assertIn("entry.get('verificationResult') == 'verified'", attestation['run'])
        self.assertIn('len(matched) != 1', attestation['run'])
        # The attestation step must run after promotion so it verifies the
        # actually published digest.
        names = [step.get('name') for step in publish['steps']]
        self.assertLess(names.index('Promote the qualified runtime image'),
                        names.index('Verify the signed runtime attestation identity'))
        self.assertLess(names.index('Verify the signed runtime attestation identity'),
                        names.index('Publish the qualified release'))


if __name__ == '__main__':
    unittest.main()
