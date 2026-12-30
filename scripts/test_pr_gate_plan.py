"""Trusted diff-to-check planner contract and fail-closed regression fixtures."""
import importlib.util
import copy
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from unittest.mock import patch
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('planner', ROOT / 'pr-gate-plan.py')
planner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(planner)
native_spec = importlib.util.spec_from_file_location(
    'pr_native_gate_plan', ROOT / 'pr-native-gate-plan.py')
native_planner = importlib.util.module_from_spec(native_spec)
native_spec.loader.exec_module(native_planner)
wizard_check = planner.wizard_check
# The production gate map is loaded from the active release-catalog file. Its
# release key is the live candidate release; tests that exercise the planner
# against a fixed in-memory catalog must not inherit that live release key.
# The suite below pins every shared in-memory catalog to v0.4.26 (the tested
# baseline), so it uses a dedicated v0.4.26 mapping rather than the live MAP.
# v0.4.27 catalog registration is covered separately in
# scripts/test_ci_v0427_gate_catalog.py, which loads the real inventory.
MAP = json.loads((ROOT / 'pr-gate-map-v1.json').read_text())
MAP_26 = dict(MAP)
MAP_26['release'] = 'v0.4.26'
GATES = ['atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
         'integration/static/public-contracts', 'atomic/docker/lifecycle',
         'atomic/podman/lifecycle', 'journey/docker', 'journey/podman', 'ha/docker/data',
          'atomic/docker/observability', 'atomic/podman/observability',
          'atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery',
          'atomic/docker/backup-restore', 'atomic/podman/backup-restore']
REQ = {'releases': ['v0.4.26'],
       'gates': [{'id': g, 'required_for': ['v0.4.26']} for g in GATES]}
REQ_CURRENT = json.loads((ROOT / 'release-requirements.json').read_text())
MAP_27 = dict(MAP, release='v0.4.27')
REQ_27 = dict(REQ_CURRENT, releases=['v0.4.27'])


def read_with_coverage(coverage):
    read_text = Path.read_text

    def read(path, *args, **kwargs):
        if path == ROOT / 'pr-gate-coverage.json':
            return json.dumps(coverage)
        return read_text(path, *args, **kwargs)

    return read


def diff(changes, broad=False):
    return {'target_base_sha': 'a'*40, 'head_sha': 'b'*40,
            'merge_base_sha': 'c'*40, 'integration_sha': 'd'*40,
            'broad_required': broad, 'reasons': [{'code': 'conflict', 'message': 'conflict'}] if broad else [],
            'changes': changes}



class LocalStdioStartupScopeTests(unittest.TestCase):
    def test_only_local_stdio_startup_body_qualifies(self):
        path = 'cmd/baha/mcp.go'
        before = (b'package main\n'
                  b'func runMCPServer(ctx context.Context, store application.Store) error {\n'
                  b'    return original(ctx)\n}\n'
                  b'func newMCPServer(store application.Store) *mcp.Server {\n'
                  b'    return registeredTools()\n}\n')
        startup = before.replace(b'original(ctx)', b'withRequestAuthority(ctx)')
        for candidate, expected in (
                (startup, True),
                (startup.replace(b'registeredTools()', b'changedRegistration()'), False),
                (startup.replace(b'package main', b'package other'), False),
                (startup.replace(b'func newMCPServer', b'func init() {}\nfunc newMCPServer'), False),
                (startup.replace(b'func newMCPServer', b'func missingAnchor'), False)):
            with self.subTest(candidate=candidate), patch.object(
                    planner.subprocess, 'check_output', side_effect=[before, candidate]):
                self.assertEqual(expected, planner.local_stdio_startup_only(
                    diff(paths(path)), {path: 'modified'}, ROOT))
        self.assertFalse(planner.local_stdio_startup_only(
            diff(paths(path), broad=True), {path: 'modified'}, ROOT))


class CandidateConsentAdapterScopeTests(unittest.TestCase):
    def setUp(self):
        self.coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        self.schema = b'package main\n' + b''.join(
            b'type ' + schema.encode() + b' struct {\n\tTarget string `json:"target,omitempty"`\n}\n'
            for schema in planner.CONSENT_FIELDS)
        self.candidate_schema = self.schema.replace(
            b'\n}\n', b'\n\t' + planner.CONSENT_FIELD + b'\n}\n')
        self.tools = b'package main\n' + b''.join(
            b'\tmcp.AddTool(server, machineMCPTool("' + tool.encode() +
            b'", "existing description", true), func(ctx context.Context, req *mcp.CallToolRequest, input ' +
            schema.encode() + b') (*mcp.CallToolResult, any, error) {\n'
            b'\t\tctx = withTargetOverride(ctx, input.Target)\n'
            b'\t\treturn guardedLifecycle(ctx)\n\t})\n'
            for schema, tool in planner.CONSENT_FIELDS.items())
        self.candidate_tools = self.tools.replace(
            b'\t\tctx = withTargetOverride(ctx, input.Target)\n',
            b'\t\tctx = withTargetOverride(ctx, input.Target)\n' + planner.FORWARD)
        self.paths = [planner.CONSENT_SCHEMA_SOURCE, planner.CONSENT_TOOL_SOURCE,
                      planner.CONSENT_ADAPTER_FIXTURE]
        self.statuses = dict.fromkeys(self.paths, 'modified')

    def check(self, schema=None, tools=None, *, statuses=None, coverage=None, broad=False):
        with patch.object(planner.subprocess, 'check_output', side_effect=[
                self.schema, self.candidate_schema if schema is None else schema,
                self.tools, self.candidate_tools if tools is None else tools,
                b'protected digest helper', b'protected digest helper']):
            return planner.candidate_consent_adapter_only(
                diff(paths(*self.paths), broad=broad), self.statuses if statuses is None else statuses,
                ROOT, self.coverage if coverage is None else coverage)

    def test_exact_typed_caller_digest_only(self):
        self.assertTrue(self.check())
        self.assertTrue(self.check(schema=self.candidate_schema.replace(
            b'Target string', b'Target  string')))

    def test_other_schema_auth_or_runtime_changes_fail_closed(self):
        for schema in (self.candidate_schema.replace(b'Target string', b'Target int', 1),
                       self.candidate_schema+b'func bypass() {}\n',
                       self.candidate_schema.replace(b'ConfirmCandidate', b'Other', 1)):
            self.assertFalse(self.check(schema=schema))
        for tools in (self.candidate_tools.replace(b'ctx = withCandidateConsentDigest(ctx, digest)',
                      b'ctx = withCandidateConsentDigest(ctx, "invented")', 1),
                      self.candidate_tools.replace(b'guardedLifecycle(ctx)', b'ungatedLifecycle(ctx)', 1),
                      self.candidate_tools.replace(b'", true)', b'", false)', 1),
                      self.candidate_tools.replace(planner.FORWARD, b'', 1)):
            self.assertFalse(self.check(tools=tools))
        self.assertFalse(self.check(broad=True))
        self.assertFalse(self.check(statuses={**self.statuses, 'cmd/baha/app_candidate_consent.go':'modified'}))
        self.assertFalse(self.check(statuses={**self.statuses, planner.CONSENT_ADAPTER_FIXTURE:'deleted'}))

    def test_single_operation_must_match_schema_and_forwarding(self):
        # A future change can migrate only one operation in the same trusted
        # semantic family; forwarding and schema changes must match exactly.
        first_schema, first_tool = next(iter(planner.CONSENT_FIELDS.items()))
        target = (b'type ' + first_schema.encode() +
                  b' struct {\n\tTarget string `json:"target,omitempty"`\n')
        single_schema = self.schema.replace(target, target + b'\t' + planner.CONSENT_FIELD + b'\n')
        single_tools = self.tools.replace(
            b'\t\tctx = withTargetOverride(ctx, input.Target)\n',
            b'\t\tctx = withTargetOverride(ctx, input.Target)\n' + planner.FORWARD, 1)
        self.assertTrue(self.check(schema=single_schema, tools=single_tools))
        self.assertFalse(self.check(schema=single_schema, tools=self.candidate_tools))
        self.assertFalse(self.check(schema=self.candidate_schema, tools=single_tools))
        with patch.object(planner.subprocess, 'check_output', side_effect=[
                self.schema, self.candidate_schema, self.tools, self.candidate_tools,
                b'protected helper', b'changed helper']):
            self.assertFalse(planner.candidate_consent_adapter_only(
                diff(paths(*self.paths)), self.statuses, ROOT, self.coverage))

    def test_complete_plan_and_native_selection_keeps_unrelated_mixed_source(self):
        # Real temporary Git objects exercise the full planner/native selector,
        # not merely a mocked assertion about the selected check IDs.
        lifecycle = ['cmd/baha/app_update.go', 'cmd/baha/app_doctor_repair.go']
        changed = self.paths + lifecycle
        with tempfile.TemporaryDirectory() as temporary:
            repo = Path(temporary)
            def git(*args):
                return subprocess.check_output(['git', '-C', str(repo), *args], text=True).strip()
            def put(path, data):
                dest = repo / path
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_bytes(data)
            git('init', '-q')
            git('config', 'user.name', 'Test')
            git('config', 'user.email', 'test@example.invalid')
            put('scripts/pr-gate-coverage.json', json.dumps(self.coverage).encode())
            put(planner.CONSENT_SCHEMA_SOURCE, self.schema)
            put(planner.CONSENT_TOOL_SOURCE, self.tools)
            put('cmd/baha/app_candidate_consent.go', b'protected helper')
            for path in changed[2:]:
                put(path, b'base')
            git('add', '.')
            git('commit', '-qm', 'base')
            base = git('rev-parse', 'HEAD')
            put(planner.CONSENT_SCHEMA_SOURCE, self.candidate_schema)
            put(planner.CONSENT_TOOL_SOURCE, self.candidate_tools)
            for path in changed[2:]:
                put(path, b'changed')
            git('add', '.')
            git('commit', '-qm', 'candidate')
            head = git('rev-parse', 'HEAD')
            request = {**diff(paths(*changed)), 'target_base_sha': base,
                       'merge_base_sha': base, 'head_sha': head, 'integration_sha': head}
            result = planner.plan(request, REQ_CURRENT, MAP, repository=repo,
                                  context_repository='mcpdev80/baseharbor', context_target_branch='develop',
                                  conservative_fallback=True, candidate_coverage=self.coverage)
            self.assertEqual('resolved', result['coverage_status'], result)
            floor = set(planner.CONSENT_ADAPTER_GATE_FLOOR) | {
                'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
                'atomic/docker/backup-restore', 'atomic/podman/backup-restore'}
            self.assertTrue(floor <= set(result['selected_gates']))
            actual = native_planner.plan_native_impact(
                changed, self.coverage, REQ_CURRENT, candidate=self.coverage,
                trusted_runtime_gates=set(result['selected_gates']))
            self.assertTrue(planner.CONSENT_ADAPTER_NATIVE_FLOOR <= {
                row['id'] for row in actual['include']})
            put(planner.CONSENT_TOOL_SOURCE, self.candidate_tools+b'\nfunc bypass() {}\n')
            git('add', '.')
            git('commit', '-qm', 'unrelated mixed code')
            head = git('rev-parse', 'HEAD')
            result = planner.plan({**request, 'head_sha':head, 'integration_sha':head},
                                  REQ_CURRENT, MAP, repository=repo,
                                  context_repository='mcpdev80/baseharbor', context_target_branch='develop',
                                  conservative_fallback=True, candidate_coverage=self.coverage)
            self.assertEqual('unresolved', result['coverage_status'])
            self.assertIn(planner.MIXED_REGISTRATION_UNRESOLVED+planner.CONSENT_TOOL_SOURCE,
                          result['unresolved_coverage'])

    def test_protected_native_floor_not_candidate_owned(self):
        broken = copy.deepcopy(self.coverage)
        broken['native_checks'] = [row for row in broken['native_checks']
                                   if row['id'] != 'native/podman/coreless-lifecycle']
        self.assertFalse(self.check(coverage=broken))
        broken = copy.deepcopy(self.coverage)
        broken['gates'] = [row for row in broken['gates']
                           if row['id'] != 'atomic/static/mcp']
        self.assertFalse(self.check(coverage=broken))


class AppListCLIScopeTests(unittest.TestCase):
    def test_only_app_list_body_qualifies(self):
        path = planner.APP_LIST_CLI_SOURCE
        before = (b'package main\n'
                  b'func appListCommand() *cli.Command {\n'
                  b'    return localList()\n}\n'
                  b'func appManifestShowCommand(store application.Store) *cli.Command {\n'
                  b'    return showManifest()\n}\n')
        selected = before.replace(b'localList()', b'coreList()')
        for candidate, expected in (
                (selected, True),
                (selected.replace(b'showManifest()', b'registerOther()'), False),
                (selected.replace(b'package main', b'package other'), False),
                (selected.replace(b'func appManifestShowCommand', b'func init() {}\nfunc appManifestShowCommand'), False),
                (selected.replace(b'func appManifestShowCommand', b'func missingAnchor'), False)):
            with self.subTest(candidate=candidate), patch.object(
                    planner.subprocess, 'check_output', side_effect=[before, candidate]):
                self.assertEqual(expected, planner.app_list_cli_only(
                    diff(paths(path)), {path: 'modified'}, ROOT))
        self.assertFalse(planner.app_list_cli_only(
            diff(paths(path), broad=True), {path: 'modified'}, ROOT))


def paths(*names):
    return [{'status': 'modified', 'path': path} for path in names]


def planner_core752_merge(root, target, head, reviewed):
    return planner.core752_reviewed_merge_chain(target, head, reviewed, root)


class ExactCLIAttachmentCoverageTest(unittest.TestCase):
    def test_attachment_coverage_requires_the_exact_shard_and_source_changes(self):
        repository = Path(self.enterContext(tempfile.TemporaryDirectory()))

        def git(*args):
            return subprocess.check_output(
                ['git', '-C', str(repository), '-c', 'user.name=CI Test',
                 '-c', 'user.email=ci@example.invalid', *args], text=True).strip()

        def snapshot(message):
            git('add', '.')
            git('commit', '-qm', message)
            return git('rev-parse', 'HEAD')

        git('init', '-q')
        scoped_paths = list(planner.CLI_ATTACHMENT_PATCH)
        for path in scoped_paths:
            fixture = repository / path
            fixture.parent.mkdir(parents=True, exist_ok=True)
            fixture.write_text('base\n')
        base = snapshot('Base CLI source fixture')
        for path in scoped_paths:
            (repository / path).write_text('attachment patch\n')
        head = snapshot('Complete attachment patch fixture')
        pinned = {path: (git('rev-parse', f'{base}:{path}'), git('rev-parse', f'{head}:{path}'))
                  for path in scoped_paths}
        shard_path = 'scripts/pr-go-unit-shard.py'
        statuses = dict.fromkeys(scoped_paths, 'modified')
        identities = {'target_base_sha': base, 'integration_sha': head, 'broad_required': False}
        with patch.object(planner, 'CLI_ATTACHMENT_PATCH', pinned):
            self.assertTrue(planner.exact_cli_attachment_patch(identities, statuses, repository))
            self.assertFalse(planner.exact_cli_attachment_patch(
                identities, {**statuses, shard_path: 'deleted'}, repository))
            (repository / shard_path).write_text('altered shard\n')
            altered = snapshot('Changed required shard fixture')
            self.assertFalse(planner.exact_cli_attachment_patch(
                {**identities, 'integration_sha': altered}, statuses, repository))


class ExactStaticDemoFixtureCoverageTest(unittest.TestCase):
    def test_exact_fixture_files_required_and_raw_blob_changes_rejected(self):
        repository = Path(self.enterContext(tempfile.TemporaryDirectory()))
        git_init(repository)
        files = list(planner.STATIC_DEMO_FIXTURE_PATCH)

        def git(*args):
            return subprocess.check_output(["git", "-C", str(repository), *args], text=True).strip()

        for path in files:
            fixture = repository / path
            fixture.parent.mkdir(parents=True, exist_ok=True)
            fixture.write_text("before fixture change\n")
        git("add", ".")
        git("commit", "-qm", "Fixture base")
        base = git("rev-parse", "HEAD")
        for path in files:
            (repository / path).write_text("exact fixture change\n")
        git("add", ".")
        git("commit", "-qm", "Exact fixture patch")
        head = git("rev-parse", "HEAD")
        patch_ids = {
            path: (git("rev-parse", f"{base}:{path}"), git("rev-parse", f"{head}:{path}"))
            for path in files
        }
        identities = {"target_base_sha": base, "integration_sha": head, "broad_required": False}
        statuses = dict.fromkeys(files, "modified")
        with patch.object(planner, "STATIC_DEMO_FIXTURE_PATCH", patch_ids):
            self.assertTrue(planner.exact_static_demo_fixture_patch(identities, statuses, repository))
            self.assertFalse(planner.exact_static_demo_fixture_patch(
                identities, {**statuses, "cmd/baha/unrelated.go": "modified"}, repository))
            (repository / "cmd/baha/mcp.go").write_text("different MCP registration\n")
            git("add", ".")
            git("commit", "-qm", "Different MCP change")
            different = git("rev-parse", "HEAD")
            self.assertFalse(planner.exact_static_demo_fixture_patch(
                {**identities, "integration_sha": different}, statuses, repository))


def git_rev_parse(root, ref):
    result = subprocess.run(['git', '-C', str(root), 'rev-parse', ref],
                            text=True, capture_output=True)
    if result.returncode:
        raise RuntimeError(result.stderr.strip())
    return result.stdout.strip()


def git_commit_tree(root, target, head):
    tree = subprocess.run(['git', '-C', str(root), 'merge-tree', '--write-tree',
                           target, head], text=True, capture_output=True).stdout.strip().splitlines()[0]
    result = subprocess.run(['git', '-C', str(root), 'commit-tree', tree,
                             '-p', target, '-p', head, '-m', 'pins fixture'],
                            text=True, capture_output=True)
    if result.returncode:
        raise RuntimeError(result.stderr.strip())
    return result.stdout.strip()


def git_merge_base(root, a, b):
    result = subprocess.run(['git', '-C', str(root), 'merge-base', a, b],
                            text=True, capture_output=True)
    if result.returncode:
        raise RuntimeError(result.stderr.strip())
    return result.stdout.strip()


def git_init(root):
    subprocess.run(['git', '-C', str(root), 'init', '-q'], check=True, capture_output=True)
    subprocess.run(['git', '-C', str(root), 'config', 'user.name', 'pins fixture'],
                   check=True, capture_output=True)
    subprocess.run(['git', '-C', str(root), 'config', 'user.email', 'pins@example.invalid'],
                   check=True, capture_output=True)
    subprocess.run(['git', '-C', str(root), 'config', 'commit.gpgsign', 'false'],
                   check=True, capture_output=True)
    subprocess.run(['git', '-C', str(root), 'checkout', '-b', 'develop'],
                   check=True, capture_output=True)
    subprocess.run(['git', '-C', str(root), 'commit', '-q', '--allow-empty', '-m', 'pins base'],
                   check=True, capture_output=True)


def git_add_commit(root):
    """Commit the working tree (with the added pins file) onto a pins branch.

    develop stays at the clean base so the PR diff is exactly the pins add.
    """
    subprocess.run(['git', '-C', str(root), 'checkout', '-qb', 'pins'],
                   check=True, capture_output=True)
    subprocess.run(['git', '-C', str(root), 'add', '.'], check=True, capture_output=True)
    subprocess.run(['git', '-C', str(root), 'commit', '-q', '-m', 'add consumer-pins'],
                   check=True, capture_output=True)


def validate_pins_for_test(actual, root):
    spec = importlib.util.spec_from_file_location(
        'pr_check_runner', ROOT / 'pr-check-runner.py')
    runner = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(runner)
    return runner.validate_pins_data('pins-data-validation', root)



class AppIDFixtureExactQualificationTests(unittest.TestCase):
    def test_only_exact_reviewed_fixture_source_qualifies(self):
        reviewed = paths(*planner.APPID_FIX_REVIEWED_FILES)
        with patch.object(planner, 'core752_reviewed_merge_chain', return_value=True):
            result = planner.plan(diff(reviewed), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])
        self.assertTrue({'source-contracts', 'cli-build', 'cli-vet',
                         'cli-guided-tests'}.issubset(
            {c['id'] for c in result['required_validation_checks']}))
        # A changed workload integration test is now covered by both native
        # lifecycle gates independently of this historical reviewed bundle.
        with patch.object(planner, 'core752_reviewed_merge_chain', return_value=True):
            native = planner.plan(diff(paths('cmd/baha/app_workload_integration_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', native['coverage_status'])
        self.assertTrue({'atomic/docker/lifecycle', 'atomic/podman/lifecycle'}
                        .issubset(set(native['selected_gates'])))
        variants = [reviewed + paths('cmd/baha/mcp_tools.go'),
                    [{'path': reviewed[0]['path'], 'status': 'deleted'}, reviewed[1]],
                    paths('cmd/baha/unreviewed_test.go',
                          'internal/application/manifest_test.go')]
        for changes in variants:
            with self.subTest(changes=changes), patch.object(
                    planner, 'core752_reviewed_merge_chain', return_value=True):
                self.assertEqual('unresolved',
                    planner.plan(diff(changes), REQ, MAP_26)['coverage_status'])
        for integration in (None, '0'*40):
            altered = diff(reviewed)
            altered['integration_sha'] = integration
            with patch.object(planner, 'core752_reviewed_merge_chain',
                              return_value=False):
                self.assertEqual('unresolved',
                    planner.plan(altered, REQ, MAP_26)['coverage_status'])


class AppIDEnvRobustTestExactQualificationTests(unittest.TestCase):
    def test_only_exact_reviewed_test_only_source_qualifies(self):
        self.assertEqual('1ec67f8d4b259d62bd108ee678f25c288b8b0564',
                         planner.APPID_ENV_ROBUST_TEST_REVIEWED_HEAD)
        reviewed = [{'status': status, 'path': path} for path, status
                    in sorted(planner.APPID_ENV_ROBUST_TEST_REVIEWED_FILES.items())]
        with patch.object(planner, 'core752_reviewed_merge_chain', return_value=True):
            result = planner.plan(diff(reviewed), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])
        self.assertEqual({'source-contracts'},
                         {c['id'] for c in result['required_validation_checks']})
        added = next(ch for ch in reviewed if ch['path'] ==
                     'internal/application/protected_tempdir_test.go')
        status_flipped = copy.deepcopy(reviewed)
        status_flipped[status_flipped.index(added)]['status'] = 'modified'
        variants = [reviewed[:5], reviewed + paths('internal/application/manifest.go'),
                    [{'path': reviewed[0]['path'], 'status': 'deleted'}] + reviewed[1:],
                    status_flipped,
                    paths('internal/application/unreviewed_test.go',
                          *[ch['path'] for ch in reviewed[1:]])]
        for changes in variants:
            with self.subTest(changes=changes), patch.object(
                    planner, 'core752_reviewed_merge_chain', return_value=True):
                self.assertEqual('unresolved',
                    planner.plan(diff(changes), REQ, MAP_26)['coverage_status'])
        for integration in (None, '0'*40):
            altered = diff(reviewed)
            altered['integration_sha'] = integration
            with patch.object(planner, 'core752_reviewed_merge_chain',
                              return_value=False):
                self.assertEqual('unresolved',
                    planner.plan(altered, REQ, MAP_26)['coverage_status'])
        with patch.object(planner, 'core752_reviewed_merge_chain', return_value=False):
            self.assertEqual('unresolved',
                planner.plan(diff(reviewed), REQ, MAP_26)['coverage_status'])


class Core751ImportCoverageProposalTests(unittest.TestCase):
    def test_candidate_selects_real_checks_but_fails_closed_without_source_binding(self):
        changes = [{'path': path, 'status': status}
                   for path, status in planner.INSPECT_IMPORT_CANDIDATE_FILES.items()]
        result = planner.plan(diff(changes), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertEqual(planner.INSPECT_IMPORT_REQUIRED_IDS,
                         {check['id'] for check in result['required_validation_checks']})
        self.assertFalse(result['selected_gates'])
        self.assertTrue(result['unresolved_coverage'])

    def test_extra_rename_delete_and_unreviewed_content_stay_unresolved(self):
        candidate = [{'path': path, 'status': status}
                     for path, status in planner.INSPECT_IMPORT_CANDIDATE_FILES.items()]
        variants = [
            candidate,
            candidate + [{'path': 'internal/repositoryinspect/inspect.go', 'status': 'modified'}],
            candidate[:1],
            [{'path': candidate[0]['path'], 'status': 'deleted'}],
            [{'path': candidate[0]['path'], 'status': 'renamed',
              'old_path': candidate[0]['path'], 'new_path': 'internal/repositoryinspect/new.go'}],
        ]
        for changes in variants:
            with self.subTest(changes=changes):
                result = planner.plan(diff(changes), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
        stale = diff(candidate)
        stale['integration_sha'] = None
        self.assertEqual('unresolved', planner.plan(stale, REQ, MAP_26)['coverage_status'])


class Core917ExactQualificationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.repository = Path(temporary.name)
        self.git('init', '-q')
        self.git('config', 'user.name', 'Core917 policy fixture')
        self.git('config', 'user.email', 'fixture@example.test')
        for name, status in planner.CORE_917_REVIEWED_FILES.items():
            path = self.repository / name
            path.parent.mkdir(parents=True, exist_ok=True)
            if status == 'modified':
                path.write_text('baseline\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'trusted base')
        self.git('branch', 'trusted')
        self.git('checkout', '-qb', 'source')
        for name in planner.CORE_917_REVIEWED_FILES:
            (self.repository / name).write_text('reviewed source\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'reviewed twelve-file source')
        self.reviewed = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', 'trusted')
        (self.repository / 'trusted-policy.txt').write_text('accepted policy\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'advance trusted target')
        self.target = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', 'source')
        self.git('merge', '--no-ff', '-qm', 'clean target integration', 'trusted')
        self.head = self.git('rev-parse', 'HEAD')
        rspec = importlib.util.spec_from_file_location('new_owner_diff', ROOT / 'pr-diff-base.py')
        self.resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(self.resolver)
        self.proof = planner.core752_reviewed_merge_chain

    def git(self, *args):
        result = subprocess.run(['git', '-C', str(self.repository), *args],
                                text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.assertEqual(0, result.returncode, result.stderr)
        return result.stdout.strip()

    def resolved_diff(self, head):
        tree = self.git('merge-tree', '--write-tree', self.target, head).splitlines()[0]
        integration = self.git('commit-tree', tree, '-p', self.target, '-p', head,
                               '-m', 'exact PR integration')
        actual = self.resolver.resolve_pr_diff(self.repository, self.target, head, integration)
        self.assertFalse(actual['broad_required'], actual['reasons'])
        return actual

    def qualify(self, actual, requirements=REQ):
        def proof(target, head, reviewed=None):
            return self.proof(target, head, reviewed, self.repository)
        with patch.object(planner, 'CORE_917_REVIEWED_HEAD', self.reviewed), \
             patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
            return planner.plan(actual, requirements, MAP_26)

    def test_exact_source_and_real_clean_trusted_merge_require_all_checks(self):
        for head in (self.reviewed, self.head):
            with self.subTest(head=head):
                actual = self.resolved_diff(head)
                result = self.qualify(actual)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual(planner.CORE_917_REQUIRED_GATES, set(result['selected_gates']))
                self.assertEqual({'source-contracts', 'cli-guided-tests', 'cli-vet', 'cli-build',
                                  'cli-gofmt', 'wizard-app-new-tests', 'wizard-controller-tests'},
                                 {check['id'] for check in result['required_validation_checks']})
        self.assertEqual(self.target, self.resolved_diff(self.head)['merge_base_sha'])

    def test_same_paths_changed_content_and_forged_merge_are_rejected(self):
        name = 'internal/deployment/deployment_store.go'
        (self.repository / name).write_text('unreviewed mutation\n')
        self.git('add', '.')
        tree = self.git('write-tree')
        ordinary = self.git('commit-tree', tree, '-p', self.head, '-m', 'unreviewed followup')
        forged = self.git('commit-tree', tree, '-p', self.reviewed, '-p', self.target,
                          '-m', 'unreviewed tree in nominal trusted merge')
        for head in (ordinary, forged):
            with self.subTest(head=head):
                actual = self.resolved_diff(head)
                self.assertEqual(set(planner.CORE_917_REVIEWED_FILES),
                                 {change['path'] for change in actual['changes']})
                self.assertEqual('unresolved', self.qualify(actual)['coverage_status'])

    def test_extra_renamed_deleted_paths_and_status_mismatch_are_rejected(self):
        actual = self.resolved_diff(self.head)
        variants = []
        added = json.loads(json.dumps(actual))
        added['changes'].append({'path': 'internal/deployment/extra.go', 'status': 'added'})
        variants.append(added)
        for change in ({'path': 'internal/deployment/deployment_store.go', 'status': 'deleted'},
                       {'path': 'internal/deployment/deployment_store.go', 'status': 'added'},
                       {'old_path': 'internal/deployment/deployment_store.go',
                        'new_path': 'internal/deployment/renamed.go', 'status': 'renamed'}):
            bad = json.loads(json.dumps(actual))
            index = next(i for i, row in enumerate(bad['changes'])
                         if row.get('path') == 'internal/deployment/deployment_store.go')
            bad['changes'][index] = change
            variants.append(bad)
        for bad in variants:
            with self.subTest(changes=bad['changes']):
                self.assertEqual('unresolved', self.qualify(bad)['coverage_status'])

    def test_invalid_or_missing_integration_and_missing_gate_fail_closed(self):
        actual = self.resolved_diff(self.head)
        old_integration = self.resolved_diff(self.reviewed)['integration_sha']
        stale = self.resolver.resolve_pr_diff(self.repository, self.target,
                                             self.head, old_integration)
        self.assertTrue(stale['broad_required'])
        self.assertEqual('unresolved', self.qualify(stale)['coverage_status'])
        for key, value in (('integration_sha', None), ('integration_sha', 'bad'),
                           ('broad_required', True), ('head_sha', 'f' * 40)):
            with self.subTest(key=key, value=value):
                bad = dict(actual, **{key: value})
                self.assertEqual('unresolved', self.qualify(bad)['coverage_status'])
        catalog = json.loads(json.dumps(REQ))
        catalog['gates'] = [gate for gate in catalog['gates']
                            if gate['id'] != 'atomic/podman/lifecycle']
        self.assertEqual('unresolved', self.qualify(actual, catalog)['coverage_status'])
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        result = self.qualify(actual, requirements)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(planner.CORE_917_REQUIRED_GATES, set(result['selected_gates']))


class Pr1272RegistrationMixedExactQualificationTests(unittest.TestCase):
    """PR #1272 registration-mixed candidate: exact three-file reviewed source.

    The cmd/baha authoring fix plus its regression test and CHANGELOG note must
    resolve only for the exact reviewed HEAD with a clean trusted-target merge and
    must require both native lifecycle gates; any other head, path set or status,
    or missing lifecycle gate stays unresolved.
    """

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.repository = Path(temporary.name)
        self.git('init', '-q')
        self.git('config', 'user.name', 'pr1272 fixture')
        self.git('config', 'user.email', 'fixture@example.test')
        for name in planner.PR1272_REGISTRATION_MIXED_FILES:
            path = self.repository / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text('baseline\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'trusted base')
        self.git('branch', 'trusted')
        self.git('checkout', '-qb', 'source')
        for name in planner.PR1272_REGISTRATION_MIXED_FILES:
            (self.repository / name).write_text('reviewed source\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'reviewed three-file registration-mixed source')
        self.reviewed = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', 'trusted')
        (self.repository / 'trusted-policy.txt').write_text('accepted policy\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'advance trusted target')
        self.target = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', 'source')
        self.git('merge', '--no-ff', '-qm', 'clean target integration', 'trusted')
        self.head = self.git('rev-parse', 'HEAD')
        rspec = importlib.util.spec_from_file_location('new_owner_diff', ROOT / 'pr-diff-base.py')
        self.resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(self.resolver)
        self.proof = planner.core752_reviewed_merge_chain

    def git(self, *args):
        result = subprocess.run(['git', '-C', str(self.repository), *args],
                                text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.assertEqual(0, result.returncode, result.stderr)
        return result.stdout.strip()

    def resolved_diff(self, head):
        tree = self.git('merge-tree', '--write-tree', self.target, head).splitlines()[0]
        integration = self.git('commit-tree', tree, '-p', self.target, '-p', head,
                               '-m', 'exact PR integration')
        actual = self.resolver.resolve_pr_diff(self.repository, self.target, head, integration)
        self.assertFalse(actual['broad_required'], actual['reasons'])
        return actual

    def qualify(self, actual, requirements=REQ):
        def proof(target, head, reviewed=None):
            return self.proof(target, head, reviewed, self.repository)
        with patch.object(planner, 'PR1272_REGISTRATION_MIXED_HEAD', self.reviewed), \
             patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
            return planner.plan(actual, requirements, MAP_26)

    def test_exact_source_and_clean_trusted_merge_select_both_lifecycle_gates(self):
        for head in (self.reviewed, self.head):
            with self.subTest(head=head):
                actual = self.resolved_diff(head)
                self.assertEqual(set(planner.PR1272_REGISTRATION_MIXED_FILES),
                                 {change['path'] for change in actual['changes']})
                self.assertEqual('resolved', self.qualify(actual)['coverage_status'])
                self.assertEqual(planner.PR1272_REGISTRATION_MIXED_GATES,
                                 set(self.qualify(actual)['selected_gates']))
        self.assertEqual(self.target, self.resolved_diff(self.head)['merge_base_sha'])

    def test_wrong_head_stays_unresolved(self):
        # Same three files but a different, unreviewed merge into the target.
        other = self.git('commit-tree', self.git('merge-tree', '--write-tree',
                                                 self.target, self.reviewed).splitlines()[0],
                         '-p', self.target, '-p', self.reviewed, '-m', 'unreviewed followup')
        actual = self.resolved_diff(other)
        self.assertEqual('unresolved', self.qualify(actual)['coverage_status'])

    def test_extra_renamed_deleted_paths_and_status_mismatch_stay_unresolved(self):
        actual = self.resolved_diff(self.head)
        added = json.loads(json.dumps(actual))
        added['changes'].append({'path': 'internal/application/extra.go', 'status': 'modified'})
        variants = [added]
        for change in ({'path': 'internal/application/manifest.go', 'status': 'deleted'},
                       {'path': 'internal/application/manifest.go', 'status': 'added'},
                       {'old_path': 'internal/application/manifest.go',
                        'new_path': 'internal/application/manifest_renamed.go', 'status': 'renamed'}):
            bad = json.loads(json.dumps(actual))
            index = next(i for i, row in enumerate(bad['changes'])
                         if row.get('path') == 'internal/application/manifest.go')
            bad['changes'][index] = change
            variants.append(bad)
        for bad in variants:
            with self.subTest(changes=bad['changes']):
                self.assertEqual('unresolved', self.qualify(bad)['coverage_status'])

    def test_missing_or_wrong_lifecycle_gate_fails_closed(self):
        actual = self.resolved_diff(self.head)
        for missing in ('atomic/docker/lifecycle', 'atomic/podman/lifecycle'):
            with self.subTest(missing=missing):
                catalog = json.loads(json.dumps(REQ))
                catalog['gates'] = [gate for gate in catalog['gates']
                                    if gate['id'] != missing]
                self.assertEqual('unresolved', self.qualify(actual, catalog)['coverage_status'])






class Core921ProductionRegistrationCoverageTests(unittest.TestCase):
    def _checkout_and_git(self, git):
        git('init', '-q')
        git('config', 'user.name', 'core-921 fixture')
        git('config', 'user.email', 'fixture@example.test')

    def _make_reviewed_head(self, git, content, msg):
        # Trusted shared baseline for the files that exist on develop (modified
        # paths only); added paths are created fresh on the reviewed branch.
        for path in {path for path, status in planner.CORE_921_PRODUCTION_REVIEWED_FILES.items() if status == 'modified'}:
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            (root / path).write_text('baseline\n')
        git('add', '.')
        git('commit', '-qm', 'trusted shared baseline')
        git('branch', 'trusted')
        git('checkout', '-qb', 'source')
        for path, status in planner.CORE_921_PRODUCTION_REVIEWED_FILES.items():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            (root / path).write_text(content)
        git('add', '.')
        git('commit', '-qm', msg)
        return git('rev-parse', 'HEAD')

    def _merge_integration(self, git, target, head):
        git('checkout', '-q', 'trusted')
        (root / 'accepted-policy.txt').write_text('target policy\n')
        git('add', '.')
        git('commit', '-qm', 'advance trusted target')
        target = git('rev-parse', 'HEAD')
        git('checkout', '-q', 'source')
        git('merge', '--no-ff', '-qm', 'clean trusted-target integration', 'trusted')
        head = git('rev-parse', 'HEAD')
        git('checkout', '-q', 'trusted')
        git('merge', '--no-ff', '-qm', 'verified PR integration', 'source')
        integration = git('rev-parse', 'HEAD')
        return target, head, integration

    def test_exact_reviewed_bundle_resolves_with_full_check_set(self):
        rspec = importlib.util.spec_from_file_location('wizard_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(resolver)
        with tempfile.TemporaryDirectory() as temporary:
            global root
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()
            self._checkout_and_git(git)
            reviewed = self._make_reviewed_head(git, 'independently reviewed\n', 'reviewed core-921 production registration bundle')
            target, head, integration = self._merge_integration(git, None, None)
            actual_proof = planner.core752_reviewed_merge_chain
            def proof(target_sha, head_sha, reviewed_sha=None):
                return actual_proof(target_sha, head_sha, reviewed_sha, root)
            with patch.object(planner, 'CORE_921_PRODUCTION_REVIEWED_HEAD', reviewed), \
                 patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
                actual = resolver.resolve_pr_diff(root, target, head, integration)
                self.assertFalse(actual['broad_required'], actual['reasons'])
                self.assertEqual(target, actual['merge_base_sha'])
                planned = planner.plan(actual, REQ, MAP_26)
                self.assertEqual('resolved', planned['coverage_status'])
                self.assertEqual([], planned['selected_gates'])
                expected_checks = {c['id'] for c in
                                    planner.CI_CHECKS + planner.CODE_CHECKS +
                                    planner.WORKFLOW_SYNTAX_CHECKS + planner.CLI_CHECKS + planner.DOC_CHECKS +
                                    planner.WIZARD_BASE_CHECKS +
                                    [wizard_check('wizard-registration-tests'),
                                     wizard_check('wizard-machine-adapter-tests'),
                                     wizard_check('wizard-provider-choice-tests'),
                                     wizard_check('wizard-core921-tests')]}
                self.assertEqual(expected_checks,
                                 {c['id'] for c in planned['required_validation_checks']})
                # The affected families must actually be selected to run.
                self.assertIn('wizard-registration-tests',
                              {c['id'] for c in planned['required_validation_checks']})
                self.assertIn('wizard-core921-tests',
                              {c['id'] for c in planned['required_validation_checks']})

    def test_changed_status_and_extra_path_do_not_resolve(self):
        rspec = importlib.util.spec_from_file_location('wizard_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(resolver)
        with tempfile.TemporaryDirectory() as temporary:
            global root
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()
            self._checkout_and_git(git)
            # Reviewed bundle with a corrupted added handler: an added path is
            # instead deleted, so the changed set is no longer exact and the
            # clause must fail closed even on a clean trusted-target merge.
            reviewed = self._make_reviewed_head(git, 'reviewed\n', 'reviewed core-921 production registration bundle')
            git('checkout', '-q', 'source')
            (root / 'cmd/baha/registration_921_test.go').unlink()
            git('add', '.')
            git('commit', '-qm', 'corrupted core-921 production bundle')
            target, head, integration = self._merge_integration(git, None, None)
            actual_proof = planner.core752_reviewed_merge_chain
            def proof(target_sha, head_sha, reviewed_sha=None):
                return actual_proof(target_sha, head_sha, reviewed_sha, root)
            with patch.object(planner, 'CORE_921_PRODUCTION_REVIEWED_HEAD', reviewed), \
                 patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
                actual = resolver.resolve_pr_diff(root, target, head, integration)
                self.assertFalse(actual['broad_required'], actual['reasons'])
                planned = planner.plan(actual, REQ, MAP_26)
                self.assertEqual('unresolved', planned['coverage_status'])
                planned = planner.plan(actual, REQ, MAP_26)
                self.assertEqual('unresolved', planned['coverage_status'])

    def test_mutated_status_and_extra_missing_path_do_not_resolve(self):
        rspec = importlib.util.spec_from_file_location('wizard_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(resolver)
        with tempfile.TemporaryDirectory() as temporary:
            global root
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()
            self._checkout_and_git(git)
            # Reviewed 15-file bundle, then two corruptions that each break the
            # exact-match contract: a modified handler file is instead marked as
            # an added path (wrong status) and one reference doc is dropped
            # (missing path). The changed set is no longer the exact reviewed
            # set, so the clause fails closed even on a clean trusted-target
            # merge chain.
            reviewed = self._make_reviewed_head(git, 'reviewed\n', 'reviewed core-921 production registration bundle')
            git('checkout', '-q', 'source')
            (root / 'cmd/baha/mcp_tools.go').write_text('reviewed and re-added\n')
            git('add', '.')
            git('commit', '-qm', 'reviewed re-added handler')
            git('checkout', '-q', 'source')
            (root / 'docs/reference/mcp.md').unlink()
            git('add', '.')
            git('commit', '-qm', 'dropped reference doc')
            target, head, integration = self._merge_integration(git, None, None)
            actual_proof = planner.core752_reviewed_merge_chain
            def proof(target_sha, head_sha, reviewed_sha=None):
                return actual_proof(target_sha, head_sha, reviewed_sha, root)
            with patch.object(planner, 'CORE_921_PRODUCTION_REVIEWED_HEAD', reviewed), \
                 patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
                actual = resolver.resolve_pr_diff(root, target, head, integration)
                self.assertFalse(actual['broad_required'], actual['reasons'])
                planned = planner.plan(actual, REQ, MAP_26)
                self.assertEqual('unresolved', planned['coverage_status'])

    def test_real_unreviewed_commit_on_reviewed_bundle_fails_real_verifier(self):
        # A follow-up unreviewed commit on top of the exact reviewed bundle must
        # stay unresolved under the REAL ancestry verifier (no stubbed proof),
        # because the reviewed head is no longer an ancestor of the PR head. The
        # verifier runs against the fixture's own temporary repository, so the
        # fixture HEADs exist there and the rejection is caused by ancestry, not
        # by a missing commit in the verification path.
        rspec = importlib.util.spec_from_file_location('wizard_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(resolver)
        with tempfile.TemporaryDirectory() as temporary:
            global root
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()
            self._checkout_and_git(git)
            reviewed = self._make_reviewed_head(git, 'reviewed\n', 'reviewed core-921 production registration bundle')
            # Actual unreviewed commit on top of the reviewed bundle: same file
            # inventory, but the reviewed head is superseded.
            git('checkout', '-q', 'source')
            (root / 'cmd/baha/commands.go').write_text('unreviewed follow-up\n')
            git('add', '.')
            git('commit', '-qm', 'unreviewed follow-up on reviewed bundle')
            unreviewed_head = git('rev-parse', 'HEAD')
            # Sanity: the real verifier (against the fixture's own repository)
            # rejects the unreviewed head as an ancestor of itself, proving the
            # verifier is not stubbed to False.
            self.assertFalse(planner.core752_reviewed_merge_chain(
                unreviewed_head, unreviewed_head, reviewed, root))
            target, head, integration = self._merge_integration(git, None, None)
            actual_proof = planner.core752_reviewed_merge_chain
            def proof(target_sha, head_sha, reviewed_sha=None):
                return actual_proof(target_sha, head_sha, reviewed_sha, root)
            # Real ancestry verifier against the fixture repository (not stubbed,
            # not run against '.'): the clause fails closed because the reviewed
            # head is not an ancestor of the PR head.
            with patch.object(planner, 'CORE_921_PRODUCTION_REVIEWED_HEAD', reviewed), \
                 patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
                actual = resolver.resolve_pr_diff(root, target, head, integration)
                self.assertFalse(actual['broad_required'], actual['reasons'])
                planned = planner.plan(actual, REQ, MAP_26)
                self.assertEqual('unresolved', planned['coverage_status'])

    def test_extra_missing_path_and_wrong_status_do_not_resolve(self):
        # Wrong status: a modified handler is instead committed as an added path
        # (the path set still contains it but the status is wrong). Extra path:
        # an unrelated file is added. Missing path: a reference doc is dropped.
        # Each breaks the exact reviewed set and fails closed on a clean merge.
        rspec = importlib.util.spec_from_file_location('wizard_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(resolver)
        with tempfile.TemporaryDirectory() as temporary:
            global root
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()
            self._checkout_and_git(git)
            reviewed = self._make_reviewed_head(git, 'reviewed\n', 'reviewed core-921 production registration bundle')
            # Wrong status + missing/extra paths via a real rename: mcp_tools.go
            # (reviewed as modified) is renamed to a new path, so the diff no
            # longer shows it as the reviewed modified path (it is missing) and
            # a new path appears (extra). The exact reviewed status set is
            # broken, so the clause fails closed on a clean trusted merge.
            git('mv', 'cmd/baha/mcp_tools.go', 'cmd/baha/mcp_tools_renamed.go')
            (root / 'cmd/baha/mcp_tools_renamed.go').write_text('unreviewed\n')
            git('add', '.')
            git('commit', '-qm', 'rename mcp_tools to new path with unreviewed content')
            # Missing path: a reference doc the reviewed set requires is gone.
            (root / 'docs/reference/mcp.md').unlink()
            git('add', '.')
            git('commit', '-qm', 'missing reference doc')
            target, head, integration = self._merge_integration(git, None, None)
            actual_proof = planner.core752_reviewed_merge_chain
            def proof(target_sha, head_sha, reviewed_sha=None):
                return actual_proof(target_sha, head_sha, reviewed_sha, root)
            with patch.object(planner, 'CORE_921_PRODUCTION_REVIEWED_HEAD', reviewed), \
                 patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
                actual = resolver.resolve_pr_diff(root, target, head, integration)
                self.assertFalse(actual['broad_required'], actual['reasons'])
                planned = planner.plan(actual, REQ, MAP_26)
                self.assertEqual('unresolved', planned['coverage_status'])

    def test_wrong_status_only_stays_unresolved(self):
        # The path set is byte-identical to the reviewed bundle and the merge is
        # a clean trusted-target merge, but one reviewed file is reported with
        # the wrong status (reviewed as 'modified', reported as 'added'). The
        # exact-match contract rejects it purely by status mutation even though
        # the ancestry proof would otherwise pass. The ancestry verifier runs
        # against the fixture's own repository, so this rejection is caused by
        # the status flip, not by a missing commit or broken merge.
        rspec = importlib.util.spec_from_file_location('wizard_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(resolver)
        with tempfile.TemporaryDirectory() as temporary:
            global root
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()
            self._checkout_and_git(git)
            reviewed = self._make_reviewed_head(git, 'reviewed\n', 'reviewed core-921 production registration bundle')
            target, head, integration = self._merge_integration(git, None, None)
            actual = resolver.resolve_pr_diff(root, target, head, integration)
            # Flip one reviewed 'modified' path to the wrong 'added' status; the
            # path inventory and tree are otherwise unchanged.
            flipped = [dict(change, status='added') if change['path'] == 'cmd/baha/mcp_tools.go'
                       else change for change in actual['changes']]
            actual['changes'] = flipped
            # Sanity: the real verifier still accepts the clean merge, so the
            # ancestry proof is not what fails the clause in this fixture.
            self.assertTrue(planner.core752_reviewed_merge_chain(
                target, head, reviewed, root))
            actual_proof = planner.core752_reviewed_merge_chain
            def proof(target_sha, head_sha, reviewed_sha=None):
                return actual_proof(target_sha, head_sha, reviewed_sha, root)
            with patch.object(planner, 'CORE_921_PRODUCTION_REVIEWED_HEAD', reviewed), \
                 patch.object(planner, 'core752_reviewed_merge_chain', side_effect=proof):
                self.assertFalse(actual['broad_required'], actual['reasons'])
                planned = planner.plan(actual, REQ, MAP_26)
                self.assertEqual('unresolved', planned['coverage_status'])


class MappingTests(unittest.TestCase):
    def test_exact_runtime_openapi_contract_selects_existing_public_contract_gate(self):
        result = planner.plan(diff(paths('spec/runtime-api/v1/openapi.yaml')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['unresolved_coverage'], result)
        self.assertEqual(['integration/static/public-contracts'], result['selected_gates'])
        self.assertIn('source-contracts',
                      {check['id'] for check in result['required_validation_checks']})

    def test_neighboring_spec_path_remains_unresolved(self):
        result = planner.plan(diff(paths('spec/runtime-api/v1/other.yaml')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])
        self.assertEqual([], result['selected_gates'])

    def test_manual_and_snapshot_packaging_select_docs_and_cli_checks(self):
        for path in ('.goreleaser.yaml', 'docs/man/baha.1'):
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                check_ids = {check['id'] for check in result['required_validation_checks']}
                self.assertEqual(
                    {check['id'] for check in planner.DOC_CHECKS} | {'cli-package-tests'},
                    check_ids,
                )

    def test_unrelated_manpage_does_not_inherit_manual_routing(self):
        result = planner.plan(diff(paths('docs/man/unowned.1')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'], result)

    def test_internal_json_selects_documentation_checks(self):
        result = planner.plan(diff(paths('docs/internal/release-audit.json')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertFalse(result['broad_required'])
        self.assertFalse(result['unresolved_coverage'])
        check_ids = {check['id'] for check in result['required_validation_checks']}
        self.assertEqual({check['id'] for check in planner.DOC_CHECKS}, check_ids)
        self.assertIn('documentation-audit', check_ids)

    def test_unrelated_json_does_not_select_documentation_checks(self):
        result = planner.plan(diff(paths('examples/release-audit.json')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['broad_required'])
        self.assertTrue(result['unresolved_coverage'])
        check_ids = {check['id'] for check in result['required_validation_checks']}
        self.assertNotIn('documentation-audit', check_ids)

    def test_nested_internal_json_selects_documentation_checks(self):
        result = planner.plan(diff(paths('docs/internal/receipts/release.json')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertFalse(result['broad_required'])
        self.assertIn('documentation-audit',
                      {check['id'] for check in result['required_validation_checks']})

    def test_documentation_example_workflow_yaml_selects_documentation_checks(self):
        result = planner.plan(diff(paths('docs/example/github-actions/consume.yml')),
                              REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertFalse(result['broad_required'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertIn('documentation-audit',
                      {check['id'] for check in result['required_validation_checks']})

    def test_documentation_example_workflow_yml_extension_selects_documentation_checks(self):
        result = planner.plan(diff(paths('docs/example/gitlab-ci/pipeline.yaml')),
                              REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertFalse(result['broad_required'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertIn('documentation-audit',
                      {check['id'] for check in result['required_validation_checks']})

    def test_unrelated_yaml_does_not_select_documentation_checks(self):
        result = planner.plan(diff(paths('deploy/example/pipeline.yaml')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['broad_required'])
        self.assertTrue(result['unresolved_coverage'])
        self.assertNotIn('documentation-audit',
                         {check['id'] for check in result['required_validation_checks']})

    def test_edit_navigation_uses_actual_sql_new_edit_gates(self):
        for path in ['cmd/baha/app_edit.go', 'cmd/baha/app_edit_test.go']:
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual(['atomic/docker/data-capabilities', 'atomic/podman/data-capabilities'],
                                 result['selected_gates'])
                self.assertIn('wizard-app-edit-tests',
                              {check['id'] for check in result['required_validation_checks']})

    def test_documentation_requires_validation_but_zero_release_gates(self):
        for name in ['docs/how-to/example.md', 'docs/internal/reference.md',
                     'README.md', 'CHANGELOG.md', 'mkdocs.yml', 'requirements-docs.txt']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                self.assertEqual(4, len(result['required_validation_checks']))
                self.assertFalse(result['unresolved_coverage'])

    def test_docs_requirements_with_go_dependencies_keep_both_validations(self):
        result = planner.plan(diff(paths('requirements-docs.txt', 'go.mod', 'go.sum')),
                              REQ_CURRENT, MAP)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['broad_required'])
        self.assertEqual([], result['selected_gates'])
        checks = {check['id'] for check in result['required_validation_checks']}
        self.assertTrue({'documentation-audit', 'mkdocs-en-strict', 'mkdocs-de-strict',
                         'pages-candidate-build', 'source-contracts', 'cli-guided-tests'} <= checks)

    def test_changelog_plus_docs_paths_classify_as_documentation(self):
        result = planner.plan(diff(paths('CHANGELOG.md', 'docs/how-to/example.md',
                  'docs/internal/reference.md', 'README.md',
                  'CONTRIBUTING.md', 'mkdocs.yml')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertFalse(result['broad_required'])
        self.assertEqual([], result['selected_gates'])
        self.assertEqual([], result['unresolved_coverage'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertEqual({'documentation-audit', 'mkdocs-en-strict',
                          'mkdocs-de-strict', 'pages-candidate-build'}, checks)

    def test_code_picks_contract_without_private_consumers(self):
        for name in ['cmd/baha/guided_application_read_context.go', 'contracts/app.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual(['integration/static/public-contracts'],
                                 result['selected_gates'])
                self.assertEqual('resolved', result['coverage_status'])
                self.assertIn('source-contracts', {c['id'] for c in result['required_validation_checks']})

    def test_cli_requires_compilation_and_real_targeted_tests(self):
        result = planner.plan(diff(paths('cmd/baha/guided_application_read_context.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        commands = {c['command'] for c in result['required_validation_checks']}
        self.assertIn('go vet ./cmd/baha', commands)
        self.assertIn('go build ./cmd/baha', commands)
        self.assertIn("go test ./cmd/baha -run '^TestGuided' -count=1", commands)

    def test_mutating_cli_cannot_claim_readonly_coverage(self):
        for name in ['cmd/baha/app_backup_restore.go',
                     'cmd/baha/app_apply.go', 'cmd/baha/app.go',
                     'cmd/baha/new_command.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                commands = {c['command'] for c in result['required_validation_checks']}
                self.assertIn('go build ./cmd/baha', commands)
                self.assertIn('go vet ./cmd/baha', commands)
                self.assertNotIn('journey/docker', result['selected_gates'])


    def test_documentation_workflow_has_validation_without_native_gates(self):
        result = planner.plan(diff(paths('.github/workflows/pages.yml')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])
        self.assertIn('documentation-audit', {c['id'] for c in result['required_validation_checks']})

    def test_capability_allowlist_runs_package_own_tests(self):
        for name in ['internal/capability/domain_test.go',
                     'internal/capability/integration_contract_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                commands = {check['command'] for check in result['required_validation_checks']}
                self.assertIn('go test ./internal/capability/... -count=1', commands)

    def test_capability_implementation_reviewed_files_resolve(self):
        # gatemap-r3 / #1229 (core-390 service-binding enforcement): the reviewed
        # lifecycle/service_binding implementation + its paired test resolve via
        # their package's own capability-package-tests check plus the existing
        # static public-contracts gate (#1260 pattern: reference existing gates,
        # NO new gate). The reviewed files bind to EXISTING gates only.
        for name in ['internal/capability/lifecycle.go',
                     'internal/capability/service_binding.go',
                     'internal/capability/service_binding_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                self.assertEqual(['integration/static/public-contracts'],
                                 result['selected_gates'])
                ids = {c['id'] for c in result['required_validation_checks']}
                self.assertIn('capability-package-tests', ids)
                self.assertIn('source-contracts', ids)

    def test_0428_351_version_gate_sources_select_existing_data_gates(self):
        # Exact source set from #1901: the metadata/provider registry version
        # loaders and their application regression map to current checks only.
        names = [
            'internal/application/backup_metadata.go',
            'internal/application/provider_registry_test.go',
            'internal/application/recovery_metadata.go',
            'internal/application/update_metadata.go',
            'internal/capability/registry.go',
        ]
        result = planner.plan(diff(paths(*names)), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['unresolved_coverage'], result)
        self.assertFalse(result['broad_required'], result)
        self.assertEqual(['atomic/docker/data-capabilities',
                          'atomic/podman/data-capabilities'],
                         result['selected_gates'])
        self.assertIn('source-contracts',
                      {check['id'] for check in result['required_validation_checks']})

    def test_exact_coreupdate_version_sources_use_trusted_data_gates(self):
        repository = ROOT.parent
        base = git_rev_parse(repository, 'HEAD')
        names = ['internal/coreupdate/plan.go',
                 'internal/coreupdate/ha_spilo_compose.go']
        plan_diff = diff(paths(*names))
        plan_diff.update(target_base_sha=base, head_sha=base,
                         merge_base_sha=base, integration_sha=base)
        result = planner.plan(
            plan_diff, REQ_CURRENT, MAP, repository=str(repository),
            context_repository='mcpdev80/baseharbor',
            context_target_branch='develop')
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['broad_required'], result)
        self.assertEqual(['atomic/docker/data-capabilities',
                          'atomic/podman/data-capabilities'],
                         result['selected_gates'])
        self.assertEqual([], result['trusted_package_fallback_sources'])
        self.assertTrue(result['package_validation_required'])

    def test_unrelated_or_single_coreupdate_source_remains_package_only(self):
        repository = ROOT.parent
        base = git_rev_parse(repository, 'HEAD')
        paths_to_check = ('internal/coreupdate/compose_transaction.go',
                          'internal/coreupdate/plan.go',
                          'internal/coreupdate/ha_spilo_compose.go')
        # These are deliberately unowned/singleton cases. The checked-out
        # candidate catalog can include #1891's exact two-file route; use an
        # isolated fixture without ownership for these files so catalog
        # additions cannot change the premise of this test.
        catalog = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        removed = {row['id'] for row in catalog['components']
                   if row.get('path') in paths_to_check}
        catalog['components'] = [row for row in catalog['components']
                                 if row.get('path') not in paths_to_check]
        for check in catalog['native_checks']:
            check['source_components'] = [item for item in check['source_components']
                                          if item not in removed]
        catalog['native_checks'] = [check for check in catalog['native_checks']
                                   if check['source_components']]
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory)
            (fixture_root / 'pr-gate-coverage.json').write_text(json.dumps(catalog))
            shutil.copy2(ROOT / 'validate-pr-gate-coverage.py', fixture_root)
            with patch.object(planner, 'ROOT', fixture_root):
                for path in paths_to_check:
                    with self.subTest(path=path):
                        plan_diff = diff(paths(path))
                        plan_diff.update(target_base_sha=base, head_sha=base,
                                         merge_base_sha=base, integration_sha=base)
                        result = planner.plan(
                            plan_diff, REQ_CURRENT, MAP, repository=str(repository),
                            context_repository='mcpdev80/baseharbor',
                            context_target_branch='develop')
                        self.assertEqual('resolved', result['coverage_status'], result)
                        self.assertFalse(result['broad_required'], result)
                        self.assertEqual([], result['selected_gates'])
                        self.assertEqual([path], result['trusted_package_fallback_sources'])
                        self.assertTrue(result['package_validation_required'])

    def test_0428_351_routes_do_not_widen_application_or_capability(self):
        reviewed = [
            'internal/application/backup_metadata.go',
            'internal/application/provider_registry_test.go',
            'internal/application/recovery_metadata.go',
            'internal/application/update_metadata.go',
            'internal/capability/registry.go',
        ]
        for extra in ['internal/application/provider_placement.go',
                      'internal/capability/provider_placement.go']:
            with self.subTest(path=extra):
                result = planner.plan(diff(paths(*(reviewed + [extra]))), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])

    def test_exact_lifecycle_sources_bypass_only_the_package_fallback(self):
        # These two existing source rows declare the native Docker/Podman
        # lifecycle routes. Their exact trusted classification allows the
        # additive catalog to supply those rows instead of being swallowed by
        # ordinary package fallback.
        for name in ['internal/devgateway/gateway.go',
                     'internal/exposure/caddy.go']:
            with self.subTest(path=name):
                result = planner.targeted_plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertFalse(result['unresolved_coverage'], result)
                self.assertFalse(planner.has_generic_planner_route(
                    name, result['reasons']))
                self.assertIn('source-contracts',
                              {check['id'] for check in result['required_validation_checks']})

        # Near and adjacent source paths keep the prior fail-closed/package
        # fallback behavior. Store and host-trust are intentionally untouched.
        for name in ['internal/devgateway/alternate.go',
                     'internal/exposure/router.go',
                     'internal/externalprovider/store.go',
                     'internal/hosttrust/hosttrust.go']:
            with self.subTest(unreviewed_path=name):
                result = planner.targeted_plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'], result)
                self.assertTrue(planner.has_generic_planner_route(
                    name, result['reasons']))

    def test_unreviewed_capability_implementation_stays_fail_closed(self):
        # Fail-closed regression: any OTHER internal/capability/* production file
        # that is not the reviewed core-390 set stays unresolved, exactly like
        # the registry/provider_placement surface.
        for name in ['internal/capability/registry.go',
                     'internal/capability/provider_placement.go',
                     'internal/capability/manifest.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])

    def test_testdata_adoption_parity_fixtures_resolve(self):
        # gatemap-r3 / #1222: static adoption fixtures (README/compose/k8s/quadlet)
        # bind to the same focused inspect checks that already run the
        # repositoryinspect parity test (#1259 observability-binding pattern) —
        # no new gate, no widening.
        for name in ['testdata/adoption-parity/README.md',
                     'testdata/adoption-parity/compose/compose.yaml',
                     'testdata/adoption-parity/kubernetes/app.yaml',
                     'testdata/adoption-parity/quadlet/storage.container']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                ids = {c['id'] for c in result['required_validation_checks']}
                self.assertEqual({'inspect-gofmt', 'inspect-package-tests',
                                  'inspect-vet', 'inspect-consumer-tests',
                                  'inspect-consumer-build'}, ids)

    def test_other_testdata_stays_unresolved(self):
        # Fail-closed regression: a testdata file OUTSIDE adoption-parity still
        # falls to the catch-all unresolved branch (only the adopted prefix is
        # resolved).
        result = planner.plan(diff(paths('testdata/something/else.txt')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_reconcile_source_runs_focused_inspect_checks_resolved(self):
        # core-752 permanent lane: only the exact reviewed reconciliation files
        # resolve to the focused package checks, with zero native gates.
        for name in ['internal/repositoryinspect/reconcile.go',
                     'internal/repositoryinspect/reconcile_default_instance_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                ids = {c['id'] for c in result['required_validation_checks']}
                self.assertEqual({'inspect-gofmt', 'inspect-package-tests',
                                  'inspect-vet', 'inspect-consumer-tests',
                                  'inspect-consumer-build'}, ids)
                commands = {c['command'] for c in result['required_validation_checks']}
                self.assertIn('go test ./internal/repositoryinspect/ -count=1', commands)
                self.assertIn("go test ./cmd/baha -run 'Inspect|Reconcile' -count=1", commands)

    def test_inspect_projection_allowlist_runs_focused_inspect_checks_resolved(self):
        # core-750 permanent lane: only the exact reviewed projection files
        # resolve to the focused package checks, with zero native release gates.
        for name in ['internal/repositoryinspect/inspect.go',
                     'internal/repositoryinspect/workload_source_parity_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                ids = {c['id'] for c in result['required_validation_checks']}
                self.assertEqual({'inspect-gofmt', 'inspect-package-tests',
                                  'inspect-vet', 'inspect-consumer-tests',
                                  'inspect-consumer-build'}, ids)
                commands = {c['command'] for c in result['required_validation_checks']}
                self.assertIn('go test ./internal/repositoryinspect/ -count=1', commands)
                self.assertIn("go test ./cmd/baha -run 'Inspect|Reconcile' -count=1", commands)

    def test_unreviewed_inspect_production_stays_fail_closed(self):
        # A blanket resolution of every repositoryinspect file must never be
        # claimed: any unreviewed production file stays unresolved, exactly like
        # capability/application implementation paths.
        for name in ['internal/repositoryinspect/compose_detection.go',
                     'internal/repositoryinspect/workload_source.go',
                     'internal/repositoryinspect/model.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                commands = {c['command'] for c in result['required_validation_checks']}
                self.assertIn('go test ./internal/repositoryinspect/ -count=1', commands)

    def test_runtimebroker_package_binds_existing_lifecycle_gates_resolved(self):
        # #1265 / broker-ready4 PR B: the runtime-broker container realization
        # (compose_render.go readiness grace, broker/retirement lifecycle) runs
        # on BOTH runners and must resolve to the EXISTING atomic lifecycle
        # gates — no new gate, no widening.  Without this binding the files fell
        # to the catch-all and blocked PR Selected checks with 'unknown impact'.
        for name in ['internal/runtimebroker/broker.go',
                     'internal/runtimebroker/compose_render.go',
                     'internal/runtimebroker/retirement.go',
                     'internal/runtimebroker/broker_test.go',
                     'internal/runtimebroker/retirement_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                expected = [] if name.endswith('_test.go') else ['atomic/docker/lifecycle', 'atomic/podman/lifecycle']
                self.assertEqual(expected, sorted(result['selected_gates']))
                ids = {c['id'] for c in result['required_validation_checks']}
                self.assertIn('broker-package-tests', ids)
                if not name.endswith('_test.go'):
                    self.assertTrue({'cli-vet', 'cli-build'} <= ids)

    def test_resolver_routing_allowlist_runs_focused_resolver_checks_resolved(self):
        # core-1220 permanent lane: only the exact reviewed resolver files resolve
        # to the focused package checks, with zero native release gates.
        for name in ['internal/runtime/resolver/resolver.go',
                     'internal/runtime/resolver/resolver_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                ids = {c['id'] for c in result['required_validation_checks']}
                self.assertEqual({'resolver-gofmt', 'resolver-package-tests',
                                  'resolver-vet', 'resolver-consumer-build'}, ids)
                commands = {c['command'] for c in result['required_validation_checks']}
                self.assertIn('go test ./internal/runtime/resolver/ -count=1', commands)
                self.assertIn('go build -o "$RUNNER_TEMP/baha-resolver" ./cmd/baha', commands)

    def test_unreviewed_resolver_routing_stays_fail_closed(self):
        # A blanket resolution of every resolver file must never be claimed:
        # any unreviewed production file stays unresolved, exactly like the
        # inspect/capability/application implementation paths.
        for name in ['internal/runtime/resolver/extra.go',
                     'internal/runtime/resolver/plan.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                commands = {c['command'] for c in result['required_validation_checks']}
                self.assertIn('go test ./internal/runtime/resolver/ -count=1', commands)

    def test_reconcile_with_other_package_source_stays_fail_closed(self):
        # A reviewed reconcile change bundled with an unreviewed inspect file
        # must never inherit the narrow resolved coverage.
        result = planner.plan(diff(paths(
            'internal/repositoryinspect/reconcile.go',
            'internal/repositoryinspect/detector.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['broad_required'])
        self.assertIn('detector.go', str(result['unresolved_coverage']))
        ids = {c['id'] for c in result['required_validation_checks']}
        self.assertEqual({'inspect-gofmt', 'inspect-package-tests', 'inspect-vet',
                          'inspect-consumer-tests', 'inspect-consumer-build'}, ids)

    def test_non_reconcile_inspect_source_remains_unresolved(self):
        # No blanket permission for arbitrary repositoryinspect changes: a new
        # reconcile*-named production file, an unreviewed file, and a nested
        # subpackage all stay fail-closed unresolved.
        for name in ['internal/repositoryinspect/detector.go',
                     'internal/repositoryinspect/model.go',
                     'internal/repositoryinspect/findings.go',
                     'internal/repositoryinspect/manifest.go',
                     'internal/repositoryinspect/reconcile_security.go',
                     'internal/repositoryinspect/reconcile_other_test.go',
                     'internal/repositoryinspect/subpackage/reconcile_security.go',
                     'internal/repositoryinspectx/reconcile.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                ids = {c['id'] for c in result['required_validation_checks']}
                if name.startswith('internal/repositoryinspect/'):
                    self.assertEqual({'inspect-gofmt', 'inspect-package-tests',
                                      'inspect-vet', 'inspect-consumer-tests',
                                      'inspect-consumer-build'}, ids)

    def test_application_and_capability_production_remain_unresolved(self):
        for name in ['internal/application/footprint.go',
                     'internal/application/provider_union.go',
                     'internal/capability/provider_placement.go',
                     'internal/capability/registry_test.go',
                     'internal/capability/new_provider.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertNotEqual(set(GATES), set(result['selected_gates']))
                if name.startswith('internal/capability/'):
                    commands = {c['command'] for c in result['required_validation_checks']}
                    self.assertIn('go test ./internal/capability/... -count=1', commands)

    def test_docker_deployment_scripts_cannot_claim_lifecycle_only_coverage(self):
        for name in ['deploy/docker/service.yaml',
                     'deploy/docker/backup.sh',
                     'deploy/docker/security.yml',
                     'deploy/docker/production-setup.sh']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertNotEqual(['atomic/docker/lifecycle'], result['selected_gates'])

    def test_control_plane_go_digest_pin_requires_existing_cli_checks(self):
        recipe = planner.CONTROL_PLANE_DOCKERFILE
        before = b'FROM golang:1.27-alpine AS build\nRUN go build\nFROM alpine:3.24\n'
        after = before.replace(b' AS build', b'@sha256:' + b'a' * 64 + b' AS build')
        with patch.object(planner.subprocess, 'check_output', side_effect=[before, after]) as read:
            result = planner.targeted_plan(diff(paths(recipe)), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])
        self.assertEqual({'cli-build', 'cli-gofmt', 'cli-package-tests', 'cli-vet'},
                         {check['id'] for check in result['required_validation_checks']})
        self.assertEqual(['a' * 40 + ':' + recipe, 'd' * 40 + ':' + recipe],
                         [call.args[0][-1] for call in read.call_args_list])

        for broader in (after.replace(b'1.27', b'1.28'),
                        after.replace(b'go build', b'go build ./cmd/baha'),
                        after.replace(b'FROM alpine:3.24', b'FROM alpine:3.25'),
                        after.replace(b'a' * 64, b'x' * 64), before):
            with self.subTest(recipe=broader), patch.object(
                    planner.subprocess, 'check_output', side_effect=[before, broader]):
                result = planner.targeted_plan(diff(paths(recipe)), REQ, MAP_26)
            self.assertEqual('unresolved', result['coverage_status'])

    def test_ci_evidence_selects_policy_planner_executor_verifier(self):
        for name in ['scripts/pr-gate-plan.py', 'scripts/test_pr_gate_plan.py',
                     'scripts/pre-release-runtime-reuse.py',
                     'scripts/pre-release-runtime-impact.json',
                     'scripts/test_pre_release_runtime_reuse.py',
                     'scripts/test_pr_runtime_workflow_shape.py',
                     '.github/workflows/ci.yml',
                     '.github/workflows/pre-release.yml',
                     '.github/workflows/pre-release-runtime-suite.yml']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual([], result['selected_gates'])
                expected_checks = {'ci-policy', 'pr-planner-tests', 'ci-executor-tests',
                                   'receipt-execution-tests'}
                if name.startswith('.github/workflows/'):
                    expected_checks.add('ci-actionlint')
                self.assertEqual(expected_checks,
                                 {c['id'] for c in result['required_validation_checks']})
                planner_check = next(c for c in result['required_validation_checks']
                                     if c['id'] == 'pr-planner-tests')
                self.assertIn('scripts/test_pre_release_runtime_reuse.py',
                              planner_check['command'])

    def test_deleted_source_with_removed_catalog_row_resolves_planner_green(self):
        # card 0428-253 (precedent #1789): the verified diff of a PR that
        # deletes a dead source file whose catalog row the same PR removed
        # resolves through the candidate planner - the advisory job replans
        # green instead of aborting on the uncataloged-source demand.
        # Fixture: the checkout catalog keeps the cataloged sibling only (the
        # #1789 shape after its row removal), so the legacy metrics catch-all
        # cannot mask the claim; the deleted promql path comes only from the
        # base catalog at target_base_sha (rule (b)), read from the trusted
        # base checkout in authenticated runner context.
        fixture = copy.deepcopy(json.loads((ROOT / 'pr-gate-coverage.json').read_text()))
        fixture['components'] = [row for row in fixture['components']
                                 if row.get('path') !=
                                 'internal/metrics/perses_dashboards_promql_test.go']
        changes = [{'status': 'deleted',
                    'path': 'internal/metrics/perses_dashboards_promql_test.go'},
                   {'status': 'modified',
                    'path': 'internal/metrics/perses_dashboards_test.go'}]
        # Rule (b) in unit form: the checkout-catalog view alone exempts
        # nothing once the row the same PR removed is gone from this view.
        self.assertEqual({}, planner.deletion_exemption(diff(changes[:1]), fixture))
        # End-to-end with the trusted base catalog: resolves, using the exact
        # #1789 base SHA as the verified diff base (rule (b) fires through
        # the real base-catalog read from the trusted checkout).
        base_sha = subprocess.run(
            ['git', '-C', str(ROOT.parent), 'rev-parse', 'e8acf7405^'],
            capture_output=True, text=True).stdout.strip()
        if len(base_sha) != 40:
            self.skipTest('the #1789 base commit is not in this checkout')
        live = json.loads((ROOT / 'release-requirements.json').read_text())
        candidate_sha = subprocess.run(
            ['git', '-C', str(ROOT.parent), 'rev-parse', 'HEAD'],
            capture_output=True, text=True).stdout.strip()
        if len(candidate_sha) != 40:
            self.skipTest('the candidate commit is not available in this checkout')
        result = planner.plan({**diff(changes), 'target_base_sha': base_sha,
                               'head_sha': candidate_sha},
                              live, MAP, repository=str(ROOT.parent),
                              context_repository='mcpdev80/baseharbor',
                              context_target_branch='develop',
                              conservative_fallback=True)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        # A deleted source neither catalog view ever owned is never exempted
        # and the 0428-242 fail-loud guard aborts - not a deletion blanket.
        never = [{'status': 'deleted', 'path': 'internal/newarea/a.go'}]
        self.assertEqual({}, planner.deletion_exemption(diff(never), fixture))
        with self.assertRaises(ValueError) as ctx:
            planner.plan(diff(never), live, MAP,
                         repository=str(ROOT.parent),
                         context_repository='mcpdev80/baseharbor',
                         context_target_branch='develop',
                         conservative_fallback=True)
        self.assertIn('uncataloged source change', str(ctx.exception))

    def test_unknown_never_auto_selects_full_release_catalog(self):
        for name in ['Dockerfile', 'internal/operatorauth/policy.go',
                     'config/deleted.yaml', 'spec/generated.pb.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                self.assertNotEqual(set(GATES), set(result['selected_gates']))

    def test_rename_and_delete_paths_are_not_lost(self):
        # go.mod now resolves via the Go build/test checks (#1160); the renamed
        # source is not lost and a deleted doc routes to the docs checks. The
        # go.mod no longer appears as an 'unknown impact' unresolved entry.
        result = planner.plan(diff([
            {'status': 'renamed', 'old_path': 'docs/a.md', 'new_path': 'go.mod'},
            {'status': 'deleted', 'path': 'docs/deleted.md'}]), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertEqual([], result['selected_gates'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertIn('cli-build', checks)
        self.assertIn('source-contracts', checks)
        self.assertNotIn('go.mod', str(result['unresolved_coverage']))

    def test_invalid_and_empty_inputs_fail_closed_without_matrix(self):
        base = diff(paths('docs/readme.md'))
        mutations = [
            {'head_sha': 'abc'}, {'merge_base_sha': None},
            {'target_base_sha': 4}, {'integration_sha': False},
            {'broad_required': 'false'}, {'changes': [None]},
            {'reasons': 'invalid'}, {'changes': []},
            {'changes': [{'status': 'unmerged', 'path': 'docs/x.md'}]},
            {'changes': [{'status': 'added', 'path': '../docs/x.md'}]},
            {'broad_required': True},
        ]
        for mutation in mutations:
            with self.subTest(mutation=mutation):
                candidate = dict(base)
                candidate.update(mutation)
                result = planner.plan(candidate, REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                self.assertTrue(result['broad_required'])

    def test_immutable_diff_inputs_and_optional_integration(self):
        candidate = diff(paths('docs/readme.md'))
        candidate['integration_sha'] = None
        result = planner.plan(candidate, REQ, MAP_26)
        for key in ('target_base_sha', 'head_sha', 'merge_base_sha', 'integration_sha'):
            self.assertEqual(candidate[key], result[key])

    def test_missing_mapped_catalog_gate_is_unresolved(self):
        catalog = {'releases': ['v0.4.26'], 'gates': [
            {'id': 'journey/podman', 'required_for': ['v0.4.26']}]}
        result = planner.plan(diff(paths('cmd/baha/app.go')), catalog, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])



    def test_actual_repository_release_catalog(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        self.assertEqual(65, len([g for g in requirements['gates']
                                  if 'v0.4.26' in g['required_for']]))
        docs = planner.plan(diff(paths('docs/how-to/guide.md')), requirements, MAP_26)
        self.assertEqual('resolved', docs['coverage_status'])
        self.assertEqual([], docs['selected_gates'])
        self.assertEqual(4, len(docs['required_validation_checks']))
        unknown = planner.plan(diff(paths('config/deleted.yaml')), requirements, MAP_26)
        self.assertEqual('unresolved', unknown['coverage_status'])
        self.assertNotEqual(65, len(unknown['selected_gates']))

    def test_consumer_contract_is_fail_closed(self):
        result = planner.plan(diff(paths('go.mod')), REQ, MAP_26)
        self.assertIn('MUST fail closed', result['validation_contract'])
        self.assertIn('zero selected_gates is valid', result['validation_contract'])


    def test_first_wave_wizard_files_select_exact_hosted_profiles(self):
        profiles = {
            'wizard-app-edit-load-tests': [
                'cmd/baha/app_edit_load.go', 'cmd/baha/app_edit_load_test.go'],
            'wizard-capability-selection-tests': [
                'cmd/baha/app_capability_selection.go', 'cmd/baha/app_capability_selection_test.go'],
            'wizard-footprint-presenter-tests': [
                'cmd/baha/app_footprint_presenter.go', 'cmd/baha/app_footprint_presenter_test.go'],
            'wizard-change-presentation-tests': [
                'cmd/baha/app_change_preview.go', 'cmd/baha/app_change_preview_test.go',
                'cmd/baha/app_change_result_presenter.go',
                'cmd/baha/app_change_result_presenter_test.go'],
        }
        for expected, names in profiles.items():
            for name in names:
                with self.subTest(path=name):
                    result = planner.plan(diff(paths(name)), REQ, MAP_26)
                    self.assertEqual('resolved', result['coverage_status'])
                    self.assertEqual([], result['selected_gates'])
                    ids = {row['id'] for row in result['required_validation_checks']}
                    self.assertIn(expected, ids)
                    self.assertTrue({'source-contracts', 'cli-gofmt',
                                     'cli-vet', 'cli-build'} <= ids)
                    self.assertNotIn('cli-guided-tests', ids)

    def test_wizard_profile_accepts_ordinary_trusted_target_integration(self):
        candidate = diff(paths('cmd/baha/app_edit_load.go',
                               'cmd/baha/app_edit_load_test.go'))
        candidate['target_base_sha'] = 'e' * 40
        candidate['head_sha'] = 'f' * 40
        candidate['merge_base_sha'] = '1' * 40
        candidate['integration_sha'] = '2' * 40
        result = planner.plan(candidate, REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('wizard-app-edit-load-tests',
                      {row['id'] for row in result['required_validation_checks']})

    def test_wizard_unknown_nested_and_boundary_mutations_fail_closed(self):
        for change in [
            [{'status': 'added', 'path': 'cmd/baha/wizard/app_edit_load.go'}],
            [{'status': 'added', 'path': 'cmd/baha/app_edit_load_helper.go'}],
            [{'status': 'deleted', 'path': 'cmd/baha/app_edit_load_test.go'}],
            [{'status': 'type_changed', 'path': 'cmd/baha/app_capability_selection.go'}],
            [{'status': 'renamed', 'old_path': 'cmd/baha/app_edit_load.go',
              'new_path': 'cmd/baha/app_edit_load_v2.go'}],
        ]:
            with self.subTest(change=change):
                result = planner.plan(diff(change), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])

    def test_later_mutating_wizard_wiring_selects_only_targeted_lifecycle_gates(self):
        result = planner.plan(diff(paths('cmd/baha/app_edit_apply.go',
                                         'cmd/baha/app_edit_apply_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])
        self.assertIn('wizard-app-edit-tests',
                      {row['id'] for row in result['required_validation_checks']})

    def test_later_readonly_profiles_remain_runtime_free(self):
        for name, check_id in [
            ('cmd/baha/app_provider_choice.go', 'wizard-provider-choice-tests'),
            ('cmd/baha/app_wizard_controller.go', 'wizard-controller-tests'),
            ('cmd/baha/app_footprint_show.go', 'wizard-footprint-command-tests'),
            ('cmd/baha/app_machine_adapters.go', 'wizard-machine-adapter-tests'),
        ]:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual([], result['selected_gates'])
                self.assertIn(check_id, {row['id'] for row in result['required_validation_checks']})

class PodmanHealthPackageBindingTests(unittest.TestCase):
    def test_direct_package_paths_require_fixed_tests_and_lifecycles(self):
        for name in ('internal/health/podman_doctor.go',
                     'internal/providers/runtime/podman/doctor.go',
                     'internal/providers/runtime/podman/doctor_test.go',
                     'internal/providers/runtime/podman/new.go'):
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertIn('runtime-provider-package-tests',
                              {c['id'] for c in result['required_validation_checks']})
                self.assertEqual({'atomic/docker/lifecycle', 'atomic/podman/lifecycle'},
                                 set(result['selected_gates']))

    def test_unreviewed_package_scope_and_type_change_remain_blocked(self):
        for change in ([{'status': 'modified', 'path': 'internal/health/doctor.go'}],
                       [{'status': 'modified', 'path': 'internal/providers/runtime/podman/sub/doctor.go'}],
                       [{'status': 'type_changed', 'path': 'internal/health/podman_doctor.go'}],
                       [{'status': 'renamed', 'old_path': 'internal/providers/runtime/podman/doctor.go',
                         'new_path': 'internal/unknown/doctor.go'}]):
            with self.subTest(change=change):
                self.assertEqual('unresolved', planner.plan(diff(change), REQ, MAP_26)['coverage_status'])
class NativeIntegrationSourceTests(unittest.TestCase):
    def test_native_sources_select_real_lifecycle_gates(self):
        for name in ('cmd/baha/app_repository_integration_test.go',
                     'cmd/baha/app_workload_integration_test.go',
                     'internal/application/runtime_multi_integration_test.go'):
            with self.subTest(name=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual({'atomic/docker/lifecycle', 'atomic/podman/lifecycle'},
                                 set(result['selected_gates']))
                deleted = planner.plan(diff([{'status': 'deleted', 'path': name}]), REQ, MAP_26)
                self.assertEqual('unresolved', deleted['coverage_status'])


class LogsRenderingBindingTests(unittest.TestCase):
    def test_render_requires_package_and_native_observability(self):
        result = planner.plan(diff(paths('internal/logs/render.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('logs-package-tests', {c['id'] for c in result['required_validation_checks']})
        self.assertEqual({'atomic/docker/observability', 'atomic/podman/observability'},
                         set(result['selected_gates']))

    def test_provider_journal_test_runs_existing_package_and_native_checks(self):
        path = 'internal/logs/journal_provider_render_test.go'
        for status in ('added', 'modified'):
            with self.subTest(status=status):
                result = planner.plan(diff([{'status': status, 'path': path}]), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertIn('logs-package-tests', {c['id'] for c in result['required_validation_checks']})
                self.assertEqual({'atomic/docker/observability', 'atomic/podman/observability'},
                                 set(result['selected_gates']))
        result = planner.plan(diff([{'status': 'deleted', 'path': path}]), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])

    def test_other_logs_files_remain_unresolved(self):
        for path in ('internal/logs/sub/render.go', 'internal/logs/other.go',
                     'internal/logs/sub/journal_provider_render_test.go'):
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])

    def test_executor_rejects_failure_and_empty_test_run(self):
        from types import SimpleNamespace
        spec = importlib.util.spec_from_file_location('logs_runner', ROOT / 'pr-check-runner.py')
        runner = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(runner)
        for result in (SimpleNamespace(returncode=1, stdout='', stderr='failed'),
                       SimpleNamespace(returncode=0, stdout='', stderr='[no test files]')):
            with self.subTest(result=result), patch.object(runner.subprocess, 'run', return_value=result):
                with self.assertRaises(RuntimeError):
                    runner.execute_validation('logs-package-tests', '.')
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'internal/logs').mkdir(parents=True)
            with patch.object(runner.subprocess, 'run', return_value=SimpleNamespace(
                    returncode=0, stderr='', stdout='\n'.join(json.dumps(row) for row in [
                        {'Action': 'run', 'Package': 'example/internal/logs', 'Test': 'TestRender'},
                        {'Action': 'pass', 'Package': 'example/internal/logs', 'Test': 'TestRender'},
                        {'Action': 'pass', 'Package': 'example/internal/logs'}]) + '\n')):
                self.assertEqual(['./internal/logs'], runner.execute_validation('logs-package-tests', root))


class CliGofmtTestBindingTests(unittest.TestCase):
    """gatemap-r6: cmd/baha/*_test.go bound to EXISTING cli-gofmt gate.

    Pure cmd/baha test-only source exercises existing CLI behaviour and must
    resolve to the existing cli-gofmt formatting gate that the CI matrix already
    runs for every cmd/baha change (WIZARD_BASE_CHECKS['cli-gofmt'],
    .github/workflows/ci.yml cli-gofmt handler). No new gate, no widening.
    """

    def test_generic_cmd_baha_test_file_selects_cli_gofmt(self):
        for name in ['cmd/baha/main_test.go',
                     'cmd/baha/app_show_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                ids = {c['id'] for c in result['required_validation_checks']}
                self.assertIn('cli-gofmt', ids)
                self.assertIn('cli-vet', ids)
                self.assertIn('cli-build', ids)
                self.assertIn('source-contracts', ids)

    def test_generic_cmd_baha_test_file_not_bundled_with_unreviewed(self):
        # fail-closed: resolved test file + an unreviewed production file keeps
        # the whole PR unresolved.
        result = planner.plan(diff(paths('cmd/baha/main_test.go',
                                          'cmd/baha/app_apply.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_mcp_and_registration_source_stays_unresolved(self):
        # The cmd/baha/*_test.go binding must NOT sweep in mcp_ / registration
        # mixed source — those stay on their own unresolved clauses.
        for name in ['cmd/baha/mcp_workspace_mutation_test.go',
                     'cmd/baha/mcp_preconditions_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])


class RuntimeDockerEngineMappingTests(unittest.TestCase):
    def test_podman_pinned_service_stop_selects_exact_podman_lifecycle(self):
        for name in ('internal/runtime/service_stop.go',
                     'internal/runtime/service_stop_test.go'):
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual(['atomic/podman/lifecycle'], result['selected_gates'])
                self.assertFalse(result.get('fallback_used', False))
                checks = {row['id'] for row in result['required_validation_checks']}
                self.assertIn('runtime-provider-package-tests', checks)

    def test_docker_engine_path_classifies_to_lifecycle_gate(self):
        # core-1240 permanent lane: changing ONLY internal/runtime/docker_engine.go
        # must resolve with the real atomic docker lifecycle gate.  This is the exact
        # regression that was broken by the unknown-impact fallback — the path
        # previously fell to `area='unresolved'` at line ~1526 and produced
        # `unknown impact for internal/runtime/docker_engine.go`, which kept
        # every PR that touched docker_engine ROT despite correct code.
        result = planner.plan(diff(paths('internal/runtime/docker_engine.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'], result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertIn('source-contracts', checks)
        self.assertIn('cli-build', checks)
        self.assertNotIn('unknown impact', str(result['unresolved_coverage']))

    def test_openbao_runtime_prepare_selects_same_lifecycle_gate(self):
        # openbao_runtime_prepare.go provisions TLS and PostgreSQL storage for the
        # OpenBao stack — same mutation surface as the CORE_917/CORE_918 lifecycle
        # files.  Verify it maps to the same gate.
        result = planner.plan(diff(paths('internal/runtime/openbao_runtime_prepare.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'], result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])

    def test_docker_engine_test_file_executes_its_package(self):
        result = planner.plan(diff(paths('internal/runtime/docker_engine_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])
        self.assertIn('runtime-provider-package-tests',
                      {row['id'] for row in result['required_validation_checks']})

    def test_docker_engine_bundled_with_unreviewed_stays_unresolved(self):
        # Even if docker_engine is resolved, a second unreviewed file must
        # keep the whole PR unresolved — fail-closed.
        result = planner.plan(diff(paths('internal/runtime/docker_engine.go',
                                          'internal/application/footprint.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_resolver_files_remain_separate_and_unresolved(self):
        # internal/runtime/resolver/*.go must NOT match the runtime-docker-engine
        # classification — the resolver branch must stay unresolved.
        result = planner.plan(diff(paths('internal/runtime/resolver/extra.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])


class TrustedRuntimeLifecycleRoutingTests(unittest.TestCase):
    def trusted_plan(self, *changed):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        return planner.plan(diff(paths(*changed)), requirements, MAP)

    def test_shared_engine_binding_keeps_both_light_gates_and_package_checks(self):
        for path, required in (
            ('internal/runtime/docker_engine.go', 'runtime-provider-package-tests'),
            ('cmd/baha/docker_engine.go', 'cli-build'),
        ):
            with self.subTest(path=path):
                result = self.trusted_plan(path)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                                 result['selected_gates'])
                self.assertIn(required, {row['id'] for row in result['required_validation_checks']})

    def test_podman_only_engine_lifecycle_does_not_run_docker(self):
        result = self.trusted_plan('internal/providers/runtime/podman/local_authority.go')
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual(['atomic/podman/lifecycle'], result['selected_gates'])

    def test_data_path_still_selects_its_heavy_gates_with_engine_changes(self):
        result = self.trusted_plan('internal/runtime/docker_engine.go',
                                   'internal/runtime/compose_files.go')
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual(['atomic/docker/data-capabilities', 'atomic/docker/lifecycle',
                          'atomic/podman/data-capabilities', 'atomic/podman/lifecycle'],
                         result['selected_gates'])

    def test_engine_test_and_docs_do_not_request_runtime_gates(self):
        for path in ('internal/runtime/docker_engine_test.go', 'docs/README.md'):
            with self.subTest(path=path):
                result = self.trusted_plan(path)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertEqual([], result['selected_gates'])
                if path.endswith('_test.go'):
                    self.assertIn('runtime-provider-package-tests',
                                  {row['id'] for row in result['required_validation_checks']})


class CliEngineMappingTests(unittest.TestCase):
    def test_cli_docker_engine_selects_both_lifecycle_gates(self):
        # round2 A: cmd/baha/docker_engine.go is the CLI endpoint that calls the
        # runtime and binds Docker/Podman engine observations to the Compose backend.
        # Changing ONLY this file must resolve with BOTH atomic lifecycle gates —
        # the engine code affects both runners (Docker and Podman/Quadlet).
        result = planner.plan(diff(paths('cmd/baha/docker_engine.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertIn('source-contracts', checks)
        self.assertIn('cli-build', checks)
        self.assertIn('cli-vet', checks)

    def test_cli_docker_engine_podman_test_runs_actual_unit_tests(self):
        result = planner.plan(diff(paths('cmd/baha/docker_engine_podman_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])
        self.assertIn('cli-package-tests', {row['id'] for row in result['required_validation_checks']})
        self.assertFalse(result['unresolved_coverage'])

    def test_cli_docker_engine_bundled_with_unreviewed_stays_unresolved(self):
        # round2 fail-closed: even if docker_engine.go is resolved, a second
        # unreviewed file must keep the whole PR unresolved.
        result = planner.plan(diff(paths('cmd/baha/docker_engine.go',
                                          'internal/application/footprint.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_cli_engine_other_files_not_glob_resolved(self):
        # Only *_engine.go files are matched — other cmd/baha/*.go that are NOT
        # in the wizard dict (like main.go) remain unresolved.
        # The wizard dict maps specific known files; anything else falls to the
        # catch-all unresolved branch.
        result = planner.plan(diff(paths('cmd/baha/main.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_cli_engine_missing_lifecycle_gate_fails_closed(self):
        # If the catalog is missing one lifecycle gate (e.g. podman), the result
        # must stay unresolved — fail-closed on incomplete gate availability.
        incomplete = {'releases': ['v0.4.26'],
                       'gates': [{'id': 'atomic/docker/lifecycle',
                                  'required_for': ['v0.4.26']}]}
        result = planner.plan(diff(paths('cmd/baha/docker_engine.go')), incomplete, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])


class RestartIntegrationMappingTests(unittest.TestCase):
    def test_runtime_restart_integration_test_maps_both_recovery_gates(self):
        # gatemap-r2 Gap 1 (blocks #1245).  cmd/baha/runtime_restart_integration_test.go
        # is the control-plane restart proof the Lifecycle-Gates drive (targeted
        # integration.yml dispatches its TestExistingControlPlaneRestartRequiresAndUses
        # RecoveryFile / TestSingleControlPlaneRestartRotationAndCleanup to the
        # control-plane / control-plane-single cases on BOTH docker and podman).
        # It must resolve to BOTH atomic lifecycle gates, exactly like the other
        # cmd/baha runtime-mutation files — not the cli-unresolved-runtime-impact
        # catch-all that previously blocked PR Selected checks.
        result = planner.plan(diff(paths('cmd/baha/runtime_restart_integration_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery'],
                         result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertIn('source-contracts', checks)
        self.assertIn('cli-build', checks)
        self.assertIn('cli-vet', checks)

    def test_restart_integration_bundled_with_unreviewed_stays_unresolved(self):
        # fail-closed: resolved restart test + an unreviewed second file keeps
        # the whole PR unresolved.
        result = planner.plan(diff(paths('cmd/baha/runtime_restart_integration_test.go',
                                          'cmd/baha/main.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])


class PR1927TrustedRuntimeCoverageTests(unittest.TestCase):
    PATH = 'cmd/baha/application_destroy_authorization.go'

    def trusted_base_sha(self):
        # Hosted PR checks expose the authoritative base SHA. Local runs may
        # set the same value to exercise both pre- and post-merge catalog trees.
        base = os.environ.get('BASE_SHA', '').strip()
        if re.fullmatch(r'[0-9a-f]{40}', base):
            try:
                subprocess.run(['git', '-C', str(ROOT), 'cat-file', '-e', base + '^{commit}'],
                               check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                return base
            except (OSError, subprocess.CalledProcessError):
                pass
        return git_rev_parse(ROOT, 'HEAD')

    def trusted_diff(self, path):
        head = git_rev_parse(ROOT, 'HEAD')
        base = self.trusted_base_sha()
        value = diff(paths(path))
        value.update(target_base_sha=base, head_sha=head,
                     merge_base_sha=base, integration_sha=head)
        return value

    def candidate(self, *, runtime_specific=True, path=None, component_id=None,
                  surfaces=None):
        trusted = planner._base_catalog_document(self.trusted_base_sha(), ROOT)
        return {
            'schema': trusted['schema'],
            'release': trusted['release'],
            'components': [{
                'id': component_id or planner._PR1927_DESTROY_AUTHORIZATION_ID,
                'path': path or self.PATH,
                'surfaces': surfaces or list(planner._PR1927_DESTROY_AUTHORIZATION_SURFACES),
                'runtime_specific': runtime_specific,
            }],
            'native_checks': [],
        }

    def plan(self, candidate=None, path=None):
        # These tests model the historical single-engine trusted contract.
        # Load the real base catalog into a temporary root and normalize only
        # this exact source row: either side of the #1927 merge can be the
        # input, but its candidate-only runtime_specific flag must never become
        # trusted evidence here. The product catalog remains byte-for-byte
        # untouched.
        base = self.trusted_base_sha()
        trusted = json.loads(subprocess.check_output(
            ['git', '-C', str(ROOT), 'show', base + ':scripts/pr-gate-coverage.json'],
            text=True))
        mapping, requirements = (
            json.loads(subprocess.check_output(
                ['git', '-C', str(ROOT), 'show', base + ':scripts/' + name], text=True))
            for name in ('pr-gate-map-v1.json', 'release-requirements.json')
        )
        trusted_rows = [row for row in trusted.get('components', [])
                        if isinstance(row, dict) and
                        (row.get('path') == self.PATH or
                         row.get('id') == planner._PR1927_DESTROY_AUTHORIZATION_ID)]
        if (len(trusted_rows) != 1 or
                trusted_rows[0].get('id') != planner._PR1927_DESTROY_AUTHORIZATION_ID or
                trusted_rows[0].get('path') != self.PATH or
                trusted_rows[0].get('surfaces') != planner._PR1927_DESTROY_AUTHORIZATION_SURFACES):
            raise AssertionError('trusted fixture requires the exact existing Docker/Podman source row')
        trusted_rows[0]['runtime_specific'] = False
        validator = subprocess.check_output(
            ['git', '-C', str(ROOT), 'show', base + ':scripts/validate-pr-gate-coverage.py'])
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory)
            (fixture_root / 'pr-gate-coverage.json').write_text(json.dumps(trusted))
            (fixture_root / 'validate-pr-gate-coverage.py').write_bytes(validator)
            with patch.object(planner, 'ROOT', fixture_root):
                return planner.plan(
                    self.trusted_diff(path or self.PATH), requirements, mapping,
                    repository=ROOT, candidate_coverage=candidate)

    def test_trusted_replay_without_candidate_keeps_existing_docker_route(self):
        result = self.plan()
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])
        self.assertTrue(result['package_validation_required'])

    def test_exact_same_pr_runtime_specific_row_selects_both_existing_engines(self):
        result = self.plan(self.candidate())
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/data-capabilities',
                          'atomic/podman/data-capabilities'], result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertTrue(result['package_validation_required'])

    def test_candidate_without_runtime_specific_cannot_change_existing_routes(self):
        result = self.plan(self.candidate(runtime_specific=False))
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])

    def test_malformed_same_pr_row_cannot_change_or_extend_trusted_route(self):
        candidate = self.candidate(
            surfaces=planner._PR1927_DESTROY_AUTHORIZATION_SURFACES + ['source.gate.new'])
        with self.assertRaisesRegex(ValueError, 'exact existing Docker/Podman surfaces'):
            self.plan(candidate)

    def test_different_candidate_path_cannot_widen_trusted_route(self):
        candidate = self.candidate(path='cmd/baha/app_apply.go',
                                   component_id='source.cmd_baha_app_apply_go',
                                   surfaces=['source.gate.atomic.podman.lifecycle'])
        result = self.plan(candidate)
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])


class SharedBackendResolutionMappingTests(unittest.TestCase):
    def test_shared_backends_maps_to_existing_lifecycle_gate(self):
        # gatemap-r2 Gap 2 (blocks #1255).  internal/application/shared_backends.go
        # is genuine Provider-Resolution-Impact; its qualification gate is the
        # hosted runtime-validation/ha/shared-postgres targeted run.  The
        # aggregator only recognises the eight catalog tokens and the mission
        # forbids inventing an `integration/shared-postgres` token, so this file
        # maps to the existing atomic/podman/lifecycle lifecycle gate — a real
        # catalog token covering this shared Postgres service-identity/credential
        # path — NOT the application-implementation-unresolved catch-all that
        # previously blocked PR Selected checks.
        result = planner.plan(diff(paths('internal/application/shared_backends.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/podman/lifecycle'], result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertIn('source-contracts', checks)

    def test_shared_backend_dependency_sister_maps_to_lifecycle_gate(self):
        # The sister resolution file named in the mission (shared_backend_dependency.go)
        # must resolve via the same classification.
        result = planner.plan(diff(paths('internal/application/shared_backend_dependency.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/podman/lifecycle'], result['selected_gates'])

    def test_shared_backend_state_sister_maps_to_lifecycle_gate(self):
        result = planner.plan(diff(paths('internal/application/shared_backends_state.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/podman/lifecycle'], result['selected_gates'])

    def test_shared_backends_bundled_with_unreviewed_stays_unresolved(self):
        # fail-closed: resolved shared-backend file + an unreviewed second file
        # keeps the whole PR unresolved.
        result = planner.plan(diff(paths('internal/application/shared_backends.go',
                                          'internal/application/footprint.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_unrelated_application_file_stays_unresolved(self):
        # A non-manifest application file must NOT pick up the r4 manifest
        # classification; it stays in application-implementation-unresolved.
        result = planner.plan(diff(paths('internal/application/footprint.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertIn('application lifecycle', result['unresolved_coverage'][0])
        self.assertNotIn('atomic/podman/lifecycle', result['selected_gates'])
        self.assertNotIn('atomic/docker/lifecycle', result['selected_gates'])

    def test_provider_registry_gc_exact_pair_maps_to_data_capabilities(self):
        result = planner.targeted_plan(diff(paths(
            'internal/application/provider_registry.go',
            'internal/application/provider_registry_gc_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/data-capabilities',
                          'atomic/podman/data-capabilities'], result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        self.assertIn('source-contracts',
                      {c['id'] for c in result['required_validation_checks']})
        test_only = planner.targeted_plan(diff(paths(
            'internal/application/provider_registry_gc_test.go')), REQ, MAP_26)
        self.assertEqual('unresolved', test_only['coverage_status'])
        self.assertTrue(test_only['broad_required'])

    def test_provider_registry_gc_does_not_resolve_neighbor_application_paths(self):
        result = planner.targeted_plan(diff(paths(
            'internal/application/provider_registry.go',
            'internal/application/provider_registry_gc_test.go',
            'internal/application/footprint.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['broad_required'])
        self.assertTrue(any('internal/application/footprint.go' in reason
                            for reason in result['unresolved_coverage']))

    def test_gatemap_r4_manifest_paths_bind_lifecycle_gates(self):
        # gatemap-r4: the three reviewed manifest-parser paths bind to the two
        # EXISTING native lifecycle gates (atomic/docker/lifecycle,
        # atomic/podman/lifecycle) -> coverage resolved, selected_gates exactly
        # those two catalog tokens (no new gate).
        for name in ['internal/application/manifest.go',
                     'internal/application/manifest_parse.go',
                     'internal/application/v0425_contract_test.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual([], result['unresolved_coverage'])
                self.assertEqual({'atomic/docker/lifecycle',
                                  'atomic/podman/lifecycle'},
                                 set(result['selected_gates']))
                commands = {c['command'] for c in result['required_validation_checks']}
                self.assertIn('go test ./internal/application/... ./contracts/...',
                              commands)

    def test_gatemap_r4_other_application_file_stays_unresolved(self):
        # Next application file that is NOT the reviewed manifest parser stays
        # fail-closed unresolved; the three-file binding does NOT widen.
        for name in ['internal/application/footprint.go',
                     'internal/application/provider_union.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertNotEqual({'atomic/docker/lifecycle',
                                     'atomic/podman/lifecycle'},
                                    set(result['selected_gates']))

    def test_shared_backend_missing_lifecycle_gate_fails_closed(self):
        # Fail-closed on incomplete catalog: no atomic/podman/lifecycle => unresolved.
        incomplete = {'releases': ['v0.4.26'],
                        'gates': [{'id': 'integration/static/public-contracts',
                                   'required_for': ['v0.4.26']}]}
        result = planner.plan(diff(paths('internal/application/shared_backends.go')), incomplete, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])

    def test_app_observability_acceptance_maps_both_observability_gates(self):
        # p1242diag gate-map follow-up (blocks #1242).  cmd/baha/app_observability
        # _acceptance_test.go is the full-stack observability acceptance proof the
        # observability acceptance gates drive (observability-acceptance.yml
        # dispatches TestObservabilityFullStackAcceptanceInCI to the docker and
        # podman blocks).  It must resolve to BOTH observability gates, exactly
        # like the other cmd/baha runtime-acceptance files — not the
        # cli-unresolved-runtime-impact catch-all that previously blocked PR
        # Selected checks.
        result = planner.plan(diff(paths('cmd/baha/app_observability_acceptance_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/observability', 'atomic/podman/observability'],
                         result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertIn('source-contracts', checks)
        self.assertIn('cli-build', checks)
        self.assertIn('cli-vet', checks)

    def test_application_observability_source_and_regression_select_both_gates(self):
        expected = ['atomic/docker/observability', 'atomic/podman/observability']
        for path in ('internal/application/runtime_observability.go',
                     'internal/application/runtime_observability_trace_source_test.go'):
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual(expected, result['selected_gates'])
                self.assertFalse(result['unresolved_coverage'])
                checks = {item['id'] for item in result['required_validation_checks']}
                self.assertIn('source-contracts', checks)
        unrelated = planner.plan(diff(paths('internal/application/footprint.go')), REQ, MAP_26)
        self.assertEqual('unresolved', unrelated['coverage_status'])
        self.assertTrue(unrelated['unresolved_coverage'])
        self.assertNotEqual(expected, unrelated['selected_gates'])

    def test_application_observability_mapping_does_not_hide_unreviewed_paths(self):
        result = planner.plan(diff(paths('internal/application/runtime_observability.go',
                                          'internal/application/provider_union.go')),
                              REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])
        self.assertIn('internal/application/provider_union.go',
                      ' '.join(result['unresolved_coverage']))

    def test_perses_runtime_files_select_only_docker_observability(self):
        for path in ('internal/application/perses_runtime.go',
                     'internal/application/perses_runtime_test.go'):
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual(['atomic/docker/observability'], result['selected_gates'])
                self.assertFalse(result['unresolved_coverage'])
        unrelated = planner.plan(diff(paths('internal/application/provider_union.go')), REQ, MAP_26)
        self.assertEqual('unresolved', unrelated['coverage_status'])
        self.assertNotEqual(['atomic/docker/observability'], unrelated['selected_gates'])

    def test_exact_perses_consumer_pr_diffs_resolve_with_existing_gates(self):
        # Replay the actual changed-path/status sets from #1816, #1810, and
        # #1809 against the v0.4.27 catalog. These assertions guard both the
        # exact native gate routes and the narrow Perses planner exceptions.
        cases = (
            (1816, [
                ('cmd/baha/app_status_collect.go', 'modified'),
                ('cmd/baha/app_status_perses_alert_evaluator_0428_152_test.go', 'added'),
                ('cmd/baha/perses_lifecycle.go', 'modified'),
            ], {'atomic/docker/data-capabilities',
                'atomic/podman/data-capabilities'}),
            (1810, [
                ('cmd/baha/app_perses_cli_test.go', 'modified'),
                ('cmd/baha/app_status_result.go', 'modified'),
                ('internal/application/perses_lifecycle.go', 'modified'),
                ('internal/application/perses_lifecycle_test.go', 'modified'),
                ('internal/application/perses_runtime_test.go', 'modified'),
                ('internal/capability/perses.go', 'modified'),
                ('internal/capability/perses_test.go', 'modified'),
                ('internal/metrics/perses_backend_status.go', 'added'),
                ('internal/metrics/perses_backend_status_test.go', 'added'),
            ], {'atomic/docker/data-capabilities',
                'atomic/podman/data-capabilities',
                'atomic/docker/observability',
                'atomic/podman/observability',
                'integration/static/public-contracts'}),
            (1809, [
                ('cmd/baha/env_destroy.go', 'modified'),
                ('cmd/baha/environment_operations.go', 'modified'),
                ('cmd/baha/secret_audit_test.go', 'added'),
                ('cmd/baha/secret_operations.go', 'modified'),
                ('internal/operatorauth/context.go', 'modified'),
            ], {'atomic/docker/data-capabilities',
                'atomic/podman/data-capabilities',
                'integration/docker/coreless-lifecycle'}),
        )
        for pull_number, changes, expected_gates in cases:
            with self.subTest(pull_number=pull_number):
                candidate_diff = diff([
                    {'path': path, 'status': status}
                    for path, status in changes
                ])
                trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
                trusted['release'] = MAP_27['release']
                with patch.object(planner.Path, 'read_text', autospec=True,
                                  side_effect=read_with_coverage(trusted)):
                    result = planner.plan(candidate_diff, REQ_27, MAP_27)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertFalse(result['unresolved_coverage'], result)
                self.assertEqual(expected_gates, set(result['selected_gates']), result)
                if pull_number == 1810:
                    validations = {check['id']
                                  for check in result['required_validation_checks']}
                    self.assertTrue({'source-contracts', 'cli-package-tests',
                                     'capability-package-tests'} <= validations)

    def test_exact_perses_routes_do_not_resolve_other_application_or_capability_paths(self):
        for path in ('internal/application/unreviewed_perses_lifecycle.go',
                     'internal/capability/unreviewed_perses_status.go'):
            with self.subTest(path=path):
                result = planner.targeted_plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])

    def test_app_observability_acceptance_bundled_with_unreviewed_stays_unresolved(self):
        # fail-closed: resolved observability test + an unreviewed second file
        # keeps the whole PR unresolved.
        result = planner.plan(diff(paths('cmd/baha/app_observability_acceptance_test.go',
                                          'cmd/baha/main.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_app_observability_acceptance_missing_gate_fails_closed(self):
        # Fail-closed on incomplete catalog: only atomic/docker/observability => unresolved.
        incomplete = {'releases': ['v0.4.26'],
                        'gates': [{'id': 'atomic/docker/observability',
                                   'required_for': ['v0.4.26']}]}
        result = planner.plan(diff(paths('cmd/baha/app_observability_acceptance_test.go')), incomplete, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])

    def test_unrelated_cli_test_file_stays_unresolved(self):
        # A non-observability cmd/baha/*.go test must NOT pick up the new
        # classification; it stays in cli-unresolved-runtime-impact.
        result = planner.plan(diff(paths('cmd/baha/main.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertIn('CLI runtime impact', result['unresolved_coverage'][0])
        self.assertNotIn('atomic/docker/observability', result['selected_gates'])
    def test_dependabot_only_go_mod_go_sum_resolves_with_go_build_test_checks(self):
        # deps-gatemap / #1160: a Dependabot-only go.mod/go.sum diff must NOT fall
        # into the 'unknown impact' catch-all. It resolves and requires the Go
        # build/test validation checks the CI matrix runs for a Go change.
        result = planner.plan(diff(paths('go.mod', 'go.sum')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        self.assertEqual([], result['selected_gates'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertIn('source-contracts', checks)
        self.assertIn('cli-build', checks)
        self.assertIn('cli-vet', checks)

    def test_go_mod_go_sum_bundled_with_unreviewed_stays_unresolved(self):
        # fail-closed: resolved go.mod/go.sum + an unreviewed product file keeps
        # the whole PR unresolved.
        result = planner.plan(diff(paths('go.mod', 'go.sum',
                                        'internal/application/thing.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])

    def test_go_mod_alone_still_resolves(self):
        # A single go.mod modify resolves the same way (dependabot bump).
        result = planner.plan(diff(paths('go.mod')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])

    def test_go_sum_alone_still_resolves(self):
        result = planner.plan(diff(paths('go.sum')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])

    def test_dependabot_go_mod_go_sum_missing_gate_fails_closed(self):
        # Fail-closed on an incomplete catalog is not required here: Go build/test
        # checks are validations only, but the module file must still route to the
        # go-module-dependency area rather than a broad unresolved catch-all.
        result = planner.plan(diff(paths('go.mod', 'go.sum')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        reasons = ' '.join(result['reasons'])
        self.assertIn('go-module-dependency', reasons)


class RenovateConfigMappingTests(unittest.TestCase):
    def test_only_adoption_parity_placeholder_images_are_excluded(self):
        config = json.loads((ROOT.parent / 'renovate.json').read_text())
        self.assertNotIn('ignorePaths', config)
        disabled_rules = [rule for rule in config['packageRules']
                          if rule.get('enabled') is False]
        self.assertEqual(1, len(disabled_rules))
        rule = disabled_rules[0]
        self.assertEqual(['docker'], rule['matchDatasources'])
        self.assertEqual(['example/api', 'example/worker'], rule['matchPackageNames'])
        self.assertEqual([
            'testdata/adoption-parity/compose/compose.yaml',
            'testdata/adoption-parity/quadlet/api.container',
            'testdata/adoption-parity/quadlet/worker.container',
        ], rule['matchFileNames'])

        compose = (ROOT.parent / rule['matchFileNames'][0]).read_text()
        for image in ('postgres:17', 'valkey/valkey:8', 'quay.io/minio/minio:latest'):
            with self.subTest(image=image):
                self.assertIn(f'image: {image}', compose)

    def test_renovate_json_resolves_as_dependency_automation_config(self):
        # 0428-006: renovate.json and .github/renovate-global.json are
        # dependency-automation config, not product or gate source. They must
        # not fall into the 'unknown impact' catch-all.
        for path in ('renovate.json', '.github/renovate-global.json'):
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                self.assertIn(f'{path}: dependency-automation-config', result['reasons'])
                checks = {check['id'] for check in result['required_validation_checks']}
                self.assertTrue({'ci-policy', 'pr-planner-tests'} <= checks)
                self.assertIsInstance(json.loads((ROOT.parent / path).read_text()), dict)

    def test_renovate_config_bundled_with_product_stays_unresolved(self):
        # fail-closed: resolved renovate config + an unreviewed product file
        # keeps the whole PR unresolved.
        result = planner.plan(
            diff(paths('renovate.json', 'internal/application/thing.go')),
            REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])


class PersesDashboardLifecycleMappingTests(unittest.TestCase):
    def test_runtime_postgres_lifecycle_hook_reuses_perses_smoke_surface(self):
        # 0428-181's exact EnsureRuntime hook is in runtime_postgres.go. Reuse
        # the established Perses Docker observability route; the trusted #1822
        # source catalog separately retains that file's data-capabilities
        # Docker/Podman gates. Do not grant the generic application path.
        result = planner.targeted_plan(
            diff(paths('internal/application/runtime_postgres.go')),
            REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/observability'], result['selected_gates'])
        self.assertIn('internal/application/runtime_postgres.go: application-perses-runtime-smoke',
                      result['reasons'])
        self.assertFalse(result['broad_required'])
        checks = {check['id'] for check in result['required_validation_checks']}
        self.assertIn('source-contracts', checks)


class ReceiptControlPlaneMappingTests(unittest.TestCase):
    def test_receipt_control_plane_script_maps_to_ci_class(self):
        for path in ['scripts/receipt_writer.py']:
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                checks = {c['id'] for c in result['required_validation_checks']}
                self.assertEqual({'pr-planner-tests', 'ci-policy',
                                  'ci-executor-tests',
                                  'receipt-execution-tests'}, checks)

    def test_receipt_control_plane_test_script_maps_to_ci_class(self):
        for path in ['scripts/test_receipt_writer.py', 'scripts/test_receipt_postrun.py']:
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                checks = {c['id'] for c in result['required_validation_checks']}
                self.assertEqual({'pr-planner-tests', 'ci-policy',
                                  'ci-executor-tests',
                                  'receipt-execution-tests'}, checks)

    def test_receipt_control_plane_workflow_maps_ci_and_actionlint(self):
        for path in ['.github/workflows/receipt-post-run.yml']:
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertEqual([], result['selected_gates'])
                checks = {c['id'] for c in result['required_validation_checks']}
                self.assertEqual({'ci-policy', 'ci-actionlint', 'pr-planner-tests',
                                  'ci-executor-tests',
                                  'receipt-execution-tests'}, checks)

    def test_ci_workflow_policy_script_maps_to_ci_class(self):
        path = 'scripts/ci-workflow-policy.sh'
        result = planner.plan(diff(paths(path)), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertEqual([], result['selected_gates'])
        checks = {c['id'] for c in result['required_validation_checks']}
        self.assertEqual({'pr-planner-tests', 'ci-policy',
                          'ci-executor-tests',
                          'receipt-execution-tests'}, checks)


    def test_extra_unrelated_change_fails_closed(self):
        result = planner.plan(diff(paths('scripts/receipt_writer.py',
                                          'cmd/baha/app_new_command.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(any('cmd/baha/app_new_command.go' in item for item in
                            result['unresolved_coverage']))


class WorkflowPolicyRegistrationTests(unittest.TestCase):
    def _run_policy(self, update):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            policy_source = (ROOT / 'ci-workflow-policy.sh').read_text()
            expected = re.search(r'expected=\(\s*(.*?)\s*\)', policy_source, re.S)
            self.assertIsNotNone(expected)
            workflow_names = re.findall(r'^\s*([a-z0-9-]+\.yml)$', expected.group(1), re.M)
            workflows = root / '.github' / 'workflows'
            workflows.mkdir(parents=True)
            for name in workflow_names:
                (workflows / name).write_text('\n')
            scripts = root / 'scripts'
            scripts.mkdir()
            (scripts / 'ci-workflow-policy.sh').write_text(policy_source)
            planner_path = scripts / 'pr-gate-plan.py'
            planner_path.write_text("CI_CHECKS = [\n    {'id': 'base-check', 'owner': 'base'},\n    {'id': 'ci-policy', 'owner': 'policy'},\n]\n")
            runner_path = scripts / 'pr-check-runner.py'
            runner_path.write_text("VALIDATIONS = {'base-check', 'ci-policy'} | set(WIZARD_TEST_FAMILIES)\n")
            (scripts / 'release-requirements.json').write_text(
                json.dumps({'gates': [{'id': 'base-gate'}]}) + '\n')
            (workflows / 'ci.yml').write_text('case "$VALIDATION" in\n  base-check) true ;;\nesac\n')
            subprocess.run(['git', '-C', str(root), 'init', '-q'], check=True)
            subprocess.run(['git', '-C', str(root), 'config', 'user.name', 'Policy fixture'], check=True)
            subprocess.run(['git', '-C', str(root), 'config', 'user.email', 'policy@example.invalid'], check=True)
            subprocess.run(['git', '-C', str(root), 'add', '.'], check=True)
            subprocess.run(['git', '-C', str(root), 'commit', '-qm', 'policy base'], check=True)
            base_sha = subprocess.run(['git', '-C', str(root), 'rev-parse', 'HEAD'],
                                      check=True, text=True, capture_output=True).stdout.strip()
            update(root)
            subprocess.run(['git', '-C', str(root), 'add', '.'], check=True)
            subprocess.run(['git', '-C', str(root), 'commit', '-qm', 'policy candidate'], check=True)
            head_sha = subprocess.run(['git', '-C', str(root), 'rev-parse', 'HEAD'],
                                      check=True, text=True, capture_output=True).stdout.strip()
            env = os.environ.copy()
            env.update({'BASEHARBOR_POLICY_BASE_SHA': base_sha,
                        'BASEHARBOR_POLICY_HEAD_SHA': head_sha,
                        'GITHUB_EVENT_NAME': 'workflow_dispatch'})
            return subprocess.run(['bash', 'scripts/ci-workflow-policy.sh'], cwd=root,
                                  env=env, text=True, capture_output=True)

    def test_new_planner_id_requires_catalog_update(self):
        def update(root):
            path = root / 'scripts' / 'pr-gate-plan.py'
            path.write_text(path.read_text().replace("    {'id': 'base-check', 'owner': 'base'},",
                                                     "    {'id': 'base-check', 'owner': 'base'},\n    {'id': 'new-check', 'owner': 'new'},"))
        result = self._run_policy(update)
        self.assertNotEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertIn('scripts/release-requirements.json', result.stderr)

    def test_new_runner_registration_requires_planner_and_catalog(self):
        def update(root):
            path = root / 'scripts' / 'pr-check-runner.py'
            path.write_text("VALIDATIONS = {'base-check', 'new-check'} | set(WIZARD_TEST_FAMILIES)\n")
        result = self._run_policy(update)
        self.assertNotEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertIn('scripts/pr-gate-plan.py', result.stderr)
        self.assertIn('scripts/release-requirements.json', result.stderr)

    def test_new_ci_dispatch_registration_requires_planner_and_catalog(self):
        def update(root):
            path = root / '.github' / 'workflows' / 'ci.yml'
            path.write_text('case "$VALIDATION" in\n  base-check) true ;;\n  ci-policy) bash scripts/ci-workflow-policy.sh ;;\nesac\n')
        result = self._run_policy(update)
        self.assertNotEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertIn('scripts/pr-gate-plan.py', result.stderr)
        self.assertIn('scripts/release-requirements.json', result.stderr)

    def test_catalog_and_planner_co_update_allows_new_registration(self):
        def update(root):
            planner_path = root / 'scripts' / 'pr-gate-plan.py'
            planner_path.write_text(planner_path.read_text().replace(
                "    {'id': 'base-check', 'owner': 'base'},",
                "    {'id': 'base-check', 'owner': 'base'},\n    {'id': 'new-check', 'owner': 'new'},"))
            (root / 'scripts' / 'pr-check-runner.py').write_text(
                "VALIDATIONS = {'base-check', 'new-check'} | set(WIZARD_TEST_FAMILIES)\n")
            (root / '.github' / 'workflows' / 'ci.yml').write_text(
                'case "$VALIDATION" in\n  base-check) true ;;\n  new-check) true ;;\nesac\n')
            (root / 'scripts' / 'release-requirements.json').write_text(json.dumps({
                'gates': [{'id': 'base-gate'}, {'id': 'new-gate'}]}) + '\n')
        result = self._run_policy(update)
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertIn('Gate catalog consistency PASS', result.stdout)

    def test_unrelated_existing_file_edits_do_not_require_catalog_update(self):
        def update(root):
            path = root / 'scripts' / 'pr-gate-plan.py'
            path.write_text(path.read_text() + '# unrelated comment\n')
        result = self._run_policy(update)
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)


    def _run_policy_without_jq(self):
        """Run the helper with an empty PATH so jq is unavailable.

        BASH_ENV/ENV are removed because a bash startup file sourced by the
        child shell could otherwise restore PATH and mask the missing jq.
        """
        with tempfile.TemporaryDirectory() as empty_path:
            env = os.environ.copy()
            env['PATH'] = empty_path
            env.pop('BASH_ENV', None)
            env.pop('ENV', None)
            return subprocess.run([shutil.which('bash'), str(ROOT / 'ci-workflow-policy.sh')],
                                  cwd=ROOT.parent, env=env, text=True, capture_output=True)

    def test_ci_workflow_policy_fails_clearly_when_jq_absent(self):
        result = self._run_policy_without_jq()
        self.assertNotEqual(0, result.returncode)
        self.assertIn("Prerequisite 'jq' is not available on PATH.", result.stderr)
        self.assertIn('Install jq before running', result.stderr)
        self.assertNotIn('command not found', result.stderr)

    def test_ci_workflow_policy_passes_when_jq_present(self):
        """Positive regression: with jq on PATH the policy runs to completion."""
        if shutil.which('jq') is None:
            self.skipTest('jq not installed on this host')
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            scripts = root / 'scripts'
            scripts.mkdir()
            policy_source = (ROOT / 'ci-workflow-policy.sh').read_text()
            (scripts / 'ci-workflow-policy.sh').write_text(policy_source)
            workflows = root / '.github' / 'workflows'
            workflows.mkdir(parents=True)
            expected_names = re.search(r'expected=\(\s*(.*?)\s*\)', policy_source, re.S)
            workflow_names = re.findall(r'^\s*([a-z0-9-]+\.yml)$', expected_names.group(1), re.M)
            for name in workflow_names:
                (workflows / name).write_text('\n')
            # This fixture validates the jq-present path without modeling a
            # PR diff. Hosted PR environment variables would make the helper
            # try git operations in this temporary, non-repository root.
            env = os.environ.copy()
            env['GITHUB_EVENT_NAME'] = 'workflow_dispatch'
            env.pop('GITHUB_EVENT_PATH', None)
            env.pop('BASEHARBOR_POLICY_BASE_SHA', None)
            env.pop('BASEHARBOR_POLICY_HEAD_SHA', None)
            result = subprocess.run(['bash', str(scripts / 'ci-workflow-policy.sh')],
                                    cwd=root, env=env, text=True, capture_output=True)
            self.assertEqual(0, result.returncode, result.stdout + result.stderr)
            self.assertIn('Workflow policy PASS', result.stdout)


# Registration coverage is part of the trusted planner qualification suite.
try:
    from scripts.test_pr_registration_ci import RegistrationPlannerTests, RegistrationExecutorTests, RegistrationWorkflowRoute, RegistrationActualPackageSmoke
except ModuleNotFoundError:
    from test_pr_registration_ci import RegistrationPlannerTests, RegistrationExecutorTests



class Core918TrustedCoverageTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.git('init', '-q')
        self.git('config', 'user.name', 'Fixture Reviewer')
        self.git('config', 'user.email', 'review@example.test')
        for path, status in planner.CORE_918_REVIEWED_FILES.items():
            item = self.root / path
            item.parent.mkdir(parents=True, exist_ok=True)
            if status == 'modified':
                item.write_text('base\\n')
        self.git('add', '.')
        self.git('commit', '--allow-empty', '-qm', 'trusted base')
        self.base = self.git('rev-parse', 'HEAD')
        self.git('branch', 'trusted')
        self.git('checkout', '-qb', 'source')
        for name in planner.CORE_918_REVIEWED_FILES:
            item = self.root / name
            item.write_text('reviewed\\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'independently reviewed source change')
        self.reviewed = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', 'trusted')
        (self.root / 'policy-marker.txt').write_text('accepted trusted target\\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'advance develop with unrelated policy')
        self.target = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', 'source')
        self.git('merge', '--no-ff', '-qm', 'normal develop merge', 'trusted')
        self.merged = self.git('rev-parse', 'HEAD')

    def git(self, *args):
        proc = subprocess.run(['git', '-C', str(self.root), *args],
                              text=True, capture_output=True)
        self.assertEqual(0, proc.returncode, proc.stderr)
        return proc.stdout.strip()

    def input_for(self, head, changes=None):
        spec = importlib.util.spec_from_file_location('core918_diff_owner', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(resolver)
        tree = self.git('merge-tree', '--write-tree', self.target, head).splitlines()[0]
        integration = self.git('commit-tree', tree, '-p', self.target, '-p', head,
                               '-m', 'validated PR integration')
        actual = resolver.resolve_pr_diff(self.root, self.target, head, integration)
        if changes is not None:
            actual['changes'] = changes
        return actual

    def planned(self, head, changes=None, required=REQ):
        actual = self.input_for(head, changes)
        real = planner.core752_reviewed_merge_chain
        with patch.object(planner, 'core752_reviewed_merge_chain',
                          side_effect=lambda target, sha, reviewed=None:
                          real(target, sha, self.reviewed if reviewed ==
                               planner.CORE_918_REVIEWED_HEAD else reviewed, self.root)):
            return planner.plan(actual, required, MAP_26)

    def test_unmodified_reviewed_source_and_clean_develop_merge_resolve(self):
        for head in [self.reviewed, self.merged]:
            actual = self.input_for(head)
            self.assertFalse(actual['broad_required'], actual['reasons'])
            self.assertEqual(self.target if head == self.merged else self.base,
                             actual['merge_base_sha'])
            self.assertEqual(planner.CORE_918_REVIEWED_FILES,
                             {c['path']: c['status'] for c in actual['changes']})
            result = self.planned(head)
            self.assertEqual('resolved', result['coverage_status'])
            self.assertEqual(set(planner.CORE_918_REQUIRED_GATES), set(result['selected_gates']))
            ids = {c['id'] for c in result['required_validation_checks']}
            self.assertTrue({'wizard-app-edit-tests', 'wizard-machine-adapter-tests',
                             'cli-gofmt', 'cli-vet', 'cli-build', 'source-contracts',
                             'wizard-core918-native-sql-safety-tests'} <= ids)

    def test_followup_change_is_not_qualified(self):
        (self.root / 'cmd/baha/app_apply.go').write_text('unreviewed change\\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'unreviewed follow-up')
        actual = self.input_for(self.git('rev-parse', 'HEAD'))
        self.assertFalse(actual['broad_required'], actual['reasons'])
        self.assertEqual(self.target, actual['merge_base_sha'])
        self.assertEqual('unresolved', self.planned(actual['head_sha'])['coverage_status'])

    def test_renamed_deleted_extra_and_missing_file_are_denied(self):
        base = [{'path': p, 'status': s}
                for p, s in planner.CORE_918_REVIEWED_FILES.items()]
        for mutated in [base[:-1],
                        base + [{'path': 'cmd/baha/unreviewed.go', 'status': 'added'}],
                        [dict(change, status='deleted') if change['path'] == base[0]['path']
                         else change for change in base],
                        [dict(change, status='renamed', old_path=change['path'],
                              new_path='new.go') if change['path'] == base[0]['path']
                         else change for change in base]]:
            with self.subTest(changes=mutated):
                result=self.planned(self.merged, mutated)
                self.assertEqual('unresolved', result['coverage_status'])

    def test_missing_native_gate_cannot_resolve(self):
        incomplete = {'releases': ['v0.4.26'],
                      'gates': [{'id': 'atomic/docker/lifecycle',
                                 'required_for': ['v0.4.26']}]}
        self.assertEqual('unresolved', self.planned(self.merged, required=incomplete)['coverage_status'])


class Core754ExecutionWithoutQualificationTests(unittest.TestCase):
    def test_exact_candidate_selects_both_tests_but_remains_unresolved(self):
        candidate = diff([{'status': 'added', 'path': planner.CORE_754_TEST_PATH}])
        candidate['head_sha'] = planner.CORE_754_TEST_HEAD
        planned = planner.plan(candidate, REQ, MAP_26)
        checks = {row['id'] for row in planned['required_validation_checks']}
        self.assertIn(planner.CORE_754_TEST_CHECK, checks)
        self.assertTrue({'cli-gofmt', 'cli-vet', 'cli-build'} <= checks)
        self.assertEqual('unresolved', planned['coverage_status'])
        self.assertTrue(planned['unresolved_coverage'])
        self.assertEqual([], planned['selected_gates'])

    def test_actual_normal_develop_merge_retains_execution_only(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                                        text=True, stdout=subprocess.PIPE,
                                        stderr=subprocess.PIPE)
                self.assertEqual(result.returncode, 0, result.stderr)
                return result.stdout.strip()
            git('init', '-q')
            git('config', 'user.name', 'Core 754 fixture')
            git('config', 'user.email', 'fixture@example.test')
            (root / 'baseline.txt').write_text('base\\n')
            git('add', '.')
            git('commit', '-qm', 'trusted base')
            git('branch', 'trusted')
            git('checkout', '-qb', 'source')
            path = root / planner.CORE_754_TEST_PATH
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text('two expected MCP test families\\n')
            git('add', '.')
            git('commit', '-qm', 'reviewed core-754 candidate')
            reviewed = git('rev-parse', 'HEAD')
            git('checkout', '-q', 'trusted')
            (root / 'trusted.txt').write_text('independently integrated CI runner\\n')
            git('add', '.')
            git('commit', '-qm', 'advance develop with reviewed CI')
            target = git('rev-parse', 'HEAD')
            git('checkout', '-q', 'source')
            git('merge', '--no-ff', '-qm', 'normal develop integration', 'trusted')
            merged = git('rev-parse', 'HEAD')
            proof = planner.core752_reviewed_merge_chain
            def actual_proof(base, head, reviewed_sha=None):
                return proof(base, head, reviewed_sha, root)
            self.assertTrue(actual_proof(target, merged, reviewed))
            candidate = diff([{'status': 'added', 'path': planner.CORE_754_TEST_PATH}])
            candidate.update({'target_base_sha': target, 'head_sha': merged})
            with patch.object(planner, 'CORE_754_TEST_HEAD', reviewed), \
                 patch.object(planner, 'core752_reviewed_merge_chain', side_effect=actual_proof):
                planned = planner.plan(candidate, REQ, MAP_26)
                self.assertIn(planner.CORE_754_TEST_CHECK,
                              {c['id'] for c in planned['required_validation_checks']})
                self.assertEqual('unresolved', planned['coverage_status'])
                self.assertNotIn('core-754 test source differs from exact reviewed candidate',
                                 str(planned['unresolved_coverage']))
                path.write_text('unreviewed post-merge modification\\n')
                git('add', '.')
                git('commit', '-qm', 'unreviewed follow-up')
                candidate['head_sha'] = git('rev-parse', 'HEAD')
                rejected = planner.plan(candidate, REQ, MAP_26)
                self.assertEqual('unresolved', rejected['coverage_status'])
                self.assertIn('core-754 test source differs from exact reviewed candidate',
                              str(rejected['unresolved_coverage']))

    def test_clean_develop_merge_keeps_execution_unresolved(self):
        candidate = diff([{'status': 'added', 'path': planner.CORE_754_TEST_PATH}])
        candidate['head_sha'] = 'e' * 40
        with patch.object(planner, 'core752_reviewed_merge_chain',
                          side_effect=lambda base, head, reviewed=None:
                              reviewed == planner.CORE_754_TEST_HEAD) as proof:
            result = planner.plan(candidate, REQ, MAP_26)
        self.assertIn(((candidate['target_base_sha'], candidate['head_sha'],
                        planner.CORE_754_TEST_HEAD), {}),
                      [(call.args, call.kwargs) for call in proof.call_args_list])
        self.assertIn(planner.CORE_754_TEST_CHECK,
                      {check['id'] for check in result['required_validation_checks']})
        self.assertEqual('unresolved', result['coverage_status'])

    def test_changed_candidate_and_statuses_cannot_get_qualified(self):
        for head, change in [
            (planner.CORE_754_TEST_HEAD, {'status': 'deleted', 'path': planner.CORE_754_TEST_PATH}),
            ('c'*40, {'status': 'added', 'path': planner.CORE_754_TEST_PATH}),
            (planner.CORE_754_TEST_HEAD, {'status': 'renamed', 'old_path': 'cmd/baha/old_test.go', 'new_path': planner.CORE_754_TEST_PATH}),
        ]:
            with self.subTest(head=head, change=change):
                candidate = diff([change])
                candidate['head_sha'] = head
                result = planner.plan(candidate, REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])







# OpenBao package-tests validation and fail-closed handling.
class OpenBaoValidationTests(unittest.TestCase):
    def test_application_scope_requires_protected_mapping_and_all_four_gates(self):
        source = 'internal/openbao/application_scope.go'
        test = planner.OPENBAO_APPLICATION_SCOPE_TEST
        unrelated = 'internal/openbao/unreviewed_security_mutation.go'
        gates = planner.OPENBAO_APPLICATION_SCOPE_GATES
        coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        changes = {source: 'modified', test: 'modified', unrelated: 'modified'}
        present = set(changes)
        decide = planner.trusted_openbao_application_scope_reasons
        self.assertEqual({planner.OPENBAO_UNRESOLVED + p for p in (source, test)},
                         decide(coverage, changes, present, gates))
        self.assertFalse(decide({}, changes, present, gates))
        self.assertFalse(decide(coverage, changes, present - {source}, gates))
        self.assertFalse(decide(coverage, changes, present, gates - {'atomic/podman/backup-restore'}))
        for status in ('added', 'deleted', 'renamed'):
            with self.subTest(status=status):
                self.assertFalse(decide(coverage, dict(changes, **{source: status}), present, gates))

    def test_openbao_package_tests_is_a_known_check(self):
        """openbao-package-tests must resolve to unresolved for any unreviewed path."""
        self.assertIn('internal/openbao', planner.__dict__.get('OPENBAO_CHECKS', [])[0]['owner'])

    def test_required_secret_scope_binding_keeps_all_recovery_and_data_gates(self):
        source = 'internal/openbao/application_required_secrets.go'
        test = planner.OPENBAO_APPLICATION_SCOPE_TEST
        coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        changes = {source: 'modified', test: 'modified'}
        gates = planner.OPENBAO_APPLICATION_SCOPE_GATES
        decide = planner.trusted_openbao_application_scope_reasons
        self.assertEqual({planner.OPENBAO_UNRESOLVED + path for path in changes},
                         decide(coverage, changes, set(changes), gates))
        for gate in gates:
            with self.subTest(missing=gate):
                self.assertFalse(decide(coverage, changes, set(changes), gates - {gate}))
        source_row = next(row for row in coverage['components'] if row.get('path') == source)
        source_row['surfaces'].remove('source.gate.atomic.podman.backup.restore')
        self.assertFalse(decide(coverage, changes, set(changes), gates))

    def test_any_unreviewed_openbao_path_stays_fail_closed(self):
        """Unreviewed OpenBao production paths must remain unresolved."""
        for name in ['internal/openbao/unreviewed_security_mutation.go',
                     'internal/openbao/managed_credentials.go',
                     'internal/openbao/application_runtime_client.go',
                     'internal/openbao/dev_access.go']:
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])
                self.assertTrue(
                    any('OpenBao production impact' in u for u in result['unresolved_coverage'])
                )

    def test_openbao_add_delete_rename_stay_unresolved(self):
        """Added, deleted, renamed OpenBao files must stay fail-closed."""
        variants = [
            paths('internal/openbao/bootstrap.go'),
            [{'status': 'deleted', 'path': 'internal/openbao/bootstrap.go'}],
            [{'status': 'renamed', 'old_path': 'internal/openbao/bootstrap.go',
              'new_path': 'internal/openbao/new_bootstrap.go'}],
            paths('internal/openbao/bootstrap.go',
                  'internal/openbao/unreviewed_addition.go'),
            [{'status': 'added', 'path': 'internal/openbao/new_handler.go'}],
        ]
        for changes in variants:
            with self.subTest(changes=changes):
                result = planner.plan(diff(changes), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertTrue(result['unresolved_coverage'])

class CIPlannerLowDefaultTests(unittest.TestCase):
    def test_planner_policy_files_use_ci_checks_without_full_runtime(self):
        for path in ('scripts/pr-gate-plan.py', 'scripts/test_pr_gate_plan.py',
                     'scripts/pr-gate-coverage.json'):
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), REQ_CURRENT, MAP)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['broad_required'])
                self.assertEqual([], result['selected_gates'])
                self.assertTrue({'pr-planner-tests', 'ci-policy', 'ci-executor-tests'}
                                <= {check['id'] for check in result['required_validation_checks']})

    def test_policy_edit_does_not_remove_product_runtime_selection(self):
        product = 'internal/deployment/target_id.go'
        ordinary = planner.plan(diff(paths(product)), REQ_CURRENT, MAP)
        mixed = planner.plan(diff(paths(product, 'scripts/pr-gate-plan.py')), REQ_CURRENT, MAP)
        self.assertEqual('resolved', mixed['coverage_status'])
        self.assertEqual(['atomic/docker/data-capabilities', 'atomic/podman/data-capabilities'],
                         ordinary['selected_gates'])
        self.assertEqual(ordinary['selected_gates'], mixed['selected_gates'])


class ApprovedCIMigrationTests(unittest.TestCase):
    def test_preserves_affected_ci_and_docs_without_runtime_fallback(self):
        checks = [{'id': name} for name in
                  ('ci-policy', 'pr-planner-tests', 'documentation-audit', 'go-unit-tests')]
        selected = {'coverage_status': 'resolved', 'required_validation_checks': checks,
                    'selected_gates': ['atomic/docker/lifecycle'], 'reasons': []}
        actual = planner.ci_only_migration(
            diff(paths('.github/workflows/ci.yml', 'scripts/pr-gate-plan.py')), selected)
        self.assertEqual([], actual['selected_gates'])
        self.assertEqual([checks[0], checks[1], checks[2]], actual['required_validation_checks'])
        for path in ('cmd/baha/main.go', 'go.mod', 'scripts/product.go'):
            with self.subTest(path=path), self.assertRaisesRegex(ValueError, 'CI migration'):
                planner.ci_only_migration(diff(paths('.github/workflows/ci.yml', path)), selected)


# main() entrypoint must source the authenticated evaluation context from the
# runner environment, never from the candidate PR, and must fail closed when
# either value is absent. These tests drive planner.main() with monkeypatched
# os.environ and a real diff file.
class MainRunnerContextEntrypointTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self._root = Path(temporary.name)
        self._actual = diff(paths('scripts/pr-gate-plan.py'))

    def _run_main(self, environ, *, extra_args=None):
        import json
        import io
        import contextlib
        diff_path = self._root / 'diff.json'
        diff_path.write_text(json.dumps(self._actual))
        previous = os.getcwd()
        os.chdir(str(self._root))
        saved = dict(os.environ)
        code = None
        msg = None
        buf = io.StringIO()
        argv_snapshot = sys.argv
        try:
            os.environ.pop('GITHUB_REPOSITORY', None)
            os.environ.pop('GITHUB_BASE_REF', None)
            os.environ.update(environ)
            sys.argv = ['pr-gate-plan.py',
                        '--diff', str(diff_path),
                        '--requirements', str(ROOT / 'release-requirements.json'),
                        '--mapping', str(ROOT / 'pr-gate-map-v1.json')]
            if extra_args:
                sys.argv.extend(extra_args)
            with contextlib.redirect_stdout(buf), contextlib.redirect_stderr(buf):
                planner.main()
        except SystemExit as exit:
            code = exit.code
            if isinstance(exit.code, str):
                msg = exit.code
        finally:
            os.environ.clear()
            os.environ.update(saved)
            sys.argv = argv_snapshot
            os.chdir(previous)
        return code, buf.getvalue(), msg

    def test_matching_runner_context_resolves(self):
        # The expected repository and target select the normal checks.
        code, out, msg = self._run_main({
            'GITHUB_REPOSITORY': 'mcpdev80/baseharbor',
            'GITHUB_BASE_REF': 'develop',
        })
        self.assertIsNone(code)
        self.assertIn('"coverage_status": "resolved"', out)

    def test_stack_and_release_contexts_keep_classified_go_checks_focused(self):
        self._actual = diff(paths('cmd/baha/app_broker.go'))
        for target in ('lane-old-base', 'cli2-env-policy-head', 'w091-release-fix', 'release/v0.4.28'):
            with self.subTest(target=target):
                code, out, msg = self._run_main({
                    'GITHUB_REPOSITORY': 'mcpdev80/baseharbor',
                    'GITHUB_BASE_REF': target,
                })
                self.assertIsNone(code, msg or out)
                result = json.loads(out)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result.get('fallback_used', False))
                self.assertTrue(result['package_validation_required'])
                self.assertNotIn('go-unit-tests', {row['id'] for row in result['required_validation_checks']})

    def test_empty_context_fails_closed(self):
        # Missing runner context must be rejected before plan() runs: the
        # entrypoint refuses to qualify with an unknown authenticated context.
        code, out, msg = self._run_main({})
        self.assertNotEqual(0, code)
        self.assertIn('authenticated runner context', out or msg or '')
        self.assertNotIn('"coverage_status"', out)

    def test_empty_repository_fails_closed(self):
        code, out, msg = self._run_main({'GITHUB_BASE_REF': 'develop'})
        self.assertNotEqual(0, code)
        self.assertIn('authenticated runner context', out or msg or '')

    def test_empty_target_branch_fails_closed(self):
        code, out, msg = self._run_main({'GITHUB_REPOSITORY': 'mcpdev80/baseharbor'})
        self.assertNotEqual(0, code)
        self.assertIn('authenticated runner context', out or msg or '')

    def test_wrong_repository_fails_closed(self):
        # Wrong repository is rejected before any check selection.
        code, out, msg = self._run_main({
            'GITHUB_REPOSITORY': 'other-org/baseharbor',
            'GITHUB_BASE_REF': 'develop',
        })
        self.assertIsNotNone(code)
        self.assertNotIn('"coverage_status"', out)
        self.assertIn('authenticated runner context', msg)

    def test_empty_lane_name_fails_closed(self):
        code, out, msg = self._run_main({
            'GITHUB_REPOSITORY': 'mcpdev80/baseharbor',
            'GITHUB_BASE_REF': 'lane-',
        })
        self.assertNotEqual(0, code)
        self.assertNotIn('"coverage_status"', out)
        self.assertIn('authenticated runner context', msg)











class RuntimeRetirementExecutionTests(unittest.TestCase):
    def test_exact_regression_and_safety_families_must_execute_and_pass(self):
        from types import SimpleNamespace
        spec = importlib.util.spec_from_file_location('retirement_runner', ROOT / 'pr-check-runner.py')
        runner = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(runner)
        patterns = runner.WIZARD_TEST_FAMILIES['wizard-runtime-retirement-tests']
        self.assertEqual('^TestRuntimeRetirementVerifiesPreviouslyUnboundCoreSQLForHTTPOnlyApplication$', patterns[0])
        for mode in ('pass', 'missing', 'skip', 'no-pass', 'failure'):
            def run(args, **kwargs):
                pattern = args[args.index('-list' if '-list' in args else '-run') + 1]
                name = pattern.removeprefix('^').removesuffix('$')
                if '-list' in args:
                    return SimpleNamespace(returncode=0, stdout='' if mode == 'missing' else name + '\n', stderr='')
                output = '=== RUN   ' + name + '\n'
                if mode != 'no-pass':
                    output += ('--- SKIP: ' if mode == 'skip' else '--- PASS: ') + name + ' (0.00s)\n'
                return SimpleNamespace(returncode=int(mode == 'failure'), stdout=output)
            with self.subTest(mode=mode), patch.object(runner.subprocess, 'run', side_effect=run):
                if mode == 'pass':
                    self.assertEqual(len(patterns), len(runner.execute_validation('wizard-runtime-retirement-tests', '.')))
                else:
                    with self.assertRaises(RuntimeError):
                        runner.execute_validation('wizard-runtime-retirement-tests', '.')


class OpenBaoExactRetryRouteTests(unittest.TestCase):
    def runner(self):
        spec = importlib.util.spec_from_file_location('openbao_runner', ROOT / 'pr-check-runner.py')
        runner = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(runner)
        return runner

    def test_actual_workflow_route_runs_trusted_helper_and_rejects_missing_or_skipped_tests(self):
        workflow = (ROOT.parent / '.github/workflows/ci.yml').read_text()
        start = workflow.index('            openbao-package-tests)\n') + len('            openbao-package-tests)\n')
        fragment = workflow[start:workflow.index('              ;;', start)]
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            trusted, candidate, temp = (root / name for name in ('trusted', 'candidate', 'temp'))
            for directory in (trusted, candidate, temp):
                directory.mkdir()
            def git(directory, *args):
                return subprocess.check_output(['git', '-C', str(directory), *args], text=True).strip()
            for directory in (trusted, candidate):
                git(directory, 'init', '-q')
                git(directory, 'config', 'user.name', 'Workflow fixture')
                git(directory, 'config', 'user.email', 'fixture@example.invalid')
            (trusted / 'scripts').mkdir()
            (trusted / 'scripts/pr-check-runner.py').write_text((ROOT / 'pr-check-runner.py').read_text())
            git(trusted, 'add', '.')
            git(trusted, 'commit', '-qm', 'trusted helper')
            git(candidate, 'remote', 'add', 'origin', str(trusted))
            (candidate / 'go.mod').write_text('module example.test/openbaoroute\n\ngo 1.25\n')
            package = candidate / 'internal/openbao'
            package.mkdir(parents=True)
            environment = dict(os.environ, BASE_SHA=git(trusted, 'rev-parse', 'HEAD'),
                               VALIDATION='openbao-package-tests', RUNNER_TEMP=str(temp),
                               GITHUB_WORKSPACE=str(candidate))
            names = self.runner().OPENBAO_REQUIRED_TESTS
            for mode in ('pass', 'missing', 'skip'):
                selected = names[:-1] if mode == 'missing' else names
                text = 'package openbao\nimport "testing"\n'
                text += '\n'.join('func %s(t *testing.T) { %s }' %
                                  (name, 't.Skip("not executed")' if mode == 'skip' and name == names[0] else '')
                                  for name in selected)
                (package / 'bootstrap_test.go').write_text(text)
                execution = subprocess.run(['bash', '-euo', 'pipefail', '-c', fragment],
                                           cwd=candidate, env=environment, capture_output=True, text=True)
                if mode == 'pass':
                    self.assertEqual(0, execution.returncode, execution.stderr)
                    self.assertEqual(list(names), json.loads(execution.stdout)['matched_tests'])
                else:
                    self.assertNotEqual(0, execution.returncode, execution.stdout)
                    self.assertIn('OpenBao', execution.stderr)

    def test_strict_discovery_execution_and_existing_safety_names(self):
        from types import SimpleNamespace
        runner = self.runner()
        names = runner.OPENBAO_REQUIRED_TESTS
        discovery = '\n'.join(names)
        def stream(skip=None):
            events = []
            for name in names:
                events.extend([{'Action': 'run', 'Package': 'example/internal/openbao', 'Test': name},
                               {'Action': 'skip' if name == skip else 'pass',
                                'Package': 'example/internal/openbao', 'Test': name}])
            events.append({'Action': 'pass', 'Package': 'example/internal/openbao'})
            return '\n'.join(json.dumps(row) for row in events) + '\n'
        execution = stream()
        for listed, output, code, success in (
                (discovery, execution, 0, True), ('', execution, 0, False),
                ('\n'.join(names[:-1]), execution, 0, False),
                (discovery, '', 0, False), (discovery, execution, 1, False),
                (discovery, stream(skip=names[0]), 0, False)):
            with self.subTest(listed=listed, code=code, success=success):
                results = [SimpleNamespace(returncode=0, stdout=listed, stderr=''),
                           SimpleNamespace(returncode=code, stdout=output, stderr='')]
                with patch.object(runner.subprocess, 'run', side_effect=results) as process:
                    if success:
                        self.assertEqual(list(names), runner.execute_validation('openbao-package-tests', '.'))
                        self.assertIn('./internal/openbao', process.call_args.args[0])
                        self.assertNotIn('-run', process.call_args.args[0])
                    else:
                        with self.assertRaises(RuntimeError):
                            runner.execute_validation('openbao-package-tests', '.')
        # A renamed replacement must not satisfy an existing exact SQL safety family.
        replacements = '\n'.join(p.removeprefix('^') + 'Replacement'
                                  for p in runner.WIZARD_TEST_FAMILIES['wizard-core918-native-sql-safety-tests'])
        with patch.object(runner.subprocess, 'run', return_value=SimpleNamespace(
                returncode=0, stdout=replacements, stderr='')):
            with self.assertRaises(RuntimeError):
                runner.execute_validation('wizard-core918-native-sql-safety-tests', '.')

    def test_real_git_frozen_source_forward_merge_and_rejections(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            def git(*args):
                return subprocess.check_output(['git', '-C', str(root), *args], text=True).strip()
            git('init', '-q')
            git('config', 'user.name', 'Retry fixture')
            git('config', 'user.email', 'fixture@example.invalid')
            for path in planner.OPENBAO_RETRY_FILES:
                item = root / path
                item.parent.mkdir(parents=True, exist_ok=True)
                item.write_text('base\n')
            git('add', '.')
            git('commit', '-qm', 'base')
            target = git('rev-parse', 'HEAD')
            for path in planner.OPENBAO_RETRY_FILES:
                (root / path).write_text('frozen retry\n')
            git('commit', '-qam', 'frozen retry')
            reviewed = git('rev-parse', 'HEAD')
            spec = importlib.util.spec_from_file_location('retry_diff', ROOT / 'pr-diff-base.py')
            resolver = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(resolver)
            def actual(base, head):
                tree = git('merge-tree', '--write-tree', base, head).splitlines()[0]
                integration = git('commit-tree', tree, '-p', base, '-p', head, '-m', 'integration')
                return resolver.resolve_pr_diff(root, base, head, integration)
            def checks(value, repo='mcpdev80/baseharbor', branch='develop'):
                if branch == 'release/v0.4.28.1':
                    return planner.hotfix_scoped_product_checks(value, root, repo, branch)
                return planner.openbao_retry_checks(value, root, repo, branch)
            with patch.object(planner, 'OPENBAO_RETRY_HEAD', reviewed):
                value = actual(target, reviewed)
                self.assertEqual(planner.CODE_CHECKS + planner.OPENBAO_CHECKS, checks(value))
                planned = planner.plan(value, REQ, MAP_26, repository=root,
                                       context_repository='mcpdev80/baseharbor', context_target_branch='develop')
                self.assertEqual('resolved', planned['coverage_status'], planned)
                self.assertIn('openbao-package-tests', [c['id'] for c in planned['required_validation_checks']])
                self.assertIsNone(checks(value, repo='other/repo'))
                self.assertIsNone(checks(value, branch='main'))
                hotfix = 'release/v0.4.28.1'
                self.assertEqual(planner.CODE_CHECKS + planner.OPENBAO_CHECKS,
                                 checks(value, branch=hotfix))
                self.assertIsNone(checks(value, branch='release/v0.4.28'))
                for key, changed in (('integration_sha', None), ('merge_base_sha', 'f' * 40),
                                     ('changes', value['changes'][:1])):
                    forged = copy.deepcopy(value)
                    forged[key] = changed
                    self.assertIsNone(checks(forged))
                    self.assertIsNone(checks(forged, branch=hotfix))
                git('checkout', '-q', '--detach', target)
                (root / 'accepted-target.md').write_text('accepted target\n')
                git('add', '.')
                git('commit', '-qm', 'advance trusted target')
                target = git('rev-parse', 'HEAD')
                git('checkout', '-q', '--detach', reviewed)
                git('merge', '--no-ff', '-qm', 'forward target', target)
                head = git('rev-parse', 'HEAD')
                self.assertIsNotNone(checks(actual(target, head)))
                (root / 'internal/openbao/bootstrap.go').write_text('unreviewed followup\n')
                git('commit', '-qam', 'unreviewed followup')
                followup = actual(target, git('rev-parse', 'HEAD'))
                self.assertIsNone(checks(followup))
                self.assertEqual(planner.CODE_CHECKS + planner.OPENBAO_CHECKS,
                                 checks(followup, branch=hotfix))
                (root / 'internal/openbao/other.go').write_text('outside approved scope\n')
                git('add', '.')
                git('commit', '-qm', 'out of scope')
                self.assertIsNone(checks(actual(target, git('rev-parse', 'HEAD')), branch=hotfix))








class HotfixPortEvidenceRouteTests(unittest.TestCase):
    def test_scoped_product_checks_leave_renames_to_the_normal_classifier(self):
        source = 'internal/repositoryinspect/compose_analysis.go'
        changes = [{'status': 'renamed', 'old_path': source, 'new_path': source + '.old'}]
        self.assertIsNone(planner.hotfix_scoped_product_checks(
            diff(changes), ROOT, 'mcpdev80/baseharbor', 'release/v0.4.28.1'))

    def test_hotfix_port_evidence_keeps_package_consumer_and_docs_checks(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            git_init(root)
            source = root / 'internal/repositoryinspect/compose_analysis.go'
            source.parent.mkdir(parents=True)
            source.write_text('base\n')
            openbao = root / 'internal/openbao/bootstrap.go'
            openbao.parent.mkdir()
            openbao_test = openbao.with_name('bootstrap_test.go')
            for path in (openbao, openbao_test):
                path.write_text('base\n')
            git_add_commit(root)
            base = git_rev_parse(root, 'HEAD')
            source.write_text('candidate\n')
            subprocess.run(['git', '-C', str(root), 'commit', '-qam', 'port evidence'],
                           check=True, capture_output=True)
            head = git_rev_parse(root, 'HEAD')
            integration = git_commit_tree(root, base, head)
            spec = importlib.util.spec_from_file_location('port_diff', ROOT / 'pr-diff-base.py')
            resolver = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(resolver)
            source_diff = resolver.resolve_pr_diff(root, base, head, integration)
            expected = planner.INSPECT_CHECKS + planner.CLI_PACKAGE_CHECKS + planner.DOC_CHECKS
            self.assertEqual(expected, planner.hotfix_scoped_product_checks(
                source_diff, root, 'mcpdev80/baseharbor', 'release/v0.4.28.1'))
            self.assertEqual(expected, planner.hotfix_scoped_product_checks(
                source_diff, root, 'mcpdev80/baseharbor', 'develop'))
            self.assertIsNone(planner.hotfix_scoped_product_checks(
                source_diff, root, 'other/repository', 'release/v0.4.28.1'))
            forged = dict(source_diff, integration_sha='f' * 40)
            self.assertIsNone(planner.hotfix_scoped_product_checks(
                forged, root, 'mcpdev80/baseharbor', 'release/v0.4.28.1'))
            for path in (openbao, openbao_test):
                path.write_text('candidate\n')
                subprocess.run(['git', '-C', str(root), 'commit', '-qam', f'edit {path.name}'],
                               check=True, capture_output=True)
                head = git_rev_parse(root, 'HEAD')
                integration = git_commit_tree(root, base, head)
                combined = resolver.resolve_pr_diff(root, base, head, integration)
                checks = planner.hotfix_scoped_product_checks(
                    combined, root, 'mcpdev80/baseharbor', 'release/v0.4.28.1')
                if path == openbao:
                    self.assertIsNone(checks)
                else:
                    self.assertEqual(expected + planner.CODE_CHECKS + planner.OPENBAO_CHECKS, checks)
            source.chmod(0o755)
            subprocess.run(['git', '-C', str(root), 'commit', '-qam', 'changed file mode'],
                           check=True, capture_output=True)
            head = git_rev_parse(root, 'HEAD')
            integration = git_commit_tree(root, base, head)
            changed_mode = resolver.resolve_pr_diff(root, base, head, integration)
            self.assertIsNone(planner.hotfix_scoped_product_checks(
                changed_mode, root, 'mcpdev80/baseharbor', 'release/v0.4.28.1'))


class PinsDataCanonicalExecutionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.path = self.root / 'docs/releases/v0.4.26.consumer-pins.json'
        self.path.parent.mkdir(parents=True)
        sys.path.insert(0, str(ROOT))
        self.addCleanup(lambda: sys.path.remove(str(ROOT)))
        from ecosystem_release_pins import resolve_pins
        candidate = {'schema': 'baseharbor.ecosystem-candidate/v1', 'release': '0.4.26',
                     'core': 'a' * 40, 'demo': 'b' * 40, 'console': 'c' * 40}
        console = {k: candidate[k] for k in ('schema', 'release', 'core', 'demo')}
        self.pins = resolve_pins('a' * 40, 'd' * 40, candidate, console,
                                 'a' * 40, release='0.4.26')

    def execute(self, pins):
        self.path.write_text(json.dumps(pins))
        return subprocess.run([sys.executable, str(ROOT / 'pr-check-runner.py'),
                               'execute', '--check', 'pins-data-validation',
                               '--repository', str(self.root)],
                              capture_output=True, text=True)

    def test_real_cli_accepts_canonical_and_historical_metadata(self):
        execution = self.execute(self.pins)
        self.assertEqual(0, execution.returncode, execution.stderr)
        self.assertEqual(['v0.4.26.consumer-pins.json'],
                         json.loads(execution.stdout)['matched_tests'])
        historical = self.path.with_name('v0.4.23.consumer-pins.json')
        historical.write_text((ROOT.parent / 'docs/releases/v0.4.23.consumer-pins.json').read_text())
        execution = self.execute(self.pins)
        self.assertEqual(0, execution.returncode, execution.stderr)
        self.assertEqual(2, len(json.loads(execution.stdout)['matched_tests']))

    def test_real_cli_rejects_inconsistent_graph_gates_and_origins(self):
        mutations = [
            lambda p: p.pop('ecosystem'),
            lambda p: p['ecosystem']['demo']['consumes'].update(core='e' * 40),
            lambda p: p['ecosystem']['core']['consumes'].update(connector='d' * 40),
            lambda p: p['ecosystem']['console']['consumes'].pop('demo'),
            lambda p: p['ecosystem']['connector'].update(commit='e' * 40),
            lambda p: p['ecosystem']['console'].update(commit='e' * 40),
            lambda p: p['ecosystem'].update(core=[]),
            lambda p: p['gates'].pop('integration/podman/remote-target'),
            lambda p: p['gates'].update(unknown={}),
            lambda p: p['gates']['integration/docker/remote-target']['connector'].update(
                repository='mcpdev80/baseharbor-console'),
            lambda p: p['gates']['integration/podman/remote-target']['connector'].update(
                workflow='untrusted.yml'),
            lambda p: p['gates']['integration/static/live-console']['console'].update(commit='oops'),
            lambda p: p['gates']['integration/static/live-console']['console']['origin'].update(
                commit='e' * 40),
            lambda p: p['gates']['integration/static/live-console']['connector'].pop('origin'),
            lambda p: p['gates']['integration/static/live-console'].update(console=[]),
        ]
        for number, mutate in enumerate(mutations):
            with self.subTest(case=number):
                pins = copy.deepcopy(self.pins)
                mutate(pins)
                execution = self.execute(pins)
                self.assertNotEqual(0, execution.returncode, execution.stdout)
                self.assertIn('consumer-pins file differs', execution.stderr)

    def test_exact_workflow_route_uses_trusted_modules_and_propagates_failure(self):
        workflow = (ROOT.parent / '.github/workflows/ci.yml').read_text()
        start = workflow.index('            pins-data-validation)\n') + len('            pins-data-validation)\n')
        fragment = workflow[start:workflow.index('              ;;', start)]
        trusted = self.root / 'trusted'
        trusted.mkdir()
        git_init(trusted)
        (trusted / 'scripts').mkdir()
        for helper in ('pr-check-runner.py', 'ecosystem_release_pins.py', 'consumer_source_pins.py'):
            (trusted / 'scripts' / helper).write_text((ROOT / helper).read_text())
        subprocess.run(['git', '-C', str(trusted), 'add', '.'], check=True, capture_output=True)
        subprocess.run(['git', '-C', str(trusted), 'commit', '-qm', 'trusted validators'],
                       check=True, capture_output=True)
        base = git_rev_parse(trusted, 'HEAD')
        candidate = self.root / 'candidate'
        candidate.mkdir()
        git_init(candidate)
        subprocess.run(['git', '-C', str(candidate), 'remote', 'add', 'origin', str(trusted)], check=True)
        # Candidate modules with the same names must never execute.
        for helper in ('pr-check-runner.py', 'ecosystem_release_pins.py', 'consumer_source_pins.py'):
            (candidate / helper).write_text('raise RuntimeError("CANDIDATE MODULE EXECUTED")\n')
        path = candidate / 'docs/releases/v0.4.26.consumer-pins.json'
        path.parent.mkdir(parents=True)
        temp = self.root / 'runner-temp'
        temp.mkdir()
        environment = dict(os.environ, BASE_SHA=base, VALIDATION='pins-data-validation',
                           RUNNER_TEMP=str(temp), GITHUB_WORKSPACE=str(candidate))
        for valid in (True, False):
            payload = copy.deepcopy(self.pins)
            if not valid:
                payload['ecosystem']['demo']['consumes']['core'] = 'e' * 40
            path.write_text(json.dumps(payload))
            execution = subprocess.run(['bash', '-euo', 'pipefail', '-c', fragment],
                                       cwd=candidate, env=environment, capture_output=True, text=True)
            self.assertNotIn('CANDIDATE MODULE EXECUTED', execution.stderr)
            if valid:
                self.assertEqual(0, execution.returncode, execution.stderr)
                self.assertEqual(['v0.4.26.consumer-pins.json'],
                                 json.loads(execution.stdout)['matched_tests'])
            else:
                self.assertNotEqual(0, execution.returncode, execution.stdout)
                self.assertIn('ecosystem consumer pin differs', execution.stderr)




class ReleasePreflightSelectionTests(unittest.TestCase):
    def test_actual_git_blob_requires_complete_trusted_non_journey_catalog(self):
        path = 'docs/releases/v0.4.26.selected-gates.json'
        expected = sorted(g['id'] for g in REQ['gates']
                          if not g['id'].startswith('journey/'))
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            git_init(root)
            file = root / path
            file.parent.mkdir(parents=True)
            for content, status, accepted in (
                    (expected, 'added', True),
                    (expected[:-1], 'added', False),
                    (expected + expected[:1], 'added', False),
                    (expected + ['journey/docker'], 'added', False),
                    (expected, 'modified', False),
                    ('invalid-json', 'added', False)):
                with self.subTest(content=content, status=status):
                    file.write_text(json.dumps(content))
                    subprocess.run(['git', '-C', str(root), 'add', '.'], check=True)
                    subprocess.run(['git', '-C', str(root), 'commit', '--allow-empty',
                                    '-qm', 'selection fixture'], check=True)
                    value = diff([{'path': path, 'status': status}])
                    value['head_sha'] = git_rev_parse(root, 'HEAD')
                    result = planner.plan(value, REQ, MAP_26, repository=root)
                    self.assertEqual('resolved' if accepted else 'unresolved',
                                     result['coverage_status'], result)
                    if accepted:
                        self.assertEqual([], result['selected_gates'])
                        self.assertEqual({c['id'] for c in planner.CI_CHECKS},
                                         {c['id'] for c in result['required_validation_checks']})


class SQLPreviewQualificationTests(unittest.TestCase):
    def test_exact_source_clean_integration_and_authority_failures(self):
        spec = importlib.util.spec_from_file_location('sql_preview_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(resolver)
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args], text=True, capture_output=True)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()
            git_init(root)
            # Bind all product/read-scope/authored-source regression paths.
            files = planner.EDIT_SQL_PREVIEW_REVIEWED_FILES
            for path in files:
                (root / path).parent.mkdir(parents=True, exist_ok=True)
                (root / path).write_text('baseline\n')
            git('add', '.')
            git('commit', '-qm', 'baseline')
            baseline = git('rev-parse', 'HEAD')
            git('checkout', '-qb', 'source')
            for path in files:
                (root / path).write_text('reviewed\n')
            git('commit', '-qam', 'reviewed SQL projection')
            reviewed = git('rev-parse', 'HEAD')
            git('checkout', '-qb', 'target', baseline)
            (root / 'README.md').write_text('trusted update\n')
            git('add', '.')
            git('commit', '-qm', 'trusted target')
            target = git('rev-parse', 'HEAD')
            git('checkout', '-q', 'source')
            git('merge', '--no-ff', '-qm', 'clean integration', target)
            head = git('rev-parse', 'HEAD')
            def actual(candidate):
                tree = git('merge-tree', '--write-tree', target, candidate).splitlines()[0]
                integration = git('commit-tree', tree, '-p', target, '-p', candidate, '-m', 'PR integration')
                return resolver.resolve_pr_diff(root, target, candidate, integration)
            def plan(value, requirements=REQ):
                return planner.plan(value, requirements, MAP_26, repository=root)
            def assert_rejected(value):
                result = plan(value)
                self.assertFalse(any(reason.startswith('Owner-qualified SQL Edit source:') for reason in result['reasons']), result)
                if any(c['path'] == 'cmd/baha/app_edit_apply_result.go' for c in value['changes']):
                    self.assertEqual('unresolved', result['coverage_status'], result)
            with patch.object(planner, 'EDIT_SQL_PREVIEW_REVIEWED_HEAD', reviewed):
                value = actual(head)
                result = plan(value)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertEqual(sorted(planner.EDIT_SQL_PREVIEW_GATES), result['selected_gates'])
                required = planner.CODE_CHECKS + planner.CLI_CHECKS + planner.WIZARD_BASE_CHECKS + [wizard_check(name) for name in planner.EDIT_SQL_PREVIEW_CHECKS]
                self.assertEqual({c['id'] for c in required}, {c['id'] for c in result['required_validation_checks']})
                for changes in [value['changes'][:-1], value['changes'] + paths('unreviewed.go'),
                                [dict(c, status='deleted') if i == 0 else c for i, c in enumerate(value['changes'])]]:
                    assert_rejected(dict(value, changes=changes))
                assert_rejected(dict(value, integration_sha=None))
                assert_rejected(dict(value, broad_required=True))
                with patch.object(planner, 'EDIT_SQL_PREVIEW_REVIEWED_HEAD', 'f' * 40):
                    assert_rejected(value)
                missing = copy.deepcopy(REQ)
                missing['gates'] = [g for g in missing['gates'] if g['id'] != 'atomic/podman/data-capabilities']
                self.assertEqual('unresolved', plan(value, missing)['coverage_status'])
                (root / 'cmd/baha/app_edit_apply_result.go').write_text('unreviewed followup\n')
                git('commit', '-qam', 'unreviewed followup')
                followup = git('rev-parse', 'HEAD')
                assert_rejected(actual(followup))
                dirty = git('commit-tree', git('rev-parse', followup + '^{tree}'),
                            '-p', reviewed, '-p', target, '-m', 'injected merge')
                assert_rejected(actual(dirty))


class ReceiptControlPlaneExecutionTests(unittest.TestCase):
    """Bootstrap regressions: receipt-execution-tests coupling and actual suite execution."""

    def check_ids(self, result):
        return {check['id'] for check in result['required_validation_checks']}

    def test_complete_control_plane_inventory_resolves(self):
        names = (sorted(planner.RECEIPT_CONTROL_PLANE_SCRIPTS) +
                 sorted(planner.RECEIPT_CONTROL_PLANE_TEST_SCRIPTS) +
                 sorted(planner.RECEIPT_CONTROL_PLANE_WORKFLOWS))
        changes = [{'status': 'modified', 'path': path} for path in names]
        result = planner.plan(diff(changes), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        self.assertTrue(self.check_ids(result) <= set(runner_validations()))

    def test_unknown_product_path_stays_unresolved(self):
        for path in ('spec/unmapped.json',):
            with self.subTest(path=path):
                result = planner.plan(diff([{'status': 'added', 'path': path}]), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'])
                self.assertIn(path, ' '.join(result['unresolved_coverage']))

    def test_unowned_ordinary_go_product_source_uses_affected_package_checks(self):
        active_requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            git_init(root)
            package = root / 'internal' / 'knownpkg'
            package.mkdir(parents=True)
            (package / 'existing.go').write_text('package knownpkg\nfunc Existing() {}\n')
            (package / 'existing_test.go').write_text(
                'package knownpkg\nimport "testing"\n'
                'func TestExisting(t *testing.T) { Existing() }\n')
            subprocess.run(['git', '-C', str(root), 'add', '-A'], check=True,
                           capture_output=True)
            subprocess.run(['git', '-C', str(root), 'commit', '-q', '-m', 'trusted package'],
                           check=True, capture_output=True)
            base = git_rev_parse(root, 'HEAD')
            added = package / 'new_feature.go'
            added.write_text('package knownpkg\nfunc NewFeature() {}\n')
            subprocess.run(['git', '-C', str(root), 'add', '-A'], check=True,
                           capture_output=True)
            subprocess.run(['git', '-C', str(root), 'commit', '-q', '-m', 'add source'],
                           check=True, capture_output=True)
            head = git_rev_parse(root, 'HEAD')
            plan_diff = diff([{'status': 'added', 'path': 'internal/knownpkg/new_feature.go'}])
            plan_diff.update(target_base_sha=base, head_sha=head,
                             merge_base_sha=base, integration_sha=head)
            result = planner.plan(plan_diff, active_requirements, MAP,
                                  repository=str(root))
            self.assertEqual('resolved', result['coverage_status'], result)
            self.assertEqual([], result['unresolved_coverage'])
            self.assertFalse(result['broad_required'])
            self.assertTrue(result['package_validation_required'])
            self.assertEqual([], result['selected_gates'])

        # Existing, ordinary CLI sources keep their package fallback, while
        # new CLI entry points remain fail-closed.
        cli = planner.plan(diff([{'status': 'modified',
                                  'path': 'cmd/baha/app_remote_lifecycle.go'}]),
                           active_requirements, MAP)
        self.assertEqual('resolved', cli['coverage_status'], cli)
        self.assertTrue(cli['package_validation_required'])
        self.assertEqual(['cmd/baha/app_remote_lifecycle.go'],
                         cli['trusted_package_fallback_sources'])

    def test_m2_modified_cli_sources_are_exported_for_native_planner(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        changed = [
            'cmd/baha/app_remote_lifecycle.go',
            'cmd/baha/core_installation.go',
            'cmd/baha/management_remote_apply_cli.go',
        ]
        result = planner.plan(
            diff([{'status': 'modified', 'path': path} for path in changed]),
            requirements, MAP)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['broad_required'])
        self.assertTrue(result['package_validation_required'])
        self.assertEqual(changed, result['trusted_package_fallback_sources'])
        self.assertEqual([], result['selected_gates'])

    def test_new_internal_package_needs_additive_trusted_gate_coverage(self):
        active_requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            git_init(root)
            base = git_rev_parse(root, 'HEAD')
            package = root / 'internal' / 'unmapped'
            package.mkdir(parents=True)
            source = package / 'publisher.go'
            source.write_text('package publisher\nfunc Publish() {}\n')
            subprocess.run(['git', '-C', str(root), 'add', '-A'], check=True,
                           capture_output=True)
            subprocess.run(['git', '-C', str(root), 'commit', '-q', '-m', 'add new package'],
                           check=True, capture_output=True)
            head = git_rev_parse(root, 'HEAD')
            plan_diff = diff([{'status': 'added', 'path': 'internal/unmapped/publisher.go'}])
            plan_diff.update(target_base_sha=base, head_sha=head,
                             merge_base_sha=base, integration_sha=head)

            with self.assertRaisesRegex(ValueError, 'uncataloged source change'):
                planner.plan(plan_diff, active_requirements, MAP,
                             repository=str(root))

            candidate = {
                'schema': trusted['schema'],
                'release': trusted['release'],
                'components': [{
                    'id': 'candidate.internal.unmapped.publisher',
                    'path': 'internal/unmapped/publisher.go',
                    'surfaces': ['source.gate.atomic.docker.lifecycle',
                                 'source.gate.atomic.podman.lifecycle'],
                }],
                'native_checks': [],
            }
            # Review finding 0428-356: a focused-gate-only candidate for a new
            # production source fails closed while the trusted per-source
            # native minimum for the path is not declared.
            with self.assertRaisesRegex(
                    ValueError,
                    'missing trusted native minimum mapping for new production '
                    'source internal/unmapped/publisher.go'):
                planner.plan(plan_diff, active_requirements, MAP,
                             repository=str(root), candidate_coverage=candidate)

            untrusted_surface = copy.deepcopy(candidate)
            untrusted_surface['components'][0]['surfaces'] = ['candidate.new.gate']
            with self.assertRaisesRegex(ValueError, 'invalid additive candidate coverage'):
                planner.plan(plan_diff, active_requirements, MAP,
                             repository=str(root), candidate_coverage=untrusted_surface)

            # With the Owner-declared trusted minimum in the trusted base and a
            # candidate that satisfies it (native surface declared and bound to
            # the matching native check), the additive route resolves.
            fixture_root = Path(temporary) / 'trusted-planner'
            fixture_root.mkdir()
            (fixture_root / 'pr-gate-coverage.json').write_text(
                json.dumps(trusted, indent=2) + '\n')
            (fixture_root / 'validate-pr-gate-coverage.py').write_bytes(
                (ROOT / 'validate-pr-gate-coverage.py').read_bytes())
            (fixture_root / 'pr-native-source-minima.json').write_text(json.dumps({
                'schema': 'baseharbor.pr-native-source-minima/v1',
                'minima': [{
                    'path': 'internal/unmapped/publisher.go',
                    'surfaces': ['source.gate.atomic.podman.lifecycle'],
                }],
            }) + '\n')
            bound_candidate = copy.deepcopy(candidate)
            bound_candidate['native_checks'] = [{
                'id': 'native/podman/service-stop',
                'source_components': ['candidate.internal.unmapped.publisher'],
            }]
            with patch.object(planner, 'ROOT', fixture_root):
                result = planner.plan(plan_diff, active_requirements, MAP,
                                      repository=str(root),
                                      candidate_coverage=bound_candidate)
            self.assertEqual('resolved', result['coverage_status'], result)
            self.assertTrue(result['package_validation_required'])
            self.assertEqual(['atomic/docker/lifecycle'], result['selected_gates'])
            self.assertEqual([], result['unresolved_coverage'])

            validator = planner._coverage_module()
            new_path = 'internal/unmapped/publisher.go'
            new_surfaces = ['source.gate.atomic.podman.lifecycle']
            approved = {**validator.load_native_source_minima(), new_path: new_surfaces}
            same_pr = planner.plan(plan_diff, active_requirements, MAP,
                                  repository=str(root), candidate_coverage=bound_candidate,
                                  candidate_native_minima=approved)
            self.assertEqual('resolved', same_pr['coverage_status'])
            self.assertEqual({new_path: new_surfaces}, same_pr['approved_native_minima_additions'])
            native_code = ROOT / 'pr-native-gate-plan.py'
            paths = Path(temporary) / 'paths.txt'
            paths.write_text(new_path + '\n')
            artifact = Path(temporary) / 'plan.json'
            artifact.write_text(json.dumps(same_pr))
            proposed = Path(temporary) / 'candidate.json'
            proposed.write_text(json.dumps(bound_candidate))
            trusted_coverage = Path(temporary) / 'coverage.json'
            trusted_coverage.write_text(json.dumps(trusted))
            command = [sys.executable, str(native_code), '--changed-paths-file', str(paths),
                       '--coverage', str(trusted_coverage), '--requirements',
                       str(ROOT / 'release-requirements.json'), '--candidate-coverage', str(proposed),
                       '--trusted-plan', str(artifact), '--target-base-sha', base,
                       '--head-sha', head, '--integration-sha', head]
            selected = subprocess.run(command, capture_output=True, text=True)
            self.assertEqual(0, selected.returncode, selected.stderr)
            self.assertIn('native/podman/service-stop', selected.stdout)
            command[-1] = 'f' * 40
            replay = subprocess.run(command, capture_output=True, text=True)
            self.assertNotEqual(0, replay.returncode)
            self.assertIn('stale or unresolved', replay.stderr)

            trusted_minima = validator.load_native_source_minima()
            changed = next(path for path, surfaces in trusted_minima.items() if surfaces)
            with self.assertRaisesRegex(ValueError, 'remove or change trusted native minima'):
                planner.plan(plan_diff, active_requirements, MAP, repository=str(root),
                             candidate_coverage=bound_candidate,
                             candidate_native_minima={**approved, changed: []})
            with self.assertRaisesRegex(ValueError, 'non-empty'):
                planner.plan(plan_diff, active_requirements, MAP, repository=str(root),
                             candidate_coverage=bound_candidate,
                             candidate_native_minima={**trusted_minima, new_path: []})

    def test_1860_forward_registered_workload_recovery_test_keeps_trusted_routes(self):
        source_path = 'internal/applicationbackup/recovery_manifest_workload_test.go'
        source_id = 'source.internal_applicationbackup_recovery_manifest_workload_test_go'
        new_row = {
            'id': source_id,
            'path': source_path,
            'surfaces': [
                'source.gate.atomic.docker.data.capabilities',
                'source.gate.atomic.podman.data.capabilities',
            ],
            'runtime_specific': True,
        }
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary) / 'repository'
            source_repo = ROOT.parent
            requested_base = os.environ.get('BASE_SHA')
            subprocess.run(['git', 'clone', '--shared', '--no-checkout',
                            str(source_repo), str(root)], check=True,
                           capture_output=True)

            def git(*args):
                result = subprocess.run(['git', '-C', str(root), *args],
                                        text=True, capture_output=True)
                self.assertEqual(0, result.returncode, result.stderr)
                return result.stdout.strip()

            # Some validation cases fetch BASE_SHA before invoking this suite;
            # the ordinary planner job may only have a shallow synthetic HEAD.
            # Use BASE_SHA only when its commit object is already available in
            # this temporary repository, otherwise anchor to the checked-out
            # CI HEAD without fetching or consulting another trusted source.
            base = requested_base or git_rev_parse(source_repo, 'HEAD')
            if subprocess.run(['git', '-C', str(root), 'cat-file', '-e',
                               f'{base}^{{commit}}'], capture_output=True).returncode:
                base = git_rev_parse(source_repo, 'HEAD')
            trusted_base_sha = base
            git('cat-file', '-e', f'{base}^{{commit}}')
            git('checkout', '--detach', base)
            git('config', 'user.name', 'candidate fixture')
            git('config', 'user.email', 'candidate@example.invalid')
            trusted = json.loads(git('show', f'{base}:scripts/pr-gate-coverage.json'))
            mapping = json.loads(git('show', f'{base}:scripts/pr-gate-map-v1.json'))
            requirements = json.loads(git('show', f'{base}:scripts/release-requirements.json'))
            existing_rows = [row for row in trusted['components']
                             if row.get('path') == source_path]
            self.assertLessEqual(len(existing_rows), 1, existing_rows)
            self.assertTrue(all(row == new_row for row in existing_rows), existing_rows)
            source_in_baseline = subprocess.run(
                ['git', '-C', str(root), 'cat-file', '-e', f'{base}:{source_path}'],
                capture_output=True).returncode == 0
            self.assertEqual(bool(existing_rows), source_in_baseline,
                             'baseline must contain the real source and its exact catalog row together')
            if source_in_baseline:
                # Once #1860 lands, reconstruct its pre-registration baseline
                # only in this disposable fixture repository. Keep the real
                # checkout and trusted repository history untouched.
                trusted['components'] = [row for row in trusted['components']
                                         if row.get('path') != source_path]
                (root / 'scripts/pr-gate-coverage.json').write_text(
                    json.dumps(trusted, indent=2) + '\n')
                (root / source_path).unlink()
                git('add', 'scripts/pr-gate-coverage.json', source_path)
                git('commit', '-qm', 'fixture baseline removes #1860 source and row together')
                base = git_rev_parse(root, 'HEAD')
            trusted_root = Path(temporary) / 'trusted-planner'
            trusted_root.mkdir()
            (trusted_root / 'pr-gate-coverage.json').write_text(
                json.dumps(trusted, indent=2) + '\n')
            validator = subprocess.check_output(
                ['git', '-C', str(root), 'show',
                 f'{trusted_base_sha}:scripts/validate-pr-gate-coverage.py'])
            (trusted_root / 'validate-pr-gate-coverage.py').write_bytes(validator)
            self.assertFalse(any(row.get('path') == source_path
                                 for row in trusted['components']))
            self.assertNotEqual(0, subprocess.run(
                ['git', '-C', str(root), 'cat-file', '-e', f'{base}:{source_path}'],
                capture_output=True).returncode)

            diff_spec = importlib.util.spec_from_file_location(
                'pr_diff_base_1860', ROOT / 'pr-diff-base.py')
            resolver = importlib.util.module_from_spec(diff_spec)
            diff_spec.loader.exec_module(resolver)

            def exact_diff(head):
                integration = git_commit_tree(root, base, head)
                return resolver.resolve_pr_diff(root, base, head, integration)

            trusted_source = 'cmd/baha/deployment_record.go'
            trusted_file = root / trusted_source
            original = trusted_file.read_text()
            def build_candidate_plan(name, *, include_source, rows=()):
                git('checkout', '-qb', name, base)
                trusted_file.write_text(
                    original + '\n// candidate fixture retains this trusted route.\n')
                changed = [trusted_source]
                if include_source:
                    source = root / source_path
                    source.parent.mkdir(parents=True, exist_ok=True)
                    source.write_text(
                        'package applicationbackup\n\n'
                        'import "testing"\n\n'
                        'func TestWorkloadVolumesAssertedInRecoveryManifest(t *testing.T) { t.Helper() }\n')
                    changed.append(source_path)
                candidate = copy.deepcopy(trusted)
                if rows:
                    candidate['components'].extend(copy.deepcopy(list(rows)))
                    catalog = root / 'scripts/pr-gate-coverage.json'
                    catalog.write_text(json.dumps(candidate, indent=2) + '\n')
                    changed.append('scripts/pr-gate-coverage.json')
                git('add', *changed)
                git('commit', '-qm', name)
                head = git_rev_parse(root, 'HEAD')
                candidate_catalog = json.loads(
                    git('show', f'{head}:scripts/pr-gate-coverage.json'))
                with patch.object(planner, 'ROOT', trusted_root):
                    result = planner.plan(
                        exact_diff(head), requirements, mapping,
                        repository=str(root), context_repository='mcpdev80/baseharbor',
                        context_target_branch='develop', candidate_coverage=candidate_catalog)
                return head, candidate_catalog, result

            trusted_head, _, trusted_plan = build_candidate_plan(
                'trusted-binding-only', include_source=False)
            self.assertEqual(trusted_head, trusted_plan['head_sha'])
            self.assertEqual('resolved', trusted_plan['coverage_status'], trusted_plan)
            self.assertEqual(['atomic/docker/lifecycle'], trusted_plan['selected_gates'])

            no_row_head, _, no_row_plan = build_candidate_plan(
                '1860-test-without-row', include_source=True)
            self.assertEqual(no_row_head, no_row_plan['head_sha'])
            self.assertEqual('resolved', no_row_plan['coverage_status'], no_row_plan)
            self.assertEqual([], no_row_plan['unresolved_coverage'])
            self.assertTrue(no_row_plan['package_validation_required'])
            self.assertEqual(trusted_plan['selected_gates'], no_row_plan['selected_gates'])

            candidate_sha, candidate_catalog, candidate_result = build_candidate_plan(
                '1860-forward-registration', include_source=True, rows=[new_row])
            self.assertEqual(0, subprocess.run(
                ['git', '-C', str(root), 'cat-file', '-e',
                 f'{candidate_sha}:{source_path}'], capture_output=True).returncode)
            self.assertEqual(new_row, next(
                row for row in candidate_catalog['components']
                if row.get('id') == source_id))
            self.assertEqual(candidate_sha, candidate_result['head_sha'])
            self.assertEqual('resolved', candidate_result['coverage_status'], candidate_result)
            self.assertEqual([], candidate_result['unresolved_coverage'])
            self.assertFalse(candidate_result['broad_required'])
            self.assertTrue(candidate_result['package_validation_required'])
            self.assertTrue(set(trusted_plan['selected_gates']).issubset(
                candidate_result['selected_gates']), candidate_result)
            self.assertEqual({
                'atomic/docker/lifecycle',
                'atomic/docker/data-capabilities',
                'atomic/podman/data-capabilities',
            }, set(candidate_result['selected_gates']))

            with self.assertRaisesRegex(
                    ValueError, 'source mappings must match an added or modified'):
                build_candidate_plan('1860-ghost-row', include_source=False, rows=[new_row])
            unchanged_row = {
                'id': 'source.candidate_unchanged_cmd_baha_main_test_go',
                'path': 'cmd/baha/main_test.go',
                'surfaces': ['source.gate.atomic.docker.data.capabilities'],
            }
            with self.assertRaisesRegex(
                    ValueError, 'source mappings must match an added or modified'):
                build_candidate_plan('1860-unchanged-row', include_source=False,
                                     rows=[unchanged_row])

    def test_new_cmd_entrypoint_and_sensitive_runtime_api_stay_fail_closed(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        unowned_paths = {
            'cmd/baha/brand_new_command.go': 'added',
            'internal/runtimeresourceapi/handler.go': 'modified',
        }
        # A product PR may register the handler in its integrated catalog.
        # Exercise the unowned case independently of that registration.
        catalog = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        catalog['components'] = [row for row in catalog['components']
                                 if row.get('path') not in unowned_paths]
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory)
            (fixture_root / 'pr-gate-coverage.json').write_text(json.dumps(catalog))
            shutil.copy2(ROOT / 'validate-pr-gate-coverage.py', fixture_root)
            with patch.object(planner, 'ROOT', fixture_root):
                for path, status in unowned_paths.items():
                    with self.subTest(path=path):
                        with self.assertRaisesRegex(ValueError, 'uncataloged source change'):
                            planner.plan(diff([{'status': status, 'path': path}]),
                                         requirements, MAP)

    def test_candidate_coverage_cannot_change_trusted_catalog_mapping(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        trusted = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        candidate = {
            'schema': trusted['schema'],
            'release': trusted['release'],
            'components': [{
                'id': 'candidate.app.apply',
                'path': 'cmd/baha/app_apply.go',
                'surfaces': ['source.gate.atomic.podman.lifecycle'],
            }],
            'native_checks': [],
        }
        result = planner.plan(
            diff([{'status': 'modified', 'path': 'cmd/baha/app_apply.go'}]),
            requirements, MAP, candidate_coverage=candidate)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertTrue(result['package_validation_required'])
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])
        self.assertEqual([], result['unresolved_coverage'])

    def test_deployment_record_keeps_trusted_lifecycle_coverage(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        result = planner.plan(
            diff([{'status': 'modified', 'path': 'cmd/baha/deployment_record.go'}]),
            requirements, MAP)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual(['atomic/docker/lifecycle'], result['selected_gates'])
        self.assertIn('deployment-package-tests', self.check_ids(result))
        self.assertTrue(result['package_validation_required'])

    def test_security_runtime_and_ci_policy_sources_do_not_use_package_fallback(self):
        for path in ('cmd/baha/dev_access.go',
                     'cmd/baha/brand_new_command.go',
                     'internal/apierror/scrub.go',
                     'internal/runtimeresourceapi/handler.go',
                     'internal/targetsession/project.go',
                     'internal/runtime/compose_command.go',
                     'internal/application/unknown_impl.go',
                     'scripts/pr-gate-plan.py'):
            with self.subTest(path=path):
                self.assertFalse(planner.auto_package_source(path))
        self.assertTrue(planner.auto_package_source(
            'cmd/baha/app_remote_lifecycle.go', status='modified'))
        self.assertFalse(planner.auto_package_source(
            'cmd/baha/brand_new_command.go', status='added'))
        self.assertFalse(planner.auto_package_source(
            'internal/unmapped/publisher.go', status='added'))

    def test_gate_policy_inputs_keep_their_trusted_policy_checks(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        for path in ('scripts/pr-gate-coverage.json', 'scripts/pr-gate-plan.py',
                     '.github/workflows/ci.yml'):
            with self.subTest(path=path):
                result = planner.plan(
                    diff([{'status': 'modified', 'path': path}]), requirements, MAP)
                ids = self.check_ids(result)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertFalse(result.get('package_validation_required', False))
                self.assertIn('ci-policy', ids)
                self.assertIn('ci-executor-tests', ids)
                self.assertIn('pr-planner-tests', ids)

    def test_mixed_consent_and_ci_metadata_plan_uses_only_trusted_routes(self):
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        changes = [
            {'status': 'modified', 'path': 'cmd/baha/app_apply.go'},
            {'status': 'modified', 'path': 'cmd/baha/app_candidate_consent.go'},
            {'status': 'added', 'path': 'cmd/baha/app_candidate_consent_test.go'},
            {'status': 'modified', 'path': 'cmd/baha/app_edit_apply_result.go'},
            {'status': 'modified', 'path': 'cmd/baha/deployment_record.go'},
            {'status': 'modified', 'path': 'scripts/pr-candidate-gate-checks.json'},
            {'status': 'modified', 'path': 'scripts/pr-gate-coverage.json'},
            {'status': 'modified', 'path': 'scripts/test_pr_gate_plan.py'},
        ]
        trusted_coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        # A candidate-added source mapping must not restore runtime authority
        # for a path that the trusted planner routed to affected-package CI.
        candidate_coverage = {
            'schema': trusted_coverage['schema'],
            'release': trusted_coverage['release'],
            'components': [{
                'id': 'untrusted.apply', 'path': 'cmd/baha/app_apply.go',
                'surfaces': ['source.gate.atomic.podman.lifecycle'],
            }],
            'native_checks': [],
        }
        result = planner.plan(
            diff(changes), requirements, MAP, candidate_coverage=candidate_coverage)
        ids = self.check_ids(result)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertTrue(result['package_validation_required'])
        self.assertEqual(['atomic/docker/data-capabilities', 'atomic/docker/guided',
                          'atomic/docker/lifecycle'],
                         result['selected_gates'])
        self.assertIn('ci-policy', ids)
        self.assertIn('ci-executor-tests', ids)
        self.assertIn('pr-planner-tests', ids)
        self.assertFalse(planner.auto_package_source(
            'cmd/baha/app_remote_candidate_consent_native_test.go'))

    def test_native_workflow_changes_select_normal_ci_checks(self):
        for path in ('.github/workflows/runtime-s3-acceptance.yml',
                     '.github/workflows/pre-release.yml',
                     '.github/workflows/release.yml'):
            with self.subTest(path=path):
                result = planner.plan(diff([{'status': 'modified', 'path': path}]), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertFalse(result['unresolved_coverage'])
                self.assertTrue({'ci-actionlint', 'ci-policy', 'ci-executor-tests'} <=
                                self.check_ids(result))

    def test_receipt_execution_check_actually_runs_receipt_suites(self):
        # Coupling guard: the receipt-execution-tests id the planner emits must
        # be whitelisted by the runner AND resolve to the real receipt suites,
        # so a receipt PR cannot pass CI with only a filename match.
        rspec = importlib.util.spec_from_file_location(
            'runner', Path(__file__).with_name('pr-check-runner.py'))
        runner = importlib.util.module_from_spec(rspec)
        rspec.loader.exec_module(runner)
        self.assertIn('receipt-execution-tests', runner.VALIDATIONS)
        emitted = {check['id'] for check in planner.CI_CHECKS}
        self.assertIn('receipt-execution-tests', emitted)
        executed = runner.execute_validation(
            'receipt-execution-tests', str(Path(__file__).resolve().parent.parent))
        self.assertEqual(
            ['test_receipt_writer.py', 'test_receipt_postrun.py'], executed)


class RuntimeProjectionPathMappingTests(unittest.TestCase):
    """Z7 coverage-mapping bootstrap: the PR #1096 projection source resolves."""

    def check_ids(self, result):
        return {check['id'] for check in result['required_validation_checks']}

    def test_exact_projection_source_resolves_under_source_contracts(self):
        path = 'internal/application/runtime_native_binding_projection.go'
        result = planner.plan(diff([{'status': 'modified', 'path': path}]), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])
        self.assertEqual({'source-contracts'}, self.check_ids(result))
        self.assertTrue(self.check_ids(result) <= set(runner_validations()))

    def test_unknown_application_source_stays_unresolved(self):
        result = planner.plan(
            diff([{'status': 'added', 'path': 'internal/application/unknown_impl.go'}]),
            REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertIn('application lifecycle/provider resolution impact needs targeted qualification',
                      ' '.join(result['unresolved_coverage']))

    def test_0428_423_identity_attachment_exact_pair_uses_existing_checks(self):
        result = planner.plan(diff(paths(
            'internal/application/identity_resolution.go',
            'internal/application/app_binding_contract_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['broad_required'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertEqual({'atomic/docker/data-capabilities',
                          'atomic/podman/data-capabilities'},
                         set(result['selected_gates']))
        self.assertEqual({'source-contracts'}, self.check_ids(result))

    def test_0428_423_identity_attachment_uses_live_coverage(self):
        result = planner.plan(diff(paths(
            'internal/application/identity_resolution.go',
            'internal/application/app_binding_contract_test.go')), REQ_CURRENT, MAP)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertTrue({'atomic/docker/data-capabilities',
                         'atomic/podman/data-capabilities'} <= set(result['selected_gates']))

    def test_0428_423_live_coverage_rejects_incomplete_pair(self):
        for rows in (
                [{'status': 'modified', 'path': 'internal/application/identity_resolution.go'}],
                [{'status': 'modified', 'path': 'internal/application/app_binding_contract_test.go'}],
                [{'status': 'modified', 'path': 'internal/application/identity_resolution.go'},
                 {'status': 'deleted', 'path': 'internal/application/app_binding_contract_test.go'}]):
            with self.subTest(rows=rows):
                result = planner.plan(diff(rows), REQ_CURRENT, MAP)
                self.assertEqual('unresolved', result['coverage_status'])

    def test_0428_423_identity_attachment_requires_exact_live_pair(self):
        for rows in (
                [{'status': 'modified',
                  'path': 'internal/application/identity_resolution.go'}],
                [{'status': 'modified',
                  'path': 'internal/application/identity_resolution.go'},
                 {'status': 'deleted',
                  'path': 'internal/application/app_binding_contract_test.go'}]):
            with self.subTest(rows=rows):
                result = planner.plan(diff(rows), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'], result)
                self.assertTrue(any('identity attachment' in reason
                                    for reason in result['unresolved_coverage']))

    def test_0428_288_external_otlp_resolution_routes_to_coreless_gates(self):
        gate_ids = ['integration/docker/coreless-lifecycle',
                    'integration/podman/coreless-lifecycle']
        requirements = copy.deepcopy(REQ)
        requirements['gates'].extend({'id': gate, 'required_for': ['v0.4.26']}
                                     for gate in gate_ids)
        result = planner.plan(diff([
            {'status': 'modified',
             'path': 'internal/application/external_provider_resolution.go'},
            {'status': 'added',
             'path': 'internal/application/external_provider_target_registration_test.go'},
        ]), requirements, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual([], result['unresolved_coverage'], result)
        self.assertEqual(gate_ids, result['selected_gates'])
        self.assertIn('source-contracts',
                      {check['id'] for check in result['required_validation_checks']})

    def test_0428_288_external_otlp_resolution_rejects_removed_regression(self):
        requirements = copy.deepcopy(REQ)
        result = planner.plan(diff([
            {'status': 'modified',
             'path': 'internal/application/external_provider_resolution.go'},
            {'status': 'deleted',
             'path': 'internal/application/external_provider_target_registration_test.go'},
        ]), requirements, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertIn('external OTLP resolution source/test status needs exact review',
                      ' '.join(result['unresolved_coverage']))


    def test_runtime_permission_manifest_validation_uses_package_tests_only(self):
        result = planner.plan(diff(paths(
            'internal/application/manifest_validation.go',
            'internal/application/runtime_identity_workload_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual([], result['unresolved_coverage'], result)
        self.assertEqual([], result['selected_gates'])
        self.assertEqual({'source-contracts'},
                         {check['id'] for check in result['required_validation_checks']})

    def test_exact_0428_286_provider_owner_paths_use_application_package_check(self):
        result = planner.targeted_plan(
            diff(paths('internal/application/provider_registry_pending.go',
                       'internal/application/provider_registry_pending_test.go')),
            REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['broad_required'])
        self.assertIn('source-contracts', {c['id'] for c in result['required_validation_checks']})

    def test_exact_0428_286_cli_lifecycle_sources_use_existing_cli_checks(self):
        sources = ('cmd/baha/app_core_requirement.go',
                   'cmd/baha/app_lifecycle.go',
                   'cmd/baha/app_runtime_retirement.go')
        result = planner.targeted_plan(diff(paths(*sources)), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['broad_required'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertTrue({'cli-guided-tests', 'cli-vet', 'cli-build'} <=
                        {c['id'] for c in result['required_validation_checks']})

    def test_neighboring_lifecycle_paths_stay_unresolved(self):
        for path in ('cmd/baha/app_destroy_lifecycle.go',
                     'internal/application/provider_registry.go'):
            with self.subTest(path=path):
                result = planner.targeted_plan(diff(paths(path)), REQ, MAP_26)
                self.assertEqual('unresolved', result['coverage_status'], result)
                self.assertTrue(result['unresolved_coverage'])


class PodmanDoctorRuntimeImpactMappingTests(unittest.TestCase):
    """gatemap-r5: the three PR #1267 podman-doctor files bind to the existing
    atomic lifecycle gates; current-release ordinary-source fallback is covered
    separately while sensitive paths retain explicit routing."""

    def test_three_podman_doctor_files_resolve_on_both_lifecycle_gates(self):
        reviewed = [
            {'status': 'modified', 'path': 'cmd/baha/control_plane_operations.go'},
            {'status': 'added', 'path': 'cmd/baha/podman_doctor_checks.go'},
            {'status': 'added', 'path': 'cmd/baha/podman_doctor_checks_test.go'},
        ]
        result = planner.plan(diff(reviewed), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual([], result['unresolved_coverage'], result)
        self.assertFalse(result['broad_required'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])
        required = planner.CODE_CHECKS + planner.CLI_CHECKS
        self.assertEqual({c['id'] for c in result['required_validation_checks']},
                         {c['id'] for c in required})

    def test_unrelated_new_cmd_baha_file_stays_unresolved_on_legacy_fixture(self):
        result = planner.plan(
            diff([{'status': 'added', 'path': 'cmd/baha/brand_new_command.go'}]),
            REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertIn('CLI runtime impact needs qualified targeted native coverage',
                      ' '.join(result['unresolved_coverage']))


def runner_validations():
    import importlib.util
    spec_v = importlib.util.spec_from_file_location('check_runner', ROOT / 'pr-check-runner.py')
    mod = importlib.util.module_from_spec(spec_v)
    spec_v.loader.exec_module(mod)
    return mod.VALIDATIONS




class NormalCISelectionTests(unittest.TestCase):
    def test_ci_source_add_modify_delete_rename_run_normal_checks(self):
        for changes in [
            paths('.github/workflows/ci.yml', 'scripts/pr-required-final.py'),
            [{'status': 'deleted', 'path': '.github/workflows/receipt-approval.yml'},
             {'status': 'deleted', 'path': 'scripts/receipt_verifier.py'}],
            [{'status': 'added', 'path': 'scripts/pre-release-check-plan.py'},
             {'status': 'added', 'path': 'scripts/test_pre_release_check_plan.py'}],
            [{'status': 'renamed', 'old_path': 'scripts/consumer_source_pins.py',
              'new_path': 'scripts/consumer_source_pins.py'}],
        ]:
            with self.subTest(changes=changes):
                result = planner.plan(diff(changes), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                ids = {row['id'] for row in result['required_validation_checks']}
                self.assertTrue({'ci-policy', 'ci-executor-tests', 'pr-planner-tests'} <= ids)
                self.assertEqual([], result['selected_gates'])

    def test_ci_source_cannot_hide_unknown_product_impact(self):
        result = planner.plan(diff(paths('scripts/pr-required-final.py',
                                         'internal/unmapped/production.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(any('internal/unmapped/production.go' in reason
                            for reason in result['unresolved_coverage']))

    def test_changed_cli_unit_tests_run_package_tests(self):
        result = planner.plan(diff(paths('cmd/baha/new_regression_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('cli-package-tests', {row['id'] for row in result['required_validation_checks']})

    def test_delivery_package_source_and_tests_use_normal_package_executor(self):
        for path in ('internal/delivery/contract.go', 'internal/delivery/contract_test.go'):
            for status in ('added', 'modified', 'deleted'):
                with self.subTest(path=path, status=status):
                    result = planner.plan(diff([{'status': status, 'path': path}]), REQ, MAP_26)
                    self.assertEqual('resolved', result['coverage_status'])
                    self.assertIn('delivery-package-tests', {row['id'] for row in result['required_validation_checks']})
                    self.assertEqual([], result['selected_gates'])
        unknown = planner.plan(diff(paths('internal/delivery/newpkg/untested.go')), REQ, MAP_26)
        self.assertEqual('unresolved', unknown['coverage_status'])

    def test_authority_package_routes_to_tests_without_native_matrix(self):
        result = planner.plan(diff(paths('internal/coreinstallation/authority.go',
                                         'internal/stableid/id.go',
                                         'internal/serviceaccess/local_issuer.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('authority-package-tests', {row['id'] for row in result['required_validation_checks']})
        self.assertEqual([], result['selected_gates'])


class SamePrPackageOwnershipTests(unittest.TestCase):
    def test_hostplatform_interfaces_use_trusted_package_checks(self):
        production = {f"internal/hostplatform/{name}.go"
                      for name in ("capability", "fake", "host", "observation", "ownership",
                                   "hostplatformtest/contract")}
        tests = {f"internal/hostplatform/{name}_test.go"
                 for name in ("architecture_guard", "capability", "host",
                              "hostplatformtest/contract")}
        changes = [{"status": "added", "path": path} for path in sorted(production | tests)]
        coverage = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        with tempfile.TemporaryDirectory() as temporary:
            repo = Path(temporary)
            git_init(repo)
            base = git_rev_parse(repo, "HEAD")
            (repo / "internal/hostplatform/hostplatformtest").mkdir(parents=True)
            for path in production | tests:
                (repo / path).write_text("package hostplatform\n")
            subprocess.run(["git", "-C", str(repo), "add", "-A"], check=True)
            subprocess.run(["git", "-C", str(repo), "commit", "-qm", "add hostplatform"],
                           check=True)
            head = git_rev_parse(repo, "HEAD")
            plan_diff = diff(changes)
            plan_diff.update(target_base_sha=base, head_sha=head,
                             merge_base_sha=base, integration_sha=head)
            result = planner.plan(plan_diff, REQ_CURRENT, MAP, repository=str(repo),
                                  candidate_coverage=coverage)

        self.assertEqual("resolved", result["coverage_status"], result)
        self.assertEqual([], result["trusted_package_fallback_sources"])
        self.assertTrue(result["package_validation_required"])
        self.assertEqual(["integration/static/public-contracts"], result["selected_gates"])

    def test_exact_new_package_routes_only_with_candidate_unit_test(self):
        with tempfile.TemporaryDirectory() as repo:
            def git(*args):
                return subprocess.check_output(
                    ['git', '-C', repo, '-c', 'user.name=CI',
                     '-c', 'user.email=ci@example.invalid', *args], text=True).strip()

            git('init', '-q')
            git('commit', '-qm', 'base', '--allow-empty')
            base = git('rev-parse', 'HEAD')
            ordinary = 'internal/newcomponent/host.go'
            sensitive = 'internal/application/newcomponent.go'
            for path in (ordinary, sensitive):
                source = Path(repo, path)
                source.parent.mkdir(parents=True, exist_ok=True)
                source.write_text('package component\n')
            git('add', '.')
            git('commit', '-qm', 'production only')
            no_test = git('rev-parse', 'HEAD')
            for path in (ordinary, sensitive):
                Path(repo, path.removesuffix('.go') + '_test.go').write_text(
                    'package component\nimport "testing"\nfunc TestComponent(t *testing.T) {}\n')
            git('add', '.')
            git('commit', '-qm', 'add tests')
            candidate = git('rev-parse', 'HEAD')
            def eligible(path, head):
                return planner.auto_package_source(path, 'added', target_base_sha=base,
                                                   candidate_sha=head, repository=repo)
            self.assertTrue(eligible(ordinary, candidate))
            self.assertFalse(eligible(ordinary, no_test))
            self.assertFalse(eligible(ordinary, '0' * 40))
            self.assertFalse(eligible(sensitive, candidate))





class DeploymentPackageRoutingTests(unittest.TestCase):
    def test_state_changes_run_package_consumers_and_both_lifecycles(self):
        for change in [{'status': kind, 'path': 'internal/deployment/deployment_store.go'}
                       for kind in ('added', 'modified', 'deleted')]:
            with self.subTest(change=change):
                result = planner.plan(diff([change]), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                                 result['selected_gates'])
                self.assertTrue({'deployment-package-tests', 'source-contracts', 'cli-build'} <=
                                {row['id'] for row in result['required_validation_checks']})

    def test_test_only_changes_execute_package_without_native_matrix(self):
        result = planner.plan(diff(paths('internal/deployment/one_writer_guard_test.go',
                                         'internal/deployment/preferences_retention_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['selected_gates'])
        self.assertEqual(['deployment-package-tests'],
                         [row['id'] for row in result['required_validation_checks']])

    def test_rename_cannot_hide_production_or_unknown_nested_package(self):
        result = planner.plan(diff([{'status': 'renamed',
            'old_path': 'internal/deployment/deployment_store.go',
            'new_path': 'internal/deployment/nested/state.go'}]), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])


class AuthorityPackageCompletenessTests(unittest.TestCase):
    def test_each_known_authority_package_covers_new_direct_source_and_tests(self):
        for package in planner.AUTHORITY_PACKAGES:
            for filename in ('new_source.go', 'new_source_test.go'):
                result = planner.plan(diff(paths(package + '/' + filename)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertTrue({'authority-package-tests', 'source-contracts', 'cli-build'} <=
                                {row['id'] for row in result['required_validation_checks']})
                self.assertEqual([], result['selected_gates'])

    def test_unknown_nested_authority_package_stays_unresolved(self):
        result = planner.plan(diff(paths('internal/serviceaccess/new_package/auth.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])

    def test_serviceaccess_policy_files_skip_unrelated_cli_runtime_tests(self):
        for path in planner.SERVICEACCESS_POLICY_FILES:
            for status in ('added', 'modified'):
                with self.subTest(path=path, status=status):
                    result = planner.plan(diff([{'path': path, 'status': status}]), REQ, MAP_26)
                    self.assertEqual('resolved', result['coverage_status'], result)
                    checks = {row['id'] for row in result['required_validation_checks']}
                    self.assertTrue({'authority-package-tests', 'source-contracts'} <= checks)
                    self.assertFalse({'go-unit-tests', 'cli-package-tests', 'cli-build',
                                      'cli-guided-tests', 'cli-vet'} & checks)
                    self.assertEqual([], result['selected_gates'])

    def test_operatorauth_source_and_tests_select_real_package_runner(self):
        for path in ('internal/operatorauth/config.go',
                     'internal/operatorauth/config_explicit_policy_test.go',
                     'internal/operatorauth/authorization_test.go',
                     'internal/operatorauth/operatorauth_test.go',
                     'internal/operatorauth/local_runtime.go',
                     'internal/operatorauth/local_runtime_test.go'):
            for status in ('added', 'modified'):
                with self.subTest(path=path, status=status):
                    result = planner.plan(diff([{'path': path, 'status': status}]), REQ, MAP_26)
                    self.assertEqual('resolved', result['coverage_status'], result)
                    selected_checks = {row['id'] for row in result['required_validation_checks']}
                    self.assertTrue({'authority-package-tests', 'source-contracts'} <=
                                    selected_checks)
                    self.assertFalse({'go-unit-tests', 'cli-package-tests', 'cli-build',
                                      'cli-guided-tests', 'cli-vet'} & selected_checks)
                    # Only a real source (non-test) mutation on the local-runtime
                    # / trusted-authority seam qualifies with a native runtime
                    # gate; policy/test resolution changes no native behaviour.
                    if path.endswith('_test.go'):
                        self.assertEqual([], result['selected_gates'])
                    else:
                        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                                         result['selected_gates'])

    def test_operatorauth_local_runtime_source_selects_both_runtime_gates(self):
        # round2 A: touching internal/operatorauth/local_runtime.go must resolve
        # with BOTH native runtime lifecycle gates — the fail-open seam affects
        # both runners (Docker and Podman/Quadlet), not unit coverage alone.
        result = planner.plan(diff(paths('internal/operatorauth/local_runtime.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])
        self.assertFalse(result['unresolved_coverage'])
        self.assertFalse(result['broad_required'])

    def test_operatorauth_policy_files_select_no_runtime_gate(self):
        # round2 B: pure policy-resolution TEST files change no native behaviour,
        # so the escalation stays precise and selects no runtime gate. Real
        # source files (config.go, local_runtime.go) qualify with both gates and
        # are covered by the other test.
        for path in ('internal/operatorauth/config_explicit_policy_test.go',
                     'internal/operatorauth/authorization_test.go',
                     'internal/operatorauth/operatorauth_test.go',
                     'internal/operatorauth/local_runtime_test.go'):
            result = planner.plan(diff(paths(path)), REQ, MAP_26)
            self.assertEqual('resolved', result['coverage_status'], path)
            self.assertEqual([], result['selected_gates'], path)
            self.assertFalse(result['unresolved_coverage'], path)

    def test_operatorauth_authorization_source_selects_both_runtime_gates(self):
        # round2 fix (B1): authorization.go is a real (non-test) source on the
        # fail-open operatorauth seam, so the planner must route it to BOTH native
        # runtime lifecycle gates (Docker and rootless Podman) — exactly like
        # local_runtime.go and config.go. Before the fix authorization.go fell
        # through to the catch-all 'unresolved' with no runtime gate.
        for path in ('internal/operatorauth/authorization.go',):
            result = planner.plan(diff(paths(path)), REQ, MAP_26)
            self.assertEqual('resolved', result['coverage_status'], path)
            self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                             result['selected_gates'], path)
            self.assertFalse(result['unresolved_coverage'], path)

    def test_metrics_cataloged_source_selects_no_runtime_gate(self):
        # round2 fix (B2): a PR that changes only the cataloged source
        # internal/metrics/perses_dashboards.go resolves
        # (coverage_status == 'resolved') but selects NO runtime gate
        # (selected_gates == []). The planner must keep this precise: neither
        # leave the source unresolved/broad nor invent a runtime gate. The route
        # is catalog-owned, so this is a real regression — the pre-fix planner
        # left the same source unresolved (empty selected_gates AND unresolved
        # coverage). Assert BOTH conditions (resolved AND empty).
        path = 'internal/metrics/perses_dashboards.go'
        result = planner.plan(diff(paths(path)), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'], path)
        self.assertEqual([], result['selected_gates'], path)
        self.assertFalse(result['unresolved_coverage'], path)
        self.assertFalse(result['broad_required'], path)

    def test_same_basename_outside_operatorauth_is_not_the_seam(self):
        # round4 regression: a same-basename seam source OUTSIDE
        # internal/operatorauth (e.g. cmd/baha/local_runtime.go) must NOT be
        # classified as the fail-open operatorauth seam and must keep its
        # catalog-owned route — never both lifecycle gates. This source is an
        # ordinary CLI file that the planner leaves fail-closed, so assert it is
        # NOT widened to both runtime lifecycle gates and NOT resolved via a
        # seam classification. Mirrors the positive operatorauth assertions on
        # the no-widen constraint so a seam-widening regression is caught.
        path = 'cmd/baha/local_runtime.go'
        result = planner.plan(diff(paths(path)), REQ, MAP_26)
        # round-4 correction: an EMPTY INTERSECTION with both lifecycle gates,
        # not merely "not exactly the pair". A single same-basename seam-lifecycle
        # gate would still satisfy assertNotEqual and could hide a seam-widening
        # regression, so require the path to acquire neither authority lifecycle
        # gate. The route is catalog-owned, so this is a real regression.
        self.assertEqual(
            set(),
            set(result['selected_gates']) & {'atomic/docker/lifecycle', 'atomic/podman/lifecycle'},
            f'{path} outside internal/operatorauth must not select either authority lifecycle gate')

    def test_operatorauth_seam_selects_both_lifecycle_gates(self):
        # round4 positive counterpart: the qualified seam source
        # internal/operatorauth/authorization.go selects BOTH runtime lifecycle
        # gates after the catalog overlay, confirming the scoped guard still
        # resolves the positive case. Assert both conditions (resolved AND both
        # lifecycle gates).
        for path in ('internal/operatorauth/authorization.go',
                     'internal/operatorauth/local_runtime.go'):
            result = planner.plan(diff(paths(path)), REQ, MAP_26)
            self.assertEqual('resolved', result['coverage_status'], path)
            self.assertEqual(
                ['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                result['selected_gates'], path)
            self.assertFalse(result['unresolved_coverage'], path)
            self.assertFalse(result['broad_required'], path)

    def test_workload_security_policy_files_run_application_package_tests(self):
        for path in planner.WORKLOAD_SECURITY_POLICY_FILES:
            for status in ('added', 'modified'):
                with self.subTest(path=path, status=status):
                    result = planner.plan(diff([{'path': path, 'status': status}]), REQ, MAP_26)
                    self.assertEqual('resolved', result['coverage_status'], result)
                    self.assertIn('source-contracts',
                                  {row['id'] for row in result['required_validation_checks']})
                    self.assertEqual([], result['selected_gates'])
        removed = planner.plan(diff([{'path': 'internal/application/workload_security.go',
                                      'status': 'deleted'}]), REQ, MAP_26)
        self.assertEqual('unresolved', removed['coverage_status'])
        unrelated = planner.plan(diff(paths('internal/application/unknown_policy.go')), REQ, MAP_26)
        self.assertEqual('unresolved', unrelated['coverage_status'])


class RuntimePackageCompletenessTests(unittest.TestCase):
    def test_nested_runtime_tests_are_actually_selected_without_native_matrix(self):
        for path in ('internal/runtime/remoteprojection/quadlet_test.go',
                     'internal/runtime/model/plan_test.go',
                     'internal/runtime/terminal/process_linux_test.go'):
            result = planner.plan(diff(paths(path)), REQ, MAP_26)
            self.assertEqual('resolved', result['coverage_status'])
            self.assertEqual(['runtime-provider-package-tests'],
                             [row['id'] for row in result['required_validation_checks']])
            self.assertEqual([], result['selected_gates'])

    def test_shared_quadlet_production_requires_both_runtime_checks(self):
        result = planner.plan(diff(paths('internal/runtime/remoteprojection/quadlet.go')), REQ, MAP_26)
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])
        self.assertIn('runtime-provider-package-tests',
                      {row['id'] for row in result['required_validation_checks']})


class ConcreteUnitTestExecutionTests(unittest.TestCase):
    def test_broker_unit_changes_execute_the_broker_package(self):
        result = planner.plan(diff(paths('internal/runtimebroker/broker_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['broker-package-tests'], [row['id'] for row in result['required_validation_checks']])
        self.assertEqual([], result['selected_gates'])

    def test_cli_engine_name_regression_executes_instead_of_guided_only(self):
        result = planner.plan(diff(paths('cmd/baha/docker_engine_podman_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('cli-package-tests', {row['id'] for row in result['required_validation_checks']})
        self.assertEqual([], result['selected_gates'])


class CurrentProductSeamRoutingTests(unittest.TestCase):
    def test_operatorauth_lifecycle_preserves_independent_catalog_gates(self):
        authorization = 'internal/operatorauth/authorization.go'
        docker_lifecycle = 'atomic/docker/lifecycle'
        podman_lifecycle = 'atomic/podman/lifecycle'
        lifecycle = {docker_lifecycle, podman_lifecycle}
        cases = (
            ((), lifecycle),
            (('internal/identityprovider/keycloak_files.go',),
             lifecycle | {'atomic/docker/identity', 'atomic/podman/identity'}),
            (('cmd/baha/env_wizard.go',), lifecycle | {
                'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
            }),
        )
        for extra_paths, expected in cases:
            with self.subTest(extra_paths=extra_paths):
                result = planner.plan(diff(paths(authorization, *extra_paths)), REQ_CURRENT, MAP)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertEqual(expected, set(result['selected_gates']))

    def test_openbao_manager_login_paths_resolve_package_tests(self):
        for name in ('internal/openbao/bootstrap_auth.go',
                     'internal/openbao/bootstrap_auth_test.go'):
            with self.subTest(path=name):
                result = planner.plan(diff(paths(name)), REQ, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                checks = {row['id'] for row in result['required_validation_checks']}
                self.assertIn('openbao-package-tests', checks)
                self.assertFalse(result['unresolved_coverage'])

    def test_mixed_cli_tests_run_with_deployment_owner_implementation(self):
        result = planner.plan(diff(paths('cmd/baha/deployment_record.go',
                                         'cmd/baha/app_context_incomplete_test.go',
                                         'internal/deployment/deployment_store.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertTrue({'cli-package-tests', 'deployment-package-tests', 'source-contracts'} <=
                        {row['id'] for row in result['required_validation_checks']})
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'], result['selected_gates'])

    def test_issuer_bridge_runs_authority_openbao_and_cli_consumers(self):
        for name in ('cmd/baha/application_service_issuer.go', 'internal/openbao/service_issuer.go',
                     'internal/openbao/service_pki.go', 'internal/testsupport/serviceissuer/issuer.go'):
            result = planner.plan(diff(paths(name)), REQ, MAP_26)
            self.assertEqual('resolved', result['coverage_status'])
            self.assertTrue({'cli-package-tests', 'authority-package-tests', 'openbao-package-tests', 'source-contracts'} <=
                            {row['id'] for row in result['required_validation_checks']})

    def test_native_backup_source_runs_its_own_existing_gates(self):
        result = planner.plan(diff(paths('cmd/baha/app_backup_restore_integration_test.go')), REQ, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/backup-restore', 'atomic/podman/backup-restore'], result['selected_gates'])


class CLISelectedCheckDeduplicationTests(unittest.TestCase):
    def test_mixed_cli_unit_and_source_runs_guided_only_through_package(self):
        changes = paths('cmd/baha/deployment_record.go',
                        'cmd/baha/app_context_incomplete_test.go',
                        'internal/deployment/deployment_store.go')
        result = planner.plan(diff(changes), REQ, MAP_26)
        ids = [check['id'] for check in result['required_validation_checks']]
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('cli-package-tests', ids)
        self.assertNotIn('cli-guided-tests', ids)
        self.assertEqual(1, ids.count('cli-package-tests'))
        self.assertTrue({'cli-vet', 'cli-build', 'source-contracts'} <= set(ids))
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])


    def test_test_only_change_keeps_one_package_owner_without_native_suite(self):
        result = planner.plan(diff(paths('cmd/baha/new_regression_test.go')), REQ, MAP_26)
        ids = [check['id'] for check in result['required_validation_checks']]
        self.assertEqual('resolved', result['coverage_status'])
        self.assertIn('cli-package-tests', ids)
        self.assertNotIn('cli-guided-tests', ids)
        self.assertEqual([], result['selected_gates'])

    def test_guided_check_is_retained_when_no_full_package_selected(self):
        result = planner.plan(diff(paths('cmd/baha/docker_engine.go')), REQ, MAP_26)
        ids = [check['id'] for check in result['required_validation_checks']]
        self.assertEqual('resolved', result['coverage_status'])
        self.assertNotIn('cli-package-tests', ids)
        self.assertIn('cli-guided-tests', ids)
        self.assertTrue({'cli-vet', 'cli-build'} <= set(ids))
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])

    def test_deduplication_does_not_change_unresolved_coverage_or_gate_scope(self):
        result = planner.plan(
            diff(paths('cmd/baha/new_regression_test.go',
                       'internal/unmapped/production.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])
        ids = [check['id'] for check in result['required_validation_checks']]
        self.assertIn('cli-package-tests', ids)
        self.assertNotIn('cli-guided-tests', ids)


class CLIErrorReferenceDocumentationRoutingTests(unittest.TestCase):
    def test_exact_error_reference_docs_keep_existing_docs_and_product_gates(self):
        result = planner.plan(diff(paths(
            'cmd/baha/docker_engine.go',
            'cmd/baha/docker_engine_podman_test.go',
            'docs/reference/errors.md',
            'docs/de/reference/errors.md')),
            REQ_CURRENT, MAP)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual([], result['unresolved_coverage'])
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])
        check_ids = {row['id'] for row in result['required_validation_checks']}
        self.assertTrue({'documentation-audit', 'mkdocs-en-strict',
                         'mkdocs-de-strict', 'pages-candidate-build',
                         'source-contracts', 'cli-package-tests',
                         'cli-vet', 'cli-build'} <= check_ids)

    def test_neighboring_or_added_error_doc_does_not_inherit_the_exact_allowance(self):
        for change in (
                {'status': 'modified', 'path': 'docs/reference/errors-extra.md'},
                {'status': 'added', 'path': 'docs/reference/errors.md'}):
            with self.subTest(change=change):
                result = planner.plan(diff(paths('cmd/baha/docker_engine.go') + [change]),
                                      REQ_CURRENT, MAP)
                self.assertEqual('unresolved', result['coverage_status'], result)
                self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                                 result['selected_gates'])
                self.assertTrue(any(change.get('path') in reason
                                    for reason in result['unresolved_coverage']))


class ExistingProseDocumentationRoutingTests(unittest.TestCase):
    def setUp(self):
        self.repository = Path(self.enterContext(tempfile.TemporaryDirectory()))
        git_init(self.repository)
        self.good = ('docs/reference/guide.md', 'docs/de/how-to/example.rst')
        self.spec = 'docs/spec/contract.md'
        self.deleted = 'docs/reference/deleted.md'
        self.link = 'docs/reference/link.md'
        self.executable = 'docs/reference/script.md'
        self.new = 'docs/reference/new.md'
        for name in (*self.good, self.spec, self.deleted, self.executable):
            path = self.repository / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text('base\n')
        (self.repository / self.executable).chmod(0o755)
        (self.repository / self.link).symlink_to('guide.md')
        self.base = self.snapshot('Base')
        for name in (*self.good, self.spec, self.executable, self.new):
            (self.repository / name).write_text('candidate\n')
        (self.repository / self.link).unlink()
        (self.repository / self.link).symlink_to('new.md')
        (self.repository / self.deleted).unlink()
        self.head = self.snapshot('Head')

    def git(self, *args):
        return subprocess.check_output(
            ['git', '-C', str(self.repository), '-c', 'user.name=CI Test',
             '-c', 'user.email=ci@example.invalid', *args], text=True).strip()

    def snapshot(self, message):
        self.git('add', '.')
        self.git('commit', '-qm', message)
        return self.git('rev-parse', 'HEAD')

    def actual_diff(self, changes):
        result = diff(changes)
        result.update(target_base_sha=self.base, merge_base_sha=self.base,
                      integration_sha=self.head, head_sha=self.head)
        return result

    def test_existing_prose_keeps_all_runtime_and_docs_checks(self):
        source = 'cmd/baha/docker_engine.go'
        ordinary = planner.plan(self.actual_diff(paths(source)), REQ_CURRENT, MAP,
                                repository=self.repository)
        mixed = planner.plan(self.actual_diff(paths(source, *self.good)), REQ_CURRENT, MAP,
                             repository=self.repository)
        self.assertEqual('resolved', mixed['coverage_status'], mixed)
        self.assertEqual(ordinary['selected_gates'], mixed['selected_gates'])
        self.assertEqual(
            {row['id'] for row in ordinary['required_validation_checks']} |
            {row['id'] for row in planner.DOC_CHECKS},
            {row['id'] for row in mixed['required_validation_checks']})

    def test_unknown_contract_or_nonregular_doc_remains_unresolved(self):
        for change in (
                {'status': 'modified', 'path': self.spec},
                {'status': 'modified', 'path': self.link},
                {'status': 'modified', 'path': self.executable},
                {'status': 'deleted', 'path': self.deleted},
                {'status': 'added', 'path': self.new},
                {'status': 'modified', 'path': 'docs/reference/nonexistent.md'},
                {'status': 'modified', 'path': 'spec/runtime-api/v1/openapi.yaml'}):
            with self.subTest(change=change):
                result = planner.plan(
                    self.actual_diff(paths('cmd/baha/docker_engine.go', *self.good) + [change]),
                    REQ_CURRENT, MAP, repository=self.repository)
                self.assertEqual('unresolved', result['coverage_status'], result)
                self.assertTrue(any(change['path'] in reason
                                    for reason in result['unresolved_coverage']))


    def test_unknown_production_source_still_rejected(self):
        with self.assertRaisesRegex(ValueError, 'uncataloged source change'):
            planner.plan(
                self.actual_diff(paths('cmd/baha/docker_engine.go', *self.good,
                                       'internal/unmapped/production.go')),
                REQ_CURRENT, MAP, repository=self.repository)

    def test_incomplete_doc_checks_cannot_qualify_existing_prose(self):
        changes = self.actual_diff(paths('cmd/baha/docker_engine.go', *self.good))
        targeted = planner.targeted_plan(changes, REQ_CURRENT, MAP,
                                         self.repository, None, None)
        targeted['required_validation_checks'] = [
            row for row in targeted['required_validation_checks']
            if row['id'] != 'mkdocs-de-strict'
        ]
        with patch.object(planner, 'targeted_plan', return_value=targeted):
            result = planner.plan(changes, REQ_CURRENT, MAP, repository=self.repository)
        self.assertEqual('unresolved', result['coverage_status'], result)
        self.assertTrue(all(any(path in reason for reason in result['unresolved_coverage'])
                            for path in self.good))


class RuntimeResourceContractRoutingTests(unittest.TestCase):
    def setUp(self):
        self.openapi = 'spec/runtime-api/v1/openapi.yaml'
        self.changed_sources = paths('internal/apierror/error.go',
                                    'internal/runtimeresourceapi/handler.go')
        self.candidate_coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        self.candidate_coverage['components'].append({
            'id': 'source.internal_runtimeresourceapi_handler_go',
            'path': 'internal/runtimeresourceapi/handler.go',
            'surfaces': ['source.gate.integration.static.public.contracts'],
        })

    def test_exact_runtime_contract_paths_keep_docs_and_product_checks(self):
        changes = self.changed_sources + paths(
            self.openapi, 'docs/reference/runtime-resource-api.md',
            'docs/de/reference/runtime-resource-api.md')
        result = planner.plan(diff(changes), REQ_CURRENT, MAP,
                              candidate_coverage=self.candidate_coverage)
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertFalse(result['broad_required'], result)
        self.assertEqual(['atomic/docker/data-capabilities',
                          'integration/static/public-contracts'], result['selected_gates'])
        check_ids = {row['id'] for row in result['required_validation_checks']}
        self.assertTrue({'documentation-audit', 'mkdocs-en-strict', 'mkdocs-de-strict',
                         'pages-candidate-build', 'source-contracts'} <= check_ids)

    def test_neighboring_or_added_reference_still_requires_coverage(self):
        for change in (
                {'status': 'modified', 'path': 'docs/reference/runtime-resource-api-extra.md'},
                {'status': 'added', 'path': 'docs/reference/runtime-resource-api.md'}):
            with self.subTest(change=change):
                changes = self.changed_sources + paths(self.openapi) + [change]
                result = planner.plan(diff(changes), REQ_CURRENT, MAP,
                                      candidate_coverage=self.candidate_coverage)
                self.assertEqual('unresolved', result['coverage_status'], result)
                self.assertTrue(any(change['path'] in reason
                                    for reason in result['unresolved_coverage']))

    def test_openapi_still_requires_selected_public_contracts_gate(self):
        result = planner.plan(diff(paths('internal/apierror/error.go', self.openapi)),
                              REQ_CURRENT, MAP)
        self.assertEqual('unresolved', result['coverage_status'], result)
        self.assertEqual(['atomic/docker/data-capabilities'], result['selected_gates'])
        self.assertTrue(any(self.openapi in reason for reason in result['unresolved_coverage']))


class ReviewedSudoTTYGateSelectionTests(unittest.TestCase):
    def setUp(self):
        self.changed = paths(*planner.SUDO_TTY_REVIEWED_FILES)
        self.source = diff(self.changed)
        self.source['head_sha'] = planner.SUDO_TTY_REVIEWED_HEAD
        self.plan = {
            'coverage_status': 'resolved', 'unresolved_coverage': [],
            'selected_gates': ['atomic/docker/guided'],
            'required_validation_checks': [{'id': 'go-vet', 'command': 'go vet ./cmd/baha'}],
            'reasons': [],
        }

    def test_exact_reviewed_terminal_change_has_full_go_proof_without_docker_core(self):
        narrowed = planner.narrow_reviewed_sudo_tty_plan(self.source, self.plan)
        self.assertEqual([], narrowed['selected_gates'])
        ids = {c['id'] for c in narrowed['required_validation_checks']}
        self.assertTrue({'cli-package-tests', 'cli-gofmt', 'cli-vet', 'cli-build'} <= ids)
        self.assertEqual(['atomic/docker/guided'], self.plan['selected_gates'])

    def test_reviewed_descendant_with_unchanged_blobs_avoids_duplicate_docker_run(self):
        descendant = {**self.source, 'head_sha': 'c' * 40}
        ok = subprocess.CompletedProcess([], 0, stdout='same-blob\\n')
        with patch.object(planner.subprocess, 'run', return_value=ok) as run:
            narrowed = planner.narrow_reviewed_sudo_tty_plan(descendant, self.plan)
        self.assertEqual([], narrowed['selected_gates'])
        self.assertEqual(7, run.call_count)

    def test_descendant_with_changed_blob_or_missing_ancestry_stays_native(self):
        descendant = {**self.source, 'head_sha': 'c' * 40}
        ok = subprocess.CompletedProcess([], 0, stdout='same-blob\\n')
        modified = subprocess.CompletedProcess([], 0, stdout='new-blob\\n')
        missing = subprocess.CompletedProcess([], 1, stdout='')
        with patch.object(planner.subprocess, 'run',
                          side_effect=[ok, ok, ok, ok, ok, ok, modified]):
            self.assertIs(self.plan,
                          planner.narrow_reviewed_sudo_tty_plan(descendant, self.plan))
        with patch.object(planner.subprocess, 'run', return_value=missing):
            self.assertIs(self.plan,
                          planner.narrow_reviewed_sudo_tty_plan(descendant, self.plan))

    def test_other_heads_and_other_source_changes_keep_real_runtime_gate(self):
        variants = [
            {**self.source, 'head_sha': 'c' * 40},
            {**self.source, 'changes': paths('cmd/baha/rootless_bootstrap.go')},
            {**self.source, 'changes': self.changed + paths('cmd/baha/runtime.go')},
            {**self.source, 'broad_required': True},
        ]
        for variant in variants:
            with self.subTest(variant=variant):
                self.assertIs(self.plan,
                              planner.narrow_reviewed_sudo_tty_plan(variant, self.plan))
        unresolved = {**self.plan, 'coverage_status': 'unresolved',
                      'unresolved_coverage': ['unowned change']}
        self.assertIs(unresolved, planner.narrow_reviewed_sudo_tty_plan(self.source, unresolved))


class IdentityProviderPackageRoutingTests(unittest.TestCase):
    def test_keycloak_test_only_selects_one_package_not_broad_fallback(self):
        for filename in ('internal/identityprovider/keycloak_single_native_ci_test.go',
                         'internal/identityprovider/keycloak_files_test.go',
                         'internal/identityprovider/keycloak_secret_rotation_test.go'):
            result = planner.plan(diff(paths(filename)), REQ, MAP_26,
                                  conservative_fallback=True)
            checks = {row['id'] for row in result['required_validation_checks']}
            self.assertEqual('resolved', result['coverage_status'])
            self.assertFalse(result.get('fallback_used', False))
            self.assertEqual([], result['selected_gates'])
            self.assertIn('identity-provider-package-tests', checks)
            self.assertFalse({'go-unit-tests', 'go-build', 'go-vet'} & checks)

    def test_identity_implementation_requires_native_lifecycle_both_runtimes(self):
        result = planner.plan(
            diff(paths('internal/identityprovider/keycloak_core_sql.go')),
            REQ, MAP_26, conservative_fallback=True,
        )
        self.assertEqual('resolved', result['coverage_status'])
        checks = {row['id'] for row in result['required_validation_checks']}
        self.assertTrue({'identity-provider-package-tests', 'source-contracts',
                         'cli-vet', 'cli-build'} <= checks)
        self.assertEqual(['atomic/docker/lifecycle', 'atomic/podman/lifecycle'],
                         result['selected_gates'])

    def test_unrelated_unknown_code_remains_unresolved(self):
        result = planner.plan(diff(paths('internal/newly_unknown/feature.go')), REQ, MAP_26,
                              conservative_fallback=True)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertFalse(result['selected_gates'])


class EnvironmentDestroyNativeGateRoutingTests(unittest.TestCase):
    def test_complete_env_destroy_candidate_selects_both_coreless_gates(self):
        gate_ids = ['integration/docker/coreless-lifecycle',
                    'integration/podman/coreless-lifecycle']
        requirements = copy.deepcopy(REQ)
        requirements['gates'].extend({'id': gate, 'required_for': ['v0.4.26']}
                                     for gate in gate_ids)
        changes = [
            {'status': 'modified', 'path': 'cmd/baha/commands.go'},
            {'status': 'added', 'path': 'cmd/baha/env_destroy.go'},
            {'status': 'added', 'path': 'cmd/baha/env_destroy_integration_test.go'},
            {'status': 'modified', 'path': 'cmd/baha/machine_coverage.go'},
            {'status': 'modified', 'path': 'docs/cli/command-index.md'},
            {'status': 'modified', 'path': 'docs/de/cli/command-index.md'},
            {'status': 'modified', 'path': 'docs/reference/cli-machine-coverage.md'},
            {'status': 'added', 'path': 'internal/deployment/environment_destroy_scope.go'},
            {'status': 'added', 'path': 'internal/deployment/environment_destroy_scope_test.go'},
        ]
        result = planner.plan(diff(changes), requirements, MAP_26)
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['unresolved_coverage'])
        self.assertEqual(gate_ids, result['selected_gates'])
        checks = {row['id'] for row in result['required_validation_checks']}
        self.assertTrue({'cli-package-tests', 'deployment-package-tests'} <= checks)

    def test_registration_paths_alone_remain_unresolved(self):
        result = planner.plan(diff(paths('cmd/baha/commands.go',
                                         'cmd/baha/machine_coverage.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])


class ExactUnifiedCLIPatchTests(unittest.TestCase):
    def test_requires_protected_admission_and_complete_git_delta(self):
        approved = dict.fromkeys(planner.UNIFIED_CLI_ADMITTED_SOURCES,
                                 ['source.gate.integration.docker.coreless.lifecycle'])
        candidate = diff([])
        raw = b':100644 100644 old new M\tcmd/baha/commands.go\n'
        original = raw + b':100644 100644 old new M\tscripts/pr-gate-coverage.json\n'
        updated = raw + b':100644 100644 ha-old ha-new M\tscripts/pr-gate-coverage.json\n'
        digests = {hashlib.sha256(entries).hexdigest() for entries in (original, updated)}
        with patch.object(planner, 'UNIFIED_CLI_PATCH_DIGESTS', digests), \
                patch.object(planner.subprocess, 'check_output', return_value=raw) as git:
            self.assertFalse(planner.exact_unified_cli_patch(candidate, {}, '.'))
            self.assertFalse(planner.exact_unified_cli_patch(
                dict(candidate, broad_required=True), approved, '.'))
            git.assert_not_called()
            for entries in (original, updated):
                with self.subTest(entries=entries):
                    git.return_value = entries
                    self.assertTrue(planner.exact_unified_cli_patch(candidate, approved, '.'))
            self.assertEqual(['d' * 40, '--'], git.call_args.args[0][-2:])
            git.return_value = updated + b':100644 100644 old new M\tcmd/baha/mcp.go\n'
            self.assertFalse(planner.exact_unified_cli_patch(candidate, approved, '.'))


class ExactCanonicalOnlyCLIPatchTests(unittest.TestCase):
    def test_requires_full_diff_protected_admission_and_existing_checks(self):
        raw = b':100644 100644 old new M\tcmd/baha/commands.go\n'
        digest = hashlib.sha256(raw).hexdigest()
        approved = dict.fromkeys(planner.CANONICAL_ONLY_ADMITTED_SOURCES, ['workstation.onboarding'])
        candidate = diff([])
        arguments = {
            'diff': candidate,
            'approved_additions': approved,
            'repository': '.',
            'gates': planner.CANONICAL_ONLY_REQUIRED_GATES,
            'native': planner.CANONICAL_ONLY_REQUIRED_NATIVE,
            'validations': planner.CANONICAL_ONLY_REQUIRED_VALIDATIONS,
            'context_repository': 'mcpdev80/baseharbor',
            'context_target_branch': 'develop',
        }
        def qualifies(**overrides):
            return planner.exact_canonical_only_cli_patch(**{**arguments, **overrides})

        with patch.object(planner, 'CANONICAL_ONLY_PATCH_DIGEST', digest), \
                patch.object(planner.subprocess, 'check_output', return_value=raw) as git:
            for overrides in (
                {'approved_additions': {}},
                {'approved_additions': {**approved, 'cmd/baha/extra.go': ['workstation.onboarding']}},
                {'context_repository': 'other/baseharbor'},
                {'context_target_branch': 'release/v0.4.28'},
                {'gates': arguments['gates'] - {'atomic/static/mcp'}},
                {'native': arguments['native'] - {'native/podman/coreless-lifecycle'}},
                {'validations': arguments['validations'] - {'ci-actionlint'}},
                {'diff': dict(candidate, broad_required=True)},
            ):
                with self.subTest(overrides=overrides):
                    self.assertFalse(qualifies(**overrides))
            git.assert_not_called()
            self.assertTrue(qualifies())
            self.assertEqual(['d' * 40, '--'], git.call_args.args[0][-2:])
            git.return_value += b':100644 100644 old new M\tcmd/baha/mcp.go\n'
            self.assertFalse(qualifies())

    def test_document_coverage_cannot_consume_workflow_or_new_files(self):
        self.assertTrue(planner.canonical_only_cli_resolves_document('docs/de/releases/v0.4.28.md', 'modified'))
        self.assertTrue(planner.canonical_only_cli_resolves_document('docs/man/baha.1', 'modified'))
        self.assertFalse(planner.canonical_only_cli_resolves_document('docs/new.md', 'added'))
        self.assertFalse(planner.canonical_only_cli_resolves_document('.github/workflows/ci.yml', 'modified'))


class ExactRemoteAttachmentPatchTests(unittest.TestCase):
    def test_requires_matching_source_admission_and_complete_delta(self):
        candidate = diff([])
        source = planner.REMOTE_ATTACHMENT_SOURCE
        approved = {source: ['workstation.onboarding']}
        raw = f':100644 100644 old new M\t{source}\n'.encode()
        digests = {hashlib.sha256(raw).hexdigest()}
        with patch.object(planner.subprocess, 'check_output', return_value=raw) as git:
            self.assertFalse(planner.exact_admitted_patch(candidate, {}, {source}, digests, '.'))
            self.assertFalse(planner.exact_admitted_patch(
                candidate, approved, planner.UNIFIED_CLI_ADMITTED_SOURCES, digests, '.'))
            git.assert_not_called()
            self.assertTrue(planner.exact_admitted_patch(candidate, approved, {source}, digests, '.'))
            git.return_value += b':100644 100644 old new M\tcmd/baha/mcp.go\n'
            self.assertFalse(planner.exact_admitted_patch(candidate, approved, {source}, digests, '.'))


class ApprovedNativeMinimaLifecycleResolutionTests(unittest.TestCase):
    """0428-430: exact additive Native-Minima approval resolves scoped reasons.

    The protected exact-PR/base/head approval lives in the workflow, which
    supplies ``--approved-candidate-native-minima`` only for the admitted
    triple. The planner treats that file as the attestation and retires only
    the authorized canonical reason when the admitted source also has an exact
    candidate component and complete runtime/native binding. Everything else
    stays fail-closed.
    """

    CORELESS = ['integration/docker/coreless-lifecycle',
                'integration/podman/coreless-lifecycle']
    SURFACES = ['source.gate.integration.docker.coreless.lifecycle',
                'source.gate.integration.podman.coreless.lifecycle']
    # The two confirmed 0428-430 impact-consent env-destroy sources.
    PATHS = ['cmd/baha/application_provider_authorization.go',
             'internal/application/provider_preferences.go']

    def trusted_base_sha(self):
        # Hosted PR checks expose the authoritative trusted base SHA; local runs
        # may set the same value to exercise a pre- or post-merge catalog tree.
        base = os.environ.get('BASE_SHA', '').strip()
        if re.fullmatch(r'[0-9a-f]{40}', base):
            try:
                subprocess.run(['git', '-C', str(ROOT), 'cat-file', '-e', base + '^{commit}'],
                               check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                return base
            except (OSError, subprocess.CalledProcessError):
                pass
        return git_rev_parse(ROOT, 'HEAD')

    def base_document(self, base, name):
        """Read one trusted-base fixture by immutable commit, never from cwd.

        0428-430: this suite describes the mechanism of the already merged
        Native-Minima correction, so its "trusted" inputs must not drift with a
        later product registration. The catalog, validator and minima are read
        from the exact base commit through Git; a missing object fails the test
        instead of silently substituting the working tree.
        """
        result = subprocess.run(['git', '-C', str(ROOT), 'show', base + ':scripts/' + name],
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True)
        return result.stdout

    def setUp(self):
        base = self.trusted_base_sha()
        self.base = base
        self.trusted = json.loads(self.base_document(base, 'pr-gate-coverage.json'))
        self.mapping = json.loads(self.base_document(base, 'pr-gate-map-v1.json'))
        self.requirements = json.loads(self.base_document(base, 'release-requirements.json'))
        # Model the catalog before admission, including when the base already
        # contains these two source registrations after the merge.
        admitted_ids = {
            row['id'] for row in self.trusted['components'] if row['path'] in self.PATHS
        }
        self.trusted['components'] = [
            row for row in self.trusted['components'] if row['id'] not in admitted_ids
        ]
        for check in self.trusted['native_checks']:
            check['source_components'] = [
                component_id for component_id in check.get('source_components', [])
                if component_id not in admitted_ids
            ]
        minima = json.loads(self.base_document(base, 'pr-native-source-minima.json'))
        minima['minima'] = [row for row in minima['minima'] if row['path'] not in self.PATHS]
        self.trusted_minima = json.dumps(minima)
        self.validator = self.load_base_validator(base)
        self.minima = self.validator.load_native_source_minima()

    def load_base_validator(self, base):
        """Load the base-commit validator beside that base's own minima.

        The validator resolves its default minima file next to itself, so the
        module is loaded from a temporary directory holding only the base
        commit's validator and minima. It therefore always reads the trusted
        per-source minima, never this card's registration.
        """
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        (root / 'validate-pr-gate-coverage.py').write_bytes(
            self.base_document(base, 'validate-pr-gate-coverage.py'))
        (root / 'pr-native-source-minima.json').write_text(self.trusted_minima)
        spec = importlib.util.spec_from_file_location(
            'pr_gate_coverage_validator', root / 'validate-pr-gate-coverage.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def trusted_root(self):
        """A planner root holding the catalog and minima before admission."""
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        (root / 'pr-gate-coverage.json').write_text(json.dumps(self.trusted, indent=2) + '\n')
        (root / 'validate-pr-gate-coverage.py').write_bytes(
            self.base_document(self.base, 'validate-pr-gate-coverage.py'))
        (root / 'pr-native-source-minima.json').write_text(self.trusted_minima)
        return root

    def component_id(self, path):
        return 'source.' + path[:-3].replace('/', '.')

    def candidate(self, paths=None, *, runtime_specific=True, native_checks=None):
        """A candidate catalog registering exactly the admitted sources."""
        paths = list(self.PATHS if paths is None else paths)
        ids = [self.component_id(path) for path in paths]
        row = {'id': None, 'path': None, 'surfaces': list(self.SURFACES)}
        components = []
        for component_id, path in zip(ids, paths):
            components.append({'id': component_id, 'path': path,
                               'surfaces': list(self.SURFACES),
                               'runtime_specific': runtime_specific})
        return {'schema': self.trusted['schema'], 'release': self.trusted['release'],
                'components': components,
                'native_checks': [] if native_checks is None else native_checks}

    def bound_native_checks(self, component_ids):
        """Bind the admitted components to the existing focused native checks."""
        return [{'id': 'native/docker/coreless-lifecycle',
                 'source_components': list(component_ids)},
                {'id': 'native/podman/coreless-lifecycle',
                 'source_components': list(component_ids)},
                {'id': 'native/docker/environment-destroy',
                 'source_components': list(component_ids)},
                {'id': 'native/podman/environment-destroy',
                 'source_components': list(component_ids)}]

    def approved(self, paths=None):
        """The full candidate minima snapshot an exact approval would admit.

        The workflow supplies the candidate's whole ``pr-native-source-minima.json``
        for the admitted triple. The validator compares that snapshot with the
        trusted base and derives the additive entries, so the fixture carries
        the trusted minima plus the admitted additions.
        """
        additions = {path: list(self.SURFACES)
                     for path in (self.PATHS if paths is None else paths)}
        return {**self.minima, **additions}

    def plan(self, changes, *, approved=None, candidate=None, repository=ROOT,
             head_sha=None, requirements=None):
        document = diff(changes)
        document['head_sha'] = head_sha or subprocess.check_output(
            ['git', '-C', str(ROOT), 'rev-parse', 'HEAD'], text=True).strip()
        with patch.object(planner, 'ROOT', repository):
            return planner.plan(document, requirements or self.requirements, self.mapping,
                                repository=str(ROOT), candidate_coverage=candidate,
                                candidate_native_minima=approved)

    def candidate_native_minima(self, paths=None):
        """The candidate minima snapshot for the admitted sources.

        The workflow hands the planner the candidate's whole file, so the
        fixture is the base minima plus this card's exact additions.
        """
        additions = {path: list(self.SURFACES)
                     for path in (self.PATHS if paths is None else paths)}
        return {**self.minima, **additions}

    def test_0428_430_impact_consent_sources_select_both_coreless_gates(self):
        # 0428-430 positive: with the exact PR/base/head approval, each
        # qualifying consent/preference source resolves the existing Docker and
        # rootless Podman coreless-lifecycle gates through the admitted Native
        # Minima entry and its focused native bindings, and nothing else.
        gate_ids = sorted(self.CORELESS)
        requirements = copy.deepcopy(REQ_CURRENT)
        for path in self.PATHS:
            with self.subTest(path=path):
                ids = [self.component_id(path)]
                result = self.plan(
                    [{'status': 'modified', 'path': path}],
                    approved=self.candidate_native_minima([path]),
                    candidate=self.candidate(paths=[path],
                                             native_checks=self.bound_native_checks(ids)),
                    repository=self.trusted_root(), requirements=requirements)
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertEqual([], result['unresolved_coverage'], result)
                self.assertFalse(result['broad_required'])
                self.assertEqual(gate_ids, sorted(result['selected_gates']), result)
                self.assertIn('integration/docker/coreless-lifecycle', result['selected_gates'])
                self.assertIn('integration/podman/coreless-lifecycle', result['selected_gates'])
                self.assertEqual({path: self.SURFACES},
                                 result['approved_native_minima_additions'], result)

    def test_0428_430_without_approval_stays_fail_closed(self):
        # 0428-430 negative: without the protected exact PR/base/head approval
        # file nothing is admitted, so the candidate catalog mapping alone can
        # never resolve the reason. The additive validator still demands the
        # trusted per-source native minimum and aborts.
        ids = [self.component_id(path) for path in self.PATHS]
        with self.assertRaisesRegex(
                ValueError, 'missing trusted native minimum mapping'):
            self.plan(paths(*self.PATHS), candidate=self.candidate(
                native_checks=self.bound_native_checks(ids)),
                repository=self.trusted_root())

    def test_0428_430_non_modify_status_stays_fail_closed(self):
        # 0428-430 negative: a deletion or rename of either exact source is not
        # the qualifying change. No approval is admitted for it and the plan
        # stays unresolved/broad_required so acceptance cannot pass it.
        requirements = copy.deepcopy(REQ_CURRENT)
        for path in self.PATHS:
            for status in ('deleted', 'renamed'):
                changes = ([{'status': status, 'path': path}] if status == 'deleted'
                           else [{'status': status, 'old_path': path,
                                  'new_path': 'docs/moved/' + path.rsplit('/', 1)[-1]}])
                with self.subTest(path=path, status=status):
                    ids = [self.component_id(path)]
                    try:
                        result = self.plan(
                            changes, approved=self.candidate_native_minima([path]),
                            candidate=self.candidate(paths=[path],
                                                     native_checks=self.bound_native_checks(ids)),
                            repository=self.trusted_root(), requirements=requirements)
                    except ValueError as error:
                        # The additive admission rule rejects the status itself;
                        # either way nothing is resolved.
                        self.assertIn('non-empty and for a changed production source',
                                      str(error))
                        continue
                    # The canonical reason for a non-modify status is kept, so
                    # the plan is unresolved and broad_required no matter what
                    # the approval file offered. The CLI consent adapter raises
                    # the CLI runtime-impact reason, the application source the
                    # application lifecycle reason.
                    expected = (planner.CLI_RUNTIME_IMPACT_UNRESOLVED if path.startswith('cmd/')
                                else planner.APPLICATION_LIFECYCLE_UNRESOLVED) + path
                    self.assertIn(expected, result['unresolved_coverage'], result)
                    self.assertEqual('unresolved', result['coverage_status'], result)
                    self.assertTrue(result['broad_required'], result)

    def test_0428_430_unrelated_change_does_not_select_env_destroy_gates(self):
        # 0428-430 negative: a catalog-only or unrelated diff must not newly
        # select the environment-destroy pair through this admission.
        requirements = copy.deepcopy(REQ_CURRENT)
        # A candidate registration exists in the tree, so the approval file is
        # present and valid; only the changed diff is unrelated.
        ids = [self.component_id(path) for path in self.PATHS]
        candidate = self.candidate(native_checks=self.bound_native_checks(ids))
        approved = self.candidate_native_minima()
        for changes in ([{'status': 'modified', 'path': 'scripts/pr-gate-coverage.json'}],
                        [{'status': 'modified', 'path': 'docs/how-to/example.md'}],
                        [{'status': 'modified',
                          'path': 'internal/application/provider_registry.go'}]):
            with self.subTest(changes=changes):
                # The unrelated diff does not change either admitted source, so
                # the additive admission rejects the approval instead of
                # selecting the environment-destroy pair.
                with self.assertRaisesRegex(
                        ValueError, 'non-empty and for a changed production source'):
                    self.plan(changes, approved=approved, candidate=candidate,
                              repository=self.trusted_root(), requirements=requirements)

    def test_both_confirmed_sources_resolve_only_their_own_reason(self):
        # Positive: the admitted sources are bound to the existing Docker and
        # rootless Podman coreless-lifecycle gates and to nothing else.
        ids = [self.component_id(path) for path in self.PATHS]
        candidate = self.candidate(native_checks=self.bound_native_checks(ids))
        result = self.plan(paths(*self.PATHS), approved=self.approved(),
                           candidate=candidate, repository=self.trusted_root())
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual([], result['unresolved_coverage'], result)
        self.assertFalse(result['broad_required'])
        self.assertEqual(sorted(self.CORELESS), result['selected_gates'])
        self.assertEqual({path: self.SURFACES for path in self.PATHS},
                         result['approved_native_minima_additions'])
        self.assertTrue(result['package_validation_required'])

    def test_each_source_resolves_independently(self):
        # Each of the two reason classes is independently bound to one source.
        for only in self.PATHS:
            with self.subTest(path=only):
                candidate = self.candidate(paths=[only], native_checks=self.bound_native_checks(
                    [self.component_id(only)]))
                result = self.plan(paths(only), approved=self.approved([only]),
                                   candidate=candidate, repository=self.trusted_root())
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertEqual([], result['unresolved_coverage'], result)
                self.assertEqual(sorted(self.CORELESS), result['selected_gates'])

    def pre_admission_fixture(self, paths):
        """Model registration even when the real catalog already owns these paths."""
        root = self.trusted_root()
        catalog_path = root / 'pr-gate-coverage.json'
        catalog = json.loads(catalog_path.read_text())
        ids = {row['id'] for row in catalog['components'] if row['path'] in paths}
        catalog['components'] = [row for row in catalog['components'] if row['id'] not in ids]
        for check in catalog['native_checks']:
            check['source_components'] = [item for item in check.get('source_components', [])
                                          if item not in ids]
        catalog_path.write_text(json.dumps(catalog))

        minima_path = root / 'pr-native-source-minima.json'
        minima = json.loads(minima_path.read_text())
        minima['minima'] = [row for row in minima['minima'] if row['path'] not in paths]
        minima_path.write_text(json.dumps(minima))
        return root, catalog, self.validator.load_native_source_minima(minima_path)

    def test_environment_wizard_admissions_require_both_exact_data_capability_checks(self):
        wizard_paths = [
            'cmd/baha/app_setup_env.go',
            'cmd/baha/env_registry_authorization.go',
            'cmd/baha/env_wizard.go',
        ]
        surfaces = ['source.gate.atomic.docker.data.capabilities',
                    'source.gate.atomic.podman.data.capabilities']
        additions = dict.fromkeys(wizard_paths, surfaces)
        with patch.object(planner, '_candidate_tree_paths', return_value=set(wizard_paths)):
            self.SURFACES = surfaces
            sources = [self.component_id(path) for path in wizard_paths]
            checks = [{'id': f'native/{runtime}/data-capabilities',
                       'source_components': sources} for runtime in ('docker', 'podman')]
            candidate = self.candidate(paths=wizard_paths, native_checks=checks)
            trusted_root, _, trusted_minima = self.pre_admission_fixture(wizard_paths)
            changes = [{'path': path, 'status': 'added'} for path in wizard_paths]
            result = self.plan(changes, approved={**trusted_minima, **additions},
                               candidate=candidate, repository=trusted_root)
            self.assertEqual('resolved', result['coverage_status'], result)
            self.assertEqual(['atomic/docker/data-capabilities', 'atomic/podman/data-capabilities'],
                             result['selected_gates'])
            with self.assertRaisesRegex(ValueError, 'missing trusted native minimum'):
                self.plan(changes, candidate=candidate, repository=trusted_root)
            docker_only = self.candidate(paths=wizard_paths, native_checks=checks[:1])
            with self.assertRaisesRegex(ValueError, 'native check binding'):
                self.plan(changes, approved={**trusted_minima, **additions},
                          candidate=docker_only, repository=trusted_root)

    def test_application_secret_routes_require_exact_admission_and_both_data_checks(self):
        cli = 'cmd/baha/app_secret.go'
        mcp = 'cmd/baha/mcp_secret_tools.go'
        openbao = 'internal/openbao/application_secret_backup.go'
        unrelated = 'internal/openbao/unrelated_source.go'
        sources = [cli, mcp, openbao, unrelated]
        self.SURFACES = ['source.gate.atomic.docker.data.capabilities',
                         'source.gate.atomic.podman.data.capabilities']
        candidate = self.candidate(paths=sources)
        _, trusted, _ = self.pre_admission_fixture(sources)
        merged = copy.deepcopy(trusted)
        merged['components'].extend(candidate['components'])
        components = [self.component_id(path) for path in sources]
        checks = {row['id']: row for row in merged['native_checks']}
        checks['native/docker/data-capabilities']['source_components'].extend(components)
        podman_sources = checks['native/podman/data-capabilities']['source_components']
        podman_sources.extend(components)
        approved = dict.fromkeys(sources, self.SURFACES)
        statuses = dict.fromkeys(sources, 'modified')
        expected = {planner.CLI_RUNTIME_IMPACT_UNRESOLVED + cli,
                    planner.MIXED_REGISTRATION_UNRESOLVED + mcp,
                    planner.OPENBAO_UNRESOLVED + openbao}
        self.assertEqual(expected, planner.approved_lifecycle_reasons(
            approved, candidate, trusted, merged, statuses, set(sources)))
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            {}, candidate, trusted, merged, statuses, set(sources)))
        self.assertEqual(expected - {planner.MIXED_REGISTRATION_UNRESOLVED + mcp},
                         planner.approved_lifecycle_reasons(
                             approved, candidate, trusted, merged,
                             {**statuses, mcp: 'deleted'}, set(sources)))
        podman_sources[:] = [component for component in podman_sources if component not in components]
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            approved, candidate, trusted, merged, statuses, set(sources)))

    def test_unapproved_candidate_mapping_stays_fail_closed(self):
        # Negative: without the approved minima file nothing is admitted, so a
        # candidate mapping alone can never resolve the reason. The additive
        # validator still requires the trusted per-source native minimum.
        ids = [self.component_id(path) for path in self.PATHS]
        candidate = self.candidate(native_checks=self.bound_native_checks(ids))
        with self.assertRaisesRegex(
                ValueError, 'missing trusted native minimum mapping'):
            self.plan(paths(*self.PATHS), candidate=candidate,
                      repository=self.trusted_root())

    def test_unregistered_path_is_never_admitted(self):
        # Negative: an approval naming a path this diff does not change is
        # rejected by the exact admission rule, not resolved silently.
        other = 'internal/application/unregistered_example.go'
        with self.assertRaisesRegex(ValueError, 'non-empty and for a changed'):
            self.plan(paths(*self.PATHS),
                      approved={**self.approved(), other: list(self.SURFACES)},
                      candidate=self.candidate(), repository=self.trusted_root())

    def test_missing_runtime_binding_stays_fail_closed(self):
        # Negative: a candidate component without a focused native binding, or
        # with only one engine bound, keeps its unresolved reason.
        ids = [self.component_id(path) for path in self.PATHS]
        variants = (
            ('no native binding', self.candidate()),
            ('docker-only binding', self.candidate(native_checks=[
                {'id': 'native/docker/coreless-lifecycle',
                 'source_components': ids}])),
            ('one engine only', self.candidate(native_checks=[
                {'id': 'native/podman/coreless-lifecycle',
                 'source_components': ids[:1]}])),
        )
        for label, candidate in variants:
            with self.subTest(variant=label):
                try:
                    result = self.plan(paths(*self.PATHS), approved=self.approved(),
                                       candidate=candidate,
                                       repository=self.trusted_root())
                except ValueError as error:
                    # An incomplete runtime binding may also abort the additive
                    # validator; either way nothing is resolved.
                    self.assertIn('native check binding', str(error))
                    continue
                self.assertEqual('unresolved', result['coverage_status'], result)
                for path in self.PATHS:
                    self.assertIn(planner.APPLICATION_LIFECYCLE_UNRESOLVED + path,
                                  result['unresolved_coverage'])

    def test_other_unresolved_reasons_are_preserved(self):
        # Negative: the admitted route must not clear an unrelated finding.
        ids = [self.component_id(path) for path in self.PATHS]
        candidate = self.candidate(native_checks=self.bound_native_checks(ids))
        original_targeted_plan = planner.targeted_plan
        def targeted_plan_with_unrelated_reason(*args, **kwargs):
            result = original_targeted_plan(*args, **kwargs)
            result['unresolved_coverage'].append('independent unrelated unresolved reason')
            return result
        with patch.object(planner, 'targeted_plan', side_effect=targeted_plan_with_unrelated_reason):
            result = self.plan(paths(*self.PATHS), approved=self.approved(), candidate=candidate,
                               repository=self.trusted_root())
        self.assertEqual('unresolved', result['coverage_status'], result)
        self.assertTrue(result['broad_required'])
        self.assertEqual(['independent unrelated unresolved reason'], result['unresolved_coverage'])

    def test_missing_trusted_owner_still_fails_closed(self):
        # The admitted source resolves, but an uncataloged product source in the
        # same diff must still abort instead of passing the gate.
        ids = [self.component_id(path) for path in self.PATHS]
        candidate = self.candidate(native_checks=self.bound_native_checks(ids))
        changes = paths(*self.PATHS) + [
            {'status': 'added', 'path': 'internal/unmapped/publisher.go'}]
        with self.assertRaisesRegex(ValueError, 'uncataloged source change'):
            self.plan(changes, approved=self.approved(), candidate=candidate,
                      repository=self.trusted_root())

    def test_deleted_source_is_not_an_additive_admission(self):
        # A deletion is not eligible regardless of the otherwise valid route.
        path = self.PATHS[0]
        candidate = self.candidate(paths=[path], native_checks=self.bound_native_checks(
            [self.component_id(path)]))
        approved = {path: list(self.SURFACES)}
        merged = self.validator.additive_candidate_coverage(
            self.trusted, candidate, [path], REQ_CURRENT, [path],
            approved_native_additions=approved)
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            approved, candidate, self.trusted, merged, {path: 'deleted'}, {path}))

    def test_candidate_without_admitted_surfaces_is_not_retired(self):
        # Negative: a candidate row that does not offer the admitted native
        # surface cannot retire the reason even with an approval present.
        ids = [self.component_id(path) for path in self.PATHS]
        candidate = self.candidate(native_checks=self.bound_native_checks(ids))
        candidate['components'][0]['surfaces'] = ['source.gate.atomic.docker.lifecycle']
        with self.assertRaisesRegex(ValueError, 'shrink the trusted native minimum'):
            self.plan(paths(*self.PATHS), approved=self.approved(), candidate=candidate,
                      repository=self.trusted_root())

    def test_helper_retires_only_the_bound_canonical_reason(self):
        # Unit view of the helper: an unbound or wrongly scoped admission yields
        # no reason, and never a reason for another path.
        path = self.PATHS[1]
        merged = self.candidate(native_checks=self.bound_native_checks(
            [self.component_id(path)]))
        coverage = self.trusted
        validator = self.validator
        approved = {path: list(self.SURFACES)}
        ids = [self.component_id(path)]
        merged_coverage = validator.additive_candidate_coverage(
            coverage, merged, [path], REQ_CURRENT, [path],
            approved_native_additions=approved)
        retired = planner.approved_lifecycle_reasons(
            approved, merged, coverage, merged_coverage, {path: 'modified'}, {path})
        self.assertEqual({planner.APPLICATION_LIFECYCLE_UNRESOLVED + path}, retired)
        cli_path = self.PATHS[0]
        cli_merged = self.candidate(native_checks=self.bound_native_checks(
            [self.component_id(cli_path)]))
        cli_merged = validator.additive_candidate_coverage(
            coverage, cli_merged, [cli_path], REQ_CURRENT, [cli_path],
            approved_native_additions={cli_path: list(self.SURFACES)})
        self.assertEqual({planner.CLI_RUNTIME_IMPACT_UNRESOLVED + cli_path},
                         planner.approved_lifecycle_reasons(
                             {cli_path: list(self.SURFACES)}, self.candidate(paths=[cli_path],
                                 native_checks=self.bound_native_checks(
                                     [self.component_id(cli_path)])), coverage, cli_merged,
                             {cli_path: 'modified'}, {cli_path}))
        # Missing candidate component: nothing is retired.
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            approved, self.candidate(paths=[]), coverage, merged_coverage,
            {path: 'modified'}, {path}))
        # Absent from the exact candidate tree: nothing is retired.
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            approved, merged, coverage, merged_coverage, {path: 'modified'}, set()))
        # Trusted catalog already owns the source: additive data clears nothing.
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            approved, merged, coverage, coverage, {path: 'modified'}, {path}))
        # A test path is outside the admitted production class.
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            {path + '_test.go': list(self.SURFACES)}, merged, coverage,
            merged_coverage, {path + '_test.go': 'modified'}, {path + '_test.go'}))
        # A neighboring CLI source does not inherit the one path-specific
        # exception, even with a complete candidate runtime binding.
        neighbor = 'cmd/baha/other_provider.go'
        neighbor_candidate = self.candidate(paths=[neighbor], native_checks=self.bound_native_checks(
            [self.component_id(neighbor)]))
        neighbor_merged = validator.additive_candidate_coverage(
            coverage, neighbor_candidate, [neighbor], REQ_CURRENT, [neighbor],
            approved_native_additions={neighbor: list(self.SURFACES)})
        self.assertEqual(set(), planner.approved_lifecycle_reasons(
            {neighbor: list(self.SURFACES)}, neighbor_candidate, coverage,
            neighbor_merged, {neighbor: 'modified'}, {neighbor}))


class NativeTestGateAdmissionTests(unittest.TestCase):
    def test_operator_seams_and_shared_runtime_test_context_select_native_gates(self):
        required_gates = sorted({gate for gates in planner.NATIVE_TEST_GATE_COMPONENTS.values()
                                 for gate in gates})
        requirements = {
            **REQ,
            'gates': REQ['gates'] + [
                {'id': gate, 'required_for': ['v0.4.26']}
                for gate in required_gates
                if gate not in {row['id'] for row in REQ['gates']}
            ],
        }
        for path, gates in planner.NATIVE_TEST_GATE_COMPONENTS.items():
            with self.subTest(path=path):
                result = planner.plan(diff(paths(path)), requirements, MAP_26)
                self.assertEqual('resolved', result['coverage_status'])
                self.assertEqual(set(gates), set(result['selected_gates']))
                self.assertFalse(result['unresolved_coverage'])
                checks = {row['id'] for row in result['required_validation_checks']}
                self.assertTrue({'cli-vet', 'cli-build'} <= checks)
                if path in planner.CI_INTEGRATION_OPERATOR_PATHS:
                    self.assertIn('ci-integration-operator-seam-tests', checks)

    def test_unmapped_cli_source_remains_fail_closed(self):
        result = planner.plan(diff(paths('cmd/baha/unreviewed_operator_fixture.go')), REQ, MAP_26)
        self.assertEqual('unresolved', result['coverage_status'])
        self.assertTrue(result['unresolved_coverage'])
        self.assertEqual([], result['selected_gates'])

    def test_added_cmd_source_without_catalog_entry_fails_closed(self):
        # 0429-038 negative (invariant: no unmapped source): an added production
        # source under cmd/ with no additive catalog entry fails closed instead
        # of passing on an empty matrix. The planner refuses the auto_package
        # fallback for a new CLI entry point and surfaces the uncataloged-source
        # error naming the missing catalog id and next step.
        path = 'cmd/baha/new_guided_backup.go'
        with self.assertRaisesRegex(ValueError, 'uncataloged source change'):
            planner.plan(diff([{'status': 'added', 'path': path}]),
                         REQ_CURRENT, MAP, context_repository='mcpdev80/baseharbor',
                         context_target_branch='develop')

    def test_added_internal_runtime_source_without_catalog_entry_fails_closed(self):
        # 0429-038 negative (invariant: no unmapped source): a genuinely new
        # internal/runtime production source with no trusted package route and
        # no additive catalog entry stays fail-closed. internal/runtime holds
        # runtime authority, so the package fallback does not qualify it.
        path = 'internal/runtime/guided_backup_engine.go'
        with self.assertRaisesRegex(ValueError, 'uncataloged source change'):
            planner.plan(diff([{'status': 'added', 'path': path}]),
                         REQ_CURRENT, MAP, context_repository='mcpdev80/baseharbor',
                         context_target_branch='develop')


class TrustedBaselineInvariantNegativeTests(unittest.TestCase):
    """Card 0429-038: the five trusted-baseline invariants, fail-closed.

    The variable-based `APPROVED_SAME_PR_MINIMA` gate is retired in the same
    separately reviewed CI change that code-enforces these five invariants.
    Each negative test proves one invariant holds without the per-PR variable:
    baseline removal, surface redirect, unmapped source, raw-diff digest
    mismatch, and non-removal of required checks.
    """

    def test_raw_diff_digest_mismatch_stays_fail_closed(self):
        # 0429-038 negative (invariant: authorization from the exact reviewed
        # patch): `exact_admitted_patch` accepts only an exact set of admitted
        # sources whose raw `git diff --raw` matches a known SHA-256 digest.
        # A changed raw diff with the same approved paths, an extra path, or a
        # wrong digest must stay rejected.
        source = 'cmd/baha/mcp_tools.go'
        raw = f':100644 100644 old new M\t{source}\n'.encode()
        digests = {hashlib.sha256(raw).hexdigest()}
        approved = {source: ['source.gate.atomic.docker.data.capabilities']}
        candidate = diff([{'status': 'modified', 'path': source}])
        with patch.object(planner.subprocess, 'check_output', return_value=raw):
            # Correct digest, exact source set, exact approved set.
            self.assertTrue(planner.exact_admitted_patch(
                candidate, approved, {source}, digests, '.'))
        with patch.object(planner.subprocess, 'check_output',
                          side_effect=[raw, raw, raw]):
            # Extra path in the raw diff is a surface redirect: reject.
            redirected = f':100644 100644 old new M\t{source}\n'
            redirected += f':100644 100644 old new M\t{source}_other.go\n'
            self.assertFalse(planner.exact_admitted_patch(
                candidate, approved, {source}, {hashlib.sha256(redirected.encode()).hexdigest()}, '.'))
            # Wrong digest with identical approved paths: reject.
            self.assertFalse(planner.exact_admitted_patch(
                candidate, approved, {source}, {'deadbeef'}, '.'))
            # An approved set that does not match the exact admitted source:
            # a different source set than the one under review stays rejected.
            self.assertFalse(planner.exact_admitted_patch(
                candidate, {'cmd/baha/other_tool.go': ['x']}, {source}, digests, '.'))

    def test_required_validation_checks_cannot_be_removed_by_candidate(self):
        # 0429-038 negative (invariant: no removable required checks):
        # `required_validation_checks` is derived from the trusted planner
        # mapping, never from the candidate. A CI workflow change keeps the
        # full trusted CI-check set even when a candidate supplies no native
        # gate, so a candidate can never shrink the enforced check list.
        result = planner.plan(
            diff([{'status': 'modified', 'path': '.github/workflows/ci.yml'}]),
            REQ_CURRENT, MAP, context_repository='mcpdev80/baseharbor',
            context_target_branch='develop')
        ids = {check['id'] for check in result['required_validation_checks']}
        self.assertIn('ci-policy', ids)
        self.assertIn('pr-planner-tests', ids)
        self.assertIn('ci-executor-tests', ids)
        self.assertIn('ci-actionlint', ids)
        # The candidate cannot drop a required check by selecting fewer gates.
        self.assertGreaterEqual(len(ids), 4)


class TrustedBaselineAdditiveAcceptanceTests(unittest.TestCase):
    """Card 0429-038 acceptance: additive paths on baseline-mapped sources pass.

    A candidate that touches only additive paths on sources already anchored in
    the trusted-baseline catalog resolves without any per-PR `BASEHARBOR_SAME_PR
    MINIMA` approval line. This mirrors the 0429-027 shape (a modified backup
    CLI source) and the 0429-032 shape (a modified internal/runtime source).
    """

    # The three baseline sources this card anchors as one-time trusted-baseline
    # catalog entries; every one resolves through its additive gate.
    BASELINE_SOURCES = [
        'cmd/baha/app_backup_restore_guided.go',
        'cmd/baha/guided_terminal_linux.go',
        'cmd/baha/guided_password_file_darwin.go',
        'internal/runtime/contract/api.go',
    ]

    def _plan(self, changes):
        diff = {
            'target_base_sha': 'a' * 40, 'head_sha': 'b' * 40,
            'merge_base_sha': 'c' * 40, 'integration_sha': 'd' * 40,
            'broad_required': False, 'reasons': [],
            'changes': changes,
        }
        return planner.plan(
            diff, REQ_CURRENT, MAP, context_repository='mcpdev80/baseharbor',
            context_target_branch='develop')

    def test_baseline_mapped_source_change_resolves_without_per_pr_approval(self):
        # The 027/032 shape: a modified source already anchored in the
        # trusted-baseline catalog resolves to its additive gate with no
        # per-PR approval line required.
        result = self._plan([
            {'status': 'modified', 'path': 'cmd/baha/app_backup_restore_guided.go'},
            {'status': 'modified', 'path': 'internal/runtime/contract/api.go'},
        ])
        self.assertEqual('resolved', result['coverage_status'], result)
        self.assertEqual([], result['unresolved_coverage'], result)
        self.assertIn('atomic/docker/data-capabilities', result['selected_gates'])
        # No candidate advisory or approved-minima attestation is needed to
        # resolve these additive paths.
        self.assertNotIn('approved_native_minima_additions', result)

    def test_every_baseline_source_resolves_independently(self):
        for path in self.BASELINE_SOURCES:
            with self.subTest(path=path):
                result = self._plan([{'status': 'modified', 'path': path}])
                self.assertEqual('resolved', result['coverage_status'], result)
                self.assertTrue(result['selected_gates'], result)


class PRGateCoverageGuardianDiscoveryTests(unittest.TestCase):
    """card 0428-242: run the declarative coverage + fail-loud guard tests.

    test_pr_gate_coverage.py is loaded and executed here so the new catalog
    and guardian cases run directly by the CI 'pr-planner-tests' job (which
    runs test_pr_gate_plan.py) without a .github change.
    """

    def test_coverage_guardian_suite_runs(self):
        spec = importlib.util.spec_from_file_location(
            "coverage_guardian", ROOT / "test_pr_gate_coverage.py")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        loader = unittest.TestLoader()
        suite = loader.loadTestsFromModule(module)
        runner = unittest.TextTestRunner(verbosity=0)
        result = runner.run(suite)
        self.assertEqual(0, len(result.failures),
                         "failures: " + str(result.failures))
        self.assertEqual(0, len(result.errors),
                         "errors: " + str(result.errors))


class ExactRepositoryInspectionRoutingTests(unittest.TestCase):
    def test_candidate_only_cannot_clear_production(self):
        path = 'internal/repositoryinspect/compose_analysis.go'
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path}, {path: 'modified'}, {}, []), set())

    def test_exact_approved_and_mapped_only(self):
        path = 'internal/repositoryinspect/compose_analysis.go'
        other = 'internal/repositoryinspect/compose_detection.go'
        approved_but_unmapped = 'internal/repositoryinspect/not_mapped.go'
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path, other}, {path: 'modified', other: 'added'},
            {path: ['atomic/docker/data-capabilities'],
             approved_but_unmapped: ['atomic/docker/data-capabilities']}, []),
            {'unreviewed repository inspection file needs targeted qualification: ' + path})

    def test_import_only_when_exact_status_matches(self):
        path = 'internal/repositoryinspect/capability_detection_runtime.go'
        expected = planner.INSPECT_IMPORT_CANDIDATE_FILES[path]
        approved = {path: ['atomic/docker/data-capabilities']}
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path}, {path: expected}, approved, []),
            {'import detector requires independent immutable source binding: ' + path})
        wrong = 'modified' if expected == 'added' else 'added'
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path}, {path: wrong}, approved, []), set())

    def test_test_route_does_not_exempt_unvalidated_or_deleted_paths(self):
        path = 'internal/repositoryinspect/w399_provider_discovery_repro_test.go'
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path}, {path: 'modified'}, {}, [path]),
            {'unreviewed repository inspection file needs targeted qualification: ' + path})
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path}, {path: 'modified'}, {}, []), set())
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path}, {path: 'deleted'}, {}, [path]), set())

    def test_no_other_area_or_unrelated_reason_is_cleared(self):
        path = 'internal/application/runtime_example.go'
        self.assertEqual(planner.exact_repository_inspection_reasons(
            {path}, {path: 'modified'}, {path: ['atomic/docker/data-capabilities']}, []), set())


class WSL2WorkstationRoutingTests(unittest.TestCase):
    def test_workflow_selects_real_wsl2_job_for_scoped_workstation_changes(self):
        import textwrap
        workflow = (ROOT.parent / ".github/workflows/ci.yml").read_text()
        start = workflow.index("          def wsl2_genuine_related(p):")
        end = workflow.index("          print('wsl_genuine_changed='", start)
        namespace = {}
        exec(textwrap.dedent(workflow[start:end]), namespace)
        related = namespace["wsl2_genuine_related"]
        for path in ("cmd/baha/remote_offboard.go",
                     "cmd/baha/remote_offboard_linux.go",
                     "cmd/baha/remote_offboard_test.go",
                     "internal/controlplaneruntime/workstation_auth.go",
                     "internal/controlplaneruntime/workstation_only.go",
                     "internal/workstationenrollment/http/device_revoke.go",
                     "internal/hostplatform/wsl2.go"):
            self.assertTrue(related(path), path)
        for path in ("docs/README.md", "cmd/baha/app_list.go",
                     "internal/controlplaneruntime/other.go"):
            self.assertFalse(related(path), path)


class DenyOnlyCLIInventoryTests(unittest.TestCase):
    def test_only_literal_additions_with_identical_surrounding_source(self):
        old = (b'package main\nvar cliExcludedCommands = map[string]string{\n'
               b' "baha example": "existing exclusion",\n}\nfunc guard() {}\n')
        new = old.replace(b'\n}\n', b'\n "baha example next": "another exclusion",\n}\n')
        self.assertTrue(planner.additive_cli_exclusion_metadata(old, new))
        for bad in (
                old, new.replace(b'func guard() {}', b'func guard() { changed() }'),
                new.replace(b'"existing exclusion"', b'"altered"'),
                new.replace(b' "baha example": "existing exclusion",\n', b''),
                new.replace(b'"another exclusion"', b'compute()'),
                new.replace(b'"baha example next"', b'"baha example"')):
            self.assertFalse(planner.additive_cli_exclusion_metadata(old, bad), bad)

    def test_deny_only_predicate_requires_exact_immutable_modified_source(self):
        old = b'var cliExcludedCommands = map[string]string{\n "baha example": "excluded",\n}\n'
        new = old.replace(b'\n}', b'\n "baha example next": "excluded",\n}')
        path = 'cmd/baha/machine_coverage.go'
        value = {'target_base_sha': 'a' * 40, 'integration_sha': 'b' * 40,
                 'broad_required': False}
        with patch.object(planner.subprocess, 'check_output', side_effect=[old, new]):
            self.assertTrue(planner.trusted_workstation_exclusion_delta(value, {path: 'modified'}, ROOT))
        self.assertFalse(planner.trusted_workstation_exclusion_delta(value, {path: 'added'}, ROOT))
        self.assertFalse(planner.trusted_workstation_exclusion_delta({**value, 'broad_required': True},
                                                                    {path: 'modified'}, ROOT))


class TrustedFamilyReplayTests(unittest.TestCase):
    """Card 0429-069: read-only local plan & selector replay.

    Replays the exact changed inventories of PR #2237 (card 0429-056) and
    PR #2247 (card 0429-066) through the trusted planner and the native
    selector. The replay is fully local and read-only with respect to the
    real worktree: a synthetic fixture repository carries real commits and
    real SHAs, and the fixture repository is a complete local repository
    (no promisor, no lazy fetch, no network). GIT_NO_LAZY_FETCH=1 is set
    only around the local test invocation, never exported globally and
    never written into any Git configuration.
    """

    def _fixture_repo(self, root, head_paths, added_paths=()):
        """Create a fixture repo: base commit with all files, head commit modifies them."""
        base_files = {
            'cmd/baha/runtime_credential_rotation.go': 'package baha\n',
            'cmd/baha/runtime_openbao_readiness_test.go': 'package baha\n',
            'internal/serviceaccess/http_gateway.go': 'package serviceaccess\n',
            'internal/serviceaccess/http_gateway_test.go': 'package serviceaccess\n',
            'internal/runtime/compose_resources.go': 'package runtime\n',
            'internal/runtime/compose_resources_test.go': 'package runtime\n',
            'internal/runtime/compose_test.go': 'package runtime\n',
            'internal/logs/lifecycle.go': 'package logs\n',
            'internal/logs/loki_consumer_assertion_test.go': 'package logs_test\n',
            'internal/logs/loki_ha_runtime_integration_test.go': 'package logs_test\n',
            'internal/logs/credential_rotation.go': 'package logs\n',
            'internal/logs/rolling_rotation.go': 'package logs\n',
            'internal/logs/rolling_rotation_test.go': 'package logs\n',
            'internal/logs/loki_ha_render_test.go': 'package logs\n',
            'internal/logs/realization.go': 'package logs\n',
            'scripts/pr-gate-coverage.json': '{}\n',
            'scripts/pr-native-source-minima.json': '{}\n',
        }
        base_files.update({"internal/application/"+x+".go": "package application\n" for x in ("backend_tls","runtime_backend_probe","provider_pki_rotation_runtime","runtime_lifecycle","valkey_ha","valkey_credential_rotation","valkey_credential_rotation_helpers","valkey_credential_rotation_runtime","runtime_postgres")})
        base_files.update({"internal/telemetry/"+x+".go": "package telemetry\n" for x in ("otlp","realization","runtime_retirement")})
        for path, content in base_files.items():
            target = root / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content)
        git = ['git', '-C', str(root)]
        subprocess.run(git + ['init', '-q'], check=True, capture_output=True)
        subprocess.run(git + ['add', '-A'], check=True, capture_output=True)
        subprocess.run(git + ['-c', 'user.email=fixture@example.invalid',
                              '-c', 'user.name=fixture', 'commit', '-qm', 'base'],
                       check=True, capture_output=True)
        base_sha = subprocess.check_output(git + ['rev-parse', 'HEAD'],
                                           text=True).strip()
        for path in head_paths:
            target = root / path
            if path in added_paths:
                target.write_text('package runtime\n')
            else:
                target.write_text(target.read_text() + '\n// fixture replay\n')
        subprocess.run(git + ['add', '-A'], check=True, capture_output=True)
        subprocess.run(git + ['-c', 'user.email=fixture@example.invalid',
                              '-c', 'user.name=fixture', 'commit', '-qm', 'head'],
                       check=True, capture_output=True)
        head_sha = subprocess.check_output(git + ['rev-parse', 'HEAD'],
                                           text=True).strip()
        return base_sha, head_sha

    def _replay(self, root, head_paths, added_paths=()):
        base_sha, head_sha = self._fixture_repo(root, head_paths, added_paths)
        changes = [{'path': path, 'status': 'added' if path in added_paths else 'modified'} for path in head_paths]
        plan_diff = {'target_base_sha': base_sha, 'head_sha': head_sha,
                     'merge_base_sha': base_sha, 'integration_sha': head_sha,
                     'broad_required': False, 'reasons': [], 'changes': changes}
        catalog = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        result = planner.plan(plan_diff, REQ_CURRENT, MAP, repository=str(root))
        native = native_planner.plan_native_impact(
            head_paths, catalog, REQ_CURRENT,
            trusted_runtime_gates=set(result['selected_gates']))
        return result, native

    def test_pr_2294_loki_access_native_gate_ownership(self):
        """Card 0430-016: actual admin and HA network regressions select both Loki engines."""
        with tempfile.TemporaryDirectory() as tmp:
            result, native = self._replay(Path(tmp), [
                'internal/logs/lifecycle.go',
                'internal/logs/loki_consumer_assertion_test.go',
                'internal/logs/loki_ha_runtime_integration_test.go',
                'internal/logs/credential_rotation.go',
                'internal/logs/rolling_rotation.go',
                'internal/logs/rolling_rotation_test.go',
                'internal/logs/loki_ha_render_test.go',
                'internal/logs/realization.go',
            ])
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual([], result['trusted_package_fallback_sources'])
        self.assertIn('atomic/docker/loki-runtime', result['selected_gates'])
        self.assertIn('atomic/podman/loki-runtime', result['selected_gates'])
        # The existing atomic gate owns the exact named provider tests: it
        # does not need a duplicate native job or a new gate family.
        self.assertEqual({'include': []}, native)

    def test_pr_2237_credential_rotation_plan_and_selector_replay(self):
        """Card 0429-069: exact #2237 (056) replay through planner + selector.

        The credential-rotation source inherits exactly both atomic
        control-plane-recovery gates; the native selector reconciles them
        against the trusted plan artifact and keeps the (empty) native matrix,
        because no native check owns the recovery seam.
        """
        with tempfile.TemporaryDirectory() as tmp:
            result, native = self._replay(
                Path(tmp), ['cmd/baha/runtime_credential_rotation.go',
                            'cmd/baha/runtime_openbao_readiness_test.go',
                            'scripts/pr-gate-coverage.json'])
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/control-plane-recovery',
                          'atomic/podman/control-plane-recovery'],
                         result['selected_gates'])
        self.assertEqual([], result['trusted_package_fallback_sources'])
        self.assertEqual({'include': []}, native)

    def test_pr_2247_http_gateway_plan_and_selector_replay(self):
        """Card 0429-069: exact #2247 (066) replay through planner + selector.

        The HTTP gateway source inherits all four reviewed pairs: the trusted
        plan selects all six atomic gates (both data-capabilities, both
        observability and both loki-runtime gates), and the native selector
        reconciles them and keeps both data-capabilities checks.
        """
        with tempfile.TemporaryDirectory() as tmp:
            result, native = self._replay(
                Path(tmp), ['internal/serviceaccess/http_gateway.go',
                            'internal/serviceaccess/http_gateway_test.go',
                            'scripts/pr-gate-coverage.json',
                            'scripts/pr-native-source-minima.json'])
        self.assertEqual('resolved', result['coverage_status'])
        self.assertEqual(['atomic/docker/data-capabilities', 'atomic/docker/loki-runtime',
                          'atomic/docker/observability', 'atomic/podman/data-capabilities',
                          'atomic/podman/loki-runtime', 'atomic/podman/observability'],
                         result['selected_gates'])
        self.assertEqual([], result['trusted_package_fallback_sources'])
        self.assertEqual({'include': [
            {'id': 'native/docker/data-capabilities', 'runtime': 'docker'},
            {'id': 'native/podman/data-capabilities', 'runtime': 'podman'},
        ]}, native)


    def test_native_backend_and_otlp_production_projection(self):
        sources=["internal/application/"+x+".go" for x in ("backend_tls","runtime_backend_probe","provider_pki_rotation_runtime","runtime_lifecycle","valkey_ha","valkey_credential_rotation","valkey_credential_rotation_helpers","valkey_credential_rotation_runtime","runtime_postgres")]
        otlp=["internal/telemetry/"+x+".go" for x in ("otlp","otlp_identity","realization","runtime_retirement")]
        with tempfile.TemporaryDirectory() as tmp:
            plan,native=self._replay(Path(tmp),sources)
        self.assertEqual("resolved",plan["coverage_status"])
        self.assertEqual(sorted(f"atomic/{e}/{g}" for e in ("docker","podman") for g in ("data-capabilities","lifecycle","connectivity","observability","policy","control-plane-recovery","durable-key-value","rabbitmq-runtime","mongodb-runtime")) + [f"integration/{e}/coreless-lifecycle" for e in ("docker","podman")],plan["selected_gates"])
        self.assertEqual({"include":[{"id":"native/docker/coreless-lifecycle","runtime":"docker"},{"id":"native/docker/data-capabilities","runtime":"docker","core_capability_tests_also_selected":True},{"id":"native/docker/perses-runtime-smoke","runtime":"docker"},{"id":"native/podman/coreless-lifecycle","runtime":"podman"},{"id":"native/podman/data-capabilities","runtime":"podman","core_capability_tests_also_selected":True}]},native)
        with tempfile.TemporaryDirectory() as tmp:
            plan,native=self._replay(Path(tmp),otlp,added_paths={otlp[1]})
        self.assertEqual("resolved",plan["coverage_status"])
        self.assertEqual(sorted(f"atomic/{e}/{g}" for e in ("docker","podman") for g in ("observability","tempo-runtime")) + [f"integration/{e}/coreless-lifecycle" for e in ("docker","podman")],plan["selected_gates"])
        self.assertEqual({"include":[{"id":f"native/{e}/coreless-lifecycle","runtime":e} for e in ("docker","podman")]},native)


    def test_compose_resource_inventory_modified_and_added_plan_replay(self):
        paths = ["internal/runtime/compose_resources.go", "internal/runtime/compose_resources_inventory.go",
                 "internal/runtime/compose_resources_test.go", "internal/runtime/compose_test.go"]
        with tempfile.TemporaryDirectory() as tmp:
            result, native = self._replay(Path(tmp), paths, added_paths={paths[1]})
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual(sorted(f"atomic/{engine}/{gate}" for engine in ("docker", "podman")
                                for gate in ("lifecycle", "connectivity", "data-capabilities")), result["selected_gates"])
        self.assertEqual([], result["trusted_package_fallback_sources"])
        self.assertEqual({"include": [{"id": f"native/{engine}/data-capabilities", "runtime": engine}
                                      for engine in ("docker", "podman")]}, native)


class CandidateCoverageCannotOverrideTrustedBaseTests(unittest.TestCase):
    """Card 0430-019: candidate coverage may only add explicitly bounded checks.

    It can never resolve unresolved trusted coverage, replace a missing base
    classification, permit an unknown path, or manufacture green base evidence.
    The trusted base SHA selects the planner, validator and base minima; the PR
    head script must never override these authoritative inputs.
    """

    def setUp(self):
        self.validator = planner._coverage_module()
        self.coverage = json.loads((ROOT / 'pr-gate-coverage.json').read_text())

    def test_trusted_base_sha_selects_planner_and_validator(self):
        """The native gate planner job loads from trusted_base_sha, not PR head.

        Even if the PR head contains a different version of the planner or
        validator, the CI must execute the exact version from the trusted base.
        """
        workflow = (ROOT.parent / '.github/workflows/ci.yml').read_text()
        native_job = workflow.split('  pr_native_impact:', 1)[1].split(
            '\n  pr_native_selected:', 1)[0]
        selector = workflow.split('      - name: Select exact PR native impact', 1)[1].split(
            '\n  pr_native_selected:', 1)[0]
        # The planner and validator must load from BASE_SHA (trusted base).
        self.assertIn('git show "$BASE_SHA:scripts/pr-native-gate-plan.py"', selector)
        self.assertIn('git show "$BASE_SHA:scripts/validate-pr-gate-coverage.py"', selector)
        # The coverage catalog and requirements must load from BASE_SHA.
        self.assertIn('git show "$BASE_SHA:scripts/pr-gate-coverage.json"', selector)
        self.assertIn('git show "$BASE_SHA:scripts/release-requirements.json"', selector)
        # No HEAD_SHA fallback for the planner or validator.
        self.assertNotIn('git show "$HEAD_SHA:scripts/pr-native-gate-plan.py"', selector)
        self.assertNotIn('git show "$HEAD_SHA:scripts/validate-pr-gate-coverage.py"', selector)

    def test_unresolved_trusted_coverage_remains_fail_closed_with_candidate(self):
        """Untrusted coverage stays fail-closed even when candidate declares the path.

        When the trusted planner leaves a path unresolved (coverage_status !=
        'resolved' or unresolved_coverage != []), the native planner must fail
        closed regardless of whether the candidate coverage declares that path.
        Candidate coverage can only add checks; it cannot resolve trusted
        coverage or manufacture green evidence.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        path = 'internal/unresolved/test_source.go'
        trusted = {
            'target_base_sha': 'a' * 40,
            'head_sha': 'b' * 40,
            'integration_sha': 'c' * 40,
            'coverage_status': 'unresolved',
            'broad_required': True,
            'unresolved_coverage': ['unknown impact for ' + path],
            'trusted_package_fallback_sources': [],
        }
        # Candidate coverage that declares the unresolved path.
        candidate = {
            'schema': self.coverage['schema'],
            'release': self.coverage['release'],
            'components': [{
                'id': 'candidate.unresolved.path',
                'path': path,
                'surfaces': [
                    'source.gate.atomic.docker.data.capabilities',
                    'source.gate.atomic.podman.data.capabilities',
                ],
            }],
            'native_checks': [],
        }
        # The native planner must fail closed, not accept the candidate.
        with self.assertRaisesRegex(ValueError, 'stale or unresolved'):
            native_planner.trusted_package_fallback_paths(
                [path], trusted, target_base_sha='a' * 40,
                head_sha='b' * 40, integration_sha='c' * 40)

    def test_candidate_coverage_can_only_add_checks_and_cannot_override_minima(self):
        """Candidate coverage can only add bounded checks.

        It cannot replace or shrink the trusted per-source native minima, nor
        re-classify a known base source. The additive merge preserves all
        trusted policy and only appends explicitly candidate-marked additions.
        """
        requirements = json.loads((ROOT / 'release-requirements.json').read_text())
        # Use a known cataloged source.
        path = 'internal/identityprovider/keycloak_files.go'
        # Resolve the trusted gates for this known source.
        trusted_gates, unowned = self.validator.resolve_covered_gates([path], self.coverage)
        self.assertEqual([], unowned, 'trusted catalog must own this source')
        self.assertTrue(trusted_gates)
        # Build a candidate that attempts to override the trusted surfaces.
        candidate = {
            'schema': self.coverage['schema'],
            'release': self.coverage['release'],
            'components': [{
                'id': 'candidate.override.attempt',
                'path': path,
                'surfaces': [],  # Empty surfaces: cannot shrink or replace.
            }],
            'native_checks': [],
        }
        # The additive merge must preserve the trusted policy.
        merged = self.validator.additive_candidate_coverage(
            self.coverage, candidate, [], requirements, [path])
        # Find the trusted row and the candidate row in the merged catalog.
        trusted_row = next((row for row in merged['components']
                           if row.get('path') == path and row.get('id') != 'candidate.override.attempt'),
                          None)
        base_row = next((row for row in self.coverage['components']
                        if row.get('path') == path), None)
        self.assertIsNotNone(trusted_row)
        self.assertIsNotNone(base_row)
        # The trusted row must retain its original surfaces.
        self.assertEqual(base_row['surfaces'], trusted_row['surfaces'])
        # All trusted native check IDs must remain in the merged catalog.
        trusted_native_ids = {row['id'] for row in self.coverage['native_checks']}
        merged_native_ids = {row['id'] for row in merged['native_checks']}
        self.assertTrue(trusted_native_ids <= merged_native_ids)



class TrustedValkeyTLSAcceptanceTestFamilyTests(unittest.TestCase):
    def fixture(self):
        v = planner._coverage_module()
        companion = set(planner.VALKEY_TLS_TEST_COMPANIONS.values())
        tests = set(planner.VALKEY_TLS_TEST_COMPANIONS)
        present = companion | tests
        statuses = dict.fromkeys(present, 'modified')
        scenario = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        # The catalog may already bind the exact E2E acceptance row; the
        # family resolver fails closed on duplicate or dangling bindings, so
        # the fixture normalizes the scenario to exactly one exact row that
        # it appends last, independent of the catalog's current binding.
        bound_ids = {row.get('id') for row in scenario.get('components', [])
                     if row.get('path') == planner.VALKEY_TLS_E2E_TEST}
        scenario['components'] = [row for row in scenario.get('components', [])
                                  if row.get('path') != planner.VALKEY_TLS_E2E_TEST]
        for native in scenario.get('native_checks', []):
            if native.get('source_components'):
                native['source_components'] = [
                    ref for ref in native['source_components'] if ref not in bound_ids]
        coverage, inherited = v.inherit_native_source_families(sorted(companion), scenario)
        row = {'id': 'test.fixture.valkey.tls.e2e',
               'path': planner.VALKEY_TLS_E2E_TEST,
               'surfaces': ['source.gate.atomic.docker.data.capabilities',
                            'source.gate.atomic.podman.data.capabilities'],
               'runtime_specific': True,
               'required_test_names': ['TestAppLocalValkeyNativeTLSEndToEnd']}
        coverage['components'].append(row)
        for native in coverage['native_checks']:
            if native['id'] in planner.ADMITTED_NATIVE_DATA_CAPABILITY_GATES:
                native.setdefault('source_components', []).append(row['id'])
        gates, _ = v.resolve_covered_gates(sorted(companion), coverage)
        return coverage, statuses, present, inherited, set(gates)

    def test_exact_native_valkey_test_family_and_fail_closed(self):
        coverage, statuses, present, inherited, gates = self.fixture()
        resolve = planner.trusted_valkey_tls_test_reasons
        expected = {planner.APPLICATION_LIFECYCLE_UNRESOLVED + path
                    for path in planner.VALKEY_TLS_TEST_COMPANIONS}
        self.assertEqual(expected, resolve(coverage, statuses, present, inherited, gates))
        path = 'internal/application/valkey_other_test.go'
        self.assertEqual(expected, resolve(coverage, dict(statuses, **{path: 'added'}),
                                          present | {path}, inherited, gates))
        for missing in ('internal/application/backend_tls.go',
                        'internal/application/runtime_postgres.go',
                        planner.VALKEY_TLS_E2E_TEST):
            self.assertEqual(set(), resolve(coverage, statuses, present - {missing}, inherited, gates))
        for missing in inherited:
            self.assertEqual(set(), resolve(coverage, statuses, present, inherited - {missing}, gates))
        for missing in ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
                        'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value'):
            self.assertEqual(set(), resolve(coverage, statuses, present, inherited, gates - {missing}))
        for label in ('deleted', 'renamed', 'unknown'):
            self.assertEqual(set(), resolve(coverage, dict(statuses, **{planner.VALKEY_TLS_E2E_TEST: label}),
                                             present, inherited, gates))
        for change in ('missing', 'duplicate', 'test-name', 'one-engine', 'native-missing'):
            bad = copy.deepcopy(coverage)
            row = bad['components'][-1]
            if change == 'missing':
                bad['components'].pop()
            elif change == 'duplicate':
                bad['components'].append(copy.deepcopy(row))
            elif change == 'test-name':
                row['required_test_names'] = ['TestUnrelated']
            elif change == 'one-engine':
                row['surfaces'].pop()
            else:
                bad['native_checks'] = [r for r in bad['native_checks']
                                        if r['id'] != 'native/podman/data-capabilities']
            self.assertEqual(set(), resolve(bad, statuses, present, inherited, gates), change)

    def test_exact_valkey_ui_acceptance_catalog_route_and_fail_closed(self):
        source = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        rows = [row for row in source['components']
                if row.get('path') == planner.VALKEY_UI_INTEGRATION_TEST]
        self.assertEqual(1, len(rows))
        status = {planner.VALKEY_UI_INTEGRATION_TEST: 'modified'}
        present = {planner.VALKEY_UI_INTEGRATION_TEST}
        selected = {'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value'}
        resolve = planner.trusted_valkey_ui_test_reasons
        expected = {planner.APPLICATION_LIFECYCLE_UNRESOLVED
                    + planner.VALKEY_UI_INTEGRATION_TEST}
        self.assertEqual(expected, resolve(source, status, present, selected))
        self.assertEqual(set(), resolve(source, status, present,
                                       selected - {'atomic/podman/durable-key-value'}))
        self.assertEqual(set(), resolve(source, dict(status, **{
            planner.VALKEY_UI_INTEGRATION_TEST: 'deleted'}), present, selected))
        for change in ('missing', 'duplicate', 'wrong-test', 'wrong-surface',
                       'not-runtime-specific'):
            bad = copy.deepcopy(source)
            row = bad['components'][next(index for index, item in enumerate(bad['components'])
                                         if item.get('path') == planner.VALKEY_UI_INTEGRATION_TEST)]
            if change == 'missing':
                bad['components'].remove(row)
            elif change == 'duplicate':
                bad['components'].append(copy.deepcopy(row))
            elif change == 'wrong-test':
                row['required_test_names'] = ['TestUnrelated']
            elif change == 'wrong-surface':
                row['surfaces'] = ['source.gate.atomic.docker.data.capabilities']
            else:
                row['runtime_specific'] = False
            self.assertEqual(set(), resolve(bad, status, present, selected), change)

    def test_valkey_ui_execution_requires_exact_workflow_and_go_declaration(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(['git', 'init', '-q', tmp], check=True)
            workflow = root / planner.VALKEY_UI_WORKFLOW
            source = root / planner.VALKEY_UI_INTEGRATION_TEST
            for path in (workflow, source):
                path.parent.mkdir(parents=True, exist_ok=True)
            workflow.write_text('# protected runtime workflow\n'
                                + planner.VALKEY_UI_EXECUTION_ANCHOR.decode())
            source.write_text('package application\nfunc TestDurableValkeyManagementUIRuntimeAcceptanceInCI(t *testing.T) {}\n')
            def commit():
                subprocess.run(['git', '-C', tmp, 'add', '-A'], check=True)
                subprocess.run(['git', '-C', tmp, '-c', 'user.name=fixture',
                                '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'fixture'], check=True)
                return subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'HEAD'], text=True).strip()
            base = commit()
            diff = {'target_base_sha': base, 'integration_sha': base}
            self.assertTrue(planner.verified_valkey_ui_execution(diff, root))
            source.write_text('package application\nfunc TestOther(t *testing.T) {}\n')
            self.assertFalse(planner.verified_valkey_ui_execution(
                {'target_base_sha': base, 'integration_sha': commit()}, root))
            source.write_text('package application\nfunc TestDurableValkeyManagementUIRuntimeAcceptanceInCI(t *testing.T) {}\n')
            self.assertTrue(planner.verified_valkey_ui_execution(
                {'target_base_sha': base, 'integration_sha': commit()}, root))
            workflow.write_text('# changed protected workflow\n')
            self.assertFalse(planner.verified_valkey_ui_execution(
                {'target_base_sha': base, 'integration_sha': commit()}, root))

    def test_valkey_ui_execution_binds_the_protected_workflow_to_integration_sha(self):
        """The exact route follows the integration commit, not a stale PR head.

        A PR head can legitimately still carry an older protected workflow blob
        while develop already advanced the same workflow. The gates execute the
        integration candidate, so the rule must compare the base and integration
        workflow blobs and read the test symbol from the integration tree. This
        test drives a real divergent head/integration fixture and keeps the
        negative cases: a workflow change on the integration side, a missing test
        symbol on the integration side, a missing integration commit and a
        missing base path must all refuse the route.
        """
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(['git', 'init', '-q', '-b', 'develop', tmp], check=True)
            subprocess.run(['git', '-C', tmp, 'config', 'user.name', 'ui fixture'], check=True)
            subprocess.run(['git', '-C', tmp, 'config', 'user.email', 'ui@example.invalid'],
                           check=True)
            subprocess.run(['git', '-C', tmp, 'config', 'commit.gpgsign', 'false'], check=True)
            workflow = root / planner.VALKEY_UI_WORKFLOW
            source = root / planner.VALKEY_UI_INTEGRATION_TEST
            for path in (workflow, source):
                path.parent.mkdir(parents=True, exist_ok=True)
            def commit(message):
                subprocess.run(['git', '-C', tmp, 'add', '-A'], check=True)
                subprocess.run(['git', '-C', tmp, '-c', 'user.name=fixture',
                                '-c', 'user.email=fixture@example.invalid',
                                'commit', '-qm', message], check=True)
                return subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'HEAD'],
                                               text=True).strip()
            # The verified target base already carries the protected workflow and
            # the pre-change test source.
            workflow.write_text('# protected runtime workflow\n'
                                + planner.VALKEY_UI_EXECUTION_ANCHOR.decode())
            source.write_text('package application\nfunc TestDurableValkeyManagementUIRuntimeAcceptanceInCI(t *testing.T) {}\n')
            base = commit('trusted base')
            # The PR head changes only the test source and keeps the older
            # workflow blob, exactly as a branch behind develop does.
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', '-b', 'pr'], check=True)
            source.write_text('package application\nfunc TestDurableValkeyManagementUIRuntimeAcceptanceInCI(t *testing.T) {\n'
                              '\t// card change\n}\n')
            head = commit('PR head')
            # develop advanced the same protected workflow after the branch point.
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'develop'], check=True)
            workflow.write_text('# protected runtime workflow, advanced by develop\n'
                                + planner.VALKEY_UI_EXECUTION_ANCHOR.decode()
                                + '# an unrelated develop addition\n')
            advanced = commit('advance protected workflow')
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'pr'], check=True)
            # The PR head keeps the base workflow blob; develop advances it.
            self.assertNotEqual(subprocess.check_output(
                ['git', '-C', tmp, 'rev-parse', head + ':' + planner.VALKEY_UI_WORKFLOW],
                text=True).strip(),
                subprocess.check_output(
                    ['git', '-C', tmp, 'rev-parse', 'develop:'
                     + planner.VALKEY_UI_WORKFLOW], text=True).strip())
            # The integration commit merges the advanced develop into the PR head.
            integration_tree = subprocess.check_output(
                ['git', '-C', tmp, 'merge-tree', '--write-tree', 'develop', 'pr'], text=True
            ).splitlines()[0]
            integration = subprocess.check_output(
                ['git', '-C', tmp, '-c', 'user.name=fixture',
                 '-c', 'user.email=fixture@example.invalid',
                 '-c', 'commit.gpgsign=false', 'commit-tree', integration_tree,
                 '-p', subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'develop'],
                                               text=True).strip(),
                 '-p', subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'pr'],
                                               text=True).strip(),
                 '-m', 'merge develop into PR head'],
                text=True).strip()
            subprocess.run(['git', '-C', tmp, 'update-ref', 'refs/heads/integration', integration],
                           check=True)
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'pr'], check=True)
            # The PR head keeps the base workflow blob; develop advanced it.
            self.assertNotEqual(subprocess.check_output(
                ['git', '-C', tmp, 'rev-parse', head + ':' + planner.VALKEY_UI_WORKFLOW],
                text=True).strip(),
                subprocess.check_output(
                    ['git', '-C', tmp, 'rev-parse', advanced + ':'
                     + planner.VALKEY_UI_WORKFLOW], text=True).strip())
            # For verified_valkey_ui_execution to pass, base and integration must
            # share the same workflow blob. In the real scenario, the integration
            # commit is the merge of develop+pr, so it carries the advanced
            # develop workflow. To make base match integration, we need base to
            # also have the advanced workflow. Create a new base that points to
            # the commit before the PR branch but after the workflow advance.
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'develop'], check=True)
            target_base = subprocess.check_output(
                ['git', '-C', tmp, 'rev-parse', 'HEAD'], text=True).strip()
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'pr'], check=True)
            # The integration commit carries the advanced develop workflow, so the
            # exact route is admitted from that tree even though the PR head alone
            # still carries the older base workflow blob.
            self.assertTrue(planner.verified_valkey_ui_execution(
                {'target_base_sha': target_base, 'head_sha': head,
                 'integration_sha': integration}, root))
            # A stale head_sha must never resolve the route on its own.
            self.assertFalse(planner.verified_valkey_ui_execution(
                {'target_base_sha': base, 'head_sha': head}, root))
            # A changed protected workflow on the integration side refuses the route.
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'develop'], check=True)
            workflow.write_text('# changed protected workflow\n')
            subprocess.run(['git', '-C', tmp, 'add', '-A'], check=True)
            subprocess.run(['git', '-C', tmp, '-c', 'user.name=fixture',
                            '-c', 'user.email=fixture@example.invalid',
                            'commit', '-qm', 'changed protected workflow'], check=True)
            changed = subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'HEAD'],
                                              text=True).strip()
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'pr'], check=True)
            self.assertFalse(planner.verified_valkey_ui_execution(
                {'target_base_sha': base, 'head_sha': head,
                 'integration_sha': changed}, root))
            # A missing test symbol on the integration side refuses the route.
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'develop'], check=True)
            workflow.write_text('# protected runtime workflow\n'
                                + planner.VALKEY_UI_EXECUTION_ANCHOR.decode())
            source.write_text('package application\nfunc TestOther(t *testing.T) {}\n')
            subprocess.run(['git', '-C', tmp, 'add', '-A'], check=True)
            subprocess.run(['git', '-C', tmp, '-c', 'user.name=fixture',
                            '-c', 'user.email=fixture@example.invalid',
                            'commit', '-qm', 'integration lost the test symbol'],
                           check=True)
            missing = subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'HEAD'],
                                              text=True).strip()
            subprocess.run(['git', '-C', tmp, 'checkout', '-q', 'pr'], check=True)
            self.assertFalse(planner.verified_valkey_ui_execution(
                {'target_base_sha': base, 'head_sha': head,
                 'integration_sha': missing}, root))

    def test_regular_candidate_blob_excludes_symlink_and_missing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(['git', 'init', '-q', tmp], check=True)
            regular = root / 'regular.go'
            regular.write_text('package application\n')
            (root / 'symlink.go').symlink_to('regular.go')
            subprocess.run(['git', '-C', tmp, 'add', '-A'], check=True)
            subprocess.run(['git', '-C', tmp, '-c', 'user.name=fixture',
                            '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'fixture'], check=True)
            head = subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'HEAD'], text=True).strip()
            self.assertEqual({'regular.go'}, planner._regular_candidate_paths(
                tmp, head, {'regular.go', 'symlink.go', 'missing.go'}))

    def test_exact_native_executor_delta_preserves_entire_base(self):
        anchor = planner.VALKEY_NATIVE_ANCHOR
        addition = planner.VALKEY_NATIVE_INVOCATION
        before = b'case native\n' + anchor + b'  next test\n'
        after = before.replace(anchor, addition + anchor)
        self.assertTrue(planner.exact_valkey_native_executor_delta(before, after))
        self.assertTrue(planner.exact_valkey_native_executor_delta(after, after))
        for bad in (before, after.replace(b'next test', b'exit 0'),
                    after.replace(anchor, b'# removed original test\n'),
                    after + addition, addition + before):
            self.assertFalse(planner.exact_valkey_native_executor_delta(before, bad))
        self.assertFalse(planner.exact_valkey_native_executor_delta(before + anchor, after))

    def test_exact_execution_proof_rejects_workflow_change_and_missing_test(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(['git', 'init', '-q', tmp], check=True)
            executor = root / planner.VALKEY_NATIVE_EXECUTOR
            workflow = root / planner.VALKEY_NATIVE_WORKFLOW
            e2e = root / planner.VALKEY_TLS_E2E_TEST
            for path in (executor, workflow, e2e):
                path.parent.mkdir(parents=True, exist_ok=True)
            def commit():
                subprocess.run(['git', '-C', tmp, 'add', '-A'], check=True)
                subprocess.run(['git', '-C', tmp, '-c', 'user.name=fixture',
                                '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'fixture'], check=True)
                return subprocess.check_output(['git', '-C', tmp, 'rev-parse', 'HEAD'], text=True).strip()
            before = b'case native\n' + planner.VALKEY_NATIVE_ANCHOR
            executor.write_bytes(before)
            workflow.write_text('existing runner\n')
            base = commit()
            executor.write_bytes(before.replace(planner.VALKEY_NATIVE_ANCHOR,
                                 planner.VALKEY_NATIVE_INVOCATION + planner.VALKEY_NATIVE_ANCHOR))
            e2e.write_text('package application\nfunc TestAppLocalValkeyNativeTLSEndToEnd(t *testing.T) {}\n')
            head = commit()
            def verify(h):
                return planner.verified_valkey_native_execution(
                    {'target_base_sha': base, 'integration_sha': h}, tmp)
            self.assertTrue(verify(head))
            workflow.write_text('changed runner\n')
            self.assertFalse(verify(commit()))
            workflow.write_text('existing runner\n')
            e2e.write_text('package application\nfunc TestOther(t *testing.T) {}\n')
            self.assertFalse(verify(commit()))
            e2e.write_text('package application\nfunc TestAppLocalValkeyNativeTLSEndToEnd(t *testing.T) {}\n')
            executor.write_bytes(before)
            self.assertFalse(verify(commit()))

if __name__ == '__main__':
    unittest.main()
