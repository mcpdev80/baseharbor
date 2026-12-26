import contextlib
import copy
import hashlib
import importlib.util
import json
import os
import pathlib
import re
import shutil
import subprocess
import tarfile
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

    def test_publication_tag_guard_reads_the_complete_changelog(self):
        release = yaml.safe_load((self.source / '.github/workflows/release.yml').read_text())
        guard = next(step['run'] for step in release['jobs']['tag']['steps'] if step.get('id') == 'tag')
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            output = root / 'outputs'
            subprocess.run(['git', 'init', '-q', directory], check=True)
            subprocess.run(['git', 'remote', 'add', 'origin', directory], cwd=root, check=True)
            notes = root / 'docs' / 'releases'
            notes.mkdir(parents=True)
            (notes / 'v0.4.28.md').write_text('release notes\n')
            (notes / 'v0.4.28.demo-ref').write_text('a' * 40 + '\n')
            env = {**os.environ, 'INPUT_TAG': 'v0.4.28', 'GITHUB_OUTPUT': str(output),
                   'GITHUB_REF': 'refs/tags/v0.4.28'}
            for heading in ('## [0.4.28]', '## [0.4.27]'):
                with self.subTest(heading=heading):
                    (root / 'CHANGELOG.md').write_text(heading + '\n' + 'Long changelog entry.\n' * 12000)
                    subprocess.run(['git', 'add', 'CHANGELOG.md', 'docs'], cwd=root, check=True)
                    subprocess.run(['git', '-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid',
                                    'commit', '-qm', heading], cwd=root, check=True)
                    subprocess.run(['git', '-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid',
                                    'tag', '-af', 'v0.4.28', '-m', 'Fixture tag'],
                                   cwd=root, check=True, capture_output=True)
                    env['GITHUB_SHA'] = subprocess.check_output(
                        ['git', 'rev-parse', 'HEAD'], cwd=root, text=True).strip()
                    result = subprocess.run(['bash', '-c', guard], cwd=root, env=env, capture_output=True)
                    self.assertEqual(result.returncode == 0, heading == '## [0.4.28]', result.stderr)
                    if heading == '## [0.4.28]':
                        wrong_ref = {**env, 'GITHUB_REF': 'refs/heads/main'}
                        result = subprocess.run(['bash', '-c', guard], cwd=root, env=wrong_ref, capture_output=True)
                        self.assertNotEqual(result.returncode, 0)
                        subprocess.run(['git', '-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid',
                                        'commit', '--allow-empty', '-qm', 'Unqualified workflow revision'],
                                       cwd=root, check=True)
                        wrong_sha = subprocess.check_output(
                            ['git', 'rev-parse', 'HEAD'], cwd=root, text=True).strip()
                        result = subprocess.run(['bash', '-c', guard], cwd=root,
                                                env={**env, 'GITHUB_SHA': wrong_sha}, capture_output=True)
                        self.assertNotEqual(result.returncode, 0)

    def test_new_publication_verifies_public_assets_against_qualified_archives(self):
        release = yaml.safe_load((self.source / '.github/workflows/release.yml').read_text())
        script = next(step['run'] for step in release['jobs']['release']['steps']
                      if step.get('name') == 'Publish the qualified release')
        fake_gh = """
gh() {
    case "$1 $2" in
      'api --paginate') printf '%s\n' '[]' ;;
      'release view')
        test -f "$RUNNER_TEMP/created" || return 1
        printf '{"tagName":"%s","isDraft":%s,"isPrerelease":false}\n' "$TAG" "$DRAFT" ;;
      'release create')
        if [ "$TAG" = v0.4.29 ]; then
            [[ " $* " == *' dist/baseharbor_darwin_amd64.tar.gz '* && " $* " == *' dist/baseharbor_darwin_arm64.tar.gz '* ]] || return 1
        fi
        touch "$RUNNER_TEMP/created" ;;
      'release download')
        mkdir -p "${@: -1}"
        cp dist/* "${@: -1}"
        if [ "$OMIT_DARWIN" = true ]; then
            rm -- "${@: -1}/baseharbor_darwin_arm64.tar.gz"
        fi
        if [ "$CORRUPT" = true ]; then
            printf 'corrupted' > "${@: -1}/baseharbor_linux_arm64.tar.gz"
        fi ;;
      *) return 1 ;;
    esac
}
"""
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            for tag, initial, draft, corrupt, snapshot_darwin, omit_darwin, expected in (
                    ('v0.4.28', False, False, False, False, False, True),
                    ('v0.4.28', False, False, True, False, False, False),
                    ('v0.4.28', True, False, False, False, False, True),
                    ('v0.4.28', True, True, False, False, False, False),
                    ('v0.4.29', False, False, False, True, False, True),
                    ('v0.4.29', False, False, False, False, False, False),
                    ('v0.4.29', True, False, False, True, True, False)):
                with self.subTest(tag=tag, existing=initial, draft=draft, corrupt=corrupt,
                                  snapshot_darwin=snapshot_darwin, omit_darwin=omit_darwin):
                    case = pathlib.Path(tempfile.mkdtemp(dir=root))
                    dist = case / 'dist'
                    dist.mkdir()
                    names = ['baseharbor_linux_amd64.tar.gz', 'baseharbor_linux_arm64.tar.gz']
                    if snapshot_darwin:
                        names += ['baseharbor_darwin_amd64.tar.gz', 'baseharbor_darwin_arm64.tar.gz']
                    for name in names:
                        (dist / name).write_bytes(name.encode())
                    (dist / 'checksums.txt').write_bytes(subprocess.check_output(['sha256sum', *names], cwd=dist))
                    if initial:
                        (case / 'created').touch()
                    env = {**os.environ, 'TAG': tag, 'RUNNER_TEMP': str(case),
                           'GITHUB_REPOSITORY': 'owner/project', 'DRAFT': str(draft).lower(),
                           'CORRUPT': str(corrupt).lower(),
                           'OMIT_DARWIN': str(omit_darwin).lower()}
                    result = subprocess.run(['bash', '-c', fake_gh + script], cwd=case, env=env, capture_output=True)
                    self.assertEqual(result.returncode == 0, expected, result.stderr)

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

    def test_v0429_qualification_requires_both_lifecycle_results_and_platform_jobs(self):
        finalizer = self.jobs['checks']['steps'][0]['run'].replace(
            '${{ inputs.qualify }}', 'true')
        outputs = dict.fromkeys((
            'adoption_count', 'static_count', 'heavy_docker_count', 'heavy_podman_count',
            'ha_docker_count', 'ha_podman_count', 'journey_count',
        ), '0')
        outputs.update(dict.fromkeys((
            'format_required', 'tests_required', 'docs_execute', 'workflow_execute',
            'demo_reporting_required', 'perses_required', 'lifecycle_service_stop',
        ), 'false'))
        outputs.update(dict.fromkeys((
            'integration', 'coreless_docker', 'coreless_podman', 'heavy_docker', 'heavy_podman',
        ), '[]'))
        outputs['tag'] = 'v0.4.29'
        for runtime in ('docker', 'podman'):
            outputs[f'light_{runtime}_count'] = '1'
            outputs[f'light_{runtime}'] = json.dumps([
                {'runtime': runtime, 'gate': 'lifecycle', 'reuse_from': ''},
            ])
        platform = {
            'darwin-build-vet', 'darwin-native-conformance',
            'darwin-candidate-archive-install-update', 'windows-boundary-conformance',
            'wsl2-dev-local', 'wsl2-dev-remote', 'linux-arm64-runtime', 'host-trust-owned-e2e',
        }
        outputs['platform_checks'] = json.dumps(sorted(platform))
        gate = 'native/docker/data-capabilities'
        outputs['native_checks'] = json.dumps([gate])
        outputs['release_native_matrix'] = json.dumps([
            {'runtime': 'docker', 'id': gate, 'covers': gate,
             'core_capability_tests_also_selected': 'false'},
        ])
        required = {key.replace('-', '_') for key in platform} | {
            'source', 'runtime_candidate', 'runtime_attestation', 'runtime_light_gates',
            'runtime_heavy_gates', 'ha_groups', 'runtime_light_gates_docker',
            'runtime_light_gates_podman', 'release_native_selected', 'wsl2_dev_local_rootfs',
        }
        jobs = {key: {'result': 'success' if key in required else 'skipped'}
                for key in self.jobs['checks']['needs']}
        jobs['source']['outputs'] = outputs

        def run(candidate):
            return subprocess.run(['bash', '-euo', 'pipefail', '-c', finalizer],
                                  env={**os.environ, 'JOB_RESULTS': json.dumps(candidate)},
                                  capture_output=True, text=True)

        completed = run(jobs)
        self.assertEqual(completed.returncode, 0, completed.stderr)
        for key in ('runtime_attestation', 'runtime_light_gates_podman',
                    'release_native_selected', 'wsl2_dev_local_rootfs', 'wsl2_dev_local'):
            with self.subTest(skipped=key):
                candidate = copy.deepcopy(jobs)
                candidate[key]['result'] = 'skipped'
                self.assertIn(f'{key}: expected success, got skipped', run(candidate).stderr)
        candidate = copy.deepcopy(jobs)
        candidate['source']['outputs']['light_podman'] = json.dumps([
            {'runtime': 'podman', 'gate': 'lifecycle', 'reuse_from': '123'},
        ])
        self.assertIn('lifecycle gate requires actual execution: podman', run(candidate).stderr)
        candidate = copy.deepcopy(jobs)
        candidate['source']['outputs']['platform_checks'] = json.dumps(sorted(platform | {'undefined'}))
        self.assertIn('missing executable platform obligations: undefined', run(candidate).stderr)

    def test_standalone_greenfield_workflow_has_eight_real_cli_cells(self):
        workflow = yaml.safe_load((self.source / '.github/workflows/nextjs-greenfield-e2e.yml').read_text())
        matrix = workflow['jobs']['greenfield-native']['strategy']['matrix']
        self.assertEqual(set(matrix['runtime']), {'docker', 'podman'})
        self.assertEqual(set(matrix['stack']), {'go', 'nextjs', 'python', 'quarkus'})
        self.assertEqual(len(matrix['runtime']) * len(matrix['stack']), 8)
        commands = '\n'.join(step.get('run', '') for step in workflow['jobs']['greenfield-native']['steps'])
        for command in ('app setup new ', 'ci-greenfield-apply.py', ' app status -o json',
                        ' app doctor', 'test -s baseharbor.yaml',
                        "status.get('ready') is not True", "check.get('name') == 'workload'"):
            self.assertIn(command, commands)
        apply_script = (self.source / 'scripts/ci-greenfield-apply.py').read_text()
        for guard in ('"impact-confirmation-required"', '"destructive"', '"confirmations_required"',
                      '"plan_id"', '"--confirm-candidate"', '"app", "up", "--yes"'):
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
            ['/tmp/baha', 'app', 'up', '--yes', '--verbose'],
            ['/tmp/baha', 'app', 'up', '--yes', '--verbose'],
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
        for marker in ('verify-release-buildkit-provenance.py',
                       'org.opencontainers.image.revision',
                       'test "$revision" = "$CANDIDATE_SHA"',
                       'test "$version" = "$EXPECTED_VERSION"',
                       'system version --json',
                       'test "$commit" = "$CANDIDATE_SHA"',
                       'is missing from the archive',
                       'printf \'archive_sha256=%s\\nindex_digest=%s\\n\''):
            self.assertIn(marker, run)
        self.assertEqual('${{ steps.oci.outputs.archive_sha256 }}',
                         self.jobs['runtime_candidate']['outputs']['archive_sha256'])

    def test_qualification_resolves_layers_from_manifest_and_extracts_packaged_binary(self):
        # card 0428-433 follow-up: the review found that the identity step read
        # .layers[0].digest from the OCI *config* blob (an image config has
        # .rootfs.diff_ids, never .layers) and then executed the compressed
        # layer tarball directly as 'baha'. Both defects must stay fixed.
        run = self.step('runtime_candidate', 'Verify the runtime archive source identity')['run']
        # Layers must be enumerated from the platform manifest member, not the
        # config member that carries the labels.
        self.assertIn("jq -er '.layers[].digest' \"$stage/blobs/sha256/$member\"", run)
        self.assertNotIn("'.layers[0].digest' \"$stage/blobs/sha256/$config_member\"", run)
        # The layer blob is a tarball: it must be inspected and extracted,
        # never copied and executed as the binary itself.
        self.assertIn("tar -xf \"$stage/blobs/sha256/$layer_member\" -C \"$outdir\" usr/local/bin/baha", run)
        self.assertIn("cp \"$outdir/usr/local/bin/baha\" \"$binary\"", run)
        self.assertNotRegex(run, r'cp "\$stage/blobs/sha256/\$layer_member" "\$binary"')
        # Fail closed when no layer of a platform carries the packaged binary.
        self.assertIn('test "$found" = 1', run)
        self.assertIn('No layer for linux/$arch carries usr/local/bin/baha', run)

    def test_qualification_oci_identity_step_verifies_a_real_archive(self):
        # Execute the real workflow step against a synthetic two-platform OCI
        # archive so the manifest-vs-config lookup and the layer extraction are
        # exercised for behaviour, not just for string markers.
        self._assert_oci_step('happy')

    def test_qualification_oci_identity_step_fails_closed(self):
        # Each defect the review reported must fail the step, not pass it.
        for broken in ('wrong_candidate_sha', 'wrong_version', 'no_binary_layer',
                       'unpacked_binary_layer', 'mismatched_binary',
                       'missing_provenance', 'wrong_subject', 'wrong_provenance_commit',
                       'wrong_provenance_revision', 'extra_runtime_platform',
                       'unbound_runtime_config', 'unbound_runtime_layer',
                       'mismatched_config_platform'):
            with self.subTest(broken=broken):
                self._assert_oci_step(broken, expect_success=False)

    def _build_oci_archive(self, root, candidate_sha, version='0.4.27', broken='happy'):
        """Create the OCI archive the step expects at $RUNNER_TEMP."""
        stage = root / 'runner'
        stage.mkdir(parents=True, exist_ok=True)
        blobs = stage / 'blobs' / 'sha256'
        blobs.mkdir(parents=True, exist_ok=True)

        def write(name, data):
            path = root / name
            path.write_bytes(data)
            digest = 'sha256:' + hashlib.sha256(data).hexdigest()
            (blobs / digest.split(':', 1)[1]).write_bytes(data)
            return digest

        # Base image layer: no baha binary at all.
        base = root / 'base'
        (base / 'etc').mkdir(parents=True, exist_ok=True)
        (base / 'etc' / 'alpine-release').write_text('3.24.0\n')
        base_layer = root / 'base.tar.gz'
        with contextlib.closing(tarfile.open(base_layer, 'w:gz')) as tar:
            tar.add(base / 'etc', arcname='etc')
        base_digest = write('base.tar.gz', base_layer.read_bytes())

        # Binary layer: usr/local/bin/baha, added after the base layers.
        bin_dir = root / 'binlayer' / 'usr' / 'local' / 'bin'
        bin_dir.mkdir(parents=True, exist_ok=True)
        reported = 'cafebabe' * 5 if broken == 'mismatched_binary' else candidate_sha
        # Stand-in for the packaged CLI: reports its build commit like the
        # real 'baha system version --json'.
        (bin_dir / 'baha').write_text(
            '#!/bin/sh\n'
            'if [ "$1" = system ] && [ "$2" = version ] && [ "$3" = --json ]; then\n'
            '  echo "{"\n'
            '  echo "  \\"commit\\": \\"' + reported + '\\""\n'
            '  echo "}"\n'
            'fi\n')
        (bin_dir / 'baha').chmod(0o755)
        bin_layer = root / 'bin.tar.gz'
        with contextlib.closing(tarfile.open(bin_layer, 'w:gz')) as tar:
            tar.add(root / 'binlayer' / 'usr', arcname='usr')
        bin_digest = write('bin.tar.gz', bin_layer.read_bytes())

        layers = [{'mediaType': 'application/vnd.oci.image.layer.v1.tar+gzip',
                   'size': base_layer.stat().st_size, 'digest': base_digest}]
        if broken != 'no_binary_layer':
            layers.append({'mediaType': 'application/vnd.oci.image.layer.v1.tar+gzip',
                           'size': bin_layer.stat().st_size, 'digest': bin_digest})

        manifests = []
        for arch in ('amd64', 'arm64'):
            revision = 'decafbad' * 5 if broken == 'wrong_candidate_sha' else candidate_sha
            label_version = '9.9.9' if broken == 'wrong_version' else version
            # A genuine OCI image config: it has rootfs.diff_ids and NO layers.
            config_arch = 'arm64' if broken == 'mismatched_config_platform' else arch
            config = {'architecture': config_arch, 'os': 'linux',
                      'rootfs': {'type': 'layers', 'diff_ids': [base_digest]},
                      'config': {'Labels': {
                          'org.opencontainers.image.revision': revision,
                          'org.opencontainers.image.version': label_version}}}
            config_digest = write(f'config-{arch}.json',
                                  json.dumps(config, sort_keys=True).encode())
            manifest = {'schemaVersion': 2,
                        'mediaType': 'application/vnd.oci.image.manifest.v1+json',
                        'config': {'mediaType': 'application/vnd.oci.image.config.v1+json',
                                   'size': 0, 'digest': config_digest},
                        'layers': layers}
            manifest_digest = write(f'manifest-{arch}.json',
                                    json.dumps(manifest, sort_keys=True).encode())
            manifests.append({'mediaType': 'application/vnd.oci.image.manifest.v1+json',
                              'size': 0, 'digest': manifest_digest,
                              'platform': {'os': 'linux', 'architecture': arch}})
            if broken == 'missing_provenance':
                continue
            subject = 'sha256:' + '0' * 64 if broken == 'wrong_subject' else manifest_digest
            build_commit = '0' * 40 if broken == 'wrong_provenance_commit' else candidate_sha
            vcs_revision = '0' * 40 if broken == 'wrong_provenance_revision' else candidate_sha
            statement = {
                'predicateType': 'https://slsa.dev/provenance/v1',
                'subject': [{'digest': {'sha256': subject.removeprefix('sha256:')}}],
                'predicate': {'buildDefinition': {'externalParameters': {'request': {
                    'args': {'build-arg:COMMIT': build_commit},
                    'root': {'request': {'args': {'build-arg:COMMIT': build_commit,
                                                 'vcs:revision': vcs_revision}}},
                }}}},
            }
            provenance = write(f'provenance-{arch}.json', json.dumps(statement).encode())
            attestation_config = write('attestation-config.json', b'{}')
            attestation = write(f'attestation-{arch}.json', json.dumps({
                'config': {'digest': attestation_config},
                'layers': [{'digest': provenance}],
            }).encode())
            manifests.append({
                'digest': attestation,
                'platform': {'os': 'unknown', 'architecture': 'unknown'},
                'annotations': {
                    'vnd.docker.reference.type': 'attestation-manifest',
                    'vnd.docker.reference.digest': manifest_digest,
                },
            })
        if broken == 'extra_runtime_platform':
            manifests.append({
                'mediaType': 'application/vnd.oci.image.manifest.v1+json',
                'digest': manifest_digest,
                'platform': {'os': 'windows', 'architecture': 'arm64'},
            })
        if broken == 'unbound_runtime_config':
            config_blob = blobs / config_digest.split(':', 1)[1]
            config_blob.write_bytes(config_blob.read_bytes() + b'\n')
        if broken == 'unbound_runtime_layer':
            layer_blob = blobs / base_digest.split(':', 1)[1]
            layer_blob.write_bytes(layer_blob.read_bytes() + b'unbound bytes')
        image_index = {'schemaVersion': 2, 'manifests': manifests}
        image_digest = write('image-index.json', json.dumps(image_index).encode())
        (stage / 'index.json').write_text(json.dumps({'schemaVersion': 2, 'manifests': [{
            'mediaType': 'application/vnd.oci.image.index.v1+json', 'digest': image_digest,
        }]}))
        if broken == 'unpacked_binary_layer':
            # Manifest still references the binary layer, but its blob is gone.
            (blobs / bin_digest.split(':', 1)[1]).unlink()
        # Pack the OCI layout the way buildx 'type=oci' does: index.json and
        # blobs/ at the archive root.
        # tar.add() flattens to the basename, so add each blob with its real
        # blobs/sha256/<digest> path instead of the containing directory.
        archive = stage / 'release-runtime.oci.tar'
        with contextlib.closing(tarfile.open(archive, 'w')) as tar:
            tar.add(stage / 'index.json', arcname='index.json')
            for blob in sorted(blobs.iterdir()):
                tar.add(blob, arcname=f'blobs/sha256/{blob.name}')
        return archive

    def _assert_oci_step(self, broken='happy', expect_success=True):
        candidate_sha = 'deadbeef' * 5
        step_run = self.step('runtime_candidate',
                             'Verify the runtime archive source identity')['run']
        with tempfile.TemporaryDirectory() as temp:
            root = pathlib.Path(temp)
            self._build_oci_archive(root, candidate_sha, broken=broken)
            runner_temp = root / 'runner'
            script = root / 'oci-step.sh'
            script.write_text(step_run)
            completed = subprocess.run(
                ['bash', str(script)],
                cwd=pathlib.Path(__file__).resolve().parents[1],
                env={**os.environ,
                     'RUNNER_TEMP': str(runner_temp),
                     'GITHUB_OUTPUT': str(root / 'output.txt'),
                     'CANDIDATE_SHA': candidate_sha,
                     'EXPECTED_VERSION': '0.4.27'},
                capture_output=True, text=True)
            if expect_success:
                self.assertEqual(completed.returncode, 0, completed.stderr)
                # Both platforms must have been verified, not just the first.
                for arch in ('amd64', 'arm64'):
                    self.assertTrue((runner_temp / f'baha-{arch}').is_file(), arch)
                index = (runner_temp / 'qualified-oci-index.json').read_bytes()
                expected = 'sha256:' + hashlib.sha256(index).hexdigest()
                self.assertIn(f'index_digest={expected}', (root / 'output.txt').read_text())
            else:
                self.assertNotEqual(completed.returncode, 0, broken)

    def test_qualification_requires_same_run_index_attestation(self):
        signer = self.jobs['runtime_attestation']
        self.assertIn('runtime_candidate', signer['needs'])
        self.assertIn('inputs.qualify == true', signer['if'])
        self.assertIn('head.repo.full_name == github.repository', signer['if'])
        self.assertEqual('write', signer['permissions']['id-token'])
        self.assertNotIn('id-token', self.jobs['runtime_candidate'].get('permissions', {}))
        self.assertIn('runtime_attestation', self.jobs['checks']['needs'])
        finalizer = self.step('checks', 'Require selected checks to succeed')['run']
        self.assertIn("required.add('runtime_attestation')", finalizer)
        signature = self.step('runtime_attestation', 'Attest the qualified runtime index')
        self.assertEqual('${{ needs.runtime_candidate.outputs.index_digest }}',
                         signature['with']['subject-digest'])
        self.assertFalse(signature['with']['push-to-registry'])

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
        self.assertIn('oci://ghcr.io/$GITHUB_REPOSITORY-runtime@$DIGEST', attestation['run'])
        self.assertIn('--format json', attestation['run'])
        self.assertIn('--source-ref "$GITHUB_REF" --source-digest "$GITHUB_SHA"', attestation['run'])
        self.assertIn('test "sha256:$qualified" = "$RUNTIME_INDEX"', run)
        signature = 'runtime-index-attestation.jsonl'
        version_probe = 'skopeo inspect --raw "docker://$image:$version"'
        self.assertLess(run.index(signature), run.index(version_probe))
        self.assertLess(run.index(version_probe), run.index('skopeo copy'))
        self.assertIn('''test "$(sha256sum "$RUNNER_TEMP/versioned-image" | cut -d' ' -f1)" = "$qualified"''',
                      run)
        self.assertIn("elif grep -Eqi 'manifest unknown|name unknown'", run)
        self.assertIn('--source-ref "refs/pull/$PROMOTION_PR/merge"', run)
        self.assertIn('--source-digest "$QUALIFIED_INTEGRATION"', run)
        # The attestation step must run after promotion so it verifies the
        # actually published digest.
        names = [step.get('name') for step in publish['steps']]
        self.assertLess(names.index('Promote the qualified runtime image'),
                        names.index('Verify the signed runtime attestation identity'))
        self.assertLess(names.index('Verify the signed runtime attestation identity'),
                        names.index('Publish the qualified release'))

    def test_publication_retry_accepts_repeated_verified_attestations(self):
        release = yaml.safe_load((self.source / '.github/workflows/release.yml').read_text())
        verify = next(step['run'] for step in release['jobs']['release']['steps']
                      if step.get('name') == 'Verify the signed runtime attestation identity')
        fake_gh = """
gh() {
    printf '%s\n' "$VERIFIED_ATTESTATIONS"
    return "$VERIFIER_STATUS"
}
"""
        for verified, verifier_status, expected in (
                ([{}], 0, True), ([{}, {}], 0, True), ([], 0, False),
                ({'unverified': True}, 0, False), ([{}], 1, False)):
            with self.subTest(verified=verified, status=verifier_status):
                env = {**os.environ, 'DIGEST': 'sha256:' + 'a' * 64, 'CANDIDATE': 'b' * 40,
                       'GITHUB_REPOSITORY': 'owner/project', 'GITHUB_REF': 'refs/tags/v0.4.28',
                       'GITHUB_SHA': 'c' * 40, 'VERIFIED_ATTESTATIONS': json.dumps(verified),
                       'VERIFIER_STATUS': str(verifier_status)}
                result = subprocess.run(['bash', '-c', fake_gh + verify], env=env, capture_output=True)
                self.assertEqual(result.returncode == 0, expected, result.stderr)


if __name__ == '__main__':
    unittest.main()
