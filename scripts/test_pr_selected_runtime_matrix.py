import importlib.util
import fnmatch
import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

spec=importlib.util.spec_from_file_location("runtime_matrix",Path(__file__).with_name("pr-selected-runtime-matrix.py"))
module=importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class RuntimeMatrix(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.catalog=json.loads(Path(__file__).with_name("release-requirements.json").read_text())

    def test_runtime_neutral_provider_choice_maps_to_docker_data_capabilities(self):
        root=Path(__file__).resolve().parent
        coverage_spec=importlib.util.spec_from_file_location(
            "gate_coverage",root/"validate-pr-gate-coverage.py")
        coverage_module=importlib.util.module_from_spec(coverage_spec)
        coverage_spec.loader.exec_module(coverage_module)
        coverage=json.loads((root/"pr-gate-coverage.json").read_text())
        selected,unresolved=coverage_module.resolve_covered_gates(
            ["cmd/baha/app_provider_choice.go","cmd/baha/app_provider_choice_test.go"],coverage)
        self.assertEqual(["atomic/docker/data-capabilities"],selected)
        self.assertEqual([],unresolved)

    def test_selected_backup_both_runtimes(self):
        result=module.select({"selected_gates":["atomic/podman/backup-restore","atomic/docker/backup-restore"]},self.catalog)
        self.assertEqual(["atomic/docker/backup-restore","atomic/podman/backup-restore"],
                         [r["id"] for r in result["include"]])
        self.assertEqual([],result["unsupported"])

    def test_coreless_integration_gates_dispatch_exact_runtime_jobs(self):
        gates=["integration/docker/coreless-lifecycle", "integration/podman/coreless-lifecycle"]
        stage_spec=importlib.util.spec_from_file_location(
            "stage",Path(__file__).with_name("pr-stage-boundary.py"))
        stage=importlib.util.module_from_spec(stage_spec)
        stage_spec.loader.exec_module(stage)
        staged=stage.stage({
            "schema":"baseharbor.pr-gate-plan/v1",
            "selected_gates":gates,
            "required_validation_checks":[{"id":"cli-package-tests"}],
            "required_consumer_dependencies":["core","demo"],
        })
        self.assertEqual(gates,staged["selected_gates"])
        self.assertEqual([],staged["deferred_integration_gates"])
        result=module.select(staged,self.catalog)
        self.assertEqual(gates,[row["id"] for row in result["integration_include"]])
        self.assertEqual(["docker", "podman"],
                         [row["runtime"] for row in result["integration_include"]])
        self.assertTrue(result["integration_required"])
        self.assertFalse(result["required"])
        self.assertEqual([],result["unsupported"])
        root=Path(__file__).resolve().parent.parent
        ci=(root/".github/workflows/ci.yml").read_text()
        targeted=(root/".github/workflows/targeted-integration.yml").read_text()
        self.assertIn("matrix: ${{ fromJSON(needs.pr_plan.outputs.integration_matrix) }}",ci)
        self.assertIn("uses: ./.github/workflows/targeted-integration.yml",ci)
        self.assertIn('ref: ${{ github.sha }}',ci)
        self.assertIn('gate: ${{ matrix.id }}',ci)
        self.assertIn("inputs.gate == 'integration/docker/coreless-lifecycle'",targeted)
        self.assertIn("inputs.gate == 'integration/podman/coreless-lifecycle'",targeted)
        coreless_shards=re.search(
            r"(?ms)^  pr_selected_coreless_lifecycle_shards:\n(.*?)(?=^  [a-z0-9_]+:\n|\Z)",
            targeted,
        )
        self.assertIsNotNone(coreless_shards)
        shard_block = coreless_shards.group(1)
        self.assertIn(
            "shard: [foundation, identity-backend, application, core-capability]",
            shard_block,
        )
        self.assertIn("fail-fast: false", shard_block)
        self.assertIn(
            "uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5",
            shard_block,
        )
        self.assertIn('python scripts/pre-release-integration.py --gate "$GATE"', shard_block)
        self.assertIn('--shard "${{ matrix.shard }}"', shard_block)
        self.assertIn('bash scripts/ci-runtime-reset.sh "${{ inputs.runtime }}"', shard_block)
        coreless_job=re.search(
            r"(?ms)^  pr_selected_coreless_lifecycle:\n(.*?)(?=^  [a-z0-9_]+:\n|\Z)",
            targeted,
        )
        self.assertIsNotNone(coreless_job)
        self.assertIn('needs: pr_selected_coreless_lifecycle_shards', coreless_job.group(1))
        self.assertIn('SHARDS_RESULT: ${{ needs.pr_selected_coreless_lifecycle_shards.result }}',
                      coreless_job.group(1))
        self.assertIn('git show "$controller:scripts/pr-selected-runtime-matrix.py"',ci)
        self.assertIn('.get("integration_include",[{"id":"not-required"',ci)
        self.assertIn('.get("integration_required",False)',ci)

    def test_three_native_gates_all_scheduled_without_parallel_cap(self):
        gates=["atomic/docker/backup-restore","atomic/podman/backup-restore","atomic/docker/lifecycle"]
        result=module.select({"selected_gates":gates},self.catalog)
        self.assertEqual(set(gates),{r["id"] for r in result["include"]})
        self.assertEqual([],result["unsupported"])
        workflow=(Path(__file__).resolve().parent.parent/".github/workflows/ci.yml").read_text()
        selected=workflow.split("  pr_runtime_selected:",1)[1].split("  pr_selected_final:",1)[0]
        self.assertNotIn("max-parallel:",selected)

    def test_release_runtime_matrices_have_no_concurrency_cap(self):
        root=Path(__file__).resolve().parent.parent
        release=(root/".github/workflows/pre-release.yml").read_text()
        jobs=("runtime_light_gates_docker", "runtime_light_gates_podman",
              "runtime_heavy_gates_docker", "runtime_heavy_gates_podman",
              "ha_groups_docker", "ha_groups_podman", "reference_journey")
        for job in jobs:
            with self.subTest(job=job):
                match=re.search(rf"(?ms)^  {job}:\n.*?(?=^  [^ \n]|\Z)",release)
                self.assertIsNotNone(match)
                self.assertNotIn("max-parallel:",match.group())

    def test_targeted_integration_concurrency_isolated_by_gate_and_runtime(self):
        workflow=(Path(__file__).resolve().parent.parent/
                  ".github/workflows/targeted-integration.yml").read_text()
        match=re.search(r"(?m)^  group: (.+)$",workflow)
        self.assertIsNotNone(match)
        group=match.group(1)
        self.assertIn("${{ inputs.gate || 'default' }}",group)
        self.assertIn("${{ inputs.runtime || 'default' }}",group)
        self.assertIn("cancel-in-progress:",workflow)

        def concurrency_key(ref, sha, gate, runtime):
            return (f"targeted-integration-{ref}-{sha}-"
                    f"{gate or 'default'}-{runtime or 'default'}")

        docker=concurrency_key("refs/pull/1649/merge","candidate-sha",
                               "integration/docker/coreless-lifecycle","docker")
        podman=concurrency_key("refs/pull/1649/merge","candidate-sha",
                               "integration/podman/coreless-lifecycle","podman")
        self.assertNotEqual(docker,podman)
        self.assertEqual(docker,concurrency_key(
            "refs/pull/1649/merge","candidate-sha",
            "integration/docker/coreless-lifecycle","docker"))

    def test_executor_job_fetches_the_source_used_by_runtime_regressions(self):
        workflow=(Path(__file__).resolve().parent.parent/".github/workflows/ci.yml").read_text()
        block=workflow.split('          git show "$controller:scripts/pr-selected-runtime-matrix.py"',1)[0]
        self.assertIn('controller="$effective_base"',block)
        self.assertIn('git show "$controller:scripts/pr-selected-runtime-matrix.py"',workflow)

    def test_actual_workflow_pinned_helper_schedules_all_three(self):
        workflow=(Path(__file__).resolve().parent.parent/".github/workflows/ci.yml").read_text()
        self.assertIn('git show "$controller:scripts/pr-selected-runtime-matrix.py"',workflow)
        source=Path(__file__).with_name("pr-selected-runtime-matrix.py").read_text()
        gates=["atomic/docker/backup-restore","atomic/podman/backup-restore","atomic/docker/lifecycle"]
        with tempfile.TemporaryDirectory() as folder:
            root=Path(folder)
            (root/"helper.py").write_text(source)
            (root/"plan.json").write_text(json.dumps({"selected_gates":gates}))
            (root/"requirements.json").write_text(json.dumps(self.catalog))
            output=subprocess.check_output(["python3",str(root/"helper.py"),"--plan",str(root/"plan.json"),"--requirements",str(root/"requirements.json")],text=True)
        result=json.loads(output)
        self.assertEqual(set(gates),{row["id"] for row in result["include"]})
        self.assertEqual([],result["unsupported"])
        self.assertNotIn("max-parallel:",workflow.split("  pr_runtime_selected:",1)[1].split("  pr_selected_final:",1)[0])

    def test_pr_workflow_jobs_respect_cancellation(self):
        workflow = (Path(__file__).resolve().parent.parent / ".github/workflows/ci.yml").read_text()
        conditions = [line.strip() for line in workflow.splitlines()
                      if line.startswith("    if:") and "always()" in line]
        self.assertTrue(conditions)
        self.assertFalse([line for line in conditions if "!cancelled()" not in line])

    def test_selected_runtime_does_not_continue_after_cancellation(self):
        workflow = (Path(__file__).resolve().parent.parent / ".github/workflows/ci.yml").read_text()
        job = workflow.split("  pr_runtime_selected:", 1)[1].split("    strategy:", 1)[0]
        self.assertIn("always()", job)
        self.assertIn("!cancelled()", job)

    @staticmethod
    def _evaluate_github_expression(expression, context):
        """Evaluate a GitHub Actions expression for the routing regression.

        The test drives the actual ci.yml text with a small recursive-descent
        evaluator instead of a duplicated expectation, so the reuse routing is
        checked against the workflow itself. `||` short-circuits on truthiness,
        `&&` binds tighter than `||`, and format('{0}', ...) uses str.format.
        """
        expression = expression.strip()
        if expression.startswith("${{") and expression.endswith("}}"):
            expression = expression[3:-2].strip()

        def skip_space(index):
            while index < len(expression) and expression[index] == " ":
                index += 1
            return index

        def truthy(value):
            if value is None:
                return False
            if isinstance(value, str):
                return value != ""
            return bool(value)

        def read_string(index):
            start = index
            index += 1  # skip the opening quote
            while index < len(expression) and expression[index] != "'":
                index += 1
            return expression[start + 1:index], index + 1

        def read_name(index):
            start = index
            while index < len(expression) and (expression[index].isalnum()
                                               or expression[index] in "_.-"):
                index += 1
            return expression[start:index], index

        def parse_primary(index):
            index = skip_space(index)
            if index < len(expression) and expression[index] == "!":
                value, index = parse_primary(index + 1)
                return (not truthy(value)), index
            if index < len(expression) and expression[index] == "'":
                return read_string(index)
            name, index = read_name(index)
            index = skip_space(index)
            if index < len(expression) and expression[index] == "(":
                index += 1
                arguments = []
                index = skip_space(index)
                if index < len(expression) and expression[index] != ")":
                    while True:
                        value, index = parse_comparison(index)
                        arguments.append(value)
                        index = skip_space(index)
                        if index < len(expression) and expression[index] == ",":
                            index += 1
                            continue
                        break
                if index >= len(expression) or expression[index] != ")":
                    raise ValueError("unbalanced call in " + expression)
                index += 1
                if name == "format":
                    return str(arguments[0]).format(*arguments[1:]), index
                if name == "startsWith":
                    return str(arguments[0]).startswith(str(arguments[1])), index
                if name == "endsWith":
                    return str(arguments[0]).endswith(str(arguments[1])), index
                if name == "contains":
                    return str(arguments[1]) in str(arguments[0]), index
                raise ValueError("unsupported function " + name)
            if name in context:
                return context[name], index
            raise ValueError("unknown context name " + name)

        def parse_comparison(index):
            value, index = parse_primary(index)
            index = skip_space(index)
            while index < len(expression) and expression.startswith("==", index):
                right, index = parse_primary(skip_space(index + 2))
                value = (value == right)
                index = skip_space(index)
            index = skip_space(index)
            while index < len(expression) and expression.startswith("!=", index):
                right, index = parse_primary(skip_space(index + 2))
                value = (value != right)
                index = skip_space(index)
            return value, index

        def parse_and(index):
            value, index = parse_comparison(index)
            while True:
                probe = skip_space(index)
                if expression.startswith("&&", probe):
                    right, index = parse_comparison(probe + 2)
                    value = value if not truthy(value) else right
                    continue
                return value, index

        def parse_or(index):
            value, index = parse_and(index)
            while True:
                probe = skip_space(index)
                if expression.startswith("||", probe):
                    right, index = parse_and(probe + 2)
                    value = value if truthy(value) else right
                    continue
                return value, index

        value, index = parse_or(0)
        if skip_space(index) != len(expression):
            raise ValueError("unparsed tail in " + expression)
        return value

    def test_selected_runtime_binds_candidate_artifact_only_without_reuse(self):
        workflow = (Path(__file__).resolve().parent.parent / ".github/workflows/ci.yml").read_text()
        job = workflow.split("  pr_runtime_selected:", 1)[1].split("\n  pr_selected_integration:", 1)[0]
        candidate_match = re.search(r"(?m)^      candidate_artifact: (.+)$", job)
        self.assertIsNotNone(candidate_match)
        candidate_expression = candidate_match.group(1)
        self.assertIn("matrix.reuse_from == ''", candidate_expression)
        self.assertIn("format('pr-exact-candidate-", candidate_expression)
        head = "b531d809ede8b72466f62dd9e6bfb87f7f583267"
        self.assertEqual(
            "pr-exact-candidate-" + head,
            self._evaluate_github_expression(candidate_expression, {
                "github.event.pull_request.head.sha": head,
                "matrix.reuse_from": "",
            }), "execution route must bind the exact candidate artifact")
        self.assertEqual(
            "",
            self._evaluate_github_expression(candidate_expression, {
                "github.event.pull_request.head.sha": head,
                "matrix.reuse_from": "52498186822",
            }), "reuse route must not bind a candidate artifact")

    def test_workflow_dispatches_runtime_when_trusted_matrix_requires_it(self):
        workflow=(Path(__file__).resolve().parent.parent/".github/workflows/ci.yml").read_text()
        self.assertIn('json.load(open(sys.argv[1]))["required"]', workflow)
        self.assertNotIn('echo "runtime_required=false"', workflow)
        self.assertIn("needs.pr_plan.outputs.runtime_required == 'true'", workflow)

    def test_coreless_integration_dispatch_pins_demo_and_is_a_final_dependency(self):
        workflow=(Path(__file__).resolve().parent.parent/".github/workflows/ci.yml").read_text()
        demo_job=workflow.split("  pr_demo_pin:",1)[1].split("\n  pr_runner_interface:",1)[0]
        final_job=workflow.split("  pr_selected_final:",1)[1].split("\n    if:",1)[0]
        self.assertIn("needs.pr_plan.outputs.integration_required == 'true'", demo_job)
        self.assertIn("pr_selected_integration", final_job)

    def test_unsupported_not_marked_pass(self):
        result=module.select({"selected_gates":["integration/static/public-contracts"]},self.catalog)
        self.assertFalse(result["required"])
        self.assertEqual("not-required",result["include"][0]["id"])

    def test_forged_selection_denied(self):
        with self.assertRaises(ValueError):
            module.select({"selected_gates":["atomic/docker/not-a-gate"]},self.catalog)


class PodmanBackupWorkflowRoute(unittest.TestCase):
    def test_setup_installs_the_required_toolchain_and_push_has_one_workflow(self):
        root = Path(__file__).resolve().parents[1]
        declared = re.search(r'^toolchain go(\S+)$',
                             (root / 'go.mod').read_text(), re.MULTILINE).group(1)
        setup = self.native.split('      - name: Set up Go\n', 1)[1].split(
            '\n      - name:', 1)[0]
        version = re.search(r"go-version: ['\"]?([^'\"\s]+)", setup)
        self.assertIsNotNone(version, 'setup-go must install the declared toolchain explicitly')
        self.assertEqual(declared, version.group(1))
        branch = 'runtime-validation/recovery-podman/qualification'
        matched = []
        for workflow in (root / '.github/workflows').glob('*.yml'):
            push = re.search(r'^  push:\n(?P<body>(?:^    .*\n|^\n)*)',
                             workflow.read_text(), re.MULTILINE)
            if push is None:
                continue
            branches = re.search(r'^    branches:\n(?P<body>(?:^      .*\n)*)',
                                 push['body'], re.MULTILINE)
            if branches is None:
                continue
            patterns = [line.strip()[2:].strip().strip("'\"")
                        for line in branches['body'].splitlines()
                        if line.strip().startswith('- ')]
            if any(fnmatch.fnmatchcase(branch, pattern) for pattern in patterns):
                matched.append(workflow.name)
        self.assertEqual(['targeted-integration.yml'], sorted(matched))

    @classmethod
    def setUpClass(cls):
        cls.workflow = (Path(__file__).resolve().parent.parent /
                        '.github/workflows/targeted-integration.yml').read_text()
        cls.native = cls.workflow.split('  app_backup_restore_podman:', 1)[1].split(
            '\n  core_bootstrap:', 1)[0]

    def selected(self, event, branch, gate='', message=''):
        # Execute the actual job predicates against bounded GitHub event fixtures.
        context = {'github.event_name': event, 'github.ref_name': branch,
                   'github.event.head_commit.message': message, 'inputs.gate': gate}
        jobs = re.split(r'^  ([a-z][a-z0-9_]*):\n',
                        self.workflow.split('\njobs:\n', 1)[1], flags=re.M)
        selected = []
        for name, body in zip(jobs[1::2], jobs[2::2]):
            match = re.search(r'^    if: \$\{\{ (.+) \}\}$', body, re.M)
            self.assertIsNotNone(match, 'every native job needs explicit routing: ' + name)
            expression = match.group(1)
            for key, value in sorted(context.items(), key=lambda pair: -len(pair[0])):
                expression = expression.replace(key, repr(value))
            expression = expression.replace('&&', ' and ').replace('||', ' or ')
            expression = re.sub(r'!(?!=)', 'not ', expression)
            if eval(expression, {'__builtins__': {},
                                 'always': lambda: True,
                                 'cancelled': lambda: False,
                                 'startsWith': lambda value, prefix: value.startswith(prefix),
                                 'contains': lambda value, part: part in value}):
                selected.append(name)
        return selected

    def test_push_selects_only_exact_podman_job_even_with_other_runtime_markers(self):
        self.assertIn("      - 'runtime-validation/recovery-podman/**'", self.workflow)
        for message in ['', '[rootless-runtime] [identity-runtime] [identity-ha-runtime]']:
            self.assertEqual(['app_backup_restore_podman'], self.selected(
                'push', 'runtime-validation/recovery-podman/exact-source', message=message))
        for branch in ['runtime-validation/podman/backup-recovery-other/source',
                       'runtime-validation/podman/backup-recovery', 'develop']:
            self.assertEqual([], self.selected('push', branch))

    def test_dispatch_is_preserved_without_also_running_generic_docker_job(self):
        self.assertEqual(['app_backup_restore_podman'], self.selected(
            'workflow_dispatch', 'develop', 'app-backup-restore-podman'))
        self.assertNotIn('app_backup_restore_podman', self.selected(
            'workflow_dispatch', 'develop', 'app-backup-restore'))
        self.assertEqual([], self.selected(
            'pull_request', 'runtime-validation/recovery-podman/exact-source'))

    def test_actual_receipt_parser_rejects_skip_fail_missing_and_wrong_test(self):
        import os
        import textwrap
        test_step = self.native.split('      - name: Application backup and restore on Podman\n', 1)[1]
        code = textwrap.dedent(test_step.split("<<'PYTHON'\n", 1)[1].split(
            '\n          PYTHON', 1)[0])
        package = 'github.com/mcpdev80/baseharbor/cmd/baha'
        test = 'TestAppBackupRestoreCLIRealDisasterRecovery'
        passed = [{'Package': package, 'Test': test, 'Action': 'pass'},
                  {'Package': package, 'Action': 'pass'}]
        cases = [(passed, True), ([], False), (passed[:1], False), (passed[1:], False),
                 ([{**passed[0], 'Action': 'skip'}, passed[1]], False),
                 ([{**passed[0], 'Action': 'fail'}, passed[1]], False),
                 ([{**passed[0], 'Test': test + 'Other'}, passed[1]], False),
                 (passed + [{'Package': package, 'Test': test + '/cleanup',
                             'Action': 'skip'}], False)]
        for events, success in cases:
            with self.subTest(events=events), tempfile.TemporaryDirectory() as tmp:
                folder = Path(tmp) / 'podman-backup-recovery'
                folder.mkdir()
                (folder / 'tests.jsonl').write_text('\n'.join(json.dumps(e) for e in events))
                result = subprocess.run(['python3', '-c', code], capture_output=True,
                                        text=True, env={**os.environ, 'RUNNER_TEMP': tmp})
                self.assertEqual(success, result.returncode == 0, result.stderr)

    def test_actual_source_record_shell_uses_toolchain_and_rejects_mismatch(self):
        import os
        import textwrap
        section = self.native.split('      - name: Record exact source and toolchain\n', 1)[1]
        shell = textwrap.dedent(section.split('        run: |\n', 1)[1].split(
            '\n      - name:', 1)[0])
        for toolchain, actual, success in [('go1.26.9', 'go1.26.9', True),
                                          ('go1.26.9', 'go1.25.0', False),
                                          (None, 'go1.25.0', True),
                                          (None, 'go1.26.9', False)]:
            with self.subTest(toolchain=toolchain, actual=actual), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                repo = root / 'repo'
                repo.mkdir()
                tools = root / 'bin'
                tools.mkdir()
                stub = tools / 'go'
                stub.write_text('#!/bin/sh\ncase "$*" in\n'
                                'version) printf "go version %s linux/amd64\\n" "$STUB_GO_VERSION" ;;\n'
                                '"env GOVERSION") printf "%s\\n" "$STUB_GO_VERSION" ;;\n'
                                '*) exit 99 ;;\nesac\n')
                stub.chmod(0o755)
                module = 'module example.test/record\n\ngo 1.25.0\n'
                if toolchain is not None:
                    module += '\ntoolchain ' + toolchain + '\n'
                (repo / 'go.mod').write_text(module)
                env = {**os.environ, 'GIT_AUTHOR_NAME': 'Source fixture',
                       'GIT_AUTHOR_EMAIL': 'fixture@example.test',
                       'GIT_COMMITTER_NAME': 'Source fixture',
                       'GIT_COMMITTER_EMAIL': 'fixture@example.test',
                       'PATH': str(tools) + os.pathsep + os.environ['PATH'],
                       'RUNNER_TEMP': str(root / 'evidence'),
                       'GITHUB_EVENT_NAME': 'push', 'STUB_GO_VERSION': actual}
                for args in [('init', '-q'), ('add', 'go.mod'), ('commit', '-qm', 'source fixture')]:
                    result = subprocess.run(['git', *args], cwd=repo, env=env,
                                            capture_output=True, text=True)
                    self.assertEqual(0, result.returncode, result.stderr)
                sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=repo, text=True).strip()
                env['GITHUB_SHA'] = sha
                result = subprocess.run(['bash', '-euo', 'pipefail', '-c', shell],
                                        cwd=repo, env=env, capture_output=True, text=True)
                self.assertEqual(success, result.returncode == 0, result.stdout + result.stderr)
                receipt = Path(env['RUNNER_TEMP']) / 'podman-backup-recovery'
                self.assertEqual(sha, (receipt / 'source-sha.txt').read_text().strip())
                self.assertEqual(toolchain or 'go1.25.0',
                                 (receipt / 'expected-go-version.txt').read_text().strip())

    def test_actual_runtime_image_shell_binds_binary_image_and_source_before_export(self):
        import os
        import textwrap
        source = Path(__file__).resolve().parents[1]
        section = self.native.split('      - name: Build and verify exact source runtime image\n', 1)[1]
        shell = textwrap.dedent(section.split('        run: |\n', 1)[1].split(
            '\n      - name:', 1)[0])
        for scenario in ('pass', 'image-id', 'revision', 'binary-hash',
                         'host-version', 'image-version', 'runtime-version',
                         'image-json', 'cgo', 'missing-id'):
            with self.subTest(scenario=scenario), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                repo, tools, runtime = root / 'repo', root / 'bin', root / 'runtime'
                repo.mkdir()
                tools.mkdir()
                receipt = runtime / 'podman-backup-recovery'
                receipt.mkdir(parents=True)
                dockerfile = repo / 'deploy/control-plane/Dockerfile.binary'
                dockerfile.parent.mkdir(parents=True)
                dockerfile.write_bytes((source / 'deploy/control-plane/Dockerfile.binary').read_bytes())
                env = {**os.environ, 'GIT_AUTHOR_NAME': 'Image fixture',
                       'GIT_AUTHOR_EMAIL': 'fixture@example.test',
                       'GIT_COMMITTER_NAME': 'Image fixture',
                       'GIT_COMMITTER_EMAIL': 'fixture@example.test',
                       'PATH': str(tools) + os.pathsep + os.environ['PATH'],
                       'RUNNER_TEMP': str(runtime), 'GITHUB_ENV': str(root / 'environment'),
                       'STUB_IMAGE_CASE': scenario}
                for args in [('init', '-q'), ('add', '.'), ('commit', '-qm', 'image source fixture')]:
                    subprocess.run(['git', *args], cwd=repo, env=env, check=True,
                                   capture_output=True, text=True)
                sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=repo, text=True).strip()
                env['STUB_SOURCE_SHA'] = sha
                (receipt / 'source-sha.txt').write_text(sha + '\n')
                (receipt / 'expected-go-version.txt').write_text('go1.26.9\n')
                Path(env['GITHUB_ENV']).write_text('')
                # Only the external Go/Podman executables are replaced. The
                # production workflow shell, Git and byte hashing run unchanged.
                go = tools / 'go'
                go.write_text(r'''#!/usr/bin/env python3
import json, os, pathlib, sys
args = sys.argv[1:]
source = os.environ['STUB_SOURCE_SHA']
scenario = os.environ['STUB_IMAGE_CASE']
if args == ['env', 'GOVERSION']:
    print('go1.26.9')
elif args[:2] == ['version', '-m']:
    print('candidate: go1.26.9\n\tbuild\tCGO_ENABLED=' + ('1' if scenario == 'cgo' else '0'))
elif args and args[0] == 'build':
    assert os.environ.get('CGO_ENABLED') == '0'
    assert '-trimpath' in args and args[-1] == './cmd/baha'
    assert any('-X main.commit=' + source in arg for arg in args)
    assert any('-X main.version=dev' in arg for arg in args)
    commit = '0' * 40 if scenario == 'host-version' else source
    path = pathlib.Path(args[args.index('-o') + 1])
    path.write_text('#!/usr/bin/env python3\nimport json, sys\n'
                    'assert sys.argv[1:] == ["system", "version", "--json"]\n'
                    'print(json.dumps({"version": "dev", "commit": ' + repr(commit) + '}))\n')
    path.chmod(0o755)
else:
    raise SystemExit('unexpected Go command: ' + repr(args))
''')
                go.chmod(0o755)
                podman = tools / 'podman'
                podman.write_text(r'''#!/usr/bin/env python3
import hashlib, json, os, pathlib, sys
args = sys.argv[1:]
source = os.environ['STUB_SOURCE_SHA']
scenario = os.environ['STUB_IMAGE_CASE']
image = 'localhost/baseharbor-runtime:podman-backup-' + source
root = pathlib.Path(os.environ['RUNNER_TEMP']) / 'podman-backup-runtime-build'
if args and args[0] == 'build':
    assert '--pull' in args and '--push' not in args
    assert args[args.index('--label') + 1] == 'org.opencontainers.image.revision=' + source
    assert args[args.index('--tag') + 1] == image
    assert pathlib.Path(args[args.index('-f') + 1]).read_bytes() == pathlib.Path('deploy/control-plane/Dockerfile.binary').read_bytes()
    assert pathlib.Path(args[-1]) == root and (root / 'baha').is_file()
    pathlib.Path(args[args.index('--iidfile') + 1]).write_text('' if scenario == 'missing-id' else 'sha256:' + 'a' * 64 + '\n')
    print('fixture image built')
elif args[:2] == ['image', 'inspect']:
    assert args[-1] == image
    if args[args.index('--format') + 1] == '{{.Id}}':
        print('sha256:' + ('b' if scenario == 'image-id' else 'a') * 64)
    else:
        assert args[args.index('--format') + 1] == '{{index .Labels "org.opencontainers.image.revision"}}'
        print('0' * 40 if scenario == 'revision' else source)
elif args[:4] == ['run', '--rm', '--network', 'none']:
    if '--entrypoint' in args:
        assert args[4:] == ['--entrypoint', 'sha256sum', image, '/usr/local/bin/baha']
        digest = hashlib.sha256((root / 'baha').read_bytes()).hexdigest()
        print(('0' * 64 if scenario == 'binary-hash' else digest) + '  /usr/local/bin/baha')
    else:
        assert args[4:] == [image, 'system', 'version', '--json']
        print('[]' if scenario == 'image-json' else json.dumps({
            'commit': '0' * 40 if scenario == 'image-version' else source,
            'version': 'v0.4.26-candidate' if scenario == 'runtime-version' else 'dev'}))
else:
    raise SystemExit('unexpected Podman command: ' + repr(args))
''')
                podman.chmod(0o755)
                result = subprocess.run(['bash', '-euo', 'pipefail', '-c', shell],
                                        cwd=repo, env=env, capture_output=True, text=True, timeout=30)
                self.assertEqual(scenario == 'pass', result.returncode == 0,
                                 result.stdout + result.stderr)
                environment = Path(env['GITHUB_ENV']).read_text()
                binding = receipt / 'runtime-source-binding.json'
                if scenario == 'pass':
                    self.assertEqual('BASEHARBOR_RUNTIME_IMAGE=localhost/baseharbor-runtime:podman-backup-' + sha + '\n', environment)
                    actual = json.loads(binding.read_text())
                    self.assertEqual(sha, actual['source'])
                    self.assertEqual('a' * 64, actual['image_id'])
                    self.assertEqual((receipt / 'host-binary.sha256').read_text().split()[0],
                                     actual['binary_sha256'])
                else:
                    self.assertEqual('', environment, 'unverified image must never be exported')
                    self.assertFalse(binding.exists(), 'failed image proof emitted a success receipt')

    def test_native_source_runtime_and_test_execution_are_required(self):
        for receipt in ['source-sha.txt', 'source-tree.txt', 'go-version.txt',
                        'runtime-version.txt', 'rootless.txt', 'tests.jsonl',
                        'runtime-image-build-id.txt', 'runtime-image-id.txt',
                        'runtime-image-revision.txt', 'host-binary.sha256',
                        'image-binary.sha256', 'host-version.json', 'image-version.json',
                        'runtime-source-binding.json']:
            self.assertIn(receipt, self.native)
        self.assertIn('test "$(git rev-parse HEAD)" = "$GITHUB_SHA"', self.native)
        self.assertIn('TestAppBackupRestoreCLIRealDisasterRecovery', self.native)
        self.assertNotIn('actions/upload-artifact@', self.native)


if __name__=="__main__":
    unittest.main()
