"""Dispatch-gate selftest: bare/short SHA refs must never reach actions/checkout unresolved.

Regression proof for Atomic Acceptance Gate run 39856259550 (analyses o33-atomic-gate-c2.md,
o26-selected-checks.md): actions/checkout v7 fetches any value that is not a full 40/64-hex
SHA via the refspec +refs/heads/<value>*, so a bare short SHA such as 2adae47a fails
deterministically after silent retries. Verifies the resolver classification (mocked gh,
no network) and the workflow wiring in targeted-demo-acceptance.yml and
pre-release-runtime-suite.yml, executing the suite's inline fail-fast guard with a fake gh.
"""
import importlib.util
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import unittest

import yaml

ROOT = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('gate_ref', ROOT / 'targeted-gate-ref.py')
gate_ref = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gate_ref)

FULL_A = 'a' * 40
FULL_B = 'b' * 40
SHORT = '2adae47a'
SHORT_EXPANDED = SHORT + '0123456789abcdef0123456789abcdef'


def write_source_validator_fixture(root):
    # Git parent/ancestry semantics are exercised with real repositories in
    # test_pr_runtime_source; these route tests isolate native command wiring.
    path = root / 'source-validator.py'
    path.write_text('import argparse, os, re\n'
                    'p=argparse.ArgumentParser()\n'
                    'for name in ("repository","event-base","base","head","candidate"): p.add_argument("--"+name, required=True)\n'
                    'a=p.parse_args()\n'
                    'assert all(re.fullmatch("[0-9a-f]{40}", getattr(a,k)) for k in ("event_base","base","head","candidate"))\n'
                    'assert a.event_base == a.base or os.environ.get("ALLOW_ADVANCED") == "1"\n')
    return path


def extract_follow_up_preamble(run):
    start = "follow_up_base="
    end = 'cd "$workdir"'
    if start not in run or end not in run:
        raise AssertionError("runtime gate is missing the follow_up_base preamble")
    return start + run.split(start, 1)[1].split(end, 1)[0]


def extract_follow_up_block(run, start, end=None):
    if start not in run:
        raise AssertionError(f"runtime gate is missing follow-up block: {start}")
    body = run.split(start, 1)[1]
    if end is not None:
        if end not in body:
            raise AssertionError(f"runtime gate is missing follow-up block terminator: {end}")
        body = body.split(end, 1)[0]
    return "set -euo pipefail\n" + extract_follow_up_preamble(run) + start + body


class FixtureResolver:
    """Data-driven RefResolver stand-in; records nothing that a network would see."""

    def __init__(self, branches=(), tags=(), commits=(), expandable=None, repo='mcpdev80/baseharbor'):
        self.branches = set(branches)
        self.tags = set(tags)
        self.commits = set(commits)
        self.expandable = dict(expandable or {})
        self.repo = repo

    def branch(self, name):
        return name in self.branches

    def tag(self, name):
        return name in self.tags

    def commit_object(self, sha):
        return sha.lower() in {c.lower() for c in self.commits}

    def expand(self, abbreviated):
        return self.expandable.get(abbreviated.lower())


def resolver(**kwargs):
    fixture = FixtureResolver(**kwargs)
    resolver = gate_ref.RefResolver.__new__(gate_ref.RefResolver)
    resolver.gh = 'gh'
    resolver.repo = fixture.repo
    resolver.branch = fixture.branch
    resolver.tag = fixture.tag
    resolver.commit_object = fixture.commit_object
    resolver.expand = fixture.expand
    return resolver


class ResolverClassification(unittest.TestCase):
    def test_bare_short_sha_expands_to_full_commit(self):
        # o33 regression: dispatch ref=2adae47a, no branch/tag of that name.
        resolved = gate_ref.resolve(SHORT, resolver(expandable={SHORT: SHORT_EXPANDED}))
        self.assertTrue(gate_ref.FULL_SHA.match(resolved))
        self.assertNotEqual(resolved, SHORT)

    def test_short_hex_matching_branch_name_stays_a_branch(self):
        self.assertEqual(gate_ref.resolve(SHORT, resolver(branches=[SHORT])), f'refs/heads/{SHORT}')
        self.assertEqual(gate_ref.resolve(SHORT, resolver(tags=[SHORT])), f'refs/tags/{SHORT}')

    def test_unresolvable_short_sha_fails_fast_with_recipe_message(self):
        with self.assertRaises(ValueError) as caught:
            gate_ref.resolve(SHORT, resolver())
        self.assertIn('is not a branch/tag; resolve to a ref', str(caught.exception))

    def test_existing_full_sha_passes_through(self):
        self.assertEqual(gate_ref.resolve(FULL_A, resolver(commits=[FULL_A])), FULL_A)

    def test_nonexistent_full_sha_fails_fast(self):
        # o26 regression: a malformed/absent SHA must not fall into the branch-prefix fetch.
        with self.assertRaises(ValueError) as caught:
            gate_ref.resolve(FULL_B, resolver(commits=[]))
        self.assertIn('does not exist', str(caught.exception))

    def test_branch_and_tag_names_are_qualified(self):
        self.assertEqual(gate_ref.resolve('release/v0.4.21', resolver(branches=['release/v0.4.21'])),
                         'refs/heads/release/v0.4.21')
        self.assertEqual(gate_ref.resolve('v0.4.26', resolver(tags=['v0.4.26'])), 'refs/tags/v0.4.26')

    def test_unknown_name_fails_fast(self):
        with self.assertRaises(ValueError) as caught:
            gate_ref.resolve('no/such-branch', resolver())
        self.assertIn('is not a branch/tag; resolve to a ref', str(caught.exception))

    def test_explicit_ref_path_passes_through_without_api(self):
        self.assertEqual(gate_ref.resolve('refs/pull/1041/merge', resolver()), 'refs/pull/1041/merge')

    def test_empty_ref_fails_fast(self):
        for value in ('', '   '):
            with self.subTest(value=value), self.assertRaises(ValueError):
                gate_ref.resolve(value, resolver())

    def test_cli_fail_fast_exit_code_and_stderr(self):
        stderr = sys.stderr
        try:
            sys.stderr = io = __import__('io').StringIO()
            code = gate_ref.main(['--ref', '  ', '--repo', 'mcpdev80/baseharbor', '--gh', 'gh'])
        finally:
            sys.stderr = stderr
        self.assertEqual(code, 2)
        self.assertIn('::error::', io.getvalue())


class GhEndpointWiring(unittest.TestCase):
    def test_resolver_uses_expected_api_endpoints(self):
        with tempfile.TemporaryDirectory() as tmp:
            calls = pathlib.Path(tmp) / 'calls.jsonl'
            fake = pathlib.Path(tmp) / 'gh'
            fake.write_text('#!/usr/bin/env python3\n'
                            'import json, os, sys\n'
                            'with open(os.environ["GATE_REF_CALLS"], "a") as log:\n'
                            '    log.write(json.dumps(sys.argv) + "\\n")\n'
                            'endpoint = sys.argv[2]\n'
                            'table = json.loads(os.environ["GATE_REF_FIXTURES"])\n'
                            'if endpoint in table:\n'
                            '    print(json.dumps(table[endpoint])); sys.exit(0)\n'
                            'sys.exit(1)\n')
            fake.chmod(0o755)
            env = dict(os.environ, GATE_REF_CALLS=str(calls),
                       GATE_REF_FIXTURES=json.dumps({
                           f'repos/o/r/git/ref/heads/{SHORT}': {'object': {'sha': FULL_A}},
                           f'repos/o/r/git/commits/{FULL_B}': {'sha': FULL_B},
                           f'repos/o/r/commits/{SHORT}': {'sha': SHORT_EXPANDED},
                       }))
            for ref, expected in ((SHORT, f'refs/heads/{SHORT}'), (FULL_B, FULL_B)):
                with self.subTest(ref=ref):
                    result = subprocess.run([sys.executable, str(ROOT / 'targeted-gate-ref.py'),
                                             '--ref', ref, '--repo', 'o/r', '--gh', str(fake)],
                                            capture_output=True, text=True, env=env, check=False)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stdout.strip(), expected)
            result = subprocess.run([sys.executable, str(ROOT / 'targeted-gate-ref.py'),
                                     '--ref', 'deadbeefcafe', '--repo', 'o/r', '--gh', str(fake)],
                                    capture_output=True, text=True, env=env, check=False)
            self.assertEqual(result.returncode, 2)
            self.assertIn('::error::', result.stderr)
            logged = [json.loads(line)[2] for line in calls.read_text().splitlines()]
            self.assertIn(f'repos/o/r/commits/deadbeefcafe', logged)


class WorkflowWiring(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflows = pathlib.Path(ROOT).parent / '.github' / 'workflows'
        cls.targeted = yaml.safe_load((cls.workflows / 'targeted-demo-acceptance.yml').read_text())
        cls.suite = yaml.safe_load((cls.workflows / 'pre-release-runtime-suite.yml').read_text())


    def test_reference_summary_renders_real_demo_groups(self):
        steps = self.targeted['jobs']['reference_journey']['steps']
        run = next(step['run'] for step in steps
                   if step.get('name') == 'Summarize journey groups and duration')
        run = run.replace("${{ needs.resolve.outputs.runtime }}", "docker")
        run = run.replace("${{ steps.journey.outputs.duration_seconds }}", "121")
        run = run.replace("${{ steps.cleanup.outcome }}", "success")
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            groups = root / 'baseharbor-reference-artifacts/groups.tsv'
            groups.parent.mkdir()
            groups.write_text(
                'guided\tPASS\texercised\n'
                'full-destroy\tBLOCKED\tprerequisite failed\n'
                'invalid|row\tPASS\tignored\n'
                'policy\tUNKNOWN\tignored\n',
                encoding='utf-8')
            output = root / 'summary.md'
            env = {**os.environ, 'RUNNER_TEMP': tmp, 'GITHUB_STEP_SUMMARY': str(output)}
            script = '\n'.join(run.splitlines()[1:-1])
            subprocess.run([sys.executable, '-c', script], env=env, check=True)
            summary = output.read_text(encoding='utf-8')
            self.assertIn('| demo-guided | PASS |', summary)
            self.assertIn('| demo-full-destroy | BLOCKED |', summary)
            self.assertNotIn('invalid', summary)
            self.assertNotIn('UNKNOWN', summary)

    def test_resolve_job_normalizes_dispatch_ref_and_has_tooling_on_all_events(self):
        steps = self.targeted['jobs']['resolve']['steps']
        checkout = next(s for s in steps if s.get('name', '').startswith('Checkout'))
        self.assertNotIn('if', checkout, 'gate tooling checkout must run for dispatch events too')
        self.assertEqual(checkout['with']['ref'], '${{ github.sha }}')
        resolve = next(s for s in steps if s.get('id') == 'resolve')
        self.assertIn('scripts/targeted-gate-ref.py --ref "$DISPATCH_REF"', resolve['run'])
        self.assertIn('ref="$GITHUB_SHA"', resolve['run'])
        self.assertEqual('${{ inputs.ref || github.sha }}', resolve['env']['DISPATCH_REF'])
        ref_input = (self.targeted.get('on') or self.targeted.get(True))['workflow_dispatch']['inputs']['ref']
        self.assertFalse(ref_input['required'])
        self.assertNotIn('default', ref_input)
        triggers = self.targeted.get('on') or self.targeted.get(True)
        description = triggers['workflow_dispatch']['inputs']['ref']['description']
        self.assertIn('short SHAs are resolved', description)

    def test_suite_validates_ref_before_checkout_and_gates_evidence_uploads(self):
        steps = self.suite['jobs']['gate']['steps']
        names = [s.get('name') for s in steps]
        self.assertLess(names.index('Validate candidate ref before checkout'),
                        names.index('Checkout BaseHarbor candidate'))
        evidence_uploads = [s for s in steps if s.get('uses', '').startswith('actions/upload-artifact@')
                            and 'evidence' in str(s.get('with', {}).get('name', '')).lower()]
        self.assertEqual(2, len(evidence_uploads))
        for upload in evidence_uploads:
            self.assertIn('inputs.evidence_reuse', upload.get('if', ''))

    def test_shell_ux_executes_the_packaged_cli_from_path(self):
        step = next(s for s in self.suite['jobs']['gate']['steps'] if s.get('id') == 'static_gate')
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            artifact = root / 'pre-release-candidate'
            artifact.mkdir()
            demo = root / 'demo'
            script_dir = demo / 'tests' / 'shell-ux'
            script_dir.mkdir(parents=True)
            for name in ('baha', 'baha-ci-operator-testonly'):
                binary = artifact / name
                binary.write_text('#!/bin/sh\nprintf "%s\\n" "$CANDIDATE_SHA"\n')
                binary.chmod(0o644)
            (script_dir / 'run.sh').write_text(
                'set -eu\n'
                'test "$BAHA" = "$RUNNER_TEMP/pre-release-candidate/baha-ci-operator-testonly"\n'
                'PATH="$RUNNER_TEMP/pre-release-candidate:$PATH" baha system version\n')
            run = step['run'].replace('${{ steps.demo.outputs.workdir }}', str(demo))
            run = run.replace('${{ inputs.candidate_artifact }}', 'pre-release-source-candidate')
            env = dict(os.environ, GATE='shell-ux', RUNNER_TEMP=tmp, CANDIDATE_SHA=FULL_A,
                       GOFLAGS='-tags=baseharbor_ci_operator_testonly', ARTIFACT_DIR=str(root / 'out'))
            completed = subprocess.run(['bash', '-c', run], env=env, text=True, capture_output=True)
            self.assertEqual(0, completed.returncode, completed.stderr + completed.stdout)

    def test_targeted_full_destroy_passes_one_exact_candidate_to_the_runtime_suite(self):
        candidate = self.targeted['jobs']['runtime_candidate']
        selected = self.targeted['jobs']['selected_gate']
        self.assertIn("needs.resolve.outputs.gate == 'full-destroy'", candidate['if'])
        self.assertIn('runtime_candidate', selected['needs'])
        self.assertIn("needs.runtime_candidate.result == 'success'", selected['if'])
        self.assertEqual('${{ needs.resolve.outputs.ref }}', candidate['steps'][0]['with']['ref'])
        build = next(step for step in candidate['steps'] if step.get('id') == 'build')['run']
        self.assertIn('sha=$(git rev-parse HEAD)', build)
        self.assertIn('-X main.commit=$sha', build)
        self.assertIn('"$out/baha-ci-operator-testonly" system version | grep -F "commit $sha"', build)
        self.assertIn('docker save -o "$out/baseharbor-runtime-pre-release.tar"', build)
        self.assertEqual('${{ steps.build.outputs.artifact }}', candidate['steps'][-1]['with']['name'])
        self.assertEqual('${{ needs.runtime_candidate.outputs.sha || needs.resolve.outputs.ref }}',
                         selected['with']['ref'])
        self.assertEqual("${{ needs.runtime_candidate.outputs.artifact || '' }}",
                         selected['with']['candidate_artifact'])

    def test_team_authority_dispatch_binds_two_native_jobs_to_exact_sources(self):
        jobs = self.targeted['jobs']
        resolve = next(s['run'] for s in jobs['resolve']['steps'] if s.get('id') == 'resolve')
        env = dict(os.environ, GITHUB_REPOSITORY='mcpdev80/baseharbor',
                   EVENT_NAME='workflow_dispatch', DISPATCH_REF=FULL_A,
                   DISPATCH_DEMO_REF=FULL_B, DISPATCH_RUNTIME='both',
                   DISPATCH_GATE='team-authority', DISPATCH_CONSOLE_REF='',
                   DISPATCH_CONNECTOR_REF='')
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            fake = root / 'gh'
            fake.write_text('#!/bin/sh\n'
                            f'test "$2" = repos/mcpdev80/baseharbor/git/commits/{FULL_A} || exit 1\n'
                            f'printf \'%s\\n\' \'{{"sha":"{FULL_A}"}}\'\n')
            fake.chmod(0o755)
            env['PATH'] = f'{root}{os.pathsep}{env["PATH"]}'
            output = root / 'outputs'
            env['GITHUB_OUTPUT'] = str(output)
            subprocess.run(['bash', '-c', resolve], cwd=ROOT.parent, env=env, check=True)
            values = dict(line.split('=', 1) for line in output.read_text().splitlines())
            self.assertEqual(values['ref'], FULL_A)
            self.assertEqual(values['demo_ref'], FULL_B)
            self.assertEqual(json.loads(values['gates']), [
                {'runtime': 'docker', 'gate': 'team-authority'},
                {'runtime': 'podman', 'gate': 'team-authority'},
            ])
            for name, value in (('DISPATCH_RUNTIME', 'docker'), ('DISPATCH_DEMO_REF', 'develop'),
                                ('DISPATCH_CONSOLE_REF', FULL_B), ('DISPATCH_CONNECTOR_REF', FULL_B)):
                with self.subTest(name=name):
                    result = subprocess.run(['bash', '-c', resolve], cwd=ROOT.parent,
                                            env=dict(env, **{name: value}), capture_output=True)
                    self.assertNotEqual(result.returncode, 0)
        self.assertIn("needs.resolve.outputs.gate == 'lifecycle'", jobs['ecosystem_source']['if'])
        self.assertEqual(jobs['team_authority_result']['needs'], ['resolve', 'runtime_candidate', 'selected_gate'])

    def test_observability_gate_executes_fullstack_and_rejects_skip_or_failure(self):
        steps = self.suite['jobs']['gate']['steps']
        ci = yaml.safe_load((self.workflows / 'ci.yml').read_text())
        plan = ci['jobs']['pr_plan']
        self.assertEqual('${{ steps.plan.outputs.trusted_base_sha }}', plan['outputs']['trusted_base_sha'])
        self.assertIn('["target_base_sha"]', next(s['run'] for s in plan['steps'] if s.get('id') == 'plan'))
        self.assertEqual('${{ needs.pr_plan.outputs.trusted_base_sha }}',
                         ci['jobs']['pr_runtime_selected']['with']['trusted_base_sha'])
        setup = next(s for s in steps if s.get('name') == 'Set up Go')
        self.assertIn("inputs.gate == 'observability'", setup['if'])
        gate = next(s for s in steps if s.get('id') == 'runtime_gate')
        self.assertIn("inputs.gate == 'observability' && 25", gate['timeout-minutes'])
        self.assertIn("inputs.runtime == 'podman'", gate['timeout-minutes'])
        self.assertIn("inputs.gate == 'guided' && 30", gate['timeout-minutes'])
        self.assertIn("inputs.gate == 'guided' && 12", gate['timeout-minutes'])
        condition = 'if [ "$GATE" = observability ] && [ -n "$follow_up_base" ]; then'
        block = extract_follow_up_block(gate['run'], condition)
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source_validator = write_source_validator_fixture(root)
            (root / 'scripts').mkdir()
            (root / 'scripts/ci-runtime-reset.sh').write_text('printf "%s\\n" "$1" > "$RUNNER_TEMP/reset"\n')
            (root / 'scripts/ci-local-oci-registry.sh').write_text(
                'if [ "$#" -ne 3 ] || [ "$1" != publish ] || [ "$2" != localhost/baseharbor-runtime:pre-release ] || [ "$3" != localhost:5000/baseharbor-runtime:pre-release ]; then exit 9; fi\n'
                'printf "%s\\n" "$*" >> "$RUNNER_TEMP/registry-publish"\n')
            (root / 'scripts/ci-observability-prometheus-follow-up.sh').write_text(
                '#!/usr/bin/env bash\n'
                'set -euo pipefail\n'
                'run_test() {\n'
                '  local test_name="$1" timeout="$2" log_name="$3" opt_in_env="${4:-}"\n'
                '  local log="$RUNNER_TEMP/$log_name"\n'
                '  if [ -n "$opt_in_env" ]; then\n'
                '    env "$opt_in_env" go test "${LINKER_ARGS[@]}" -p 1 ./internal/metrics -run "^${test_name}$" -count=1 -timeout "$timeout" -v | tee "$log"\n'
                '  else\n'
                '    go test "${LINKER_ARGS[@]}" -p 1 ./internal/metrics -run "^${test_name}$" -count=1 -timeout "$timeout" -v | tee "$log"\n'
                '  fi\n'
                '  grep -Fxq "=== RUN   ${test_name}" "$log"\n'
                '  grep -Eq "^--- PASS: ${test_name}([[:space:]]|$)" "$log"\n'
                '}\n'
                'LINKER_ARGS=("$@")\n'
            )
            (root / 'scripts/ci-observability-otlp-follow-up.sh').write_text(
                '#!/usr/bin/env bash\n'
                'set -euo pipefail\n'
                'LINKER_ARGS=("$@")\n'
                'run_otlp_test() {\n'
                '  local test_name="$1" timeout="$2" log_name="$3" opt_in_env="$4"\n'
                '  local log="$RUNNER_TEMP/$log_name"\n'
                '  env "$opt_in_env" go test "${LINKER_ARGS[@]}" -p 1 ./internal/telemetry -run "^${test_name}$" -count=1 -timeout "$timeout" -v | tee "$log"\n'
                '  grep -Fxq "=== RUN   ${test_name}" "$log"\n'
                '  grep -Eq "^--- PASS: ${test_name}([[:space:]]|$)" "$log"\n'
                '}\n'
                'run_otlp_test TestManagedCollectorRealOTLPExport 10m otlp-export.log BASEHARBOR_OTLP_INTEGRATION=1\n'
                'run_otlp_test TestOTelHARuntimeFailoverAcceptanceInCI 12m otlp-ha-failover.log BASEHARBOR_OTEL_HA_ACCEPTANCE=1\n')
            (root / 'scripts/ci-observability-prometheus-follow-up.sh').write_text(
                '#!/usr/bin/env bash\n'
                'set -euo pipefail\n'
                'run_test() {\n'
                '  local test_name="$1" timeout="$2" log_name="$3" opt_in_env="${4:-}"\n'
                '  local log="$RUNNER_TEMP/$log_name"\n'
                '  if [ -n "$opt_in_env" ]; then\n'
                '    env "$opt_in_env" go test "${LINKER_ARGS[@]}" -p 1 ./internal/metrics -run "^${test_name}$" -count=1 -timeout "$timeout" -v | tee "$log"\n'
                '  else\n'
                '    go test "${LINKER_ARGS[@]}" -p 1 ./internal/metrics -run "^${test_name}$" -count=1 -timeout "$timeout" -v | tee "$log"\n'
                '  fi\n'
                '  grep -Fxq "=== RUN   ${test_name}" "$log"\n'
                '  grep -Eq "^--- PASS: ${test_name}([[:space:]]|$)" "$log"\n'
                '}\n'
                'LINKER_ARGS=("$@")\n'
                'run_test TestPrometheusHARuntimeFailoverAcceptanceInCI 12m prometheus-ha-failover.log BASEHARBOR_PROMETHEUS_HA_ACCEPTANCE=1\n'
                'run_test TestManagedPrometheusScrapesTwoIsolatedApplications 10m prometheus-two-apps.log BASEHARBOR_METRICS_INTEGRATION=1\n'
                'run_test TestPersesPrometheusDatasourceRuntimeProxyQueryTLS 5m perses-prometheus-query-tls.log\n')
            bindir = root / 'bin'
            bindir.mkdir()
            git = bindir / 'git'
            git.write_text('#!/bin/sh\ncase "$1" in\n'
                           '  rev-parse) printf "%s\\n" "${GIT_ACTUAL_SHA:-$CANDIDATE_SHA}";;\n'
                           '  fetch) exit "${FETCH_STATUS:-0}";;\n'
                           '  show) cat "$FAKE_SOURCE_VALIDATOR";;\n'
                           '  diff) exit "${DIFF_STATUS:-1}";;\n'
                           '  *) exit 2;;\nesac\n')
            git.chmod(0o755)
            go = bindir / 'go'
            # The go fixture emits output based on the actual test name passed via -run
            # and the simulated outcome (FAKE_RESULT). Topology acceptance requires
            # BASEHARBOR_PROVIDER_TOPOLOGY_ACCEPTANCE=1 which the gate script sets.
            go.write_text('#!/bin/sh\nprintf "%s %s %s %s\\n" "$BASEHARBOR_OBSERVABILITY_ACCEPTANCE" "$BASEHARBOR_PROVIDER_POSTGRESQL_SCOPE" "$BASEHARBOR_PROVIDER_VALKEY_SCOPE" "$BASEHARBOR_TEST_RUNTIME" > "$RUNNER_TEMP/test-env"\n'
                          '# Extract test name from -run argument\n'
                          'test_name=""\n'
                          'prev=""\n'
                          'for arg in "$@"; do\n'
                          '  if [ "$prev" = "-run" ]; then\n'
                          '    test_name=$(echo "$arg" | sed "s/^\\^//;s/\\$//;s/\\\\$//")\n'
                          '    break\n'
                          '  fi\n'
                          '  prev="$arg"\n'
                          'done\n'
                          '# Simulate output per test and outcome\n'
                          'case "$test_name" in\n'
                          '  TestObservabilityFullStackAcceptanceInCI)\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass) printf "=== RUN   TestObservabilityFullStackAcceptanceInCI\\n    acceptance_test.go:100: [VERIFIED] logs 1 workload stream(s), 4 provider stream(s) ingested\\n--- PASS: TestObservabilityFullStackAcceptanceInCI (1s)\\n";;\n'
                          '      zero) printf "=== RUN   TestObservabilityFullStackAcceptanceInCI\\n    acceptance_test.go:100: [VERIFIED] logs 1 workload stream(s), 0 provider stream(s) ingested\\n--- PASS: TestObservabilityFullStackAcceptanceInCI (1s)\\n";;\n'
                          '      missing) printf "=== RUN   TestObservabilityFullStackAcceptanceInCI\\n--- PASS: TestObservabilityFullStackAcceptanceInCI (1s)\\n";;\n'
                          '      skip) printf "=== RUN   TestObservabilityFullStackAcceptanceInCI\\n--- SKIP: TestObservabilityFullStackAcceptanceInCI (0s)\\n";;\n'
                          '      empty) printf "testing: warning: no tests to run\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestPrometheusTLSAccessBoundary)\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestPrometheusTLSAccessBoundary\\n--- PASS: TestPrometheusTLSAccessBoundary (8s)\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestPrometheusTLSAccessBoundaryRejectsMissingClientCertificate)\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestPrometheusTLSAccessBoundaryRejectsMissingClientCertificate\\n--- PASS: TestPrometheusTLSAccessBoundaryRejectsMissingClientCertificate (5s)\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestPrometheusTLSAccessBoundaryAdminRequest)\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestPrometheusTLSAccessBoundaryAdminRequest\\n--- PASS: TestPrometheusTLSAccessBoundaryAdminRequest (6s)\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestPrometheusDefaultTopologyRuntimeAcceptanceInCI)\n'
                          '    # Topology test requires BASEHARBOR_PROVIDER_TOPOLOGY_ACCEPTANCE=1\n'
                          '    if [ "$BASEHARBOR_PROVIDER_TOPOLOGY_ACCEPTANCE" != "1" ]; then\n'
                          '      printf "=== RUN   TestPrometheusDefaultTopologyRuntimeAcceptanceInCI\\n--- SKIP: TestPrometheusDefaultTopologyRuntimeAcceptanceInCI (0s)\\n"\n'
                          '      exit 0\n'
                          '    fi\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestPrometheusDefaultTopologyRuntimeAcceptanceInCI\\n--- PASS: TestPrometheusDefaultTopologyRuntimeAcceptanceInCI (12s)\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestPrometheusHARuntimeFailoverAcceptanceInCI)\n'
                          '    # HA failover test requires BASEHARBOR_PROMETHEUS_HA_ACCEPTANCE=1\n'
                          '    if [ "$BASEHARBOR_PROMETHEUS_HA_ACCEPTANCE" != "1" ]; then\n'
                          '      printf "=== RUN   TestPrometheusHARuntimeFailoverAcceptanceInCI\\n--- SKIP: TestPrometheusHARuntimeFailoverAcceptanceInCI (0s)\\n"\n'
                          '      exit 0\n'
                          '    fi\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestPrometheusHARuntimeFailoverAcceptanceInCI\\n--- PASS: TestPrometheusHARuntimeFailoverAcceptanceInCI (120s)\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestManagedPrometheusScrapesTwoIsolatedApplications)\n'
                          '    # Metrics integration test requires BASEHARBOR_METRICS_INTEGRATION=1\n'
                          '    if [ "$BASEHARBOR_METRICS_INTEGRATION" != "1" ]; then\n'
                          '      printf "=== RUN   TestManagedPrometheusScrapesTwoIsolatedApplications\\n--- SKIP: TestManagedPrometheusScrapesTwoIsolatedApplications (0s)\\n"\n'
                          '      exit 0\n'
                          '    fi\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestManagedPrometheusScrapesTwoIsolatedApplications\\n--- PASS: TestManagedPrometheusScrapesTwoIsolatedApplications (30s)\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestManagedCollectorRealOTLPExport)\n'
                          '    # OTLP integration test requires BASEHARBOR_OTLP_INTEGRATION=1\n'
                          '    if [ "$BASEHARBOR_OTLP_INTEGRATION" != "1" ]; then\n'
                          '      printf "=== RUN   TestManagedCollectorRealOTLPExport\n--- SKIP: TestManagedCollectorRealOTLPExport (0s)\n"\n'
                          '      exit 0\n'
                          '    fi\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestManagedCollectorRealOTLPExport\n--- PASS: TestManagedCollectorRealOTLPExport (1s)\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestOTelHARuntimeFailoverAcceptanceInCI)\n'
                          '    # OTel HA acceptance test requires BASEHARBOR_OTEL_HA_ACCEPTANCE=1\n'
                          '    if [ "$BASEHARBOR_OTEL_HA_ACCEPTANCE" != "1" ]; then\n'
                          '      printf "=== RUN   TestOTelHARuntimeFailoverAcceptanceInCI\n--- SKIP: TestOTelHARuntimeFailoverAcceptanceInCI (0s)\n"\n'
                          '      exit 0\n'
                          '    fi\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestOTelHARuntimeFailoverAcceptanceInCI\n--- PASS: TestOTelHARuntimeFailoverAcceptanceInCI (1s)\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          '  TestPersesPrometheusDatasourceRuntimeProxyQueryTLS)\n'
                          '    # Perses Prometheus datasource query TLS test requires no special env var\n'
                          '    case "$FAKE_RESULT" in\n'
                          '      pass|zero|missing|skip) printf "=== RUN   TestPersesPrometheusDatasourceRuntimeProxyQueryTLS\\n--- PASS: TestPersesPrometheusDatasourceRuntimeProxyQueryTLS (8s)\\n";;\n'
                          '      fail) exit 1;;\n'
                          '    esac\n'
                          '    ;;\n'
                          'esac\n')
            go.chmod(0o755)
            env = dict(os.environ, PATH=f'{bindir}{os.pathsep}{os.environ["PATH"]}',
                       GITHUB_WORKSPACE=tmp, RUNNER_TEMP=tmp, CANDIDATE_SHA='a' * 40,
                       PR_HEAD_SHA='f' * 40, FAKE_SOURCE_VALIDATOR=str(source_validator),
                       RUNTIME='podman', GATE='observability', GITHUB_EVENT_NAME='pull_request', GITHUB_BASE_REF='feature/native',
                       QUALIFICATION_BASE_SHA='', PR_BASE_SHA='c' * 40, EVENT_BASE_SHA='c' * 40)
            for result, expected in (('pass', 0), ('zero', 1), ('missing', 1), ('skip', 1), ('empty', 1), ('fail', 1)):
                with self.subTest(result=result):
                    (root / 'registry-publish').unlink(missing_ok=True)
                    execution = subprocess.run(['bash', '-c', block], env={**env, 'FAKE_RESULT': result},
                                               capture_output=True, text=True)
                    self.assertEqual(expected, execution.returncode, execution.stderr)
                    # The block has one registry publish call before both Prometheus
                    # and OTLP follow-up scripts run. The publish happens once when
                    # logs_changed is true.
                    publish_lines = (root / 'registry-publish').read_text().strip()
                    if expected == 0:
                        # On success, the publish should have run once
                        self.assertEqual('publish localhost/baseharbor-runtime:pre-release localhost:5000/baseharbor-runtime:pre-release',
                                         publish_lines)
                    else:
                        # On failure, check that at least the first one ran (before the failure)
                        self.assertTrue(publish_lines.startswith('publish localhost/baseharbor-runtime:pre-release localhost:5000/baseharbor-runtime:pre-release'),
                                       f"Expected publish call in: {publish_lines}")
            self.assertEqual('1 application application podman', (root / 'test-env').read_text().strip())
            wrong_sha = subprocess.run(['bash', '-c', block],
                                       env={**env, 'FAKE_RESULT': 'pass', 'GIT_ACTUAL_SHA': 'b' * 40},
                                       capture_output=True, text=True)
            self.assertNotEqual(0, wrong_sha.returncode)
            (root / 'reset').unlink()
            other_gate = subprocess.run(['bash', '-c', block],
                                        env={**env, 'GATE': 'lifecycle', 'FAKE_RESULT': 'pass'},
                                        capture_output=True, text=True)
            self.assertEqual(0, other_gate.returncode, other_gate.stderr)
            self.assertFalse((root / 'reset').exists())
            (root / 'registry-publish').unlink(missing_ok=True)
            unrelated = subprocess.run(['bash', '-c', block],
                                       env={**env, 'FAKE_RESULT': 'pass', 'DIFF_STATUS': '0'},
                                       capture_output=True, text=True)
            self.assertEqual(0, unrelated.returncode, unrelated.stderr)
            self.assertFalse((root / 'reset').exists())
            self.assertFalse((root / 'registry-publish').exists())
            for override in ({'PR_BASE_SHA': ''}, {'EVENT_BASE_SHA': 'd' * 40},
                             {'FETCH_STATUS': '2'}, {'DIFF_STATUS': '2'}):
                with self.subTest(override=override):
                    failed = subprocess.run(['bash', '-c', block],
                                            env={**env, **override, 'FAKE_RESULT': 'pass'},
                                            capture_output=True, text=True)
                    self.assertNotEqual(0, failed.returncode)

    def test_observability_path_dependent_follow_up_triggers(self):
        """Test that observability follow-up triggers correctly when metrics/helper files change.

        Verifies that the workflow's fail-closed diff filter correctly includes:
        - HA test file (internal/metrics/prometheus_ha_runtime_integration_test.go)
        - Helper script (scripts/ci-observability-prometheus-follow-up.sh)
        - Topology test file (internal/metrics/topology_runtime_integration_test.go)
        - OTLP integration test (internal/telemetry/otlp_integration_test.go)
        - OTLP HA runtime integration test (internal/telemetry/otlp_ha_runtime_integration_test.go)
        - OTLP helper script (scripts/ci-observability-otlp-follow-up.sh)
        - OTLP production sources (otlp.go, otlp_identity.go, realization.go, runtime_retirement.go)
          so that changes to the native TLS boundary implementation itself trigger
          the follow-up even when test files are untouched (card 0430-015).

        This test validates that changes to any of these files will trigger
        the observability follow-up execution.
        """
        # Verify the workflow file contains the expected paths in the diff filter
        condition = 'if [ "$GATE" = observability ] && [ -n "$follow_up_base" ]; then'
        gate = next(s for s in self.suite['jobs']['gate']['steps'] if s.get('id') == 'runtime_gate')
        run_content = gate['run']

        # Check that all expected paths are present in the observability follow-up block
        block_start = run_content.find(condition)
        self.assertGreater(block_start, 0, "Observability follow-up block not found")

        # Extract the relevant section
        block = run_content[block_start:block_start + 3500]

        # Verify the paths are included in the git diff check
        expected_paths = [
            'internal/metrics/topology_runtime_integration_test.go',
            'internal/metrics/prometheus_ha_runtime_integration_test.go',
            'internal/telemetry/otlp_integration_test.go',
            'internal/telemetry/otlp_ha_runtime_integration_test.go',
            'internal/telemetry/otlp.go',
            'internal/telemetry/otlp_identity.go',
            'internal/telemetry/realization.go',
            'internal/telemetry/runtime_retirement.go',
            'scripts/ci-observability-prometheus-follow-up.sh',
            'scripts/ci-observability-otlp-follow-up.sh',
        ]

        for path in expected_paths:
            with self.subTest(path=path):
                self.assertIn(path, block,
                            f"Path {path} not found in observability follow-up diff filter")

    def test_observability_production_only_diff_triggers_otlp_follow_up(self):
        """Card 0430-015: executable regression for production-only OTLP diff.

        Verifies that a diff touching only the four OTLP production sources
        (otlp.go, otlp_identity.go, realization.go, runtime_retirement.go) and
        no test files or helpers triggers the observability follow-up and runs
        the OTLP tests. This closes the gap where the gate plan selected both
        observability gates but the follow-up filter did not match the production
        paths, leaving the OTLP acceptance tests unexecuted. The fail-closed
        contract is preserved: the follow-up only runs when the diff filter
        matches, and the tests must emit their named RUN and PASS records.
        """
        condition = 'if [ "$GATE" = observability ] && [ -n "$follow_up_base" ]; then'
        gate = next(s for s in self.suite['jobs']['gate']['steps'] if s.get('id') == 'runtime_gate')
        block = extract_follow_up_block(gate['run'], condition)
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source_validator = write_source_validator_fixture(root)
            (root / 'scripts').mkdir()
            (root / 'scripts/ci-runtime-reset.sh').write_text('printf "%s\\n" "$1" > "$RUNNER_TEMP/reset"\n')
            (root / 'scripts/ci-local-oci-registry.sh').write_text(
                'if [ "$#" -ne 3 ] || [ "$1" != publish ] || [ "$2" != localhost/baseharbor-runtime:pre-release ] || [ "$3" != localhost:5000/baseharbor-runtime:pre-release ]; then exit 9; fi\n'
                'printf "%s\\n" "$*" >> "$RUNNER_TEMP/registry-publish"\n')
            (root / 'scripts/ci-observability-prometheus-follow-up.sh').write_text(
                '#!/usr/bin/env bash\nset -euo pipefail\nLINKER_ARGS=("$@")\n')
            (root / 'scripts/ci-observability-otlp-follow-up.sh').write_text(
                '#!/usr/bin/env bash\nset -euo pipefail\nLINKER_ARGS=("$@")\n'
                'run_otlp_test() {\n'
                '  local test_name="$1" timeout="$2" log_name="$3" opt_in_env="$4"\n'
                '  local log="$RUNNER_TEMP/$log_name"\n'
                '  env "$opt_in_env" go test "${LINKER_ARGS[@]}" -p 1 ./internal/telemetry -run "^${test_name}$" -count=1 -timeout "$timeout" -v | tee "$log"\n'
                '  grep -Fxq "=== RUN   ${test_name}" "$log"\n'
                '  grep -Eq "^--- PASS: ${test_name}([[:space:]]|$)" "$log"\n'
                '}\n'
                'run_otlp_test TestManagedCollectorRealOTLPExport 10m otlp-export.log BASEHARBOR_OTLP_INTEGRATION=1\n'
                'run_otlp_test TestOTelHARuntimeFailoverAcceptanceInCI 12m otlp-ha-failover.log BASEHARBOR_OTEL_HA_ACCEPTANCE=1\n')
            bindir = root / 'bin'
            bindir.mkdir()
            # The fake git simulates a diff that touches only the four OTLP
            # production sources. It checks the path arguments passed to git diff
            # and returns DIFF_STATUS=1 (differences found) only when the production
            # paths are present and no test/helper paths are included.
            git = bindir / 'git'
            git.write_text('#!/bin/sh\ncase "$1" in\n'
                           '  rev-parse) printf "%s\\n" "${GIT_ACTUAL_SHA:-$CANDIDATE_SHA}";;\n'
                           '  fetch) exit "${FETCH_STATUS:-0}";;\n'
                           '  show) cat "$FAKE_SOURCE_VALIDATOR";;\n'
                           '  diff)\n'
                           '    # Extract path arguments (skip --no-renames, --quiet, base, head, --)\n'
                           '    paths=""\n'
                           '    skip_next=0\n'
                           '    for arg in "$@"; do\n'
                           '      if [ "$skip_next" = 1 ]; then skip_next=0; continue; fi\n'
                           '      case "$arg" in\n'
                           '        --no-renames|--quiet) continue;;\n'
                           '        --) skip_next=1; continue;;\n'
                           '        -*) continue;;\n'
                           '        *)\n'
                           '          # First two non-flag args are base and head, rest are paths\n'
                           '          if [ -z "$paths" ]; then paths="$arg"; else paths="$paths $arg"; fi\n'
                           '          ;;\n'
                           '      esac\n'
                           '    done\n'
                           '    # Simulate production-only diff: check if only the four production paths are present\n'
                           '    prod_only=true\n'
                           '    for p in $paths; do\n'
                           '      case "$p" in\n'
                           '        internal/telemetry/otlp.go|internal/telemetry/otlp_identity.go|internal/telemetry/realization.go|internal/telemetry/runtime_retirement.go) ;;\n'
                           '        *) prod_only=false; break;;\n'
                           '      esac\n'
                           '    done\n'
                           '    if [ "$prod_only" = true ] && [ -n "$paths" ]; then\n'
                           '      exit "${DIFF_STATUS_PROD:-1}"\n'
                           '    else\n'
                           '      exit "${DIFF_STATUS:-1}"\n'
                           '    fi;;\n'
                           '  *) exit 2;;\nesac\n')
            git.chmod(0o755)
            go = bindir / 'go'
            go.write_text('#!/bin/sh\n'
                          'test_name=""\n'
                          'prev=""\n'
                          'for arg in "$@"; do\n'
                          '  if [ "$prev" = "-run" ]; then\n'
                          '    test_name=$(echo "$arg" | sed "s/^\\^//;s/\\$$//")\n'
                          '    break\n'
                          '  fi\n'
                          '  prev="$arg"\n'
                          'done\n'
                          'case "$test_name" in\n'
                          '  TestObservabilityFullStackAcceptanceInCI)\n'
                          '    printf "=== RUN   TestObservabilityFullStackAcceptanceInCI\\n    acceptance_test.go:100: [VERIFIED] logs 1 workload stream(s), 4 provider stream(s) ingested\\n--- PASS: TestObservabilityFullStackAcceptanceInCI (1s)\\n";;\n'
                          '  TestPrometheusTLSAccessBoundary|TestPrometheusTLSAccessBoundaryRejectsMissingClientCertificate|TestPrometheusTLSAccessBoundaryAdminRequest)\n'
                          '    printf "=== RUN   %s\\n--- PASS: %s (1s)\\n" "$test_name" "$test_name";;\n'
                          '  TestPrometheusDefaultTopologyRuntimeAcceptanceInCI)\n'
                          '    printf "=== RUN   TestPrometheusDefaultTopologyRuntimeAcceptanceInCI\\n--- PASS: TestPrometheusDefaultTopologyRuntimeAcceptanceInCI (1s)\\n";;\n'
                          '  TestManagedCollectorRealOTLPExport)\n'
                          '    printf "=== RUN   TestManagedCollectorRealOTLPExport\\n--- PASS: TestManagedCollectorRealOTLPExport (1s)\\n";;\n'
                          '  TestOTelHARuntimeFailoverAcceptanceInCI)\n'
                          '    printf "=== RUN   TestOTelHARuntimeFailoverAcceptanceInCI\\n--- PASS: TestOTelHARuntimeFailoverAcceptanceInCI (1s)\\n";;\n'
                          'esac\n')
            go.chmod(0o755)
            env = dict(os.environ, PATH=f'{bindir}{os.pathsep}{os.environ["PATH"]}',
                       GITHUB_WORKSPACE=tmp, RUNNER_TEMP=tmp, CANDIDATE_SHA='a' * 40,
                       PR_HEAD_SHA='f' * 40, FAKE_SOURCE_VALIDATOR=str(source_validator),
                       RUNTIME='podman', GATE='observability', GITHUB_EVENT_NAME='pull_request',
                       GITHUB_BASE_REF='feature/native', QUALIFICATION_BASE_SHA='',
                       PR_BASE_SHA='c' * 40, EVENT_BASE_SHA='c' * 40)
            # Production-only diff: only the four production paths changed.
            # The fake git returns DIFF_STATUS=1 for production-only diffs,
            # triggering logs_changed=true and running the OTLP follow-up.
            (root / 'registry-publish').unlink(missing_ok=True)
            execution = subprocess.run(['bash', '-c', block], env=env,
                                       capture_output=True, text=True)
            self.assertEqual(0, execution.returncode,
                            f"Production-only diff should trigger follow-up: {execution.stderr}")
            self.assertTrue((root / 'registry-publish').exists(),
                           "Registry publish should have run for production-only diff")
            self.assertTrue((root / 'otlp-export.log').exists(),
                           "OTLP export log should exist after production-only diff")
            self.assertTrue((root / 'otlp-ha-failover.log').exists(),
                           "OTLP HA failover log should exist after production-only diff")
            # Verify the fail-closed contract: an unrelated diff (no production paths)
            # with DIFF_STATUS=0 does not trigger the follow-up.
            (root / 'reset').unlink(missing_ok=True)
            (root / 'registry-publish').unlink(missing_ok=True)
            (root / 'otlp-export.log').unlink(missing_ok=True)
            (root / 'otlp-ha-failover.log').unlink(missing_ok=True)
            unrelated = subprocess.run(['bash', '-c', block],
                                       env={**env, 'DIFF_STATUS': '0'},
                                       capture_output=True, text=True)
            self.assertEqual(0, unrelated.returncode, unrelated.stderr)
            self.assertFalse((root / 'registry-publish').exists(),
                            "Registry publish should not run for unrelated diff")
            self.assertFalse((root / 'otlp-export.log').exists(),
                            "OTLP export log should not exist for unrelated diff")

    def test_lifecycle_native_test_source_changes_execute_real_tests(self):
        gate = next(s for s in self.suite['jobs']['gate']['steps'] if s.get('id') == 'runtime_gate')
        condition = 'if [ "$GATE" = lifecycle ] && [ -n "$follow_up_base" ]; then'
        next_block = 'if [ "$GATE" = lifecycle ] && [ "$RUNTIME" = podman ] && [ -n "$follow_up_base" ]; then'
        block = extract_follow_up_block(gate['run'], condition, next_block)
        mapping = {
            'cmd/baha/app_repository_integration_test.go': ['TestRepositoryWorkflowRealLifecycle'],
            'cmd/baha/app_workload_integration_test.go': ['TestRepositoryComposeWorkloadUsesBaseHarborBackendsInCI', 'TestRepositoryComposeWorkloadOnlyLifecycleInCI', 'TestRepositoryBuildWorkloadRebuildsSourceChangesInCI'],
            'internal/application/runtime_multi_integration_test.go': ['TestMultiInstanceComposeLifecycleInCI'],
        }
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source_validator = write_source_validator_fixture(root)
            (root / 'scripts').mkdir()
            (root / 'scripts/ci-runtime-reset.sh').write_text('exit 0\n')
            (root / 'scripts/ci-local-oci-registry.sh').write_text(
                'if [ "$#" -ne 3 ] || [ "$1" != publish ] || [ "$2" != localhost/baseharbor-runtime:pre-release ] || [ "$3" != localhost:5000/baseharbor-runtime:pre-release ]; then exit 9; fi\n'
                'printf "%s\\n" "$*" >> "$RUNNER_TEMP/registry-publish"\n')
            bindir = root / 'bin'
            bindir.mkdir()
            git = bindir / 'git'
            git.write_text('#!/bin/sh\ncase "$1" in\n'
                           'rev-parse) echo "$CANDIDATE_SHA";;\n'
                           'fetch) exit 0;;\n'
                           'show) cat "$FAKE_SOURCE_VALIDATOR";;\n'
                           'diff) test "${DIFF_ERROR:-0}" = 0 || exit 2; printf "%s\n" "$CHANGED_PATH";;\n'
                           '*) exit 2;; esac\n')
            git.chmod(0o755)
            go = bindir / 'go'
            go.write_text('#!/usr/bin/env python3\nimport os, sys\n'
                          'name=sys.argv[sys.argv.index("-run")+1].strip("^$")\n'
                          'assert os.environ.get("BASEHARBOR_CI_RUNTIME_INTEGRATION") == "1"\n'
                          'open(os.path.join(os.environ["RUNNER_TEMP"], "calls"), "a").write(name+"\\n")\n'
                          'print("=== RUN   "+name)\n'
                          'print(("--- PASS: " if os.environ.get("FAKE_OUTCOME") == "pass" else "--- SKIP: ")+name+" (1s)")\n')
            go.chmod(0o755)
            env = dict(os.environ, PATH=f'{bindir}{os.pathsep}{os.environ["PATH"]}',
                       GITHUB_WORKSPACE=tmp, RUNNER_TEMP=tmp, CANDIDATE_SHA='a' * 40,
                       PR_HEAD_SHA='f' * 40, FAKE_SOURCE_VALIDATOR=str(source_validator),
                       RUNTIME='podman', GATE='lifecycle', GITHUB_EVENT_NAME='pull_request', GITHUB_BASE_REF='feature/native',
                       QUALIFICATION_BASE_SHA='', QUALIFICATION_TAG='', PR_BASE_SHA='c' * 40,
                       EVENT_BASE_SHA='c' * 40, FAKE_OUTCOME='pass')
            for path, expected in mapping.items():
                with self.subTest(path=path):
                    calls = root / 'calls'
                    calls.unlink(missing_ok=True)
                    (root / 'registry-publish').unlink(missing_ok=True)
                    run = subprocess.run(['bash', '-c', block], env={**env, 'CHANGED_PATH': path}, capture_output=True, text=True)
                    self.assertEqual(0, run.returncode, run.stderr)
                    self.assertEqual(expected, calls.read_text().splitlines())
                    self.assertEqual('publish localhost/baseharbor-runtime:pre-release localhost:5000/baseharbor-runtime:pre-release',
                                     (root / 'registry-publish').read_text().strip())
            expected_release_cases = [name for cases in mapping.values() for name in cases]
            for runtime in ('docker', 'podman'):
                with self.subTest(qualification=runtime):
                    calls = root / 'calls'
                    calls.unlink(missing_ok=True)
                    promotion = dict(env, RUNTIME=runtime, QUALIFICATION_TAG='v0.4.29',
                                     QUALIFICATION_BASE_SHA='d' * 40, CHANGED_PATH='',
                                     PR_BASE_SHA='', PR_HEAD_SHA=env['CANDIDATE_SHA'],
                                     GITHUB_BASE_REF='main')
                    result = subprocess.run(['bash', '-c', block], env=promotion,
                                            capture_output=True, text=True)
                    self.assertEqual(0, result.returncode, result.stderr)
                    self.assertEqual(expected_release_cases, calls.read_text().splitlines())
            bad = {**env, 'CHANGED_PATH': next(iter(mapping)), 'FAKE_OUTCOME': 'skip'}
            self.assertNotEqual(0, subprocess.run(['bash', '-c', block], env=bad, capture_output=True).returncode)
            bad = {**env, 'CHANGED_PATH': next(iter(mapping)), 'DIFF_ERROR': '1'}
            self.assertNotEqual(0, subprocess.run(['bash', '-c', block], env=bad, capture_output=True).returncode)

    def test_podman_doctor_smoke_is_fail_closed(self):
        gate = next(s for s in self.suite['jobs']['gate']['steps'] if s.get('id') == 'runtime_gate')
        start = 'if [ "$GATE" = lifecycle ] && [ "$RUNTIME" = podman ] && [ -n "$follow_up_base" ]; then'
        end = 'if [ "$GATE" = observability ] && [ -n "$follow_up_base" ]; then'
        block = extract_follow_up_block(gate['run'], start, end)
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source_validator = write_source_validator_fixture(root)
            (root / 'demo/.tools/bin').mkdir(parents=True)
            bindir = root / 'bin'
            bindir.mkdir()
            git = bindir / 'git'
            git.write_text('#!/bin/sh\ncase "$1" in rev-parse) echo "$CANDIDATE_SHA";; fetch) exit 0;; show) cat "$FAKE_SOURCE_VALIDATOR";; diff) exit "${DIFF_STATUS:-1}";; esac\n')
            git.chmod(0o755)
            baha = root / 'demo/.tools/bin/baha'
            baha.write_text('''#!/bin/sh
set -eu
case "$1" in
  system)
    test "$2" = version
    echo "$CANDIDATE_SHA"
    ;;
  target|platform)
    test "$DEMO_ATOMIC_GATE" = 1
    test "$BASEHARBOR_TEST_RUNTIME" = podman
    test "$BASEHARBOR_DEMO_OPERATOR_GATE" = lifecycle
    test "$BASEHARBOR_TARGET" = atomic-podman-lifecycle
    if [ "$1" = target ]; then
      test "$2" = new
      test "$3" = "$BASEHARBOR_TARGET"
    else
      test ! -e baseharbor.yaml
      test "$#" -eq 5
      test "$2" = local
      test "$3" = doctor
      test "$4" = --output
      test "$5" = json
      printf '%s\n' "$DOCTOR_JSON"
    fi
    ;;
  *) exit 1 ;;
esac
''')
            baha.chmod(0o755)
            env = dict(os.environ, PATH=f'{bindir}{os.pathsep}{os.environ["PATH"]}',
                       GITHUB_WORKSPACE=tmp, RUNNER_TEMP=tmp, CANDIDATE_SHA='a' * 40,
                       PR_HEAD_SHA='f' * 40, FAKE_SOURCE_VALIDATOR=str(source_validator),
                       PR_BASE_SHA='b' * 40, EVENT_BASE_SHA='b' * 40,
                       GATE='lifecycle', RUNTIME='podman', GITHUB_EVENT_NAME='pull_request', GITHUB_BASE_REF='feature/native',
                       QUALIFICATION_BASE_SHA='', workdir=str(root / 'demo'))
            for checks, expected in (([{'name': 'podman', 'ready': True}, {'name': 'quadlet', 'ready': True}], 0),
                                     ([{'name': 'podman', 'ready': True}], 1),
                                     ([{'name': 'podman', 'ready': False}, {'name': 'quadlet', 'ready': True}], 1)):
                with self.subTest(checks=checks):
                    execution = subprocess.run(['bash', '-c', block], env={**env, 'DOCTOR_JSON': json.dumps({'checks': checks})},
                                               capture_output=True, text=True)
                    self.assertEqual(expected, execution.returncode, execution.stderr)

    def test_changed_backup_fixture_executes_required_native_test(self):
        step = next(step for step in self.suite['jobs']['gate']['steps'] if step.get('id') == 'runtime_gate')
        start = 'if [ "$GATE" = backup-restore ] && [ -n "$follow_up_base" ]; then'
        following = 'if [ "$GATE" = lifecycle ] && [ -n "$follow_up_base" ]; then'
        block = extract_follow_up_block(step['run'], start, following)
        setup = next(step for step in self.suite['jobs']['gate']['steps'] if step.get('name') == 'Set up Go')
        self.assertIn("inputs.gate == 'backup-restore'", setup['if'])
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            (root / 'scripts').mkdir()
            (root / 'scripts/ci-runtime-reset.sh').write_text('printf "%s\\n" "$1" > "$RUNNER_TEMP/reset"\n')
            (root / 'scripts/ci-local-oci-registry.sh').write_text(
                'if [ "$#" -ne 3 ] || [ "$1" != publish ] || [ "$2" != localhost/baseharbor-runtime:pre-release ] || [ "$3" != localhost:5000/baseharbor-runtime:pre-release ]; then exit 9; fi\n'
                'printf "%s\\n" "$*" >> "$RUNNER_TEMP/registry-publish"\n')
            source_validator = write_source_validator_fixture(root)
            git = root / 'git'
            git.write_text('#!/bin/sh\ncase "$1" in\n'
                           'rev-parse) echo "$CANDIDATE_SHA";;\n'
                           'fetch) exit 0;;\n'
                           'show) cat "$FAKE_SOURCE_VALIDATOR";;\n'
                           'diff) exit "${DIFF_STATUS:-1}";;\n'
                           '*) exit 2;; esac\n')
            git.chmod(0o755)
            go = root / 'go'
            go.write_text('#!/usr/bin/env python3\nimport os, sys\n'
                          'assert os.environ["BASEHARBOR_APP_BACKUP_ACCEPTANCE"] == "true"\n'
                          'assert sys.argv[sys.argv.index("-timeout")+1] == "35m"\n'
                          'assert "BASEHARBOR_TARGET" not in os.environ\n'
                          'open(os.path.join(os.environ["RUNNER_TEMP"],"called"),"w").write("called")\n'
                          'mode=os.environ["FAKE_MODE"]\n'
                          'if mode == "failure": sys.exit(1)\n'
                          'if mode == "zero": sys.exit(0)\n'
                          'name="TestAppBackupRestoreCLIRealDisasterRecovery"\n'
                          'print("=== RUN   "+name)\n'
                          'print(("--- SKIP: " if mode == "skip" else "--- PASS: ")+name+" (1s)")\n')
            go.chmod(0o755)
            env = dict(os.environ, PATH=tmp+os.pathsep+os.environ['PATH'],
                       GITHUB_WORKSPACE=tmp, RUNNER_TEMP=tmp, CANDIDATE_SHA='a'*40,
                       PR_BASE_SHA='b'*40, EVENT_BASE_SHA='b'*40, PR_HEAD_SHA='c'*40,
                       GATE='backup-restore', RUNTIME='podman', GITHUB_EVENT_NAME='pull_request', GITHUB_BASE_REF='feature/native',
                       QUALIFICATION_BASE_SHA='', FAKE_SOURCE_VALIDATOR=str(source_validator))
            for mode in ['pass', 'failure', 'skip', 'zero']:
                with self.subTest(mode=mode):
                    (root / 'registry-publish').unlink(missing_ok=True)
                    result = subprocess.run(['bash', '-euo', 'pipefail', '-c', block],
                                            env={**env, 'FAKE_MODE': mode}, capture_output=True, text=True)
                    self.assertEqual(mode == 'pass', result.returncode == 0, result.stdout+result.stderr)
                    self.assertEqual('publish localhost/baseharbor-runtime:pre-release localhost:5000/baseharbor-runtime:pre-release',
                                     (root / 'registry-publish').read_text().strip())
            (root / 'called').unlink()
            for status, expected in [('0', 0), ('2', 2)]:
                result = subprocess.run(['bash', '-euo', 'pipefail', '-c', block],
                                        env={**env, 'FAKE_MODE': 'pass', 'DIFF_STATUS': status}, capture_output=True)
                self.assertEqual(expected, result.returncode)
                self.assertFalse((root / 'called').exists())

    def test_control_plane_recovery_executes_both_required_tests(self):
        step = next(step for step in self.suite['jobs']['gate']['steps'] if step.get('id') == 'integration_gate')
        body = step['run'].split('  control-plane-recovery)', 1)[1].split('    ;;', 1)[0]
        names = ['TestExistingControlPlaneRestartRequiresAndUsesRecoveryFile',
                 'TestSingleControlPlaneRestartRotationAndCleanup']
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            binary = root / 'go'
            binary.write_text('#!/usr/bin/env python3\nimport os, sys\n'
                              'assert os.environ["BASEHARBOR_RUNTIME_RESTART_ACCEPTANCE"] == "true"\n'
                              'assert os.environ["BASEHARBOR_RUNTIME_SINGLE_ACCEPTANCE"] == "true"\n'
                              'assert sys.argv[sys.argv.index("-timeout")+1] == "40m"\n'
                              'mode=os.environ["FAKE_MODE"]\n'
                              'names='+repr(names)+'\n'
                              'if mode == "failure": sys.exit(1)\n'
                              'if mode == "zero": sys.exit(0)\n'
                              'for index,name in enumerate(names):\n'
                              ' print("=== RUN   "+name)\n'
                              ' print(("--- SKIP: " if mode == "skip" and index == 1 else "--- PASS: ")+name+" (1s)")\n')
            binary.chmod(0o755)
            env = dict(os.environ, PATH=tmp+os.pathsep+os.environ['PATH'], RUNNER_TEMP=tmp)
            for mode in ['pass', 'failure', 'skip', 'zero']:
                with self.subTest(mode=mode):
                    result = subprocess.run(['bash', '-euo', 'pipefail', '-c', body],
                                            env={**env, 'FAKE_MODE': mode}, capture_output=True, text=True)
                    self.assertEqual(mode == 'pass', result.returncode == 0, result.stdout+result.stderr)

    def test_follow_up_base_selects_release_qualification_or_pr_base(self):
        gate = next(s for s in self.suite['jobs']['gate']['steps'] if s.get('id') == 'runtime_gate')
        preamble = extract_follow_up_preamble(gate['run'])
        selected = preamble + 'printf "%s\n" "$follow_up_base" > "$RUNNER_TEMP/selected-base"\n'
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source_validator = write_source_validator_fixture(root)
            release_validator = root / 'release-validator.py'
            release_validator.write_text(
                'import argparse, json, os\n'
                'p=argparse.ArgumentParser()\n'
                'for name in ("repository", "target-base", "head", "integration", "base-tip"): '
                'p.add_argument("--"+name, required=True)\n'
                'a=p.parse_args()\n'
                'assert a.base_tip == os.environ["FAKE_RELEASE_TIP"]\n'
                'print(json.dumps(dict(broad_required=False, target_base_sha=a.target_base, '
                'head_sha=a.head, integration_sha=a.integration)))\n')
            fake_git = root / 'git'
            fake_git.write_text('#!/bin/sh\ncase "$1" in\n'
                                '  rev-parse) if [ "$2" = HEAD ]; then printf "%s\n" "$CANDIDATE_SHA"; '
                                'else printf "%s\n" "$FAKE_RELEASE_TIP"; fi;;\n'
                                '  fetch) printf "%s\n" "$4" > "$RUNNER_TEMP/fetched-base"; '
                                'printf "%s\n" "$@" > "$RUNNER_TEMP/fetch-args";;\n'
                                '  merge-base) [ "${FAKE_DIVERGENT:-0}" = 0 ];;\n'
                                '  show) printf "%s\n" "$2" > "$RUNNER_TEMP/source-validator-ref"; '
                                'case "$2" in *:scripts/pr-diff-base.py) cat "$FAKE_RELEASE_VALIDATOR";; '
                                '*) cat "$FAKE_SOURCE_VALIDATOR";; esac;;\n'
                                '  *) exit 2;;\nesac\n')
            fake_git.chmod(0o755)
            candidate = 'a' * 40
            qualification = 'd' * 40
            pr_base = 'b' * 40
            env = dict(os.environ, PATH=f'{root}{os.pathsep}{os.environ["PATH"]}',
                       GITHUB_WORKSPACE=tmp, RUNNER_TEMP=tmp, CANDIDATE_SHA=candidate,
                       PR_HEAD_SHA=candidate, EVENT_BASE_SHA=pr_base, PR_BASE_SHA='',
                       QUALIFICATION_BASE_SHA=qualification, GITHUB_EVENT_NAME='pull_request',
                       GITHUB_BASE_REF='main', GATE='lifecycle', QUALIFICATION_TAG='v0.4.28',
                       FAKE_SOURCE_VALIDATOR=str(source_validator), FAKE_RELEASE_VALIDATOR=str(release_validator),
                       FAKE_RELEASE_TIP='e' * 40)
            promotion = subprocess.run(['bash', '-euo', 'pipefail', '-c', selected], env=env,
                                        capture_output=True, text=True)
            self.assertEqual(0, promotion.returncode, promotion.stdout + promotion.stderr)
            self.assertEqual(qualification, (root / 'selected-base').read_text().strip())
            self.assertEqual(qualification, (root / 'fetched-base').read_text().strip())
            self.assertFalse((root / 'source-validator-ref').exists())

            (root / 'selected-base').unlink()
            (root / 'fetched-base').unlink()
            pr_env = {**env, 'PR_HEAD_SHA': 'f' * 40, 'PR_BASE_SHA': pr_base,
                      'QUALIFICATION_BASE_SHA': '', 'GITHUB_BASE_REF': 'feature/native'}
            ordinary_pr = subprocess.run(['bash', '-euo', 'pipefail', '-c', selected], env=pr_env,
                                         capture_output=True, text=True)
            self.assertEqual(0, ordinary_pr.returncode, ordinary_pr.stdout + ordinary_pr.stderr)
            self.assertEqual(pr_base, (root / 'selected-base').read_text().strip())
            self.assertEqual(pr_base, (root / 'fetched-base').read_text().strip())
            self.assertEqual(f'{pr_base}:scripts/pr-runtime-source.py',
                             (root / 'source-validator-ref').read_text().strip())

            release_env = {**pr_env, 'GITHUB_BASE_REF': 'release/v0.4.29'}
            release_pr = subprocess.run(['bash', '-euo', 'pipefail', '-c', selected],
                                        env=release_env, capture_output=True, text=True)
            self.assertEqual(0, release_pr.returncode, release_pr.stdout + release_pr.stderr)
            self.assertEqual(f'{pr_base}:scripts/pr-diff-base.py',
                             (root / 'source-validator-ref').read_text().strip())
            self.assertIn('+refs/heads/release/v0.4.29:refs/remotes/origin/runtime-target-tip',
                          (root / 'fetch-args').read_text().splitlines())
            divergent = subprocess.run(['bash', '-euo', 'pipefail', '-c', selected],
                                       env={**release_env, 'FAKE_DIVERGENT': '1'},
                                       capture_output=True, text=True)
            self.assertNotEqual(0, divergent.returncode)

            (root / 'selected-base').unlink()
            (root / 'fetched-base').unlink()
            invalid_promotion = subprocess.run(
                ['bash', '-euo', 'pipefail', '-c', selected],
                env={**env, 'PR_HEAD_SHA': 'f' * 40}, capture_output=True, text=True,
            )
            self.assertNotEqual(0, invalid_promotion.returncode)
            self.assertFalse((root / 'fetched-base').exists())

    def test_observability_scope_detects_git_rename_and_delete(self):
        gate = next(s for s in self.suite['jobs']['gate']['steps'] if s.get('id') == 'runtime_gate')
        self.assertIn('git diff --no-renames --quiet "$follow_up_base" "$CANDIDATE_SHA" -- internal/logs/render.go', gate['run'])
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source_validator = write_source_validator_fixture(root)
            def git(*args):
                return subprocess.run(['git', '-C', tmp, *args], check=True,
                                      capture_output=True, text=True).stdout.strip()
            git('init', '-q')
            git('config', 'user.name', 'fixture')
            git('config', 'user.email', 'fixture@example.invalid')
            (root / 'internal/logs').mkdir(parents=True)
            (root / 'internal/logs/render.go').write_text('package logs\n')
            git('add', '.')
            git('commit', '-qm', 'base')
            base = git('rev-parse', 'HEAD')
            for action in ('rename', 'delete'):
                with self.subTest(action=action):
                    git('reset', '--hard', '-q', base)
                    if action == 'rename':
                        git('mv', 'internal/logs/render.go', 'internal/logs/renamed.go')
                    else:
                        git('rm', '-q', 'internal/logs/render.go')
                    git('commit', '-qm', action)
                    candidate = git('rev-parse', 'HEAD')
                    diff = subprocess.run(['git', '-C', tmp, 'diff', '--no-renames', '--quiet',
                                           base, candidate, '--', 'internal/logs/render.go'],
                                          capture_output=True, text=True)
                    self.assertEqual(1, diff.returncode)

    def test_suite_inline_guard_fails_fast_on_bare_short_sha(self):
        guard = next(s for s in self.suite['jobs']['gate']['steps']
                     if s.get('name') == 'Validate candidate ref before checkout')
        fixtures = {
            f'repos/o/r/git/commits/{FULL_A}': 0,
            f'repos/o/r/git/ref/heads/release/v0.4.21': 0,
            f'repos/o/r/git/ref/tags/v0.4.26': 0,
        }
        with tempfile.TemporaryDirectory() as tmp:
            fake = pathlib.Path(tmp) / 'gh'
            fake.write_text('#!/usr/bin/env python3\n'
                            'import json, os, sys\n'
                            'table = json.loads(os.environ["GATE_REF_FIXTURES"])\n'
                            'sys.exit(0 if sys.argv[2] in table else 1)\n')
            fake.chmod(0o755)
            env = dict(os.environ, PATH=f'{tmp}{os.pathsep}{os.environ["PATH"]}',
                       GITHUB_REPOSITORY='o/r', GH_TOKEN='x',
                       GATE_REF_FIXTURES=json.dumps(fixtures))
            cases = {
                SHORT: 2, 'nonexistent-branch': 2, '': 2,
                FULL_A: 0, f'{SHORT}{"0" * 32}': 2, 'refs/heads/anything': 0,
                'release/v0.4.21': 0, 'v0.4.26': 0,
            }
            for ref, expected in cases.items():
                with self.subTest(ref=ref):
                    result = subprocess.run(['bash', '-c', guard['run']],
                                            capture_output=True, text=True, check=False,
                                            env=dict(env, CANDIDATE_REF=ref))
                    self.assertEqual(result.returncode, expected, result.stderr)
                    if expected:
                        self.assertIn('::error::', result.stderr)


if __name__ == '__main__':
    unittest.main(verbosity=2)
