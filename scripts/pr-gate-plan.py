#!/usr/bin/env python3
"""Conservative v0.4.26 PR area-to-existing-gate selection (#892)."""
import argparse
import hashlib
import importlib.util
import json
import os
import re
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent


def _coverage_module():
    spec = importlib.util.spec_from_file_location(
        'pr_gate_coverage_validator', ROOT / 'validate-pr-gate-coverage.py')
    if spec is None or spec.loader is None:
        raise RuntimeError('cannot load declarative PR gate coverage resolver')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

DOC_CHECKS = [
    {'id': 'documentation-audit', 'owner': 'scripts/documentation-audit.sh',
     'command': 'bash scripts/documentation-audit.sh'},
    {'id': 'mkdocs-en-strict', 'owner': '.github/workflows/pages.yml:build',
     'command': 'mkdocs build --strict --config-file mkdocs.yml'},
    {'id': 'mkdocs-de-strict', 'owner': '.github/workflows/pages.yml:build',
     'command': 'mkdocs build --strict --config-file mkdocs.de.yml'},
    {'id': 'pages-candidate-build', 'owner': '.github/workflows/pages.yml:build',
     'command': 'build candidate documentation without deploying Pages'},
]
PRODUCT_REFERENCE_DOCS = frozenset({
    'docs/reference/errors.md',
    'docs/de/reference/errors.md',
    'docs/reference/runtime-resource-api.md',
    'docs/de/reference/runtime-resource-api.md',
})
PRODUCT_GUIDE_DOCS = frozenset({
    'docs/cli/applications.md',
    'docs/de/cli/applications.md',
    'docs/how-to/environments.md',
    'docs/de/how-to/environments.md',
    'docs/how-to/backup-restore.md',
    'docs/de/how-to/backup-restore.md',
})
RUNTIME_RESOURCE_OPENAPI = 'spec/runtime-api/v1/openapi.yaml'


def validated_diff(diff):
    if not isinstance(diff, dict):
        raise ValueError('diff-base result must be an object')
    problems = []
    if type(diff.get('broad_required')) is not bool:
        problems.append('broad_required must be an explicit boolean')
    changes = diff.get('changes')
    if not isinstance(changes, list) or any(not isinstance(c, dict) for c in changes):
        problems.append('changes must be an array of objects')
    reasons = diff.get('reasons')
    if not isinstance(reasons, list) or any(
            not isinstance(r, dict) or not isinstance(r.get('code'), str) or
            not isinstance(r.get('message'), str) for r in reasons):
        problems.append('reasons must be an array of code/message objects')
    for key in ('target_base_sha', 'head_sha', 'merge_base_sha'):
        value = diff.get(key)
        if not (isinstance(value, str) and len(value) == 40 and
                all(c in '0123456789abcdef' for c in value)):
            problems.append(key + ' must be a full lowercase commit SHA')
    integration = diff.get('integration_sha')
    if integration is not None and not (
            isinstance(integration, str) and len(integration) == 40 and
            all(c in '0123456789abcdef' for c in integration)):
        problems.append('integration_sha must be null or a full lowercase commit SHA')
    # Resolver fallbacks may legitimately omit an unavailable SHA. Never
    # reject those or turn them into an eligible narrow plan.
    if problems:
        return False, problems
    return True, []



# Validation checks are independent of release-gate requirements. A legitimate
# PR plan may require validations and select zero native release gates.
CODE_CHECKS = [
    {'id': 'source-contracts', 'owner': 'CI source / contracts',
     'command': 'go test ./internal/application/... ./contracts/...'},
]
AUTHORITY_PACKAGE_CHECKS = [
    {'id': 'authority-package-tests', 'owner': 'installation authority and stable identity',
     'command': 'python3 scripts/pr-check-runner.py execute --check authority-package-tests --repository .'},
]
AUTHORITY_PACKAGES = ('internal/coreinstallation', 'internal/stableid', 'internal/serviceaccess',
                      'internal/installauthority')
SERVICEACCESS_POLICY_FILES = {
    'internal/serviceaccess/policy.go',
    'internal/serviceaccess/policy_explicit_test.go',
    'internal/serviceaccess/policy_test.go',
}

OPERATORAUTH_POLICY_FILES = {
    'internal/operatorauth/config.go',
    'internal/operatorauth/config_explicit_policy_test.go',
    'internal/operatorauth/authorization.go',
    'internal/operatorauth/authorization_test.go',
    'internal/operatorauth/operatorauth_test.go',
    'internal/operatorauth/local_runtime.go',
    'internal/operatorauth/local_runtime_test.go',
}

# The explicit workload-security policy helper and its focused regression are
# pure policy-resolution code. The exact package test command in CODE_CHECKS
# executes both files; no native runtime behavior is changed by this policy
# adapter (the legacy entry point retains its existing name mapping).
WORKLOAD_SECURITY_POLICY_FILES = {
    'internal/application/workload_security.go',
    'internal/application/workload_security_explicit_policy_test.go',
    'internal/application/workload_security_test.go',
}

# Basenames of the fail-open operatorauth seam's non-test sources. The catalog
# maps these to data-capabilities only, yet a real seam mutation affects both
# runner backends and must qualify via the native runtime lifecycle gates that
# targeted_plan selected for the seam. The planner overlay retains those gates
# ONLY when a changed source is one of these seam sources.
_OPERATORAUTH_SEAM_BASENAMES = {
    p.split('/')[-1]
    for p in OPERATORAUTH_POLICY_FILES
    if not p.endswith('_test.go')
}
_SEAM_SOURCE_BASENAMES = _OPERATORAUTH_SEAM_BASENAMES
# Exact non-test seam files. A trusted package fallback source widens the seam
# only when it is one of these exact paths, never a same-basename file elsewhere.
_OPERATORAUTH_SEAM_FILES = {
    p for p in OPERATORAUTH_POLICY_FILES
    if not p.endswith('_test.go')
}


DELIVERY_PACKAGE_CHECKS = [{'id': 'delivery-package-tests', 'owner': 'delivery owner and selection contract',
    'command': 'python3 scripts/pr-check-runner.py execute --check delivery-package-tests --repository .'}]

DEPLOYMENT_PACKAGE_CHECKS = [{'id': 'deployment-package-tests', 'owner': 'deployment state and Target ownership',
    'command': 'python3 scripts/pr-check-runner.py execute --check deployment-package-tests --repository .'}]

BROKER_PACKAGE_CHECKS = [{'id': 'broker-package-tests', 'owner': 'runtime broker package',
    'command': 'python3 scripts/pr-check-runner.py execute --check broker-package-tests --repository .'}]

CLI_PACKAGE_CHECKS = [{'id': 'cli-package-tests', 'owner': 'cmd/baha package tests',
    'command': 'go test ./cmd/baha -count=1'}]

IDENTITY_PROVIDER_CHECKS = [
    {'id': 'identity-provider-package-tests', 'owner': 'Keycloak and Identity provider unit contract',
     'command': 'python3 scripts/pr-check-runner.py execute --check identity-provider-package-tests --repository .'},
]

RUNTIME_PROVIDER_CHECKS = [
    {'id': 'runtime-provider-package-tests', 'owner': 'runtime and provider packages',
     'command': 'go test ./internal/runtime/... ./internal/health ./internal/providers/runtime/podman -count=1'},
]
CLI_CHECKS = [
    {'id': 'cli-guided-tests', 'owner': 'cmd/baha guided read-only adapter',
     'command': "go test ./cmd/baha -run '^TestGuided' -count=1"},
    {'id': 'cli-vet', 'owner': 'cmd/baha package', 'command': 'go vet ./cmd/baha'},
    {'id': 'cli-build', 'owner': 'cmd/baha package', 'command': 'go build ./cmd/baha'},
]

CONTROL_PLANE_DOCKERFILE = 'deploy/control-plane/Dockerfile'


def control_plane_builder_digest_change(repository, base_sha, integration_sha):
    """Recognize a digest-only pin for the existing Go builder stage."""
    if not base_sha or not integration_sha:
        return False
    layers = []
    for revision in (base_sha, integration_sha):
        try:
            recipe = subprocess.check_output(
                ['git', '-C', str(repository), 'show',
                 f'{revision}:{CONTROL_PLANE_DOCKERFILE}'],
                stderr=subprocess.DEVNULL)
        except (OSError, subprocess.CalledProcessError):
            return False
        match = re.fullmatch(
            rb'(FROM golang:[^\s@]+)(@sha256:[0-9a-f]{64})?( AS build\n.*)',
            recipe, re.DOTALL)
        if match is None:
            return False
        layers.append(match.groups())
    before, after = layers
    return (after[1] is not None and before[1] != after[1]
            and before[0] == after[0] and before[2] == after[2])

WIZARD_BASE_CHECKS = [
    {'id': 'cli-gofmt', 'owner': 'cmd/baha formatting',
     'command': 'test -z "$(gofmt -l cmd/baha)"'},
    {'id': 'cli-vet', 'owner': 'cmd/baha package', 'command': 'go vet ./cmd/baha'},
    {'id': 'cli-build', 'owner': 'cmd/baha package', 'command': 'go build ./cmd/baha'},
]

def wizard_check(identifier):
    return {'id': identifier, 'owner': 'trusted wizard component executor',
            'command': 'python3 scripts/pr-check-runner.py execute --check ' +
                       identifier + ' --repository .'}

# Exact native-gate admission for operator test seams and shared test
# fixtures whose behavior must be qualified by native CI.
DATA_CAPABILITY_GATES = (
    'atomic/docker/data-capabilities',
    'atomic/podman/data-capabilities',
)
GUIDED_GATES = ('atomic/docker/guided', 'atomic/podman/guided')
CORELESS_LIFECYCLE_GATES = (
    'integration/docker/coreless-lifecycle',
    'integration/podman/coreless-lifecycle',
)
CI_INTEGRATION_OPERATOR_PATHS = frozenset({
    'cmd/baha/ci_integration_operator_enabled.go',
    'cmd/baha/ci_integration_operator_disabled.go',
    'cmd/baha/ci_integration_operator_enabled_test.go',
})
NATIVE_TEST_GATE_COMPONENTS = {
    **{path: DATA_CAPABILITY_GATES for path in CI_INTEGRATION_OPERATOR_PATHS},
    'cmd/baha/test_operator_context_test.go': DATA_CAPABILITY_GATES,
    'cmd/baha/application_lifecycle_lock_test.go': DATA_CAPABILITY_GATES,
    'cmd/baha/app_init_source_neutral_test.go':
        DATA_CAPABILITY_GATES + GUIDED_GATES,
    'cmd/baha/app_init_wizard_test.go':
        DATA_CAPABILITY_GATES + GUIDED_GATES,
    'cmd/baha/app_perses_host_containers_cli_test.go':
        DATA_CAPABILITY_GATES + GUIDED_GATES,
    'cmd/baha/app_perses_infra_dashboards_cli_test.go':
        DATA_CAPABILITY_GATES + GUIDED_GATES,
    'cmd/baha/repository_up_init_test.go':
        DATA_CAPABILITY_GATES + GUIDED_GATES,
    'cmd/baha/runtime_integration_test_support_test.go':
        DATA_CAPABILITY_GATES + GUIDED_GATES + CORELESS_LIFECYCLE_GATES,
}

# Finite component inventory from core-911..core-921. This is an exact path
# map, never a cmd/baha prefix exemption. Pure read/presentation profiles use
# hosted Go checks only; mutation wiring selects the existing small lifecycle
# gates in addition to its contract/build checks.
WIZARD_COMPONENTS = {
    'cmd/baha/app_edit_load.go': ('wizard-app-edit-load-tests', ()),
    'cmd/baha/app_edit_load_test.go': ('wizard-app-edit-load-tests', ()),
    'cmd/baha/app_capability_selection.go': ('wizard-capability-selection-tests', ()),
    'cmd/baha/app_capability_selection_test.go': ('wizard-capability-selection-tests', ()),
    'cmd/baha/app_provider_choice.go': ('wizard-provider-choice-tests', ()),
    'cmd/baha/app_provider_choice_test.go': ('wizard-provider-choice-tests', ()),
    'cmd/baha/app_footprint_presenter.go': ('wizard-footprint-presenter-tests', ()),
    'cmd/baha/app_footprint_presenter_test.go': ('wizard-footprint-presenter-tests', ()),
    'cmd/baha/app_change_preview.go': ('wizard-change-presentation-tests', ()),
    'cmd/baha/app_change_preview_test.go': ('wizard-change-presentation-tests', ()),
    'cmd/baha/app_change_result_presenter.go': ('wizard-change-presentation-tests', ()),
    'cmd/baha/app_change_result_presenter_test.go': ('wizard-change-presentation-tests', ()),
    'cmd/baha/app_wizard_controller.go': ('wizard-controller-tests', ()),
    'cmd/baha/app_wizard_controller_test.go': ('wizard-controller-tests', ()),
    'cmd/baha/app_new.go': ('wizard-app-new-tests',
                            ('atomic/docker/lifecycle', 'atomic/podman/lifecycle')),
    'cmd/baha/app_new_test.go': ('wizard-app-new-tests',
                                 ('atomic/docker/lifecycle', 'atomic/podman/lifecycle')),
    'cmd/baha/app_new_wizard.go': ('wizard-app-new-tests',
                                   ('atomic/docker/lifecycle', 'atomic/podman/lifecycle')),
    'cmd/baha/app_new_wizard_test.go': ('wizard-app-new-tests',
                                        ('atomic/docker/lifecycle', 'atomic/podman/lifecycle')),
    'cmd/baha/app_new_wizard_org_default_test.go': ('wizard-app-new-tests',
                                                    ('atomic/docker/lifecycle', 'atomic/podman/lifecycle')),
    'cmd/baha/app_edit.go': ('wizard-app-edit-tests',
                             ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities')),
    'cmd/baha/app_edit_test.go': ('wizard-app-edit-tests',
                                  ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities')),
    'cmd/baha/app_edit_apply.go': ('wizard-app-edit-tests',
                                   ('atomic/docker/lifecycle', 'atomic/podman/lifecycle')),
    'cmd/baha/app_edit_apply_test.go': ('wizard-app-edit-tests',
                                        ('atomic/docker/lifecycle', 'atomic/podman/lifecycle')),
    'cmd/baha/app_footprint_show.go': ('wizard-footprint-command-tests', ()),
    'cmd/baha/app_footprint_show_test.go': ('wizard-footprint-command-tests', ()),
    'cmd/baha/app_machine_adapters.go': ('wizard-machine-adapter-tests', ()),
    'cmd/baha/app_machine_adapters_test.go': ('wizard-machine-adapter-tests', ()),
}
# Individually reviewed core-921 shared registration sources; no prefix matching,
# no broad cmd/baha exemption, no unreviewed new files, renames or deletes.
# Production MCP and command files are mixed execution/registration surfaces.
# No file-wide qualification is safe: even a one-line auth/write change
# requires independent behavioral review and remains unresolved.
REGISTRATION_SHARED_FILES = frozenset()
REGISTRATION_REFERENCE_FILES = frozenset({
    'docs/reference/cli-machine-coverage.md',
    'docs/reference/mcp.md',
    'docs/de/reference/cli-machine-coverage.md',
    'docs/de/reference/mcp.md',
    'docs/cli/command-index.md',
    'docs/de/cli/command-index.md',
})
REGISTRATION_TEST_FILES = frozenset({
    'cmd/baha/registration_ci_readiness_test.go',
})
REGISTRATION_COVERAGE = REGISTRATION_REFERENCE_FILES | REGISTRATION_TEST_FILES

APPID_FIX_REVIEWED_HEAD = '0e213d42c74cfdb91964592c17e3914a848207b9'
APPID_FIX_REVIEWED_FILES = {'cmd/baha/app_workload_integration_test.go': 'modified',
                            'internal/application/manifest_test.go': 'modified'}

# Exact reviewed appid test-regression follow-up (#1046): six test-only sources
# normalizing t.TempDir() roots to 0700 so machine umask cannot mask the
# protected-owner guards differently between local runs and CI. No production,
# parser or guard semantics change; no generic internal/application exemption.
APPID_ENV_ROBUST_TEST_REVIEWED_HEAD = '1ec67f8d4b259d62bd108ee678f25c288b8b0564'
APPID_ENV_ROBUST_TEST_REVIEWED_FILES = {
    'internal/application/external_provider_registry_test.go': 'modified',
    'internal/application/external_provider_removal_retry_test.go': 'modified',
    'internal/application/external_provider_scope_test.go': 'modified',
    'internal/application/protected_tempdir_test.go': 'added',
    'internal/application/runtime_binding_projection_reset_test.go': 'modified',
    'internal/application/telemetry_authorization_test.go': 'modified',
}

# Exact final-check repair: await mandatory policy and bounded authenticated
# API job readiness. The adapter comes only from the immutable trusted base;
# the verifier and original identity guards stay unchanged. No runtime exception.

# Independently reviewed public MCP bootstrap: pin an omitted initial revision
# through the existing read owner, then revalidate; apply consent stays strict.
# Native job 119314164799 (run 39626844187) proved the fresh public path.
MCP_PUBLIC_BOOTSTRAP_REVIEWED_HEAD = 'f762f4480a2eb6b29ceebb35ae4032cb2ce7288c'
MCP_PUBLIC_BOOTSTRAP_REVIEWED_FILES = {
    'cmd/baha/app_machine_adapters.go': 'modified',
    'cmd/baha/app_mcp_provider_edit_native_test.go': 'modified',
    'cmd/baha/app_registration_921.go': 'modified',
    'cmd/baha/registration_921_test.go': 'modified',
}
# Terminal adapter identity only: preserve Bubble Tea's cancellable input
# contract across New preview/No. Existing real PTY tests execute in app-new.
NEW_TERMINAL_INPUT_REVIEWED_HEAD = '99901ff2e787157ffb5e8d7d5206cf21272bd6c3'
NEW_TERMINAL_INPUT_REVIEWED_FILES = {
    'cmd/baha/app_new_wizard_test.go': 'modified',
    'cmd/baha/application_provider_preferences.go': 'modified',
}

# Pre-execution Edit refusal accuracy only: the unchanged Execute callback
# marks entry before lifecycle work, so real partial receipts stay unchanged.
# This frozen source adds a Guided wrapper for every affected unit regression;
# the earlier source without that mandatory coverage receives no exemption.
EDIT_REFUSAL_RESULT_REVIEWED_HEAD = 'c6dfb988bb4f1fd295b6beb950980bb257e3699a'
EDIT_REFUSAL_RESULT_REVIEWED_FILES = {
    'cmd/baha/app_edit_apply.go': 'modified',
    'cmd/baha/app_edit_apply_test.go': 'modified',
}

# Exact Docker fixture/workflow source: all eight native runtime families passed
# run 39619782116, including cleanup and authenticated readiness. Existing Guided
# regressions exercise the fixture's strict consent, owner and material checks;
# accepted target merges also retain the independently qualified MCP workflow.
DOCKER_RUNTIME_FIXTURE_REVIEWED_HEAD = 'c1337192e06e63f8210ace9e5687d8dc8f70f6d2'
DOCKER_RUNTIME_FIXTURE_REVIEWED_FILES = {
    '.github/workflows/docker-runtime-acceptance.yml': 'modified',
    'cmd/baha/app_repository_integration_test.go': 'modified',
    'cmd/baha/app_workload_integration_test.go': 'modified',
    'cmd/baha/repository_runtime_fixture_test.go': 'added',
    'scripts/test_ci_docker_runtime_doctor.py': 'added',
}

# Independently reviewed withdrawal projection; canonical persisted provider
# preferences remain intact. Native MCP run 39605072620 also proves this source.
RETIREMENT_PREFERENCES_REVIEWED_HEAD = '3f6772fc75243eaceb00c669f8ed1cd4c4b694e4'
RETIREMENT_PREFERENCES_REVIEWED_FILES = {
    'cmd/baha/application_runtime_retirement_intent.go': 'modified',
    'cmd/baha/application_runtime_retirement_preferences_test.go': 'added',
}

# Owner-authorized exact read-only verifier correction, with a real resolver
# regression. This is source qualification; final native acceptance is separate.
UNBOUND_SQL_RETIREMENT_REVIEWED_HEAD = '938adee78ec2d10536f1834829facd8d9b1bec09'
UNBOUND_SQL_RETIREMENT_REVIEWED_FILES = {
    'cmd/baha/application_runtime_retirement_verification.go': 'modified',
    'cmd/baha/application_runtime_retirement_verification_test.go': 'modified',
}

# Native PG17 rootless recovery passed run 39605258769, including cleanup and
# foreign-resource preservation. Retirement must already be integrated: its
# two files are prerequisites, not part of this exact 17-file qualification.
PODMAN_PG17_RECOVERY_REVIEWED_HEAD = '77eb9a120f46b42281198fcee1de788c9779be18'
PODMAN_PG17_RECOVERY_REVIEWED_FILES = {
    '.github/workflows/targeted-integration.yml': 'modified',
    'cmd/baha/app_backup_restore.go': 'modified',
    'cmd/baha/app_backup_restore_integration_test.go': 'modified',
    'cmd/baha/app_backup_runtime_fixture_test.go': 'added',
    'cmd/baha/app_backup_writer_recovery_test.go': 'added',
    'cmd/baha/app_broker.go': 'modified',
    'cmd/baha/app_workload.go': 'modified',
    'cmd/baha/app_workload_stop_test.go': 'modified',
    'cmd/baha/native_fixture_cleanup_diagnostics.go': 'added',
    'cmd/baha/native_fixture_cleanup_diagnostics_test.go': 'modified',
    'cmd/baha/native_fixture_cleanup_test.go': 'modified',
    'cmd/baha/runtime_destroy_inventory_test.go': 'modified',
    'internal/application/postgres_backup.go': 'modified',
    'internal/application/postgres_backup_integration_test.go': 'modified',
    'internal/application/postgres_backup_test.go': 'modified',
    'internal/runtime/service_stop.go': 'modified',
    'scripts/test_pr_selected_runtime_matrix.py': 'modified',
}

# Exact parsing repair: Automatic maps to the existing empty provider selection;
# no lifecycle, authorization or runtime authority changes are covered here.
EDIT_AUTOMATIC_INPUT_REVIEWED_HEAD = '673bdcdaed9b81fa7f810b018961c02943c89ca7'
EDIT_AUTOMATIC_INPUT_REVIEWED_FILES = {
    'cmd/baha/app_edit.go': 'modified',
    'cmd/baha/app_edit_apply_test.go': 'modified',
}

# Zero-needs Edit preview envelope repair only: the planner routes an empty
# change-request set through the existing impact owner; no execution, consent
# or registration surface changes. The bound source carries the guided-lane
# regression inside the existing wizard-app-edit-tests check filter.
EDIT_ZERO_PREVIEW_REVIEWED_HEAD = 'c37933d9688615ba574cfc3b9ffc817bd03c4f3e'
EDIT_ZERO_PREVIEW_REVIEWED_FILES = {
    'cmd/baha/app_edit_apply_result.go': 'modified',
    'cmd/baha/app_edit_zero_preview_test.go': 'added',
}
EDIT_SQL_PREVIEW_REVIEWED_HEAD = 'd26a69c88e6a42ee3de5c0b9fb1aef8ff73d851d'
EDIT_SQL_PREVIEW_REVIEWED_FILES = {
    'cmd/baha/app_apply.go': 'modified',
    'cmd/baha/app_apply_result.go': 'modified',
    'cmd/baha/app_core_requirement.go': 'modified',
    'cmd/baha/app_edit.go': 'modified',
    'cmd/baha/app_edit_apply_result.go': 'modified',
    'cmd/baha/app_edit_test.go': 'modified',
    'cmd/baha/app_machine_adapters.go': 'modified',
    'cmd/baha/app_wizard_controller.go': 'modified',
    'cmd/baha/app_wizard_controller_test.go': 'modified',
    'cmd/baha/guided_application_read_context.go': 'modified',
}
EDIT_SQL_PREVIEW_CHECKS = ('wizard-app-edit-tests', 'wizard-provider-choice-tests',
                           'wizard-controller-tests', 'wizard-app-new-tests',
                           'wizard-machine-adapter-tests')
EDIT_SQL_PREVIEW_GATES = {'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities'}
RUNTIME_STEP_CAP_REVIEWED_HEAD = '75efeef89b61d848d5ea351877ba6423a31e58a6'
RUNTIME_STEP_CAP_REVIEWED_FILES = {
    '.github/workflows/pre-release-runtime-suite.yml': 'modified',
}
DISPATCH_GATE_REF_REVIEWED_HEAD = '0267dbdb71f63a2c77e193618e6fba4106e5cd5b'
DISPATCH_GATE_REF_REVIEWED_FILES = {
    '.github/workflows/ci.yml': 'modified',
    '.github/workflows/pre-release-runtime-suite.yml': 'modified',
    '.github/workflows/targeted-demo-acceptance.yml': 'modified',
    'scripts/targeted-gate-ref.py': 'added',
    'scripts/test_targeted_gate_ref.py': 'added',
}
# Bind complete v0.4.26 resolver routing, final consumer origin and required
# producer dependencies. Existing CI runs the real shell/approval regressions.


# Narrow, audited read-only file allowlist. Lifecycle, backup/restore,
# command routing and any newly added CLI source remain unresolved.
READ_ONLY_CLI = {
    'cmd/baha/guided_application_read_context.go',
    'cmd/baha/guided_application_read_context_test.go',
}
# Package-local conformance tests only. No production lifecycle, resolver or
# registry implementation is assumed safe from its package tests alone.
SAFE_CAPABILITY_TESTS = {
    'internal/capability/domain_test.go',
    'internal/capability/integration_contract_test.go',
}
CAPABILITY_CHECKS = [
    {'id': 'capability-package-tests', 'owner': 'internal/capability',
     'command': 'go test ./internal/capability/... -count=1'},
]
# Exact reviewed runtime native-binding projection of PR #1096 (b7b21dad): the
# credential-material + host-port projection source of the switch-back retention
# change. Its paired package regression runs under the existing source-contracts
# check (go test ./internal/application/... ./contracts/...), which qualifies
# this production file exactly like the receipt-pilot sources in the #1091
# bootstrap (83d53e86). No new gate, no runner change: the exact reviewed
# candidate resolves while every other internal/application/ source stays on
# the conservative unresolved branch below.
PROJECTION_REVIEWED_HEAD = 'b7b21dadfc2b4826d51be8a059328bcbdcad1a87'
PROJECTION_REVIEWED_FILES = frozenset({
    'internal/application/runtime_native_binding_projection.go',
    'internal/application/runtime_environment.go',
    'internal/application/runtime_placement_retention_test.go',
})
# #1265 application-implementation-unresolved (gatemap-r4): the manifest parser
# drives the real App-Apply/Promotion path.  manifest.go renders the concrete
# Manifest with its Provider/SQL/Valkey/Identity/TLS/readiness resolution;
# manifest_parse.go parses and validates it.  Bind these EXACT three files to
# the two EXISTING native lifecycle gates (atomic/docker/lifecycle,
# atomic/podman/lifecycle) — the #1259/#1262 pattern: reference existing gates,
# NO new gate, no wildcard over internal/application/*. Every other
# internal/application/* source stays on the conservative unresolved branch.
GATEMAP_R4_MANIFEST_FILES = frozenset({
    'internal/application/manifest.go',
    'internal/application/manifest_parse.go',
    'internal/application/v0425_contract_test.go',
})
# 0428-286 changes these exact CLI lifecycle sources. Their package/build checks
# run alongside the existing native routes declared by source coverage. Keep
# this exact list narrow; other cmd/baha runtime changes remain fail-closed.
APPLICATION_CLI_LIFECYCLE_RUNTIME_FILES = frozenset({
    'cmd/baha/app_core_requirement.go',
    'cmd/baha/app_lifecycle.go',
    'cmd/baha/app_runtime_retirement.go',
})
# 0428-286's pending-owner reconciliation is limited to this production source
# and its paired package regression. The application package check executes
# both; the trusted source catalog supplies the existing native data gate.
APPLICATION_PENDING_OWNER_REVIEWED = frozenset({
    'internal/application/provider_registry_pending.go',
    'internal/application/provider_registry_pending_test.go',
})
# 0428-288's external OTLP resolution fix is limited to this exact production
# source and its paired package regression. Both execute under the application
# package check; the trusted source catalog binds them to the existing native
# coreless-lifecycle gates (the OTLP handoff and lifecycle tests run there).
# Any other application path remains fail-closed below.
APPLICATION_EXTERNAL_OTLP_RESOLUTION_FILES = frozenset({
    'internal/application/external_provider_resolution.go',
    'internal/application/external_provider_target_registration_test.go',
})
# 0428-423: the exact explicit-attachment implementation and its paired
# contract regression are qualified by the application package check and the
# existing Docker/Podman data-capabilities gates. Require the exact pair so a
# future standalone edit to either path remains fail-closed.
APPLICATION_IDENTITY_ATTACHMENT_REVIEWED = frozenset({
    'internal/application/identity_resolution.go',
    'internal/application/app_binding_contract_test.go',
})
APPLICATION_IDENTITY_ATTACHMENT_SOURCE = 'internal/application/identity_resolution.go'
APPLICATION_IDENTITY_ATTACHMENT_TEST = 'internal/application/app_binding_contract_test.go'
# The CLI entry point shares files with lifecycle and MCP authoring code.
# Qualify only the exact attachment patch, including its mandatory tests and
# Go shard binding, rather than classifying either mixed file by name.
CLI_ATTACHMENT_PATCH = {
    'cmd/baha/app_repository_identity.go': (
        '04dc9272ccbb189c062474b9ef05b5c23832fbd7', 'b91d6e86fff7c63deb96f77f1ff610c8270b96ee'),
    'cmd/baha/app_repository_identity_test.go': (
        '86f34140e110da7a5f616722b6887dcc5575ec21', 'a9f459d72c95ba6f3ce52069438144507c547cf8'),
    'cmd/baha/mcp_adoption_tools.go': (
        '1b06a1342f6cb08d8885107fbe2fdb0d90861941', '0861798f1d111632a0e3b8c4503a1acecc772b88'),
    'scripts/pr-go-unit-shard.py': (
        '2b44142536a65ebc56e72fdb5ff3b9c2891742b1', '015eb7c2b944c5ea080fc23ac66d634d1ef32f15'),
}
CLI_ATTACHMENT_SOURCES = frozenset({
    'cmd/baha/app_repository_identity.go',
    'cmd/baha/mcp_adoption_tools.go',
})
PROJECTION_CHECKS = CODE_CHECKS
OPENBAO_CHECKS = [
    {'id': 'openbao-package-tests', 'owner': 'internal/openbao',
     'command': 'python3 scripts/pr-check-runner.py execute --check openbao-package-tests --repository .'},
]
LOGS_CHECKS = [
    {'id': 'logs-package-tests', 'owner': 'internal/logs',
     'command': 'python3 scripts/pr-check-runner.py execute --check logs-package-tests --repository .'},
]
OPENBAO_RETRY_HEAD = '9f715184af7b89ca3011aa4a0636c45138fe2c6b'
OPENBAO_RETRY_FILES = {'internal/openbao/bootstrap.go': 'modified',
                       'internal/openbao/bootstrap_test.go': 'modified'}
HOTFIX_PORT_EVIDENCE_FILES = frozenset({
    'cmd/baha/app_inspect.go',
    'docs/cli/applications.md',
    'docs/de/cli/applications.md',
    'internal/repositoryinspect/compose_analysis.go',
    'internal/repositoryinspect/compose_detection.go',
    'internal/repositoryinspect/compose_resolution_test.go',
    'internal/repositoryinspect/inspect.go',
    'internal/repositoryinspect/model.go',
    'internal/repositoryinspect/workload_source.go',
})
# Focused, package-scoped checks for the read-only repository-inspection
# reconciliation surface. The reconcile command is pure in-memory matching with
# package unit tests and a thin cmd/baha consumer, so these static checks cover
# its actual risk without a native runtime gate. They never exempt the whole
# package: detector, model, finding or manifest files remain unresolved below.
INSPECT_CHECKS = [
    {'id': 'inspect-gofmt', 'owner': 'internal/repositoryinspect formatting',
     'command': 'test -z "$(gofmt -l internal/repositoryinspect)"'},
    {'id': 'inspect-package-tests', 'owner': 'internal/repositoryinspect',
     'command': 'go test ./internal/repositoryinspect/ -count=1'},
    {'id': 'inspect-vet', 'owner': 'internal/repositoryinspect',
     'command': 'go vet ./internal/repositoryinspect/'},
    {'id': 'inspect-consumer-tests', 'owner': 'cmd/baha inspect/reconcile consumers',
     'command': "go test ./cmd/baha -run 'Inspect|Reconcile' -count=1"},
    {'id': 'inspect-consumer-build', 'owner': 'cmd/baha package',
     'command': 'go build -o "$RUNNER_TEMP/baha-inspect" ./cmd/baha'},
]
# Explicitly reviewed reconciliation files that the narrow lane covers. The
# package tests run at the top-level package only, so this is an exact reviewed
# allowlist, not a prefix or name heuristic: any other repositoryinspect file,
# including a future reconcile*.go or a nested subpackage, stays unresolved.
INSPECT_RECONCILE_REVIEWED = frozenset([
    'internal/repositoryinspect/reconcile.go',
    'internal/repositoryinspect/reconcile_default_instance_test.go',
])
# core-750 permanent lane: exact reviewed source of the source-neutral shared
# summary projection. Like INSPECT_RECONCILE_REVIEWED this is an exact reviewed
# path allowlist, never a prefix or name heuristic: the package tests at
# internal/repositoryinspect/ cover this production file and its parity test,
# with zero native release gates. Every other internal/repositoryinspect/*.go
# file stays fail-closed unresolved on the branch below.
INSPECT_PROJECTION_REVIEWED = frozenset([
    'internal/repositoryinspect/inspect.go',
    'internal/repositoryinspect/workload_source_parity_test.go',
])
# Focused, package-scoped checks for the runtime resolver routing surface.
# The resolver is pure in-memory target routing with a thin cmd/baha consumer,
# so package unit tests, vet and the consumer build cover its actual risk
# without a native runtime gate. They never exempt the whole package: any
# other internal/runtime/resolver/*.go stays unresolved below.
RESOLVER_CHECKS = [
    {'id': 'resolver-gofmt', 'owner': 'internal/runtime/resolver formatting',
     'command': 'test -z "$(gofmt -l internal/runtime/resolver)"'},
    {'id': 'resolver-package-tests', 'owner': 'internal/runtime/resolver',
     'command': 'go test ./internal/runtime/resolver/ -count=1'},
    {'id': 'resolver-vet', 'owner': 'internal/runtime/resolver',
     'command': 'go vet ./internal/runtime/resolver/'},
    {'id': 'resolver-consumer-build', 'owner': 'cmd/baha package',
     'command': 'go build -o "$RUNNER_TEMP/baha-resolver" ./cmd/baha'},
]
# core-1220 permanent lane: exact reviewed source of the resolver routing
# qualification. Like INSPECT_PROJECTION_REVIEWED and INSPECT_RECONCILE_REVIEWED
# this is an exact reviewed path allowlist, never a prefix or name heuristic:
# the package tests at internal/runtime/resolver/ cover this production file,
# with zero native release gates. Every other internal/runtime/resolver/*.go
# file stays fail-closed unresolved on the branch below.
RESOLVER_ROUTING_REVIEWED = frozenset([
    'internal/runtime/resolver/resolver.go',
    'internal/runtime/resolver/resolver_test.go',
])
# core-751 prospective scope is explicit but never a path-only qualification.
# Source review and immutable commit binding must precede resolved coverage.
INSPECT_IMPORT_CANDIDATE_FILES = {
    'internal/repositoryinspect/capability_detection_runtime.go': 'modified',
    'internal/repositoryinspect/capability_detection_js_context.go': 'added',
    'internal/repositoryinspect/capability_import_detection_test.go': 'added',
}
INSPECT_IMPORT_REQUIRED_IDS = frozenset(check['id'] for check in INSPECT_CHECKS)

# Independently reviewed exact candidates: commit ancestry and complete diff
# status are both mandatory, never a reusable path-only allowlist.
CORE_751_REVIEWED_HEAD = 'cf0a19bc4c8f398d7ee3fc07a635833168081ff5'
CORE_991_REVIEWED_HEAD = 'eeda633071714a0b43551ab947ad036ffaac1b1b'
CORE_982_REVIEWED_HEAD = '0ab44b7edb94618489cb505cf897ff7e6d73da6c'
# Independently qualified GC candidate is bound to its immutable full SHA.
# Any follow-up contents, changed file inventory or rename stays unresolved.
GC_999_REVIEWED_HEAD = '31089e281390c58189199b25d22925c590ab228d'
GC_999_REVIEWED_FILES = {
    '.github/workflows/artifact-gc.yml': 'modified',
    '.github/workflows/ci.yml': 'modified',
    'scripts/test_artifact_gc.py': 'modified',
}


RUNTIME_RESET_REVIEWED_HEAD = 'e6616b4504130d5143d32dd85acf65419e943f07'
RUNTIME_RESET_REVIEWED_FILES = {
    'scripts/ci-runtime-reset.sh': 'modified',
    'scripts/test_ci_runtime_reset_scope.py': 'added',
}
PODMAN_CONSENT_REVIEWED_HEAD = 'c3809b12c345f675359c85f4ac3aeffc8948eaab'
PODMAN_CONSENT_REVIEWED_FILES = {
    '.github/workflows/podman-acceptance.yml': 'modified',
    'scripts/ci-podman-typed-consent.py': 'added',
    'scripts/test_ci_podman_typed_consent.py': 'added',
}
MCP_PRECONDITIONS_REVIEWED_HEAD = '3dfac93c0775f0d6739e9d696033307250a81093'
MCP_PRECONDITIONS_REVIEWED_FILES = {
    'cmd/baha/mcp_preconditions_test.go': 'added',
}


SQL_RUNTIME_LAYOUT_REVIEWED_HEAD = '887eece62ffdfe2ba694ceb1f332dc5a74ce7872'
SQL_RUNTIME_LAYOUT_REVIEWED_FILES = {
    'internal/application/backend_probe_test.go': 'modified',
    'internal/application/runtime_environment.go': 'added',
    'internal/application/runtime_postgres.go': 'modified',
}

CORE_982_REVIEWED_FILES = {
    '.github/workflows/ci.yml': 'modified',
    'scripts/test_pr_actions_summary.py': 'added',
}
CORE_991_REVIEWED_FILES = {
    'scripts/pr-check-runner.py': 'modified',
    'scripts/pr-gate-plan.py': 'modified',
    'scripts/test_pr_check_runner.py': 'modified',
    'scripts/test_pr_gate_plan.py': 'modified',
}

# Independently reviewed immutable source and trusted merge-base for core-893 PR #930.
# SHA commits cryptographically bind file contents and tree; path matching alone never qualifies.
# This is NOT a general CI allowlist: missing, additional, renamed or unrelated
# paths continue through the conservative unresolved classifier.

# Immutable independently reviewed #953 CI/executor change; source-tree binding
# is the commit SHA, not a reusable matching-path exemption.  The stable
# merge-base permits ordinary integration of later develop commits.
CORE_752_CI_HEAD = '211d19b13a206040f0f32506e5f5f85d4a467287'
# Original review base is embodied in the authenticated reviewed commit ancestry.
# The current merge-base changes after normal develop integration.
CORE_752_CI_MERGE_BASE = 'e8b021fe63c61abc0990a560e5f2915bb70c2c13'

# Independent manager qualification of the corrected #957 source. This record
# is read only from trusted develop; it cannot authorize an unreviewed follow-up.

# Independent Maintainer source review for registration CI (#974), not task
# acceptance or authorization of future core-921 production registration edits.
# Evidence: run 38929047340; actual hosted route pilots remain required after
# integration. The immutable commit and exact statuses bind this bootstrap.

# Independently reviewed production registration, SDK error/consent semantics,
# and coreless SQL fixture. Full native MCP run 39605072620 passed every step,
# including cleanup. Retirement is a prerequisite integrated independently;
# the exact remaining 20 paths and clean Git merge bind this source only.
CORE_921_PRODUCTION_REVIEWED_HEAD = 'b31fe8918e319e3ad1505ffaaa1209c1343a5d13'
CORE_921_PRODUCTION_REVIEWED_FILES = {
    '.github/workflows/docker-runtime-acceptance.yml': 'modified',
    'cmd/baha/app_machine_adapters.go': 'modified',
    'cmd/baha/app_machine_adapters_test.go': 'modified',
    'cmd/baha/app_mcp_provider_edit_native_test.go': 'added',
    'cmd/baha/app_provider_choice.go': 'modified',
    'cmd/baha/app_registration_921.go': 'added',
    'cmd/baha/commands.go': 'modified',
    'cmd/baha/machine_coverage.go': 'modified',
    'cmd/baha/main.go': 'modified',
    'cmd/baha/mcp_tools.go': 'modified',
    'cmd/baha/registration_921_test.go': 'added',
    'contracts/machine/v1/control.golden.json': 'modified',
    'docs/cli/command-index.md': 'modified',
    'docs/de/cli/command-index.md': 'modified',
    'docs/de/reference/cli-machine-coverage.md': 'modified',
    'docs/de/reference/mcp.md': 'modified',
    'docs/reference/cli-machine-coverage.md': 'modified',
    'docs/reference/mcp.md': 'modified',
    'internal/machine/contract.go': 'modified',
    'scripts/test_pr_registration_ci.py': 'modified',
}

# Proposed exact qualification for core-917 (#975). This record becomes an
# authority only after independent policy review and integration into develop.
# Source inspection: PR review 5555616115. Focused + Docker/Podman evidence:
# run 38995396298, source d8caa81f, integration e1a7f0cb. These references explain
# the decision; current integration results must still be authenticated afresh.
# Never accept the same paths with different source, statuses or extra changes.
CORE_917_REVIEWED_HEAD = 'd8caa81f0c85bf4f9f48797408a9bfdb99c15b2e'
CORE_917_REVIEWED_FILES = {
    'cmd/baha/app_core_requirement.go': 'modified',
    'cmd/baha/app_new_wizard.go': 'modified',
    'cmd/baha/app_new_wizard_test.go': 'modified',
    'cmd/baha/app_wizard_controller.go': 'modified',
    'cmd/baha/application_backend_placement_owner.go': 'modified',
    'cmd/baha/application_provider_preferences.go': 'added',
    'internal/application/manifest.go': 'modified',
    'internal/application/provider_preferences.go': 'added',
    'internal/application/provider_preferences_test.go': 'added',
    'internal/application/provider_registry.go': 'modified',
    'internal/deployment/deployment_store.go': 'modified',
    'internal/development/project.go': 'modified',
}
CORE_917_REQUIRED_GATES = {'atomic/docker/lifecycle', 'atomic/podman/lifecycle'}

# Proposed independent core-918 qualification: immutable reviewed source, exact
# 21-file diff (including 15 previously unresolved paths), and only verified
# normal trusted-target merges. This record is NOT a reusable file allowlist.
CORE_918_REVIEWED_HEAD = '95eed33e6a3852c21b8dc1a25ccc17e601f38da8'
CORE_918_REVIEWED_FILES = {
    'cmd/baha/app_apply.go': 'modified',
    'cmd/baha/app_apply_lifecycle.go': 'modified',
    'cmd/baha/app_apply_result.go': 'added',
    'cmd/baha/app_apply_result_test.go': 'added',
    'cmd/baha/app_edit.go': 'added',
    'cmd/baha/app_edit_apply.go': 'added',
    'cmd/baha/app_edit_apply_result.go': 'added',
    'cmd/baha/app_edit_apply_test.go': 'added',
    'cmd/baha/app_edit_test.go': 'added',
    'cmd/baha/app_machine_adapters.go': 'modified',
    'cmd/baha/app_machine_adapters_test.go': 'modified',
    'cmd/baha/application_native_backend_impact.go': 'modified',
    'cmd/baha/application_native_backend_impact_test.go': 'added',
    'cmd/baha/application_native_backend_observation.go': 'modified',
    'cmd/baha/application_native_sql_projection.go': 'added',
    'cmd/baha/application_native_sql_projection_unix.go': 'added',
    'cmd/baha/application_native_sql_projection_windows.go': 'added',
    'cmd/baha/application_provider_impact.go': 'modified',
    'internal/application/backend_probe_test.go': 'modified',
    'internal/application/runtime_backend_probe.go': 'modified',
    'internal/application/runtime_postgres.go': 'modified',
}
CORE_918_REQUIRED_GATES = {'atomic/docker/lifecycle', 'atomic/podman/lifecycle'}

# PR #1272 exact reviewed candidate (registration-mixed fix, head 72c14450):
# three modified sources — a negative-schema regression test, the Workload.Compose
# omitempty authoring fix, and the restored CHANGELOG note. No production authoring
# or mutation semantics beyond the omitempty tag; no generic cmd/baha/mcp_ or
# internal/application exemption. Coverage resolves only for this exact three-file
# candidate with a clean trusted-target integration, and only if the two native
# lifecycle gates actually execute the new cmd/baha tests (core-754/mcp pattern),
# not merely path-prefix or generic test coverage.
PR1272_REGISTRATION_MIXED_HEAD = '72c14450e13f63b05f3d29bd2c4e87c65b11488c'
PR1272_REGISTRATION_MIXED_FILES = {
    'cmd/baha/mcp_application_authoring_test.go': 'modified',
    'internal/application/manifest.go': 'modified',
    'CHANGELOG.md': 'modified',
}
PR1272_REGISTRATION_MIXED_GATES = {'atomic/docker/lifecycle', 'atomic/podman/lifecycle'}

# cmd/baha test files that are bound by an EXACT reviewed-test-candidate clause
# (APPID_FIX and its follow-ups). A PR whose head does NOT match that exact
# reviewed SHA keeps the fail-closed ancestry contract and must stay unresolved
# rather than inherit the generic cmd/baha/*_test.go cli-gofmt binding. Any
# OTHER cmd/baha/*_test.go (not in this set) is eligible for the generic
# test-only binding below.
def core752_reviewed_merge_chain(target, head, reviewed=None, repository='.'):
    """Trust only clean, first-parent-preserving merges of trusted target commits.

    Every second parent must belong to the *current* trusted target history;
    each merge tree must be exactly Git's computed clean result. Never accept
    arbitrary amended content, rebases, cherry-picks or side-branch merges.
    """
    reviewed = reviewed or CORE_752_CI_HEAD
    def git(*args):
        try:
            return subprocess.run(['git', '-C', str(repository), *args],
                                  text=True, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, check=False)
        except OSError:
            return None
    if not all(isinstance(x, str) and len(x) == 40 for x in (target, head, reviewed)):
        return False
    for _ in range(64):
        if head == reviewed:
            return True
        parents = git('rev-list', '--parents', '-n', '1', head)
        if not parents or parents.returncode or len(parents.stdout.strip().split()) != 3:
            return False
        commit, previous, trusted = parents.stdout.strip().split()
        if commit != head:
            return False
        ancestry = git('merge-base', '--is-ancestor', trusted, target)
        if not ancestry or ancestry.returncode:
            return False
        expected = git('merge-tree', '--write-tree', previous, trusted)
        actual = git('rev-parse', '--verify', head + '^{tree}')
        if not expected or expected.returncode or not actual or actual.returncode:
            return False
        if expected.stdout.strip().splitlines()[0] != actual.stdout.strip():
            return False
        head = previous
    return False


# Execution of this reviewed test candidate is not content qualification.
CORE_754_TEST_HEAD = '5a3813385af5392a9be3095bd038424a4f9950b7'
CORE_754_TEST_PATH = 'cmd/baha/mcp_preconditions_test.go'
CORE_754_TEST_CHECK = 'wizard-core754-mcp-tests'

PLANNING_SCRIPTS = {'scripts/pr-gate-plan.py', 'scripts/test_pr_gate_plan.py',
                    'scripts/test_pr_gate_coverage.py',
                    'scripts/pr-diff-base.py', 'scripts/test_pr_diff_base.py'}
PLANNING_WORKFLOWS = {'.github/workflows/pages.yml'}
# Commit receipts record only the merged SHA and PR. Their normal regression
# tests run with CI helper changes; no separate evidence or approval path exists.
RECEIPT_CONTROL_PLANE_SCRIPTS = frozenset({
    'scripts/receipt_writer.py', 'scripts/ci-workflow-policy.sh',
})
RECEIPT_CONTROL_PLANE_TEST_SCRIPTS = frozenset({
    'scripts/test_receipt_writer.py', 'scripts/test_receipt_postrun.py',
})
RECEIPT_CONTROL_PLANE_WORKFLOWS = frozenset({'.github/workflows/receipt-post-run.yml'})

CI_CHECKS = [
    # card 0428-253: test_pr_ci_fallback.py carries the deleted-source
    # advisory regressions; it runs with this check AND in ci-executor-tests.
    # card 0429-069: test_pr_native_gate_plan.py carries the trusted-family
    # reconciliation regressions for pr-native-gate-plan.py; an unregistered
    # suite silently never runs (job 14144947258 precedent).
    {'id': 'pr-planner-tests', 'owner': 'scripts/test_pr_gate_plan.py',
     'command': ('python3 -m unittest scripts/test_pr_gate_plan.py '
                 'scripts/test_pr_gate_coverage.py '
                 'scripts/test_pr_native_gate_plan.py '
                 'scripts/test_pr_ci_fallback.py '
                 'scripts/test_pre_release_runtime_reuse.py')},
    {'id': 'ci-policy', 'owner': 'scripts/ci-workflow-policy.sh',
     'command': 'bash scripts/ci-workflow-policy.sh'},
    {'id': 'ci-executor-tests', 'owner': 'normal selected CI regressions',
     'command': 'python3 scripts/pr-check-runner.py execute --check ci-executor-tests --repository .'},
    {'id': 'receipt-execution-tests', 'owner': 'v0.4.27 receipt control plane',
     'command': 'PYTHONPATH=scripts python3 -m unittest scripts/test_receipt_writer.py scripts/test_receipt_postrun.py'},
]

WORKFLOW_SYNTAX_CHECKS = [
    {'id': 'ci-actionlint', 'owner': '.github/workflows workflow syntax',
     'command': 'go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck='},
]

# Lightweight Pins-Data validation for release consumer-pins metadata. A
# docs/releases/<tag>.consumer-pins.json file is immutable source data, not a
# code path: it records the exact immutable Core/Connector/Console/Demo commits
# that a release must reproduce. The pinned consumer-repository identities are
# private, so the validation reads only the file's embedded origin repository
# and commit and re-derives the acyclic, source-owned consumer graph without
# publishing or fetching private sources. No runtime gate is selected: a pins
# metadata add changes no executable code and requires no native release gate.
PINNED_CONSUMER_REPOSITORIES = {
    'core': 'mcpdev80/baseharbor', 'demo': 'mcpdev80/baseharbor-demo',
    'console': 'mcpdev80/baseharbor-console',
    'connector': 'mcpdev80/baseharbor-node-connector',
}
# Each gate must pin exactly one consumer role from the correct repository with
# a 40-hex commit; the joint live-console gate additionally requires the
# Connector origin that seeds the Console origin. This is the public surface of
# the immutable chain the release resolver reproduces.
PINNED_PINS_VALIDATION = [
    {'id': 'pins-data-validation', 'owner': 'scripts/ecosystem_release_pins.py',
     'command': ('python3 scripts/pr-check-runner.py execute --check pins-data-validation '
                 '--repository .')},
]

# Release metadata only: verify the immutable Demo SHA without scheduling
# application or runtime suites.
DEMO_SOURCE_PIN_VALIDATION = [
    {'id': 'demo-source-pin-validation', 'owner': 'exact immutable Demo source pin',
     'command': ('python3 scripts/pr-check-runner.py execute --check '
                 'demo-source-pin-validation --repository .')},
]
def openbao_retry_checks(diff, repository='.', context_repository=None,
                         context_target_branch=None):
    branch = os.environ.get('GITHUB_BASE_REF', '') if context_target_branch is None else context_target_branch
    if branch == 'develop' and exact_frozen_source_scope(
            diff, OPENBAO_RETRY_HEAD, OPENBAO_RETRY_FILES, repository, context_repository):
        return CODE_CHECKS + OPENBAO_CHECKS
    return None


def hotfix_scoped_product_checks(diff, repository, context_repository, context_target_branch):
    branch = os.environ.get('GITHUB_BASE_REF', '') if context_target_branch is None else context_target_branch
    if branch not in {'develop', 'release/v0.4.28.1'}:
        return None
    valid, _ = validated_diff(diff)
    if not valid or any(row.get('status') != 'modified' for row in diff['changes']):
        return None
    changed = {row['path'] for row in diff['changes']}
    scope = set()
    checks = []
    if changed.intersection(HOTFIX_PORT_EVIDENCE_FILES):
        scope.update(HOTFIX_PORT_EVIDENCE_FILES)
        checks.extend(INSPECT_CHECKS + CLI_PACKAGE_CHECKS + DOC_CHECKS)
    if OPENBAO_RETRY_FILES.keys() <= changed:
        scope.update(OPENBAO_RETRY_FILES)
        checks.extend(CODE_CHECKS + OPENBAO_CHECKS)
    if checks and verified_modified_source_scope(diff, scope, repository, context_repository):
        return checks
    return None


def exact_frozen_source_scope(diff, frozen_head, files, repository, context_repository):
    return (bool(frozen_head) and verified_modified_source_scope(
        diff, files, repository, context_repository, require_all=True)
        and {row['path']: row['status'] for row in diff['changes']} == files
        and core752_reviewed_merge_chain(diff['target_base_sha'], diff['head_sha'],
                                         frozen_head, repository))


def verified_modified_source_scope(diff, paths, repository, context_repository, *, require_all=False):
    """Re-resolve the exact candidate before applying a trusted hotfix path scope."""
    valid, _ = validated_diff(diff)
    context_repository = os.environ.get('GITHUB_REPOSITORY', '') if context_repository is None else context_repository
    if (not valid or diff['broad_required'] or not diff.get('integration_sha') or
            context_repository != 'mcpdev80/baseharbor'):
        return False
    changed = {row.get('path') for row in diff['changes']}
    if (not changed or not changed <= set(paths) or
            (require_all and changed != set(paths)) or
            any(row.get('status') != 'modified' for row in diff['changes'])):
        return False
    try:
        import importlib.util
        spec = importlib.util.spec_from_file_location('exact_frozen_diff', ROOT / 'pr-diff-base.py')
        resolver = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(resolver)
        actual = resolver.resolve_pr_diff(repository, diff['target_base_sha'],
                                          diff['head_sha'], diff['integration_sha'])
        if actual != diff or actual['broad_required']:
            return False
        raw = subprocess.check_output(
            ['git', '-C', str(repository), 'diff', '--raw', '--no-renames', '-z',
             diff['target_base_sha'], diff['integration_sha'], '--'],
            stderr=subprocess.DEVNULL)
        entries = raw.rstrip(b'\0').split(b'\0')
        return (len(entries) == 2 * len(changed)
                and all(entry.startswith(b':100644 100644 ') for entry in entries[::2]))
    except (OSError, subprocess.CalledProcessError, ValueError, TypeError, KeyError):
        return False


def supported_pr_target_branch(branch):
    """Accept integration, versioned release and existing stack targets."""
    if not isinstance(branch, str):
        return False
    return (branch == 'develop'
            or any(branch.startswith(prefix) and len(branch) > len(prefix)
                   for prefix in ('lane-', 'cli2-', 'w0'))
            or re.fullmatch(r'release/v[0-9]+[.][0-9]+[.][0-9]+([.][0-9]+|-[0-9A-Za-z.-]+)?',
                            branch) is not None)



PUBLISHED_DEVELOP_WORKFLOWS = {
    '.github/workflows/ci.yml',
    '.github/workflows/release.yml',
    '.github/workflows/targeted-demo-acceptance.yml',
}
PUBLISHED_DEVELOP_PROSE = {
    'docs/de/releases/index.md',
    'docs/de/releases/v0.4.28.1.md',
    'docs/de/releases/v0.4.28.md',
    'docs/de/roadmap.md',
    'docs/releases/index.md',
    'docs/releases/v0.4.28.1.md',
    'docs/releases/v0.4.28.md',
    'docs/roadmap.md',
}
PUBLISHED_DEVELOP_EVIDENCE = {
    'evidence-r28/w142-0428-287-hop.md': 'v0.4.29',
    'w219-0428-271-0428-286-1820hop-plan/evidence/2026-11-25/w219-0428-271-0428-286-1820hop.md':
        'v0.4.29',
}


def published_develop_blob(repository, context_repository, context_target_branch,
                           integration_sha, tag, path):
    """Verify a regular file against an annotated release on protected Main."""
    if (context_repository != 'mcpdev80/baseharbor' or context_target_branch != 'develop'
            or not re.fullmatch(r'[0-9a-f]{40}', str(integration_sha))
            or not re.fullmatch(r'v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2,3}', tag)):
        return None
    command = ['git', '-C', str(repository)]
    ref = 'refs/tags/' + tag
    try:
        if subprocess.check_output(command + ['cat-file', '-t', ref], stderr=subprocess.DEVNULL).strip() != b'tag':
            return None
        released = subprocess.check_output(
            command + ['rev-parse', '--verify', ref + '^{commit}'],
            stderr=subprocess.DEVNULL, text=True).strip()
        subprocess.check_call(command + ['merge-base', '--is-ancestor', released,
                                         'refs/remotes/origin/main'], stderr=subprocess.DEVNULL)
        published_entry = subprocess.check_output(
            command + ['ls-tree', released, '--', path], stderr=subprocess.DEVNULL)
        integrated_entry = subprocess.check_output(
            command + ['ls-tree', integration_sha, '--', path], stderr=subprocess.DEVNULL)
        if published_entry != integrated_entry or not published_entry.startswith(b'100644 blob '):
            return None
        return subprocess.check_output(command + ['show', released + ':' + path], stderr=subprocess.DEVNULL)
    except (OSError, subprocess.CalledProcessError):
        return None


def targeted_plan(diff, requirements, mapping, repository='.',
         context_repository=None, context_target_branch=None):
    if mapping.get('schema') != 'baseharbor.pr-gate-map/v1':
        raise ValueError('unsupported mapping schema')
    release = mapping['release']
    if release not in requirements.get('releases', []):
        raise ValueError('release absent from gate catalog')
    # Release-only gates stay tied to their explicit catalog label. In particular,
    # atomic/static/ci-fast-check is introduced for v0.4.28 and must not enter the
    # v0.4.27 PR selection or the normal feature-PR CI path.
    catalog = [g['id'] for g in requirements['gates'] if release in g['required_for']]
    if len(set(catalog)) != len(catalog) or not catalog:
        raise ValueError('duplicate or empty gate catalog')
    available = set(catalog)
    identifiers = {key: diff.get(key) for key in
                   ('target_base_sha', 'head_sha', 'merge_base_sha', 'integration_sha')}
    valid, problems = validated_diff(diff)
    unresolved = ['invalid diff-base input: ' + p for p in problems]
    reasons = []
    areas = set()
    paths = []
    path_status = {}
    if valid and diff['broad_required']:
        unresolved.append('diff-base requires unresolved coverage: ' +
                          json.dumps(diff.get('reasons', []), sort_keys=True))
    if valid:
        for change in diff['changes']:
            status = change.get('status')
            if status in ('renamed', 'copied'):
                names = [change.get('old_path'), change.get('new_path')]
            elif status in ('added', 'deleted', 'modified', 'type_changed'):
                names = [change.get('path')]
            else:
                unresolved.append('unrecognized change status: ' + repr(status))
                continue
            if any(not isinstance(n, str) or not n or n.startswith('/') or
                   '..' in n.split('/') for n in names):
                unresolved.append('invalid changed path')
                continue
            paths.extend(names)
            for name in names:
                path_status[name] = status
    if not paths:
        unresolved.append('empty or unverified changes cannot exempt checks')
    selected = set()
    validations = {}
    def require(checks):
        for check in checks:
            validations[check['id']] = check
    if (valid and not diff['broad_required'] and not unresolved and
            identifiers['integration_sha'] is not None and
            len(paths) == len(EDIT_SQL_PREVIEW_REVIEWED_FILES) and
            path_status == EDIT_SQL_PREVIEW_REVIEWED_FILES and
            core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                         identifiers['head_sha'],
                                         EDIT_SQL_PREVIEW_REVIEWED_HEAD, repository)):
        require(CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS +
                [wizard_check(name) for name in EDIT_SQL_PREVIEW_CHECKS])
        absent = sorted(EDIT_SQL_PREVIEW_GATES - available)
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'unresolved' if absent else 'resolved',
                'unresolved_coverage': ['required SQL Edit gates absent: ' + ', '.join(absent)] if absent else [],
                'broad_required': bool(absent),
                'selected_gates': sorted(EDIT_SQL_PREVIEW_GATES & available),
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': 'Every required validation and both native SQL gates must execute and pass.',
                'reasons': ['Owner-qualified SQL Edit source: exact ten-file source and clean trusted-target integration; no native waiver.']}
    # Exact source hashes bind all content, including individual file status.
    # Each clean develop merge is proved by the existing Git tree/ancestry owner.
    for reviewed, expected, checks, label in (
        (EDIT_REFUSAL_RESULT_REVIEWED_HEAD, EDIT_REFUSAL_RESULT_REVIEWED_FILES,
         CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS,
         'reviewed pre-execution Edit refusal accuracy with mandatory Guided regressions'),
        (MCP_PUBLIC_BOOTSTRAP_REVIEWED_HEAD, MCP_PUBLIC_BOOTSTRAP_REVIEWED_FILES,
         CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS +
         [wizard_check('wizard-machine-adapter-tests'), wizard_check('wizard-core921-tests')],
         'reviewed fresh public MCP proposal bootstrap with strict apply revision'),
        (NEW_TERMINAL_INPUT_REVIEWED_HEAD, NEW_TERMINAL_INPUT_REVIEWED_FILES,
         CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS + [wizard_check('wizard-app-new-tests')],
         'reviewed terminal Name delegation preserving New preview cancellation'),
        (DOCKER_RUNTIME_FIXTURE_REVIEWED_HEAD, DOCKER_RUNTIME_FIXTURE_REVIEWED_FILES,
         CI_CHECKS + CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS + WORKFLOW_SYNTAX_CHECKS,
         'reviewed native Docker fixture and authenticated eight-family runtime evidence'),
        (RETIREMENT_PREFERENCES_REVIEWED_HEAD, RETIREMENT_PREFERENCES_REVIEWED_FILES,
         CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS,
         'reviewed withdrawal preferences projection preserving canonical owners'),
        (UNBOUND_SQL_RETIREMENT_REVIEWED_HEAD, UNBOUND_SQL_RETIREMENT_REVIEWED_FILES,
         CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS +
         [wizard_check('wizard-runtime-retirement-tests')],
         'Owner-qualified already-unbound logical SQL verification; native acceptance remains separate'),
        (PODMAN_PG17_RECOVERY_REVIEWED_HEAD, PODMAN_PG17_RECOVERY_REVIEWED_FILES,
         CI_CHECKS + CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS + WORKFLOW_SYNTAX_CHECKS,
         'reviewed native PG17 rootless recovery and foreign-resource protection'),
        (EDIT_AUTOMATIC_INPUT_REVIEWED_HEAD, EDIT_AUTOMATIC_INPUT_REVIEWED_FILES,
         CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS +
         [wizard_check('wizard-app-edit-tests')],
         'reviewed Automatic input parsing repair; lifecycle unchanged'),
         (EDIT_ZERO_PREVIEW_REVIEWED_HEAD, EDIT_ZERO_PREVIEW_REVIEWED_FILES,
          CODE_CHECKS + CLI_CHECKS + WIZARD_BASE_CHECKS +
          [wizard_check('wizard-app-edit-tests')],
          'reviewed zero-needs Edit preview envelope with guided regression'),
         (RUNTIME_STEP_CAP_REVIEWED_HEAD, RUNTIME_STEP_CAP_REVIEWED_FILES,
          CI_CHECKS + WORKFLOW_SYNTAX_CHECKS,
          'reviewed data-capabilities runtime gate step budget split'),
         (DISPATCH_GATE_REF_REVIEWED_HEAD, DISPATCH_GATE_REF_REVIEWED_FILES,
          CI_CHECKS + WORKFLOW_SYNTAX_CHECKS,
          'reviewed bare-SHA dispatch input resolution before atomic gate checkout'),
        (RUNTIME_RESET_REVIEWED_HEAD, RUNTIME_RESET_REVIEWED_FILES,
         CI_CHECKS + WORKFLOW_SYNTAX_CHECKS, 'reviewed scoped-reset source'),
        (PODMAN_CONSENT_REVIEWED_HEAD, PODMAN_CONSENT_REVIEWED_FILES,
         CI_CHECKS + WORKFLOW_SYNTAX_CHECKS, 'reviewed operations-bound consent source'),
        (MCP_PRECONDITIONS_REVIEWED_HEAD, MCP_PRECONDITIONS_REVIEWED_FILES,
         WIZARD_BASE_CHECKS + [wizard_check(CORE_754_TEST_CHECK)],
         'reviewed MCP precondition tests'),
        (SQL_RUNTIME_LAYOUT_REVIEWED_HEAD, SQL_RUNTIME_LAYOUT_REVIEWED_FILES,
         CODE_CHECKS + CLI_CHECKS, 'reviewed SQL runtime layout source'),
        (CORE_751_REVIEWED_HEAD, INSPECT_IMPORT_CANDIDATE_FILES,
         INSPECT_CHECKS, 'core-751 reviewed import evidence'),
        (CORE_991_REVIEWED_HEAD, CORE_991_REVIEWED_FILES,
         CI_CHECKS + WORKFLOW_SYNTAX_CHECKS,
         'reviewed core-754/core-918 trusted CI integration'),
        (CORE_982_REVIEWED_HEAD, CORE_982_REVIEWED_FILES,
         CI_CHECKS + WORKFLOW_SYNTAX_CHECKS,
         'reviewed core-894 Actions summary presentation'),
         (GC_999_REVIEWED_HEAD, GC_999_REVIEWED_FILES,
           CI_CHECKS + WORKFLOW_SYNTAX_CHECKS,
           'reviewed exact #999 GC evidence retention candidate'),
     ):
        if (valid and not diff['broad_required'] and not unresolved and
                identifiers['integration_sha'] is not None and
                len(paths) == len(expected) and set(paths) == set(expected) and
                all(ch.get('status') == expected.get(ch.get('path'))
                    for ch in diff['changes']) and
                core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                             identifiers['head_sha'], reviewed)):
            require(checks)
            return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                    'mapping_schema': mapping['schema'], 'release': release,
                    'coverage_status': 'resolved', 'unresolved_coverage': [],
                    'broad_required': False, 'selected_gates': [],
                    'required_validation_checks': [validations[k] for k in sorted(validations)],
                    'validation_contract': ('Every listed test must execute and PASS on the '
                        'authenticated current integration. Missing, skipped and failed '
                        'validations block in the existing trusted final verifier.'),
                    'reasons': [label + ': exact source hash, complete changed status '
                                'set and proven clean trusted-target merge only']}
    # Reuse the existing content/ancestry proof for strict target updates.
    # Resolver validation proves the current PR integration parents and tree;
    # this rule only covers the immutable reviewed source and clean target merges.
    if (valid and not diff['broad_required'] and not unresolved and
            identifiers['integration_sha'] is not None and
            len(paths) == len(CORE_917_REVIEWED_FILES) and
            set(paths) == set(CORE_917_REVIEWED_FILES) and
            all(ch.get('status') == CORE_917_REVIEWED_FILES.get(ch.get('path'))
                for ch in diff['changes']) and
            core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                         identifiers['head_sha'], CORE_917_REVIEWED_HEAD)):
        require(CODE_CHECKS)
        require(CLI_CHECKS)
        require(WIZARD_BASE_CHECKS)
        require([wizard_check('wizard-app-new-tests'), wizard_check('wizard-controller-tests')])
        absent = sorted(CORE_917_REQUIRED_GATES - available)
        if absent:
            unresolved.append('reviewed core-917 gates absent from trusted catalog: ' + ', '.join(absent))
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'unresolved' if unresolved else 'resolved',
                'unresolved_coverage': unresolved, 'broad_required': bool(unresolved),
                'selected_gates': sorted(CORE_917_REQUIRED_GATES & available),
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': ('Require every listed validation and authenticated native gate '
                    'for the exact current integration; prior evidence is not automatically reusable. '
                    'If unresolved, final check MUST fail closed.'),
                'reasons': ['exact core-917 source reviewed in #975 review 5555616115; '
                            'New/controller/Guided/owner contracts and both native lifecycle gates; '
                            'qualification evidence run 38995396298, not a path-wide exemption']}
    # Independently reviewed full Edit/Apply source and exact statuses only.
    # No path-only approval: the normal trusted-target merge proof checks each
    # merge tree; unrelated changes after the review commit fail closed.
    if (valid and not diff['broad_required'] and not unresolved and
            identifiers['integration_sha'] is not None and
            len(paths) == len(CORE_918_REVIEWED_FILES) and
            set(paths) == set(CORE_918_REVIEWED_FILES) and
            all(change.get('status') == CORE_918_REVIEWED_FILES.get(change.get('path'))
                for change in diff['changes']) and
            core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                         identifiers['head_sha'], CORE_918_REVIEWED_HEAD)):
        require(CODE_CHECKS)
        require(CLI_CHECKS)
        require(WIZARD_BASE_CHECKS)
        require([wizard_check('wizard-app-edit-tests'),
                 wizard_check('wizard-machine-adapter-tests'),
                 wizard_check('wizard-core918-native-sql-safety-tests')])
        absent = sorted(CORE_918_REQUIRED_GATES - available)
        if absent:
            unresolved.append('reviewed core-918 required gates absent: ' + ', '.join(absent))
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'unresolved' if unresolved else 'resolved',
                'unresolved_coverage': unresolved, 'broad_required': bool(unresolved),
                'selected_gates': sorted(CORE_918_REQUIRED_GATES & available),
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': ('All checks and both native lifecycle gates must pass for '
                                        'the currently verified integration; missing/failed/skipped '
                                        'results fail closed.'),
                'reasons': ['Exact 21-file core-918 candidate, reviewed source SHA and '
                            'clean trusted-target integration only; no file-wide exemption']}
    # PR #1272 registration-mixed authoring fix: three modified files only. No
    # generic cmd/baha/mcp_ or internal/application exemption. Coverage resolves
    # only for this exact three-file candidate with a clean trusted-target merge
    # and only if both native lifecycle gates are present and actually run the new
    # cmd/baha tests; any other head, path set or status, or a missing lifecycle
    # gate keeps the registration-mixed fallthrough unresolved.
    if (valid and not diff['broad_required'] and not unresolved and
            identifiers['integration_sha'] is not None and
            len(paths) == len(PR1272_REGISTRATION_MIXED_FILES) and
            set(paths) == set(PR1272_REGISTRATION_MIXED_FILES) and
            all(ch.get('status') == PR1272_REGISTRATION_MIXED_FILES.get(ch.get('path'))
                for ch in diff['changes']) and
            core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                         identifiers['head_sha'],
                                         PR1272_REGISTRATION_MIXED_HEAD)):
        require(WIZARD_BASE_CHECKS)
        absent = sorted(PR1272_REGISTRATION_MIXED_GATES - available)
        if absent:
            unresolved.append('reviewed registration-mixed lifecycle gates absent: ' + ', '.join(absent))
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'unresolved' if unresolved else 'resolved',
                'unresolved_coverage': unresolved, 'broad_required': bool(unresolved),
                'selected_gates': sorted(PR1272_REGISTRATION_MIXED_GATES & available),
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': ('Every listed validation and both native lifecycle '
                    'gates must execute and pass for the exact reviewed candidate; missing, '
                    'skipped and failed results fail closed. Not a path-wide registration-mixed '
                    'exemption.'),
                'reasons': ['PR #1272 exact three-file registration-mixed candidate at '
                            '72c14450 with clean trusted-target integration; both native '
                            'lifecycle gates must run the new cmd/baha authoring tests']}
    # The exact reviewed orchestration bundle receives named targeted coverage,
    # not a directory-level security/evidence exception.
    # This authority lives on trusted develop. Only the reviewed source or
    # proven clean first-parent merges from trusted target history qualify.
    # core-921 reviewed production registration coverage. No path-only approval:
    # the exact shared registration handlers, the golden contract/registry, the
    # CLI/MCP parity sources and the six EN/DE reference docs must arrive as this
    # complete reviewed status set on a clean trusted-target merge. Unrelated
    # changes after the review commit fail closed; the normal merge proof checks
    # each merge tree. This is a shared-source coverage binding, not task
    # acceptance or authorization of future handler edits.
    # The native-proven candidate includes the complete SDK/fixture regression
    # inventory; an older registration-only subset cannot reuse its authority.
    if (valid and not diff['broad_required'] and not unresolved and
            identifiers['integration_sha'] is not None and
            len(paths) == len(CORE_921_PRODUCTION_REVIEWED_FILES) and
            set(paths) == set(CORE_921_PRODUCTION_REVIEWED_FILES) and
            all(ch.get('status') == CORE_921_PRODUCTION_REVIEWED_FILES.get(ch.get('path'))
                for ch in diff['changes']) and
            core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                         identifiers['head_sha'], CORE_921_PRODUCTION_REVIEWED_HEAD)):
        # Require the affected coverage explicitly so the new families actually
        # execute: the shared registration CI matrix, the machine-adapter and
        # provider-choice regression families, the core-921 TestCore921
        # regressions, plus the cmd/baha formatting gate. cli-guided-tests only
        # runs ^TestGuided and the existing registration runner does not select
        # ^TestCore921, so these are required as named lanes.
        require(CI_CHECKS)
        require(WORKFLOW_SYNTAX_CHECKS)
        require(CODE_CHECKS)
        require(CLI_CHECKS)
        require(DOC_CHECKS)
        require(WIZARD_BASE_CHECKS)
        require([wizard_check('wizard-registration-tests'),
                  wizard_check('wizard-machine-adapter-tests'),
                  wizard_check('wizard-provider-choice-tests'),
                  wizard_check('wizard-core921-tests')])
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'resolved', 'unresolved_coverage': [],
                'broad_required': False, 'selected_gates': [],
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': ('Require every listed validation; exact reviewed '
                    'source integration does not accept registration task or future handler changes.'),
                'reasons': ['independently reviewed exact core-921 production registration '
                            'bundle; mandatory CI/source/CLI/documentation checks on the complete '
                            'reviewed file set and clean trusted-target merge']}
    # Exact independently inspected #1008 fixture source only; no generic test exemption.
    if (valid and not diff['broad_required'] and not unresolved and
            identifiers['integration_sha'] is not None and
            len(paths) == len(APPID_FIX_REVIEWED_FILES) and
            set(paths) == set(APPID_FIX_REVIEWED_FILES) and
            all(ch.get('status') == APPID_FIX_REVIEWED_FILES.get(ch.get('path'))
                for ch in diff['changes']) and
            core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                         identifiers['head_sha'], APPID_FIX_REVIEWED_HEAD)):
        require(CODE_CHECKS)
        require(CLI_CHECKS)
        require(CI_CHECKS)
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'resolved', 'unresolved_coverage': [],
                'broad_required': False, 'selected_gates': [],
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': ('All hosted checks required; native Docker '
                                        'acceptance remains separately mandatory.'),
                'reasons': ['exact reviewed #1008 fixture-only correction']}
    # Exact reviewed appid test-regression follow-up only; coverage is the
    # existing static package validation that runs the changed test sources.
    if (valid and not diff['broad_required'] and not unresolved and
            identifiers['integration_sha'] is not None and
            len(paths) == len(APPID_ENV_ROBUST_TEST_REVIEWED_FILES) and
            set(paths) == set(APPID_ENV_ROBUST_TEST_REVIEWED_FILES) and
            all(ch.get('status') == APPID_ENV_ROBUST_TEST_REVIEWED_FILES.get(ch.get('path'))
                for ch in diff['changes']) and
            core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                         identifiers['head_sha'],
                                         APPID_ENV_ROBUST_TEST_REVIEWED_HEAD)):
        require(CODE_CHECKS)
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'resolved', 'unresolved_coverage': [],
                'broad_required': False, 'selected_gates': [],
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': ('Require every listed validation; the exact reviewed '
                    'test-only source adds no product or guard behavior beyond the '
                    'umask-deterministic tmp roots.'),
                'reasons': ['exact reviewed appid test-regression follow-up: umask-deterministic '
                            'protected tmp roots in internal/application test sources only']}
    # Reuse the existing clean trusted-target merge proof, bound to the exact
    # independently reviewed wizard CI commit and its complete seven-file diff.
    # Review-owned trusted policy for exact #953 commit. Never read a policy
    # record from PR head. The verified diff resolver validates integration
    # parents/tree separately; a moved target base is allowed, but PR content
    # and original merge-base remain immutable.
    binding_checks = None
    if not unresolved:
        binding_checks = (openbao_retry_checks(
            diff, repository, context_repository, context_target_branch)
            or hotfix_scoped_product_checks(
                diff, repository, context_repository, context_target_branch))
    if binding_checks:
        require(binding_checks)
        return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
                'mapping_schema': mapping['schema'], 'release': release,
                'coverage_status': 'resolved', 'unresolved_coverage': [],
                'broad_required': False, 'selected_gates': [],
                'required_validation_checks': [validations[k] for k in sorted(validations)],
                'validation_contract': 'All authenticated current-integration CI checks must execute and pass.',
                'reasons': ['Trusted target scope: exact repository, branch, modified path '
                            'inventory and clean integration verified.']}
    # The demo source pin is release-scoped. A changed demo-ref of any active
    # release must select the exact immutable Demo SHA validator rather than the
    # broad Go fallback. The mapping release is the validated target, but a
    # v0.4.28 demo-ref pin (the current active release in the catalog) is the
    # live pin that must resolve here too. Recognise every active-release
    # demo-ref; a release that has no demo-ref path (v0.4.24-v0.4.26 carry only
    # .md/.evidence-runs/.selected-gates.json on develop) is a legitimate no-pin
    # release and is not fabricated here. Never substitute the catalog maximum
    # for a mapping release the catalog does not name.
    for path in paths:
        tag = path[len('docs/releases/'):-len('.demo-ref')] if path.startswith('docs/releases/') \
            and path.endswith('.demo-ref') else None
        published_pin = (published_develop_blob(
            repository, context_repository, context_target_branch,
            identifiers['integration_sha'], tag, path) if tag is not None else None)
        if published_pin is not None and re.fullmatch(rb'[0-9a-f]{40}\n?', published_pin):
            area = 'published-release-documentation'
            require(DOC_CHECKS)
            if tag == release:
                require(DEMO_SOURCE_PIN_VALIDATION)
        elif path in PUBLISHED_DEVELOP_PROSE and published_develop_blob(
                repository, context_repository, context_target_branch,
                identifiers['integration_sha'], 'v0.4.29', path) is not None:
            area = 'published-release-documentation'
            require(DOC_CHECKS)
        elif path in PUBLISHED_DEVELOP_WORKFLOWS and published_develop_blob(
                repository, context_repository, context_target_branch,
                identifiers['integration_sha'], 'v0.4.29', path) is not None:
            area = 'ci-executor'
            require(CI_CHECKS)
            require(WORKFLOW_SYNTAX_CHECKS)
        elif path in PUBLISHED_DEVELOP_EVIDENCE and published_develop_blob(
                repository, context_repository, context_target_branch,
                identifiers['integration_sha'], PUBLISHED_DEVELOP_EVIDENCE[path], path) is not None:
            area = 'ci-executor'
            require(CI_CHECKS)
        elif tag is not None and tag in requirements.get('releases', []):
            area = 'release-demo-source-pin'
            require(DEMO_SOURCE_PIN_VALIDATION)
            if len(paths) != 1 or path_status.get(path) != 'modified':
                unresolved.append(
                    '{} Demo source pin must be a standalone modified file'.format(tag))
        elif re.fullmatch(r'docs/releases/v0\.4\.(?:23|24|25|26)\.consumer-pins\.json', path):
            area = 'pins-data'
            require(PINNED_PINS_VALIDATION)
            if path_status.get(path) != 'added':
                unresolved.append('pins-data file add requires exact reviewed candidate: ' + path)
        elif path == 'docs/releases/v0.4.26.selected-gates.json':
            area = 'release-preflight-selection'
            require(CI_CHECKS)
            expected = sorted(gate['id'] for gate in requirements['gates']
                              if release in gate['required_for']
                              and not gate['id'].startswith('journey/'))
            try:
                selection = json.loads(subprocess.check_output(
                    ['git', '-C', str(repository), 'show',
                     identifiers['head_sha'] + ':' + path], stderr=subprocess.DEVNULL))
                if (release != 'v0.4.26' or path_status.get(path) != 'added'
                        or selection != expected):
                    raise ValueError('selection differs from the complete preflight catalog')
            except (OSError, subprocess.CalledProcessError, ValueError, TypeError):
                unresolved.append('release preflight selection must match trusted non-journey catalog')
        elif (path in ('docs/cli/command-index.md', 'docs/de/cli/command-index.md',
                       'docs/reference/cli-machine-coverage.md')
              and 'cmd/baha/env_destroy.go' in paths
              and 'cmd/baha/env_destroy_integration_test.go' in paths):
            # Generated CLI indexes for the env-destroy command are checked by
            # the regular CLI package and documentation tests. The broad
            # registration executor also invokes unrelated MCP runtime tests;
            # the named native lifecycle test remains selected separately.
            area = 'env-destroy-generated-cli-docs'
            require(DOC_CHECKS + CODE_CHECKS + CLI_CHECKS)
        elif path in REGISTRATION_COVERAGE:
            area = 'registration-reviewed-path'
            require(CODE_CHECKS)
            require(WIZARD_BASE_CHECKS)
            require([wizard_check('wizard-registration-tests')])
            if path in REGISTRATION_REFERENCE_FILES:
                require(DOC_CHECKS)
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('shared registration rename/delete/type change needs independent review: ' + path)
        elif path == CORE_754_TEST_PATH:
            area = 'core754-mcp-test-unresolved'
            require(WIZARD_BASE_CHECKS)
            require([wizard_check(CORE_754_TEST_CHECK)])
            if (len(paths) != 1 or path_status.get(path) != 'added' or
                    not (identifiers['head_sha'] == CORE_754_TEST_HEAD or
                         core752_reviewed_merge_chain(identifiers['target_base_sha'],
                                                      identifiers['head_sha'],
                                                      CORE_754_TEST_HEAD))):
                unresolved.append('core-754 test source differs from exact reviewed candidate')
            unresolved.append('core-754 MCP test content requires independent source qualification: ' + path)
        elif path in ('internal/openbao/bootstrap_auth.go',
                      'internal/openbao/bootstrap_auth_test.go'):
            area = 'openbao-manager-login'
            require(CODE_CHECKS + OPENBAO_CHECKS)
        elif path in ('cmd/baha/application_service_issuer.go',
                      'cmd/baha/application_service_issuer_test.go',
                      'internal/openbao/service_issuer.go', 'internal/openbao/service_issuer_test.go',
                      'internal/openbao/service_pki.go', 'internal/openbao/service_pki_test.go') or \
                re.fullmatch(r'internal/testsupport/serviceissuer/[^/]+\.go', path):
            area = 'application-authority-issuer'
            require(AUTHORITY_PACKAGE_CHECKS + OPENBAO_CHECKS + CODE_CHECKS + CLI_PACKAGE_CHECKS)
            if not path.endswith('_test.go') and not path.startswith('internal/testsupport/'):
                selected.update(('atomic/docker/lifecycle', 'atomic/podman/lifecycle'))
        elif path == 'cmd/baha/deployment_record.go':
            area = 'cli-deployment-owner'
            require(DEPLOYMENT_PACKAGE_CHECKS + CODE_CHECKS + CLI_PACKAGE_CHECKS + CLI_CHECKS)
            selected.update(('atomic/docker/lifecycle', 'atomic/podman/lifecycle'))
        elif path == 'cmd/baha/app_backup_restore_integration_test.go':
            area = 'native-backup-tests'
            require(CODE_CHECKS + CLI_PACKAGE_CHECKS)
            selected.update(('atomic/docker/backup-restore', 'atomic/podman/backup-restore'))
        elif path in {
            'cmd/baha/commands.go',
            'cmd/baha/app_commands.go',
            'cmd/baha/human_new.go',
            'cmd/baha/machine_coverage.go',
            'cmd/baha/mcp.go',
            'cmd/baha/mcp_tools.go',
            'cmd/baha/mcp_application_authoring.go',
            'cmd/baha/mcp_workspace_mutation.go',
        } or (path.startswith('cmd/baha/mcp_') and path.endswith('.go')):
            if (path in ('cmd/baha/commands.go', 'cmd/baha/machine_coverage.go')
                    and 'cmd/baha/env_destroy.go' in paths
                    and 'cmd/baha/env_destroy_integration_test.go' in paths):
                # The env-destroy feature adds one CLI command registration and
                # its machine-coverage row. The companion implementation and
                # named real-runtime test are mandatory in the same candidate;
                # keep the existing mixed-source fail-closed rule for every
                # other change to these files.
                area = 'env-destroy-registration'
                require(CODE_CHECKS + CLI_CHECKS)
                selected.update(('integration/docker/coreless-lifecycle',
                                 'integration/podman/coreless-lifecycle'))
                continue
            # Registration and execution logic coexist here; mere paths or
            # generic tests cannot qualify changed authorizers/mutators.
            area = 'registration-mixed-unresolved'
            unresolved.append('mixed registration/execution source needs independent diff review: ' + path)
        elif path in ('.goreleaser.yaml', 'docs/man/baha.1'):
            area = 'cli-manual-release'
            require(DOC_CHECKS + CLI_PACKAGE_CHECKS)
        elif (path.startswith('docs/') and path.endswith(('.md', '.rst')) or
                path.startswith('docs/internal/') and path.endswith('.json') or
                path.startswith('docs/example/') and path.endswith(('.yml', '.yaml')) or
                path in ('README.md', 'CONTRIBUTING.md', 'CHANGELOG.md',
                         'mkdocs.yml', 'mkdocs.de.yml', 'requirements-docs.txt') or
                path.startswith('site/')):
            area = 'documentation'
            require(DOC_CHECKS)
        elif path in READ_ONLY_CLI:
            area = 'cli-read-only'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            selected.add('integration/static/public-contracts')
        elif path in NATIVE_TEST_GATE_COMPONENTS:
            area = 'native-test-gate-component'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            selected.update(NATIVE_TEST_GATE_COMPONENTS[path])
            if path in CI_INTEGRATION_OPERATOR_PATHS:
                require([wizard_check('ci-integration-operator-seam-tests')])
        elif path in WIZARD_COMPONENTS:
            area = 'wizard-component'
            check_id, native_gates = WIZARD_COMPONENTS[path]
            require(CODE_CHECKS)
            require(WIZARD_BASE_CHECKS)
            require([wizard_check(check_id)])
            selected.update(native_gates)
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('wizard component rename/delete/type change needs explicit review: ' + path)
        elif path in APPLICATION_CLI_LIFECYCLE_RUNTIME_FILES:
            area = 'cli-application-lifecycle-runtime'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('application lifecycle source status needs exact review: ' + path)
        elif path.startswith('cmd/baha/') and path.endswith('_engine.go'):
            # CLI-side docker_engine.go and similar *_engine.go files that call the
            # runtime and bind Docker/Podman engine observations to the Compose backend.
            # These are true runtime-mutation surfaces that affect BOTH runner backends
            # (Docker and Podman/Quadlet) and must exercise the real atomic lifecycle
            # gates on both.  Only the specific *_engine.go files are matched — no
            # directory-level blanket resolution of all cmd/baha/*.go.
            area = 'cli-engine-runtime-impact'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')
        elif path == 'cmd/baha/docker_engine_podman_test.go':
            area = 'cli-engine-unit-tests'
            require(CLI_PACKAGE_CHECKS + WIZARD_BASE_CHECKS)

        elif path == 'cmd/baha/runtime_restart_integration_test.go':
            area = 'control-plane-restart-tests'
            require(CODE_CHECKS + CLI_CHECKS)
            selected.update(('atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery'))

        elif path in (
                'cmd/baha/podman_doctor_checks.go',
                'cmd/baha/podman_doctor_checks_test.go'):
            # Podman-target doctor readiness checks (PodmanRuntimeDoctorChecks and
            # its regression test).  collectControlPlaneDoctorChecks in
            # cmd/baha/control_plane_operations.go appends podman + quadlet
            # readiness checks here BEFORE the core-deployment early return, but
            # ONLY for target.RuntimeProvider == "podman"; the Docker-target
            # doctor output is intentionally untouched.  These three files are a
            # single runtime-mutation surface that affects BOTH runner backends
            # (Docker doctor output must stay clean, Podman doctor output gains
            # two named checks) and must exercise the real atomic lifecycle gates
            # on both, exactly like the other cmd/baha runtime-mutation files.
            # Bind to the SAME existing native lifecycle gates (atomic/docker/
            # lifecycle, atomic/podman/lifecycle) — no new gate, no weakening.
            # Without this branch the three files fell to the
            # cli-unresolved-runtime-impact catch-all and blocked PR Selected
            # checks (#1267).  This branch must sit BEFORE the
            # cli-unresolved-runtime-impact catch-all.
            area = 'cli-podman-doctor-runtime-impact'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')
        elif path == 'cmd/baha/control_plane_operations.go' and path_status.get(path) == 'modified':
            # The control-plane doctor path that appends the podman/quadlet
            # readiness checks for a Podman target.  It is the exact mutation the
            # new PodmanRuntimeDoctorChecks wires into, affects both runner
            # backends (Docker output stays clean, Podman output gains two checks)
            # and binds to the SAME existing native lifecycle gates as the runtime
            # acceptance family (atomic/docker/lifecycle, atomic/podman/lifecycle)
            # — no new gate, no weakening.  Without this branch this file fell to
            # the cli-unresolved-runtime-impact catch-all and blocked PR Selected
            # checks (#1267).  This branch must sit BEFORE the
            # cli-unresolved-runtime-impact catch-all.
            area = 'cli-podman-doctor-runtime-impact'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')
        elif path == 'cmd/baha/app_status_result.go':
            # Perses backend status is exposed in local and remote application
            # status JSON. The exact source is cataloged on both existing
            # observability gates; keep unrelated CLI runtime sources on the
            # fail-closed branch below.
            area = 'cli-perses-status-observability'
            require(CODE_CHECKS + CLI_CHECKS + CLI_PACKAGE_CHECKS)
            selected.update(('atomic/docker/observability',
                             'atomic/podman/observability'))
        elif path in ('cmd/baha/app_repository_integration_test.go',
                      'cmd/baha/app_workload_integration_test.go',
                      'internal/application/runtime_multi_integration_test.go'):
            area = 'native-integration-tests'
            require(CODE_CHECKS + CLI_CHECKS)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('native integration test removal or rename needs review: ' + path)
        elif path == 'cmd/baha/app_observability_acceptance_test.go':
            # Full-stack observability acceptance for the CLI (TestObservabilityFullStack
            # AcceptanceInCI).  This boots a real native container runtime (Docker and
            # Podman/Quadlet) and runs the observability full-stack acceptance end to
            # end.  It is the exact proof the observability acceptance gates drive and
            # runs on BOTH runners (the observability-acceptance.yml dispatches this
            # test to the docker and podman blocks).  Bind it to the SAME catalog
            # observability gates as the runtime acceptance family (atomic/docker/
            # observability, atomic/podman/observability) — no new gate, no weakening.
            # Without this branch the file fell to the cli-unresolved-runtime-impact
            # catch-all and blocked PR Selected checks (#1242).
            area = 'observability-acceptance'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            selected.add('atomic/docker/observability')
            selected.add('atomic/podman/observability')
        elif re.fullmatch(r'internal/runtimebroker/[^/]+\.go', path):
            area = 'runtimebroker-package'
            require(BROKER_PACKAGE_CHECKS)
            if not path.endswith('_test.go'):
                require(CODE_CHECKS + CLI_CHECKS)
                selected.update(('atomic/docker/lifecycle', 'atomic/podman/lifecycle'))

        elif path.endswith('_test.go') and path.startswith('cmd/baha/'):
            # Mixed implementation/test PRs also execute new CLI assertions.
            # Required opt-in native fixtures keep their explicit routes above.
            area = 'cli-package-tests'
            require(CLI_PACKAGE_CHECKS)
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            require(WIZARD_BASE_CHECKS)
        elif path == 'cmd/baha/env_destroy.go':
            area = 'env-destroy-runtime-impact'
            require(CODE_CHECKS + CLI_CHECKS)
            selected.update(('integration/docker/coreless-lifecycle',
                             'integration/podman/coreless-lifecycle'))
        elif path.startswith('cmd/baha/') and path.endswith('.go'):
            area = 'cli-unresolved-runtime-impact'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            unresolved.append('CLI runtime impact needs qualified targeted native coverage: ' + path)
        elif path in SAFE_CAPABILITY_TESTS:
            area = 'capability-conformance-test'
            require(CODE_CHECKS)
            require(CAPABILITY_CHECKS)
            selected.add('integration/static/public-contracts')
        elif path in ('internal/capability/lifecycle.go',
                      'internal/capability/service_binding.go',
                      'internal/capability/service_binding_test.go'):
            # core-390 service-binding enforcement (#1229): the reviewed
            # lifecycle/service_binding implementation + its test are covered by
            # the package's own capability-package-tests check (already in
            # CAPABILITY_CHECKS) plus the existing static public-contracts gate.
            # Bind to those EXISTING gates only (#1260 pattern: reference existing
            # gates, no new gate) — no new release gate, no widening. Any other
            # internal/capability/* production file stays fail-closed unresolved
            # below.
            area = 'capability-implementation-resolved'
            require(CODE_CHECKS)
            require(CAPABILITY_CHECKS)
            selected.add('integration/static/public-contracts')
        elif path in ('internal/capability/perses.go',
                      'internal/capability/perses_test.go'):
            # The exact Perses public status contract and its regression are
            # package-level capability definitions. Their existing package
            # tests and public-contracts gate qualify this surface; native
            # status behavior is qualified by the cataloged application and
            # metrics sources, not by a directory-wide capability exemption.
            area = 'capability-perses-status-contract'
            require(CODE_CHECKS + CAPABILITY_CHECKS)
            selected.add('integration/static/public-contracts')
        elif path == 'internal/capability/registry.go':
            # 0428-351: the provider registry version loader is qualified by
            # the application package regression and the existing Docker and
            # Podman data-capabilities gates. Keep a standalone registry-only
            # edit unresolved; the exact source is accepted only as part of
            # the reviewed version-gate change set, with no directory fallback.
            if len(paths) == 1 and path_status.get(path) == 'modified':
                area = 'capability-implementation-unresolved'
                require(CODE_CHECKS)
                require(CAPABILITY_CHECKS)
                unresolved.append(
                    'provider/capability registry or lifecycle impact needs targeted qualification: '
                    + path)
            else:
                area = 'capability-version-gate'
                require(CODE_CHECKS)
                selected.update(('atomic/docker/data-capabilities',
                                 'atomic/podman/data-capabilities'))
        elif path.startswith('internal/capability/'):
            area = 'capability-implementation-unresolved'
            require(CODE_CHECKS)
            require(CAPABILITY_CHECKS)
            unresolved.append('provider/capability registry or lifecycle impact needs targeted qualification: ' + path)
        elif path.startswith('testdata/adoption-parity/'):
            # #1222 static adoption fixtures (README/compose/k8s/quadlet). Bind to
            # the same focused inspect checks that already run the
            # repositoryinspect parity test (#1259 observability-binding pattern):
            # no new gate, no widening. Only this prefix resolves; any other
            # unmatched file still falls to the fail-closed catch-all below.
            area = 'inspect-testdata-fixed'
            require(INSPECT_CHECKS)
        elif path in PROJECTION_REVIEWED_FILES:
            area = 'application-projection-reviewed-path'
            require(PROJECTION_CHECKS)
            if path_status.get(path) != 'modified' and path_status.get(path) != 'added':
                unresolved.append('runtime native binding projection source status requires exact reviewed candidate: ' + path)
        elif path.startswith('internal/application/shared_backends') or \
                path.startswith('internal/application/shared_backend_dependency') or \
                'shared_backend' in path and path.endswith('.go'):
            # Shared-backend provider resolution (shared_backends.go and its
            # sisters: shared_backend_dependency.go / selectSharedBackendDependency).
            # A consumer Manifest's SQL/Valkey providers resolve to a shared
            # Postgres/Valkey backend; service identity, credentials, TLS and
            # readiness all key off the resolved backend.  This is genuine
            # Provider-Resolution-Impact (see PR #1255: a clobbered
            # state.Environment routed readiness probes to a non-existent
            # shared-postgres-core).  The qualification gate is the hosted
            # runtime-validation/ha/shared-postgres targeted run, which runs the
            # ./internal/application TestSharedPostgres family on both runners.
            # The aggregator only recognises the eight catalog tokens; there is no
            # `integration/shared-postgres` token and the mission forbids inventing
            # one.  Map to the existing atomic/podman/lifecycle lifecycle gate — a
            # real catalog token that already maps to a real native lifecycle run
            # covering this shared Postgres service-identity/credential path.
            # Without this branch the files fell to application-implementation
            # -unresolved and blocked PR Selected checks (#1255).  This branch must
            # sit BEFORE the internal/application/ catch-all.
            area = 'application-shared-provider-resolution'
            require(CODE_CHECKS)
            selected.add('atomic/podman/lifecycle')
        elif path in GATEMAP_R4_MANIFEST_FILES:
            # #1265 application-implementation-unresolved: the manifest parser
            # drives the real App-Apply/Promotion path.  manifest.go renders the
            # concrete Manifest and its Provider/SQL/Valkey/Identity/TLS/readiness
            # resolution; manifest_parse.go parses/validates it.  Binding to the
            # two EXISTING native lifecycle gates (#1259/#1262 pattern: reference
            # existing gates, NO new gate, no wildcard over internal/application/*)
            # proves the real provider-resolution + readiness path on BOTH runners.
            # v0425_contract_test.go pins the v0.4.25 contract for both lifecycles.
            area = 'application-manifest-lifecycle'
            require(CODE_CHECKS)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')
        elif ((path.startswith('internal/health/podman_') and '/' not in path[len('internal/health/'):]) or
              (path.startswith('internal/providers/runtime/podman/') and
               '/' not in path[len('internal/providers/runtime/podman/'):])) and path.endswith('.go'):
            area = 'podman-health-package'
            require(CODE_CHECKS + CLI_CHECKS + RUNTIME_PROVIDER_CHECKS)
            if path_status.get(path) not in ('added', 'modified', 'deleted', 'renamed', 'copied'):
                unresolved.append('unsupported runtime package change: ' + path)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')
        elif path in ('internal/logs/render.go', 'internal/logs/journal_provider_render_test.go'):
            # Rendering changes affect runtime log collection as well as Go behavior.
            area = 'logs-rendering'
            require(LOGS_CHECKS)
            selected.add('atomic/docker/observability')
            selected.add('atomic/podman/observability')
            if (path == 'internal/logs/journal_provider_render_test.go' and
                    path_status.get(path) not in ('added', 'modified')):
                unresolved.append('journal provider regression removal requires review: ' + path)
        elif path in ('internal/application/perses_runtime.go',
                      'internal/application/perses_runtime_test.go',
                      'internal/application/runtime_postgres.go'):
            # The Perses implementation, its opt-in smoke test, and the exact
            # EnsureRuntime lifecycle call site are bound to the existing
            # Docker observability gate and native Perses smoke. The trusted
            # #1822 source row independently retains runtime_postgres.go's
            # Docker/Podman data-capabilities surfaces; this exact path rule
            # only resolves the Perses lifecycle impact and grants no general
            # internal/application classification.
            area = 'application-perses-runtime-smoke'
            require(CODE_CHECKS)
            selected.add('atomic/docker/observability')
        elif path == 'internal/application/perses_lifecycle.go':
            # The lifecycle status source is cataloged on both existing data-
            # capabilities gates. Keep this exact Perses source separate from
            # the application/provider-resolution catch-all.
            area = 'application-perses-status-lifecycle'
            require(CODE_CHECKS)
            selected.update(('atomic/docker/data-capabilities',
                             'atomic/podman/data-capabilities'))
        elif path == 'internal/application/perses_lifecycle_test.go':
            # The Perses lifecycle regression is cataloged on both existing
            # observability gates, which exercise the real Docker and rootless
            # Podman surfaces. No broader application path is exempted.
            area = 'application-perses-lifecycle-regression'
            require(CODE_CHECKS)
            selected.update(('atomic/docker/observability',
                             'atomic/podman/observability'))
        elif path in ('internal/application/runtime_observability.go',
                      'internal/application/runtime_observability_trace_source_test.go'):
            # The reviewed application observability emission and source
            # regression drive the existing end-to-end observability gates;
            # those workflows execute TestObservabilityFullStackAcceptanceInCI
            # on real Docker and rootless Podman/Quadlet runtimes.
            area = 'application-observability-acceptance'
            require(CODE_CHECKS)
            selected.update(('atomic/docker/observability',
                             'atomic/podman/observability'))
        elif path in WORKLOAD_SECURITY_POLICY_FILES:
            area = 'application-workload-security-policy'
            require(CODE_CHECKS)
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('workload-security policy source/test removal or rename needs review: ' + path)
        elif path == 'internal/application/runtime_identity_workload.go' or \
                path == 'internal/application/runtime_identity_workload_fallback_test.go':
            # The runtime-identity workload override is applied during the
            # workload-binding/compose lifecycle. Card 0428-307 made the missing
            # per-service runtime permission fail closed instead of falling back
            # to the shared legacy app token; the exact package regression plus
            # the existing Docker and rootless Podman/Quadlet lifecycle gates
            # (which run TestMultiInstanceComposeLifecycleInCI) cover this path.
            # Bound to those EXISTING gates only (no new gate, no widening).
            area = 'application-runtime-identity-fail-closed'
            require(CODE_CHECKS)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')
        elif path in ('internal/application/backup_metadata.go',
                      'internal/application/recovery_metadata.go',
                      'internal/application/update_metadata.go'):
            # 0428-351: these exact metadata loaders raise the shared typed
            # version mismatch; package tests and the existing two data-
            # capabilities release gates cover their loadability semantics.
            area = 'application-state-version-gate'
            require(CODE_CHECKS)
            selected.update(('atomic/docker/data-capabilities',
                             'atomic/podman/data-capabilities'))
        elif path == 'internal/application/provider_registry_test.go':
            # This exact application regression exercises the provider-registry
            # loader. Keep package tests and the existing data-capabilities
            # gates; every other application path remains fail-closed below.
            area = 'application-provider-registry-test'
            require(CODE_CHECKS)
            selected.update(('atomic/docker/data-capabilities',
                             'atomic/podman/data-capabilities'))
        elif (path in ('internal/application/provider_registry.go',
                       'internal/application/provider_registry_gc_test.go') and
              {'internal/application/provider_registry.go',
               'internal/application/provider_registry_gc_test.go'} <= set(paths)):
            # 0428-350: Target-scoped dangling-binding GC and its focused
            # regression are qualified only when both exact paths are changed
            # together. A solo provider_registry.go edit remains unresolved.
            area = 'application-provider-registry-gc'
            require(CODE_CHECKS)
            if (path_status.get('internal/application/provider_registry.go') != 'modified' or
                    path_status.get('internal/application/provider_registry_gc_test.go') not in ('added', 'modified')):
                unresolved.append('provider registry GC requires its exact modified-source and added-or-modified regression pair')
            selected.update(('atomic/docker/data-capabilities',
                             'atomic/podman/data-capabilities'))
        elif path in APPLICATION_PENDING_OWNER_REVIEWED:
            area = 'application-pending-provider-owner-reconciliation'
            require(CODE_CHECKS)
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('pending provider-owner source/test status needs exact review: ' + path)
        elif path in APPLICATION_EXTERNAL_OTLP_RESOLUTION_FILES:
            # 0428-288: the external OTLP target-registry resolution fix and
            # its exact regression. Bind to the existing coreless-lifecycle
            # integration gates, which natively execute the OTLP handoff and
            # the coreless lifecycle tests on Docker and rootless Podman.
            area = 'application-external-otlp-resolution'
            require(CODE_CHECKS)
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('external OTLP resolution source/test status needs exact review: ' + path)
            selected.update(CORELESS_LIFECYCLE_GATES)
        elif path in APPLICATION_IDENTITY_ATTACHMENT_REVIEWED:
            # 0428-423: the explicit attachment resolver is qualified only
            # with its exact application contract regression. The package
            # check executes all focused assertions; the existing data-
            # capabilities gates cover the native identity-resolution source.
            # A source or test change without the exact pair stays fail-closed.
            area = 'application-identity-attachment-reviewed-pair'
            require(CODE_CHECKS)
            if not APPLICATION_IDENTITY_ATTACHMENT_REVIEWED <= set(paths):
                unresolved.append(
                    'identity attachment source/test need exact paired qualification: ' + path)
            elif (path_status.get(APPLICATION_IDENTITY_ATTACHMENT_SOURCE) != 'modified' or
                  path_status.get(APPLICATION_IDENTITY_ATTACHMENT_TEST) not in ('added', 'modified')):
                unresolved.append(
                    'identity attachment source/test status needs exact review: ' + path)
            if path == APPLICATION_IDENTITY_ATTACHMENT_SOURCE:
                selected.update(('atomic/docker/data-capabilities',
                                 'atomic/podman/data-capabilities'))
        elif path in {'internal/application/manifest_validation.go',
                      'internal/application/runtime_identity_workload_test.go'}:
            # Runtime permission manifest validation is a pure application
            # policy check (0428-308). The application package tests execute
            # this exact path; it does not change runtime lifecycle behavior,
            # so keep coverage on source-contracts without selecting native
            # Docker/Podman lifecycle gates. Unknown application paths remain
            # fail-closed in the branch below.
            area = 'application-runtime-permission-manifest-validation'
            require(CODE_CHECKS)
        elif path.startswith('internal/application/'):
            area = 'application-implementation-unresolved'
            require(CODE_CHECKS)
            unresolved.append('application lifecycle/provider resolution impact needs targeted qualification: ' + path)
        elif path.startswith('internal/openbao/'):
            # Fail-closed OpenBao handling: no blanket path exemption.
            # Only explicitly mapped OpenBao source files receive resolved
            # coverage. Any other
            # added, deleted, renamed or unreviewed OpenBao production
            # file stays unresolved and requires independent diff review.
            area = 'openbao-unreviewed'
            require(CODE_CHECKS)
            unresolved.append('OpenBao production impact requires source/status binding or independent diff review: ' + path)
        elif path in INSPECT_IMPORT_CANDIDATE_FILES:
            area = 'inspect-import-unreviewed-source'
            require(INSPECT_CHECKS)
            if path_status.get(path) != INSPECT_IMPORT_CANDIDATE_FILES[path]:
                unresolved.append('import detector status requires source review: ' + path)
            unresolved.append('import detector requires independent immutable source binding: ' + path)
        elif path in INSPECT_RECONCILE_REVIEWED:
            area = 'inspect-reconciliation'
            require(INSPECT_CHECKS)
        elif path in INSPECT_PROJECTION_REVIEWED:
            area = 'inspect-implementation-resolved'
            require(INSPECT_CHECKS)
        elif path.startswith('internal/repositoryinspect/') and path.endswith('.go'):
            area = 'inspect-implementation-unresolved'
            require(INSPECT_CHECKS)
            unresolved.append('unreviewed repository inspection file needs targeted qualification: ' + path)
        elif path in RESOLVER_ROUTING_REVIEWED:
            area = 'resolver-routing-resolved'
            require(RESOLVER_CHECKS)
        elif path.startswith('internal/identityprovider/') and path.endswith('.go'):
            area = 'identity-provider-package'
            require(IDENTITY_PROVIDER_CHECKS)
            # Test-only additions execute the complete Identity package without
            # triggering unrelated source contracts or the full Go fallback.
            # Shared runtime/SQL dependencies retain native integration gates.
            if not path.endswith('_test.go'):
                require(CODE_CHECKS + CLI_CHECKS)
                selected.update(('atomic/docker/lifecycle', 'atomic/podman/lifecycle'))
        elif path in ('internal/runtime/service_stop.go',
                      'internal/runtime/service_stop_test.go'):
            # Podman selected-stop name planning is runtime-specific: its native
            # acceptance must exercise the pinned-name backup path on Podman.
            # Keep the Go package checks (including auto-discovered unit tests)
            # and bind this narrow source/test pair to the existing Podman
            # lifecycle gate only.
            area = 'podman-selected-service-stop'
            require(RUNTIME_PROVIDER_CHECKS)
            if path == 'internal/runtime/service_stop.go':
                require(CODE_CHECKS + CLI_CHECKS)
            selected.add('atomic/podman/lifecycle')
        elif path.startswith('internal/runtime/') and path.endswith('.go') and not path.startswith('internal/runtime/resolver/'):
            area = 'runtime-package'
            require(RUNTIME_PROVIDER_CHECKS)
            if not path.endswith('_test.go'):
                require(CODE_CHECKS + CLI_CHECKS)
                selected.update(('atomic/docker/lifecycle', 'atomic/podman/lifecycle'))
        elif path.startswith('cmd/baha/') and path.endswith('_engine.go'):
            # CLI-side docker_engine.go and similar *_engine.go files that call the
            # runtime and bind Docker/Podman engine observations to the Compose backend.
            # These are true runtime-mutation surfaces that affect BOTH runner backends
            # (Docker and Podman/Quadlet) and must exercise the real atomic lifecycle
            # gates on both.  Only the specific *_engine.go files are matched — no
            # directory-level blanket resolution of all cmd/baha/*.go.
            area = 'cli-engine-runtime-impact'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
            selected.add('atomic/docker/lifecycle')
            selected.add('atomic/podman/lifecycle')

        elif path.startswith('internal/runtime/resolver/') and path.endswith('.go'):
            area = 'resolver-routing-unresolved'
            require(RESOLVER_CHECKS)
            unresolved.append('unreviewed runtime resolver routing file needs targeted qualification: ' + path)
        elif path in ('internal/deployment/environment_destroy_scope.go',
                      'internal/deployment/environment_destroy_scope_test.go'):
            area = 'environment-destroy-deployment-scope'
            require(DEPLOYMENT_PACKAGE_CHECKS + CODE_CHECKS + CLI_CHECKS)
            selected.update(('integration/docker/coreless-lifecycle',
                             'integration/podman/coreless-lifecycle'))
        elif re.fullmatch(r'internal/deployment/[^/]+\.go', path):
            area = 'deployment-package'
            require(DEPLOYMENT_PACKAGE_CHECKS)
            if not path.endswith('_test.go'):
                # State/owner mutations affect application consumers and both runtimes.
                require(CODE_CHECKS + CLI_CHECKS)
                selected.update(('atomic/docker/lifecycle', 'atomic/podman/lifecycle'))
        elif re.fullmatch(r'internal/delivery/[^/]+\.go', path):
            area = 'delivery-package'
            require(DELIVERY_PACKAGE_CHECKS)
            require(CLI_CHECKS)
        elif path in SERVICEACCESS_POLICY_FILES:
            area = 'serviceaccess-explicit-policy'
            require(AUTHORITY_PACKAGE_CHECKS + CODE_CHECKS)
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('serviceaccess policy source/test removal or rename needs review: ' + path)
        elif path == 'internal/metrics/perses_dashboards.go':
            # The cataloged perses dashboard source is a pure metrics-view
            # (PromQL dashboard wiring) that changes no runtime lifecycle. It is
            # catalog-owned, so it resolves; the runtime gate selection is empty
            # (no Docker/Podman gate) because the dashboard surface is not a
            # runtime mutation. This is the B2 negative fixture: resolved with
            # selected_gates == []. Bound only to the exact source, no wildcard
            # over internal/metrics/** (those keep their cataloged route).
            area = 'metrics-dashboard-view'
            require(CODE_CHECKS)
        elif any(re.fullmatch(re.escape(package) + r'/[^/]+\.go', path)
                 for package in AUTHORITY_PACKAGES):
            area = 'authority-package'
            require(AUTHORITY_PACKAGE_CHECKS + CODE_CHECKS + CLI_CHECKS)
        elif path in OPERATORAUTH_POLICY_FILES:
            area = 'operatorauth-explicit-policy'
            require(AUTHORITY_PACKAGE_CHECKS + CODE_CHECKS)
            # The local-runtime / trusted-authority seam is a fail-open boundary:
            # a regression here must be qualified by a native runtime acceptance
            # (Docker and rootless Podman), not by unit coverage alone. The seam
            # source (internal/operatorauth/local_runtime.go, config.go,
            # authorization.go) affects BOTH runner backends; the policy files
            # and their focused regression are pure policy-resolution and change
            # no native behaviour, so the native lifecycle gates are bound only
            # to a real source (non-test) mutation. This keeps the escalation
            # precise instead of broadening every PR that touches the seam.
            if not path.endswith('_test.go'):
                selected.update(('atomic/docker/lifecycle', 'atomic/podman/lifecycle'))
            if path_status.get(path) not in ('added', 'modified'):
                unresolved.append('operatorauth policy source/test removal or rename needs review: ' + path)
        elif ((path.startswith('contracts/') and path.endswith(('.go', '.json')))
              or path == RUNTIME_RESOURCE_OPENAPI):
            area = 'contract'
            require(CODE_CHECKS)
            selected.add('integration/static/public-contracts')
        elif path == CONTROL_PLANE_DOCKERFILE:
            area = 'control-plane-builder-digest'
            require(CLI_PACKAGE_CHECKS + WIZARD_BASE_CHECKS)
            if (path_status.get(path) != 'modified'
                    or not control_plane_builder_digest_change(
                        repository, identifiers['target_base_sha'], identifiers['integration_sha'])):
                unresolved.append('control-plane image change needs targeted build review: ' + path)
        elif path in ('internal/devgateway/gateway.go',
                      'internal/exposure/caddy.go'):
            # #351's exact source declarations bind these two existing lifecycle
            # implementations to Docker and Podman lifecycle. Keep the explicit
            # route visible to the trusted planner so ordinary package fallback
            # cannot consume the Candidate-added lifecycle declaration first.
            # This is exact-path only; other package files remain unresolved.
            area = 'candidate-lifecycle-source'
            require(CODE_CHECKS)
        elif path.startswith('deploy/docker/'):
            area = 'docker-deployment-unresolved'
            require(CODE_CHECKS)
            unresolved.append('deployment/security/backup script impact needs specific native qualification: ' + path)
        elif path in RECEIPT_CONTROL_PLANE_WORKFLOWS:
            area = 'receipt-control-plane-workflow'
            require(CI_CHECKS)
            require(WORKFLOW_SYNTAX_CHECKS)
        elif path in RECEIPT_CONTROL_PLANE_TEST_SCRIPTS:
            area = 'receipt-control-plane-test'
            require(CI_CHECKS)
        elif path in RECEIPT_CONTROL_PLANE_SCRIPTS:
            area = 'receipt-control-plane-script'
            require(CI_CHECKS)
        elif path in PLANNING_WORKFLOWS:
            area = 'documentation-workflow'
            require(DOC_CHECKS)
            require(CI_CHECKS)
            require(WORKFLOW_SYNTAX_CHECKS)
        elif path in PLANNING_SCRIPTS:
            area = 'ci-planner'
            require(CI_CHECKS)
        elif path.startswith('.github/workflows/') or path == '.github/actionlint.yaml':
            area = 'ci-workflow'
            require(CI_CHECKS)
            require(WORKFLOW_SYNTAX_CHECKS)
        elif path in ('go.mod', 'go.sum',
                      'conformance/provider/v1/testdata/external/go.mod',
                      'conformance/provider/v1/testdata/external/go.sum'):
            # Module and dependency files: a bump changes exactly the Go build and
            # test surface, never product or gate behaviour. Bind it to the same
            # Go build/test validation checks the CI matrix runs for a Go change
            # (source-contracts, cli-build, cli-vet, cli-guided-tests, cli-gofmt)
            # -- no new gate, no widening. Without this branch a Dependabot-only
            # go.mod/go.sum diff fell to the 'unknown impact' catch-all and left
            # PR Selected Checks coverage-unresolved (#1160).
            area = 'go-module-dependency'
            require(CODE_CHECKS)
            require(CLI_CHECKS)
        elif path in ('renovate.json', '.github/renovate-global.json'):
            # Renovate settings use the existing CI policy and planner checks.
            area = 'dependency-automation-config'
            require(CI_CHECKS)
        elif path in ('scripts/pr-go-unit-shard.py', 'scripts/pr-unit-database.sh',
                         'scripts/test_pr_go_unit_shard.py', 'scripts/test_pr_unit_database_route.py'):
            # Targeted Python regressions cover the Go selection and shard engine.
            area = 'go-unit-executor'
            require(CI_CHECKS)
        elif (path.startswith('scripts/ci-') or path.startswith('scripts/pr-') or
              path.startswith('scripts/test_pr_') or
              path.startswith('scripts/verify-') or
              (path.startswith('scripts/') and path.endswith(('.py', '.sh', '.json', '.md'))) or
              path in ('AGENTS.md', '.github/copilot-instructions.md') or
              path.startswith('evidence-r27/') or path.startswith('evidence/') or
              path.startswith('baseharbor-plan/evidence/')):
            area = 'ci-executor'
            require(CI_CHECKS)
        else:
            area = 'unresolved'
            unresolved.append('unknown impact for ' + path)
        areas.add(area)
        reasons.append(path + ': ' + area)
    absent = sorted(selected - available)
    if absent:
        unresolved.append('required mapped gates absent from trusted catalog: ' +
                          ', '.join(absent))
        selected.difference_update(absent)
    status = 'unresolved' if unresolved else 'resolved'
    return {'schema': 'baseharbor.pr-gate-plan/v1', **identifiers,
            'mapping_schema': mapping['schema'], 'release': release,
            'coverage_status': status, 'unresolved_coverage': unresolved,
            'broad_required': bool(unresolved),
            'selected_gates': sorted(selected),
            'required_validation_checks': [validations[k] for k in sorted(validations)],
            'validation_contract': (
                'Enforce all required_validation_checks independently of selected_gates; '
                'zero selected_gates is valid only when coverage_status is resolved. '
                'If unresolved, final check MUST fail closed; never treat as no checks '
                'or automatically run the complete release catalog.'),
            'reasons': reasons}

CONSERVATIVE_CHECKS = [
    {'id': 'go-unit-tests', 'owner': 'all Go unit packages', 'command': 'go test ./... -count=1'},
    {'id': 'go-vet', 'owner': 'all Go packages', 'command': 'go vet ./...'},
    {'id': 'go-build', 'owner': 'all Go packages', 'command': 'go build ./...'},
]


def deduplicate_cli_package_validations(result):
    """One full CLI package run covers its Guided test subset at the same SHA.

    Keep the small Guided check when the full package is not selected. Only
    eliminate a test-subset execution, never independent format/vet/build,
    runtime-native, or security validation owners.
    """
    ids = {check['id'] for check in result['required_validation_checks']}
    if not {'cli-package-tests', 'cli-guided-tests'} <= ids:
        return result
    result = dict(result)
    result['required_validation_checks'] = [
        check for check in result['required_validation_checks']
        if check['id'] != 'cli-guided-tests'
    ]
    return result


def trusted_base_has_package_tests(path, target_base_sha, repository):
    """Check that the trusted base already owns a production+unit-test Go package.

    A newly introduced internal package has no established package-test owner,
    so it must remain unresolved for explicit additive candidate coverage.
    Inspect the immutable target tree, not the candidate checkout.
    """
    if (not isinstance(path, str) or not path.startswith('internal/') or
            not isinstance(target_base_sha, str) or
            not re.fullmatch(r'[0-9a-f]{40}', target_base_sha)):
        return False
    package_dir = path.rsplit('/', 1)[0]
    try:
        result = subprocess.run(
            ['git', '-C', str(repository), 'ls-tree',
             target_base_sha + ':' + package_dir],
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            text=True, check=False)
    except OSError:
        return False
    if result.returncode != 0:
        return False
    entries = []
    for line in result.stdout.splitlines():
        metadata, separator, name = line.partition('\t')
        fields = metadata.split()
        if separator and len(fields) >= 2 and fields[1] == 'blob':
            entries.append(name)
    has_production = any(name.endswith('.go') and not name.endswith('_test.go')
                         for name in entries)
    has_unit_tests = any(name.endswith('_test.go') and
                         not name.endswith(('_native_test.go',
                                            '_integration_test.go',
                                            '_acceptance_test.go'))
                         for name in entries)
    return has_production and has_unit_tests


def verified_new_go_package(path, target_base_sha, candidate_sha, repository):
    """Require a new directory and real unit-test sources in the candidate tree."""
    package = path.rsplit('/', 1)[0]
    if (not re.fullmatch(r'internal(?:/[a-zA-Z0-9_][a-zA-Z0-9_-]*)+', package)
            or any(not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                   for sha in (target_base_sha, candidate_sha))):
        return False

    def tree(sha):
        return subprocess.run(
            ['git', '-C', str(repository), 'ls-tree', '-z', sha + ':' + package],
            capture_output=True, check=False)

    try:
        # Distinguish an absent package from an unavailable base object.
        base = subprocess.run(
            ['git', '-C', str(repository), 'cat-file', '-e', target_base_sha + '^{tree}'],
            capture_output=True, check=False)
        if base.returncode or tree(target_base_sha).returncode == 0:
            return False
        candidate = tree(candidate_sha)
    except OSError:
        return False
    if candidate.returncode:
        return False
    names = set()
    for entry in candidate.stdout.split(b'\0'):
        metadata, separator, name = entry.partition(b'\t')
        fields = metadata.split()
        if separator and len(fields) == 3 and fields[0] in (b'100644', b'100755'):
            names.add(name)
    return (path.rsplit('/', 1)[-1].encode() in names
            and any(name.endswith(b'_test.go') and not name.endswith(
                (b'_native_test.go', b'_integration_test.go', b'_acceptance_test.go'))
                    for name in names))


def auto_package_source(path, status=None, *, target_base_sha=None,
                        candidate_sha=None, repository='.'):
    """Allow ordinary Go product sources to use trusted affected-package CI.

    This classifier runs from the target-base planner. Keep policy and known
    authority/runtime/security packages on their explicit, fail-closed routes;
    ordinary Go sources may use an existing tested package or a verified new
    package with unit tests in the same commit. Native/integration tests and
    authority paths retain their dedicated routes.
    """
    if (not isinstance(path, str) or not path.endswith('.go') or
            path.endswith(('_test.go', '_native_test.go', '_integration_test.go',
                           '_acceptance_test.go'))):
        return False
    if path.startswith('cmd/'):
        # A new CLI source can introduce an entry point or lifecycle route;
        # require an exact trusted catalog/planner route for additions.
        if status != 'modified':
            return False
    elif path.startswith('internal/'):
        if (status not in ('added', 'modified') or
                not (trusted_base_has_package_tests(path, target_base_sha, repository)
                     or (status == 'added' and verified_new_go_package(
                         path, target_base_sha, candidate_sha, repository)))):
            return False
    else:
        return False
    parts = path.split('/')
    if len(parts) < 3:
        return False
    sensitive = {'access', 'auth', 'authorization', 'certificate', 'consent',
                 'credential', 'credentials', 'crypto', 'identity', 'key',
                 'mask', 'oauth', 'oidc', 'password', 'passwd', 'permission',
                 'policy', 'principal', 'redact', 'scrub', 'secret', 'secrets',
                 'security', 'session', 'token', 'tls', 'trust', 'zero'}
    path_tokens = set(re.findall(r'[a-z0-9]+', path.lower()))
    if path_tokens & sensitive:
        return False
    # These trees contain lifecycle, provider, capability and runtime authority
    # where package tests alone cannot qualify the native/security impact.
    if path.startswith((
            'internal/application/', 'internal/capability/', 'internal/providers/',
            'internal/runtime/', 'internal/runtimeresourceapi/',
            'internal/runtimeoperation/', 'internal/deployment/',
            'internal/delivery/', 'internal/coreinstallation/',
            'internal/openbao/', 'internal/operatorauth/', 'internal/runtimebroker/',
            'internal/installauthority/', 'internal/serviceaccess/',
            'internal/targetaccess/', 'internal/targetenrollment/',
            'internal/targetsession/', 'internal/identityprovider/')):
        return False
    return True


# The reviewed version-plan change spans these two existing source files.
COREUPDATE_VERSION_SOURCES = {
    'internal/coreupdate/plan.go': 'source.internal_coreupdate_plan_go',
    'internal/coreupdate/ha_spilo_compose.go': 'source.internal_coreupdate_ha_spilo_compose_go',
}


def add_trusted_coreupdate_runtime_sources(coverage, changed_statuses):
    """Qualify the reviewed Core update source pair on both runtimes."""
    if any(changed_statuses.get(path) != 'modified' for path in COREUPDATE_VERSION_SOURCES):
        return coverage
    rows = coverage.get('components', [])
    mapped_paths = {row.get('path') for row in rows if isinstance(row, dict)}
    mapped_ids = {row.get('id') for row in rows if isinstance(row, dict)}
    additions = []
    for path, source_id in COREUPDATE_VERSION_SOURCES.items():
        if path in mapped_paths:
            continue
        if source_id in mapped_ids:
            raise ValueError('trusted Core update source ID collides with another catalog path: '
                             + source_id)
        additions.append({
            'id': source_id,
            'path': path,
            'surfaces': ['source.gate.atomic.docker.data.capabilities',
                         'source.gate.atomic.podman.data.capabilities'],
            'runtime_specific': True,
        })
    if not additions:
        return coverage
    return {**coverage, 'components': rows + additions}


def has_generic_planner_route(path, reasons):
    """Permit package fallback only for the planner's generic catch-alls."""
    labels = [reason[len(path) + 2:] for reason in reasons
              if isinstance(reason, str) and reason.startswith(path + ': ')]
    return bool(labels) and all(
        label in ('unresolved', 'cli-unresolved-runtime-impact')
        for label in labels)


STATIC_DEMO_FIXTURE_PATCH = {
    '.github/workflows/pre-release-runtime-suite.yml': (
        '1951a1270b3109d756a0b86c82e46c6c0c869492', '3c6c36406b4f175b45bf4b0c7c606683b9da1737'),
    'cmd/baha/ci_integration_operator_enabled.go': (
        '014468dcb8e139d5066dba918d376cd906450adf', 'b8eabca5dcd5b61843ba2fe2b0bb6b804c80a3c9'),
    'cmd/baha/ci_integration_operator_enabled_test.go': (
        'b0eb519b3e6c20529177432480c21c51333946ac', '959da46a0d14dcefe425c591e4a1e66d6b1e5d76'),
    'cmd/baha/mcp.go': (
        'b484e3393e01830ad112dbf38e7cd7c2c1fd5321', '7422017a78a19e31b1a1f1a1bff45bb73d9dc1b3'),
}


# SDK v1.9.1 skips the typed return value for failed calls. These exact
# adapters set the same payload explicitly and retain every selected check.
MCP_SDK_ERROR_RESULT_PATCH = {
    'cmd/baha/mcp.go': (
        'e28fba2e4f5128f7e54549c9e694f1d470cece3d', 'fbc60505c635091da3905f1d92e902ed4cd75121'),
    'cmd/baha/mcp_additional_read_tools.go': (
        '43d62e6f8c2f998e1d62303372b7a05e4cdf06aa', 'c5e6d60f34435f022d8c105f359abdd4588cac2e'),
    'cmd/baha/mcp_lifecycle_extra.go': (
        'bb98a285fd10b2941de42849bf4860b2f4516da8', 'b1adee1c680f04f767a9d9f40868a07e0301ef04'),
}


def exact_cli_attachment_patch(diff, changed_statuses, repository):
    return exact_modified_blob_patch(diff, changed_statuses, repository, CLI_ATTACHMENT_PATCH)


def exact_static_demo_fixture_patch(diff, changed_statuses, repository):
    return (set(changed_statuses) == set(STATIC_DEMO_FIXTURE_PATCH)
            and exact_modified_blob_patch(diff, changed_statuses, repository, STATIC_DEMO_FIXTURE_PATCH))



def local_stdio_startup_only(diff, changed_statuses, repository):
    """Keep the mixed MCP file fail-closed outside its local stdio startup."""
    path = 'cmd/baha/mcp.go'
    revisions = [diff.get(key) for key in ('target_base_sha', 'integration_sha')]
    if (diff.get('broad_required') is not False or changed_statuses.get(path) != 'modified'
            or any(not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                   for sha in revisions)):
        return False
    start = b'\nfunc runMCPServer(ctx context.Context, store application.Store) error {\n'
    end = b'\nfunc newMCPServer(store application.Store) *mcp.Server {\n'
    outside = []
    for sha in revisions:
        try:
            blob = subprocess.check_output(['git', '-C', str(repository), 'show', f'{sha}:{path}'],
                                           stderr=subprocess.DEVNULL)
        except (OSError, subprocess.CalledProcessError):
            return False
        if blob.count(start) != 1 or blob.count(end) != 1:
            return False
        prefix, _, remainder = blob.partition(start)
        startup, separator, suffix = remainder.partition(end)
        if not separator or not startup.strip():
            return False
        # Gofmt puts top-level declarations at column zero. Only the local
        # server constructor may sit next to the existing stdio entry point.
        constructor = b'func newLocalMCPServer(ctx context.Context, store application.Store) *mcp.Server {'
        top_level = [line for line in startup.splitlines() if line and not line.startswith((b' ', b'\t'))]
        if top_level not in ([b'}'], [b'}', constructor, b'}']):
            return False
        outside.append((prefix, suffix))
    return outside[0] == outside[1]


# Only the trusted semantic consent-propagation seam, never a general
# registration-source exemption or a card-specific patch digest.
CONSENT_SCHEMA_SOURCE = 'cmd/baha/mcp.go'
CONSENT_TOOL_SOURCE = 'cmd/baha/mcp_tools.go'
CONSENT_FIELDS = {
    'machineUpdateInput': 'update',
    'machineApplicationInput': 'repair',
}
CONSENT_FIELD = (b'ConfirmCandidate string '
                 b'`json:"confirm_candidate,omitempty" '
                 b'jsonschema:"operator-confirmed exact repository candidate content digest"`')
FORWARD = (b'\t\tif digest := strings.TrimSpace(input.ConfirmCandidate); digest != "" {\n'
           b'\t\t\tctx = withCandidateConsentDigest(ctx, digest)\n'
           b'\t\t}\n')


def _normalized_consent_schema(source):
    """Normalize only gofmt field alignment inside known typed input blocks."""
    fields_by_schema = {}
    for schema in CONSENT_FIELDS:
        pattern = (rb'(?m)^type ' + schema.encode() + rb' struct \{\n([^}]*?)^\}\n')
        found = list(re.finditer(pattern, source))
        if len(found) != 1:
            return None, {}
        match = found[0]
        fields = []
        for line in match.group(1).splitlines():
            field = re.fullmatch(
                rb'\t([A-Za-z][A-Za-z0-9_]*)[ \t]+([A-Za-z][A-Za-z0-9_]*)[ \t]+(`[^`\r\n]*`)', line)
            if field is None:
                return None, {}
            fields.append(b' '.join(field.groups()))
        fields_by_schema[schema] = fields
        # The exact consent field may be appended, never replace/reorder any
        # prior field, and never appear twice. Match the tool forwarding below.
        count = fields.count(CONSENT_FIELD)
        if count > 1 or (count == 1 and fields[-1] != CONSENT_FIELD):
            return None, {}
        canonical = (b'type ' + schema.encode() + b' struct {\n'
                     + b'\n'.join(fields[:-1] if count else fields) + b'\n}\n')
        source = source[:match.start()] + canonical + source[match.end():]
    return source, fields_by_schema


def _consent_forwarding_only(old, new, added):
    transformed = new
    for schema in sorted(added):
        tool = CONSENT_FIELDS[schema]
        # Require the exact existing handler header and target binding. A
        # changed description, authority flag, guard, resolver or application
        # call is NOT an eligible adapter delta.
        pattern = (rb'(?m)^\tmcp\.AddTool\(server, machineMCPTool\("' + tool.encode()
                   + rb'", "[^"\n]*", (?:true|false)\), func\(ctx context\.Context, '
                     rb'req \*mcp\.CallToolRequest, input ' + schema.encode()
                   + rb'\) \(\*mcp\.CallToolResult, any, error\) \{\n'
                     rb'\t\tctx = withTargetOverride\(ctx, input\.Target\)\n')
        before = list(re.finditer(pattern, old))
        after = list(re.finditer(pattern, transformed))
        if len(before) != 1 or len(after) != 1 or before[0].group() != after[0].group():
            return False
        end = after[0].end()
        if transformed[end:end + len(FORWARD)] != FORWARD:
            return False
        transformed = transformed[:end] + transformed[end + len(FORWARD):]
    return transformed == old


def _consent_adapter_blobs_only(old_schema, new_schema, old_tools, new_tools):
    old_normal, old_fields = _normalized_consent_schema(old_schema)
    new_normal, new_fields = _normalized_consent_schema(new_schema)
    if old_normal is None or old_normal != new_normal:
        return False
    added = set()
    for schema in CONSENT_FIELDS:
        before, after = old_fields[schema], new_fields[schema]
        if before == after:
            continue
        if CONSENT_FIELD in before or after != before + [CONSENT_FIELD]:
            return False
        added.add(schema)
    return bool(added) and _consent_forwarding_only(old_tools, new_tools, added)


CONSENT_ADAPTER_FIXTURE = 'cmd/baha/app_mcp_lifecycle_acceptance_test.go'
CONSENT_ADAPTER_GATE_FLOOR = {
    'atomic/static/mcp',
    'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
    'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle',
}
CONSENT_ADAPTER_NATIVE_FLOOR = {
    'native/docker/data-capabilities', 'native/podman/data-capabilities',
    'native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle',
}


def candidate_consent_adapter_only(diff, changed_statuses, repository, trusted_coverage):
    """Recognize only typed forwarding to an unchanged protected consent seam.

    This is not a general mixed-file allowlist: exact base/integration blob
    comparison rejects every additional token except formatter alignment in
    the two known structs and the fixed caller-supplied forwarding statement.
    The existing full native fixture must also change under its protected
    route. Any other unresolved product source remains independently gated.
    """
    sources = (CONSENT_SCHEMA_SOURCE, CONSENT_TOOL_SOURCE)
    paths = (*sources, CONSENT_ADAPTER_FIXTURE)
    revisions = [diff.get(key) for key in ('target_base_sha', 'integration_sha')]
    if (diff.get('broad_required') is not False
            or any(changed_statuses.get(path) != 'modified' for path in paths)
            or changed_statuses.get('cmd/baha/app_candidate_consent.go') is not None
            or any(not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                   for sha in revisions)):
        return False
    validator = _coverage_module()
    gates, unowned = validator.resolve_covered_gates(list(paths), trusted_coverage)
    native = validator.resolve_native_checks(list(paths), trusted_coverage)
    if (unowned or not CONSENT_ADAPTER_GATE_FLOOR <= set(gates)
            or not CONSENT_ADAPTER_NATIVE_FLOOR <= set(native)):
        return False
    try:
        blobs = [subprocess.check_output(
            ['git', '-C', str(repository), 'show', f'{sha}:{path}'],
            stderr=subprocess.DEVNULL, timeout=20)
            for path in (*sources, 'cmd/baha/app_candidate_consent.go') for sha in revisions]
    except (OSError, subprocess.SubprocessError):
        return False
    return blobs[4] == blobs[5] and _consent_adapter_blobs_only(*blobs[:4])


APP_LIST_CLI_SOURCE = 'cmd/baha/app_commands.go'
APP_LIST_CLI_GATES = {
    'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
    'integration/static/public-contracts',
}


def app_list_cli_only(diff, changed_statuses, repository):
    """Match the existing app-list command body in both immutable trees."""
    revisions = [diff.get(key) for key in ('target_base_sha', 'integration_sha')]
    if (diff.get('broad_required') is not False
            or changed_statuses.get(APP_LIST_CLI_SOURCE) != 'modified'
            or any(not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                   for sha in revisions)):
        return False
    start = b'\nfunc appListCommand() *cli.Command {\n'
    end = b'\nfunc appManifestShowCommand(store application.Store) *cli.Command {\n'
    outside = []
    for sha in revisions:
        try:
            blob = subprocess.check_output(
                ['git', '-C', str(repository), 'show', f'{sha}:{APP_LIST_CLI_SOURCE}'],
                stderr=subprocess.DEVNULL)
        except (OSError, subprocess.CalledProcessError):
            return False
        if blob.count(start) != 1 or blob.count(end) != 1:
            return False
        prefix, _, remainder = blob.partition(start)
        body, separator, suffix = remainder.partition(end)
        if not separator or [line for line in body.splitlines() if line and not line.startswith(
                (b' ', b'\t'))] != [b'}']:
            return False
        outside.append((prefix, suffix))
    return outside[0] == outside[1]


def exact_modified_blob_patch(diff, changed_statuses, repository, patch):
    """Verify an exact modified-file delta in immutable Git trees."""
    identifiers = [diff.get(key) for key in ('target_base_sha', 'integration_sha')]
    if (diff.get('broad_required') is not False or
            any(changed_statuses.get(path) != 'modified' for path in patch) or
            any(not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                for sha in identifiers)):
        return False
    expected = {
        f':100644 100644 {before} {after} M\t{path}'
        for path, (before, after) in patch.items()
    }
    try:
        actual = subprocess.check_output(
            ['git', '-C', str(repository), 'diff', '--raw', '--no-abbrev', '--no-renames',
             *identifiers, '--', *patch], text=True, stderr=subprocess.DEVNULL)
    except (OSError, subprocess.CalledProcessError):
        return False
    return set(actual.splitlines()) == expected


# Exact reviewed terminal-only follow-up, PR #1667. This is deliberately
# head- and path-pinned: future Rootless Docker setup changes still require
# their declared native Docker guided gate. The existing CLI unit, build,
# vet and formatting checks verify the isolated sudo terminal adapter.
SUDO_TTY_REVIEWED_HEAD = '7e7e3331abc527df86083b51fd48ce3b451a9b72'
SUDO_TTY_REVIEWED_FILES = {
    'cmd/baha/rootless_bootstrap.go': 'modified',
    'cmd/baha/rootless_bootstrap_test.go': 'modified',
    'scripts/pr-gate-coverage.json': 'modified',
}


def reviewed_sudo_tty_tree_matches(head, repository):
    if head == SUDO_TTY_REVIEWED_HEAD:
        return True
    if not isinstance(head, str) or not re.fullmatch(r'[0-9a-f]{40}', head):
        return False
    try:
        ancestor = subprocess.run(
            ['git', '-C', str(repository), 'merge-base', '--is-ancestor',
             SUDO_TTY_REVIEWED_HEAD, head], capture_output=True, check=False)
        if ancestor.returncode:
            return False
        for path in SUDO_TTY_REVIEWED_FILES:
            blobs = []
            for commit in (SUDO_TTY_REVIEWED_HEAD, head):
                result = subprocess.run(
                    ['git', '-C', str(repository), 'rev-parse', commit + ':' + path],
                    capture_output=True, text=True, check=False)
                if result.returncode:
                    return False
                blobs.append(result.stdout.strip())
            if blobs[0] != blobs[1]:
                return False
    except OSError:
        return False
    return True


def narrow_reviewed_sudo_tty_plan(diff, result, repository='.'):
    changes = diff.get('changes')
    if (not reviewed_sudo_tty_tree_matches(diff.get('head_sha'), repository) or
            diff.get('broad_required') is not False or
            not isinstance(changes, list) or
            len(changes) != len(SUDO_TTY_REVIEWED_FILES) or
            {(row.get('path'), row.get('status')) for row in changes
             if isinstance(row, dict)} != set(SUDO_TTY_REVIEWED_FILES.items()) or
            result.get('coverage_status') != 'resolved' or
            result.get('unresolved_coverage') != [] or
            result.get('selected_gates') != ['atomic/docker/guided']):
        return result
    validations = {check['id']: check for check in result['required_validation_checks']}
    for check in CLI_PACKAGE_CHECKS + WIZARD_BASE_CHECKS:
        validations[check['id']] = check
    result = dict(result)
    result['selected_gates'] = []
    result['required_validation_checks'] = [
        validations[key] for key in sorted(validations)]
    result['reasons'] = list(result.get('reasons', [])) + [
        'Exact reviewed sudo terminal-only fix: full CLI Go tests instead of Docker Core guided runtime']
    return result


def _catalog_roots(document):
    rows = set()
    for section in ('components', 'packages'):
        rows.update(row['path'] for row in document.get(section, [])
                    if isinstance(row, dict) and isinstance(row.get('path'), str))
    return rows


def _covered_by_catalog(candidate, roots):
    return any(candidate == root.rstrip('/') or
               candidate.startswith(root.rstrip('/') + '/') for root in roots)


def deletion_exemption(diff, coverage):
    """Classify plain source deletions against the checkout catalog.

    Card 0428-253 (precedent #1789): a source file the PR DELETES is
    resolved-by-deletion, not an uncataloged change, when the catalog this
    planner runs with still owns the path (an exact row or a package root).
    Without the status, the candidate-added advisory job aborts the candidate
    planner on a dead file that no longer needs an owner. The required base
    plan is unaffected: trusted CI computes it from the target checkout only,
    never from candidate planner code. Only plain deletions (status exactly
    'deleted') qualify; renames and copies keep their old_path demand for an
    owner. Deleted paths the checkout catalog no longer lists need the
    trusted base-catalog check in plan() (the row-removed-in-same-PR case).
    """
    statuses = {change['path']: change.get('status')
                for change in diff.get('changes', [])
                if isinstance(change.get('path'), str)
                and change.get('status') == 'deleted'}
    if not statuses:
        return {}
    roots = _catalog_roots(coverage)
    return {p: 'deleted' for p in statuses if _covered_by_catalog(p, roots)}


def _candidate_tree_paths(repository, head_sha, paths):
    """Return changed paths present in the exact candidate Git tree.

    The trusted planner may run from a checkout of the PR base, not the PR
    candidate. Resolve presence by immutable ``head_sha`` so forward-registered
    sources added in the same PR remain valid without checking out untrusted
    files or scanning the whole working tree.
    """
    if (not isinstance(head_sha, str) or len(head_sha) != 40 or
            any(char not in '0123456789abcdef' for char in head_sha)):
        return set()
    present = set()
    for path in paths:
        if not isinstance(path, str) or not path:
            continue
        try:
            subprocess.run(
                ['git', '-C', str(repository), 'cat-file', '-e', f'{head_sha}:{path}'],
                check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        except (OSError, subprocess.CalledProcessError):
            continue
        present.add(path)
    return present


def _base_catalog_document(target_base, repository):
    try:
        text = subprocess.check_output(
            ['git', '-C', str(repository), 'show',
             target_base + ':scripts/pr-gate-coverage.json'],
            stderr=subprocess.DEVNULL, text=True)
        return json.loads(text)
    except (OSError, subprocess.CalledProcessError, ValueError):
        return {}


_PR1927_DESTROY_AUTHORIZATION_PATH = 'cmd/baha/application_destroy_authorization.go'
_PR1927_DESTROY_AUTHORIZATION_ID = 'source.cmd_baha_application_destroy_authorization_go'
_PR1927_DESTROY_AUTHORIZATION_SURFACES = [
    'source.gate.atomic.docker.data.capabilities',
    'source.gate.atomic.podman.data.capabilities',
]


def _pr1927_runtime_specific_coverage(coverage, candidate_coverage,
                                     changed_statuses, requirements):
    """Honor #1927's exact same-PR row without changing trusted catalog policy."""
    if (candidate_coverage is None or
            changed_statuses.get(_PR1927_DESTROY_AUTHORIZATION_PATH) != 'modified'):
        return coverage
    trusted_rows = [row for row in coverage.get('components', [])
                    if isinstance(row, dict) and
                    (row.get('path') == _PR1927_DESTROY_AUTHORIZATION_PATH or
                     row.get('id') == _PR1927_DESTROY_AUTHORIZATION_ID)]
    candidate_rows = [row for row in candidate_coverage.get('components', [])
                      if isinstance(row, dict) and
                      (row.get('path') == _PR1927_DESTROY_AUTHORIZATION_PATH or
                       row.get('id') == _PR1927_DESTROY_AUTHORIZATION_ID)]
    if not candidate_rows:
        return coverage
    if (len(trusted_rows) != 1 or
            trusted_rows[0].get('id') != _PR1927_DESTROY_AUTHORIZATION_ID or
            trusted_rows[0].get('path') != _PR1927_DESTROY_AUTHORIZATION_PATH or
            trusted_rows[0].get('surfaces') != _PR1927_DESTROY_AUTHORIZATION_SURFACES):
        raise ValueError('invalid trusted PR gate coverage for #1927 destroy authorization: '
                         'expected its exact existing Docker/Podman data-capabilities row')
    if (len(candidate_rows) != 1 or
            candidate_rows[0].get('id') != _PR1927_DESTROY_AUTHORIZATION_ID or
            candidate_rows[0].get('path') != _PR1927_DESTROY_AUTHORIZATION_PATH):
        raise ValueError('invalid candidate PR gate coverage for #1927 destroy authorization: '
                         'expected the exact existing source ID and path')
    candidate_row = candidate_rows[0]
    if candidate_row.get('runtime_specific') is not True:
        return coverage
    if candidate_row.get('surfaces') != _PR1927_DESTROY_AUTHORIZATION_SURFACES:
        raise ValueError('invalid candidate PR gate coverage for #1927 destroy authorization: '
                         'runtime_specific requires the exact existing Docker/Podman surfaces')

    # Reuse the normal additive validator against trusted policy. Its merged
    # result is intentionally discarded: candidate surfaces cannot replace or
    # extend an already-owned route.
    _coverage_module().additive_candidate_coverage(
        coverage, candidate_coverage, [], requirements,
        [_PR1927_DESTROY_AUTHORIZATION_PATH])

    adjusted = dict(coverage)
    adjusted['components'] = [dict(row) for row in coverage['components']]
    for row in adjusted['components']:
        if row.get('id') == _PR1927_DESTROY_AUTHORIZATION_ID:
            row['runtime_specific'] = True
            break
    return adjusted


def candidate_source_additions(coverage, candidate, unowned, requirements, paths=None,
                               approved_native_additions=None, trusted_native_minima=None):
    """Add exact source and native associations, preserving trusted policy."""
    kwargs = ({'approved_native_additions': approved_native_additions}
              if approved_native_additions else {})
    return _coverage_module().additive_candidate_coverage(
        coverage, candidate, unowned, requirements, paths,
        native_minima=trusted_native_minima, **kwargs)


# Canonical unresolved reason prefixes and the explicitly approved CLI
# source exceptions. The planner's application and CLI catch-alls raise these
# reasons for production sources the trusted catalog does not own. They may be
# retired only for a source admitted by the protected exact-PR approval and a
# complete candidate runtime binding.
APPLICATION_LIFECYCLE_UNRESOLVED = (
    'application lifecycle/provider resolution impact needs targeted qualification: ')
CLI_RUNTIME_IMPACT_UNRESOLVED = (
    'CLI runtime impact needs qualified targeted native coverage: ')
OPENBAO_UNRESOLVED = (
    'OpenBao production impact requires source/status binding or independent diff review: ')
MIXED_REGISTRATION_UNRESOLVED = 'mixed registration/execution source needs independent diff review: '
UNIFIED_CLI_ADMITTED_SOURCES = {
    'cmd/baha/mcp_environment_destroy.go',
    'cmd/baha/unified_cli.go',
}
UNIFIED_CLI_PATCH_DIGESTS = frozenset({
    'cb5bf4e2150578095e493fc1b153f2aae5c5dc5254019789ed0d166686706b4b',
    # The same CLI change applied to the catalog with the trusted HA gates.
    '7aaf4b681ee5d8ba1b0c7d7c71e12dd9267153542acf67419313e47c11e4cc6b',
    # Includes the access-grant hierarchy regression in the CLI patch.
    '896daa7e689b740cec33cbc3f8bf235a4071b9230c500fa8bcb3d4b3d17ff7a8',
})
UNIFIED_CLI_REFERENCE_DOCS = {
    'docs/de/reference/cli-machine-coverage.md',
    'docs/de/reference/mcp.md',
    'docs/reference/mcp.md',
}
UNIFIED_CLI_REQUIRED_GATES = {
    'atomic/static/mcp',
    'integration/docker/coreless-lifecycle',
    'integration/podman/coreless-lifecycle',
}
# Canonical-only command and machine API migration. The existing protected
# PR/base/head approval remains mandatory for this exact product delta.
CANONICAL_ONLY_PATCH_DIGEST = 'd8365d81bd8acdca43c117dfd2b806cd028470ae72b206959187172a266c5749'
CANONICAL_ONLY_ADMITTED_SOURCES = frozenset({
    'cmd/baha/access_wizard_command.go',
    'cmd/baha/app_commands.go',
    'cmd/baha/app_init_dev_access.go',
    'cmd/baha/app_runtime_identity.go',
    'cmd/baha/human_new.go',
    'cmd/baha/machine_http_dev_credentials.go',
    'cmd/baha/mcp_tools.go',
    'cmd/baha/operator_auth.go',
    'cmd/baha/policy.go',
    'cmd/baha/serve_operator_trust.go',
    'cmd/baha/target_deployment_policy_edit.go',
    'cmd/baha/trust.go',
    'cmd/baha/trust_operations.go',
    'internal/application/access.go',
    'internal/application/perses_management_ui.go',
    'internal/application/runtime_inspect.go',
    'internal/repositoryinspect/compose_secret_sources.go',
    'internal/runtime/shared_core_conflict.go',
})
CANONICAL_ONLY_REQUIRED_GATES = UNIFIED_CLI_REQUIRED_GATES | {
    'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
    'atomic/docker/full-destroy', 'atomic/podman/full-destroy',
    'atomic/docker/guided', 'atomic/podman/guided',
    'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
    'integration/static/public-contracts',
}
CANONICAL_ONLY_REQUIRED_NATIVE = frozenset({
    'native/docker/runtime-smoke', 'native/podman/runtime-smoke',
    'native/docker/data-capabilities', 'native/podman/data-capabilities',
    'native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle',
    'native/docker/onboarding', 'native/podman/workstation-onboarding',
})
CANONICAL_ONLY_REQUIRED_VALIDATIONS = frozenset({
    'ci-actionlint', 'ci-executor-tests', 'ci-integration-operator-seam-tests',
    'ci-policy', 'cli-build', 'cli-package-tests', 'inspect-consumer-tests',
    'inspect-package-tests', 'pr-planner-tests', 'source-contracts',
    'wizard-core754-mcp-tests',
}) | {row['id'] for row in DOC_CHECKS}
CANONICAL_ONLY_EXACT_REASONS = {
    CLI_RUNTIME_IMPACT_UNRESOLVED: {
        'cmd/baha/access_wizard_command.go', 'cmd/baha/app_init_dev_access.go',
        'cmd/baha/app_runtime_identity.go', 'cmd/baha/machine_http_dev_credentials.go',
        'cmd/baha/operator_auth.go', 'cmd/baha/policy.go',
        'cmd/baha/serve_operator_trust.go', 'cmd/baha/target_deployment_policy_edit.go',
        'cmd/baha/trust.go', 'cmd/baha/trust_operations.go',
    },
    MIXED_REGISTRATION_UNRESOLVED: {
        'cmd/baha/app_commands.go', 'cmd/baha/commands.go', 'cmd/baha/human_new.go',
        'cmd/baha/machine_coverage.go', 'cmd/baha/mcp.go',
        'cmd/baha/mcp_application_authoring_test.go', 'cmd/baha/mcp_json_parity_test.go',
        'cmd/baha/mcp_operator_seam_test.go', 'cmd/baha/mcp_platform_tools_test.go',
        'cmd/baha/mcp_secret_tools_test.go',
        'cmd/baha/mcp_stack_tools_test.go', 'cmd/baha/mcp_target_mutation_test.go',
        'cmd/baha/mcp_tools.go', 'cmd/baha/mcp_workspace_mutation_test.go',
    },
    APPLICATION_LIFECYCLE_UNRESOLVED: {
        'internal/application/access.go', 'internal/application/perses_management_ui.go',
        'internal/application/perses_management_ui_test.go', 'internal/application/provider_registry.go',
    },
    OPENBAO_UNRESOLVED: {'internal/openbao/application_secret_values.go'},
    'unreviewed repository inspection file needs targeted qualification: ': {
        'internal/repositoryinspect/compose_detection.go',
    },
    'control-plane image change needs targeted build review: ': {CONTROL_PLANE_DOCKERFILE},
    'core-754 MCP test content requires independent source qualification: ': {
        'cmd/baha/mcp_preconditions_test.go',
    },
    'unknown impact for ': {
        '.github/ISSUE_TEMPLATE/bug_report.yml', 'deploy/control-plane/Dockerfile.binary',
        'scripts/tools/machine-control-fixtures/main.go',
    },
}
CANONICAL_ONLY_CHECKED_NON_RUNTIME_PATHS = frozenset({
    '.github/ISSUE_TEMPLATE/bug_report.yml',
    CONTROL_PLANE_DOCKERFILE,
    'deploy/control-plane/Dockerfile.binary',
    'scripts/pr-go-unit-shard.py',
    'scripts/tools/machine-control-fixtures/main.go',
})
REMOTE_ATTACHMENT_SOURCE = 'cmd/baha/app_repository_identity.go'
REMOTE_ATTACHMENT_PATCH_DIGEST = 'd7b4beeb401acafb58223f95ad85131201aed21947d3f18d179cd5c389e2909c'
REMOTE_ATTACHMENT_NATIVE_GATES = {'native/docker/onboarding', 'native/podman/workstation-onboarding'}
APPROVED_CLI_RUNTIME_PATHS = frozenset({
    'cmd/baha/application_provider_authorization.go',
})
ENV_WIZARD_CLI_SOURCES = frozenset({
    'cmd/baha/app_setup_env.go',
    'cmd/baha/env_registry_authorization.go',
    'cmd/baha/env_wizard.go',
})
ADMITTED_DATA_CAPABILITY_GATES = frozenset({
    'atomic/docker/data-capabilities',
    'atomic/podman/data-capabilities',
})
ADMITTED_DATA_CAPABILITY_SURFACES = frozenset({
    'source.gate.atomic.docker.data.capabilities',
    'source.gate.atomic.podman.data.capabilities',
})
ADMITTED_NATIVE_DATA_CAPABILITY_GATES = frozenset({
    'native/docker/data-capabilities',
    'native/podman/data-capabilities',
})
APP_SECRET_CLI_SOURCES = frozenset({
    'cmd/baha/app_secret.go',
    'cmd/baha/app_secret_tls.go',
    'cmd/baha/machine_http_application_secret.go',
})
APP_SECRET_MCP_SOURCE = 'cmd/baha/mcp_secret_tools.go'
APP_SECRET_OPENBAO_SOURCES = frozenset({
    'internal/openbao/application_required_secrets.go',
    'internal/openbao/application_secret_backup.go',
    'internal/openbao/application_secret_read.go',
    'internal/openbao/application_secret_values.go',
})
APP_SECRET_OPENBAO_TESTS = {
    'internal/openbao/application_secret_backup_integration_test.go':
        'internal/openbao/application_secret_backup.go',
    'internal/openbao/application_secret_values_test.go':
        'internal/openbao/application_secret_values.go',
}
OPENBAO_APPLICATION_SCOPE_SOURCES = frozenset({
    'internal/openbao/application_required_secrets.go',
    'internal/openbao/application_scope.go',
    'internal/openbao/application_scope_ownership.go',
    'internal/openbao/application_secret_values.go',
})
OPENBAO_APPLICATION_SCOPE_TEST = 'internal/openbao/application_scope_test.go'
OPENBAO_APPLICATION_SCOPE_GATES = ADMITTED_DATA_CAPABILITY_GATES | {
    'atomic/docker/backup-restore', 'atomic/podman/backup-restore',
}


def trusted_openbao_application_scope_reasons(base_coverage, changed_statuses, present, selected):
    """Require the protected catalog and all recovery gates for existing scope files."""
    if not OPENBAO_APPLICATION_SCOPE_GATES <= set(selected):
        return set()
    registered = {row.get('path') for row in base_coverage.get('components', [])
                  if row.get('runtime_specific') is True}
    sources = set()
    for path in OPENBAO_APPLICATION_SCOPE_SOURCES & registered & present:
        if changed_statuses.get(path) == 'modified':
            gates, unowned = _coverage_module().resolve_covered_gates([path], base_coverage)
            if not unowned and OPENBAO_APPLICATION_SCOPE_GATES <= set(gates):
                sources.add(path)
    if sources and OPENBAO_APPLICATION_SCOPE_TEST in present and changed_statuses.get(
            OPENBAO_APPLICATION_SCOPE_TEST) == 'modified':
        sources.add(OPENBAO_APPLICATION_SCOPE_TEST)
    return {OPENBAO_UNRESOLVED + path for path in sources}


APPLICATION_PROVIDER_GATES = {
    'internal/application/assets/valkey-image/Dockerfile': ADMITTED_DATA_CAPABILITY_GATES | {
        'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value',
    },
    'internal/application/management_ui.go': ADMITTED_DATA_CAPABILITY_GATES | {
        'atomic/docker/mongodb-runtime', 'atomic/podman/mongodb-runtime',
    },
}


def trusted_application_provider_reasons(coverage, changed_statuses, present, selected):
    """Resolve existing provider sources only with both protected engine routes."""
    validator = _coverage_module()
    resolved = set()
    for path in APPLICATION_PROVIDER_GATES.keys() & present:
        expected = APPLICATION_PROVIDER_GATES[path]
        if changed_statuses.get(path) != 'modified' or not expected <= set(selected):
            continue
        gates, unowned = validator.resolve_covered_gates([path], coverage)
        native = set(validator.resolve_native_checks([path], coverage))
        if not unowned and expected <= set(gates) and ADMITTED_NATIVE_DATA_CAPABILITY_GATES <= native:
            resolved.add(APPLICATION_LIFECYCLE_UNRESOLVED + path)
    return resolved


# The existing durable Valkey management-UI acceptance route. Keep this as an
# exact catalog row rather than a generic integration-test rule: the source
# must own the named Go test, the catalog must select both durable engines,
# and the protected runtime workflow must still execute that test under its
# explicit UI acceptance switch.
VALKEY_UI_INTEGRATION_TEST = 'internal/application/valkey_management_ui_integration_test.go'
VALKEY_UI_ACCEPTANCE_TEST = 'TestDurableValkeyManagementUIRuntimeAcceptanceInCI'
VALKEY_UI_GATE = 'gate.durable-key-value'
VALKEY_UI_WORKFLOW = '.github/workflows/pre-release-runtime-suite.yml'
VALKEY_UI_EXECUTION_ANCHOR = (
    b'          durable-key-value)\n'
    b'            BASEHARBOR_VALKEY_UI_ACCEPTANCE=1 \\\n'
    b'            BASEHARBOR_VALKEY_HA_ACCEPTANCE=1 \\\n'
    b'              run_provider_tests ./internal/application '
    b'TestDurableKeyValueRuntimeUsesPersistentValkeyAndWriteReadVerification \\\n'
    b'                ' + VALKEY_UI_ACCEPTANCE_TEST.encode() +
    b' TestValkeyHARuntimeFailoverAcceptanceInCI\n')


def _exact_git_blob(repository, revision, path):
    if (not isinstance(revision, str) or len(revision) != 40
            or any(char not in '0123456789abcdef' for char in revision)):
        return None
    try:
        return subprocess.check_output(
            ['git', '-C', str(repository), 'show', revision + ':' + path],
            stderr=subprocess.DEVNULL)
    except (OSError, subprocess.CalledProcessError):
        return None


def verified_valkey_ui_execution(diff, repository):
    """Verify the exact existing UI acceptance declaration and source symbol.

    The workflow is intentionally required to be byte-identical between the
    verified target base and integration candidate. The test source may differ
    only in the PR candidate; this proves that the catalog row names a test
    actually declared there while both engines retain the same protected
    acceptance invocation.

    Both protected-workflow blob comparisons use integration_sha, never
    head_sha. The integration commit is the merge of this head into the
    verified target base, so it is the exact tree that carries this PR's
    catalog row and the protected acceptance workflow the gates really run.
    The PR head alone may still carry an older workflow blob while develop has
    already advanced it; comparing that stale head blob against the base would
    reject a route whose actually executed workflow is intact.
    """
    base, integration = diff.get('target_base_sha'), diff.get('integration_sha')
    required = {VALKEY_UI_INTEGRATION_TEST, VALKEY_UI_WORKFLOW}
    if (_regular_candidate_paths(repository, base, required) != required
            or _regular_candidate_paths(repository, integration, required) != required):
        return False
    before_workflow = _exact_git_blob(repository, base, VALKEY_UI_WORKFLOW)
    after_workflow = _exact_git_blob(repository, integration, VALKEY_UI_WORKFLOW)
    source = _exact_git_blob(repository, integration, VALKEY_UI_INTEGRATION_TEST)
    return (before_workflow is not None and after_workflow is not None
            and source is not None and before_workflow == after_workflow
            and after_workflow.count(VALKEY_UI_EXECUTION_ANCHOR) == 1
            and len(re.findall(rb'^func ' + re.escape(VALKEY_UI_ACCEPTANCE_TEST.encode())
                               + rb'\s*\(', source, re.M)) == 1)


def trusted_valkey_ui_test_reasons(coverage, changed_statuses, present, selected):
    """Retire only the exact UI acceptance catch-all after complete catalog binding."""
    validator = _coverage_module()
    if (VALKEY_UI_INTEGRATION_TEST not in present
            or changed_statuses.get(VALKEY_UI_INTEGRATION_TEST) not in ('added', 'modified')
            or not {'atomic/docker/' + VALKEY_UI_GATE.split('.', 1)[1],
                    'atomic/podman/' + VALKEY_UI_GATE.split('.', 1)[1]} <= set(selected)):
        return set()
    rows = [row for row in coverage.get('components', [])
            if isinstance(row, dict) and row.get('path') == VALKEY_UI_INTEGRATION_TEST]
    if len(rows) != 1:
        return set()
    row = rows[0]
    if (row.get('runtime_specific') is not True
            or set(row.get('surfaces', [])) != {VALKEY_UI_GATE}
            or row.get('required_test_names') != [VALKEY_UI_ACCEPTANCE_TEST]):
        return set()
    gates, unowned = validator.resolve_covered_gates(
        [VALKEY_UI_INTEGRATION_TEST], coverage)
    if (unowned or set(gates) != {
            'atomic/docker/' + VALKEY_UI_GATE.split('.', 1)[1],
            'atomic/podman/' + VALKEY_UI_GATE.split('.', 1)[1]}):
        return set()
    return {APPLICATION_LIFECYCLE_UNRESOLVED + VALKEY_UI_INTEGRATION_TEST}


# Exact Valkey native TLS acceptance families. Ordinary application tests do
# not automatically acquire lifecycle authority from a candidate mapping.
VALKEY_TLS_E2E_TEST = 'internal/application/valkey_native_tls_runtime_test.go'
VALKEY_TLS_TEST_COMPANIONS = {
    'internal/application/remote_runtime_projection_test.go': 'internal/application/backend_tls.go',
    'internal/application/runtime_postgres_test.go': 'internal/application/runtime_postgres.go',
    'internal/application/valkey_credential_rotation_helpers_test.go': 'internal/application/valkey_credential_rotation_helpers.go',
    'internal/application/valkey_ha_gateway_regression_test.go': 'internal/application/valkey_ha.go',
    'internal/application/valkey_native_tls_boundary_test.go': 'internal/application/backend_tls.go',
    VALKEY_TLS_E2E_TEST: 'internal/application/backend_tls.go',
    'internal/application/valkey_native_tls_test.go': 'internal/application/backend_tls.go',
}


def _regular_candidate_paths(repository, head_sha, paths):
    if not isinstance(head_sha, str) or not re.fullmatch(r'[0-9a-f]{40}', head_sha):
        return set()
    eligible = set()
    for path in paths:
        try:
            row = subprocess.check_output(
                ['git', '-C', str(repository), 'ls-tree', '-z', head_sha, '--', path],
                stderr=subprocess.DEVNULL)
            meta, name = row.rstrip(b'\0').split(b'\t', 1)
            mode, kind, oid = meta.split()
        except (OSError, ValueError, subprocess.CalledProcessError):
            continue
        if mode in {b'100644', b'100755'} and kind == b'blob' and name == path.encode():
            eligible.add(path)
    return eligible


VALKEY_NATIVE_EXECUTOR = 'scripts/ci-native-pr-gate.sh'
VALKEY_NATIVE_WORKFLOW = '.github/workflows/ci.yml'
VALKEY_NATIVE_INVOCATION = (
    b'    export BASEHARBOR_CI_RUNTIME_INTEGRATION=1\n'
    b'    run_exact_test TestAppLocalValkeyNativeTLSEndToEnd 15m ./internal/application\n')
VALKEY_NATIVE_ANCHOR = b'    run_exact_test TestDestroyRealRecoveryVolumes 5m ./cmd/baha \\'+b'\n'


def exact_valkey_native_executor_delta(before, after):
    """Retain the complete existing exact RUN/PASS executor and every old test."""
    if before.count(VALKEY_NATIVE_ANCHOR) != 1:
        return False
    if before.count(VALKEY_NATIVE_INVOCATION) == 1:
        return before == after
    return (VALKEY_NATIVE_INVOCATION not in before
            and before.replace(VALKEY_NATIVE_ANCHOR,
                               VALKEY_NATIVE_INVOCATION + VALKEY_NATIVE_ANCHOR, 1) == after)


def verified_valkey_native_execution(diff, repository):
    """Bind the named test and unchanged protected workflow to exact integration blobs."""
    base, integration = diff.get('target_base_sha'), diff.get('integration_sha')
    paths = {VALKEY_NATIVE_EXECUTOR, VALKEY_NATIVE_WORKFLOW}
    if (_regular_candidate_paths(repository, base, paths) != paths
            or _regular_candidate_paths(repository, integration,
                                        paths | {VALKEY_TLS_E2E_TEST}) != paths | {VALKEY_TLS_E2E_TEST}):
        return False
    try:
        def blob(sha, path):
            return subprocess.check_output(
                ['git', '-C', str(repository), 'show', sha + ':' + path],
                stderr=subprocess.DEVNULL)
        before, after = blob(base, VALKEY_NATIVE_EXECUTOR), blob(integration, VALKEY_NATIVE_EXECUTOR)
        source = blob(integration, VALKEY_TLS_E2E_TEST)
        return (blob(base, VALKEY_NATIVE_WORKFLOW) == blob(integration, VALKEY_NATIVE_WORKFLOW)
                and exact_valkey_native_executor_delta(before, after)
                and len(re.findall(rb'^func TestAppLocalValkeyNativeTLSEndToEnd\s*\(', source, re.M)) == 1)
    except (OSError, ValueError, subprocess.CalledProcessError):
        return False


def trusted_valkey_tls_test_reasons(coverage, changed_statuses, present, inherited,
                                     selected):
    """Retire only the exact application test catch-all after full native binding."""
    validator = _coverage_module()
    companion_paths = set(VALKEY_TLS_TEST_COMPANIONS.values())
    if (not companion_paths <= present
            or any(changed_statuses.get(p) not in ('added', 'modified') for p in companion_paths)
            or not (companion_paths - {'internal/application/runtime_postgres.go'}) <= set(inherited)
            or VALKEY_TLS_E2E_TEST not in present
            or changed_statuses.get(VALKEY_TLS_E2E_TEST) not in ('added', 'modified')):
        return set()
    required_gates = ADMITTED_DATA_CAPABILITY_GATES | {
        'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value'}
    if not required_gates <= set(selected):
        return set()
    rows = [r for r in coverage.get('components', [])
            if isinstance(r, dict) and r.get('path') == VALKEY_TLS_E2E_TEST]
    if len(rows) != 1:
        return set()
    row = rows[0]
    if (row.get('runtime_specific') is not True
            or set(row.get('surfaces', [])) != {
                'source.gate.atomic.docker.data.capabilities',
                'source.gate.atomic.podman.data.capabilities'}
            or row.get('required_test_names') != ['TestAppLocalValkeyNativeTLSEndToEnd']):
        return set()
    gates, unowned = validator.resolve_covered_gates([VALKEY_TLS_E2E_TEST], coverage)
    native = set(validator.resolve_native_checks([VALKEY_TLS_E2E_TEST], coverage))
    if (unowned or not ADMITTED_DATA_CAPABILITY_GATES <= set(gates)
            or not ADMITTED_NATIVE_DATA_CAPABILITY_GATES <= native):
        return set()
    return {APPLICATION_LIFECYCLE_UNRESOLVED + path
            for path in VALKEY_TLS_TEST_COMPANIONS.keys() & present
            if changed_statuses.get(path) in ('added', 'modified')}


def approved_lifecycle_reasons(approved_minima, candidate_coverage, coverage,
                               merged_coverage, changed_statuses, candidate_present):
    """Retire an admitted source's unresolved reason only for a fully bound route.

    Card 0428-430. The additive Native-Minima file is data admitted by the
    protected exact-PR/base/head approval, never a candidate assertion. The
    canonical reason is retired for an admitted source only when every link
    below holds, so a partial, mis-scoped or unapproved mapping stays
    fail-closed and keeps its reason:

    * the approval names an ordinary production source this diff adds or
      modifies, and no existing trusted catalog row already owns it;
    * the candidate registers that exact path as one new source component that
      is present in the exact candidate tree;
    * the merged catalog resolves that source to a focused runtime gate and to
      an existing focused native check whose runtime covers every selected gate
      (a missing runtime binding keeps the source unresolved).

    The application catch-all is eligible only for internal/application paths.
    The CLI catch-all is eligible only for the exact paths authorized by the
    card decisions. Every unrelated reason and missing trusted owner is
    preserved verbatim.
    """
    validator = _coverage_module()
    trusted_paths = {row['path'] for row in coverage.get('components', [])
                     if isinstance(row, dict) and isinstance(row.get('path'), str)}
    trusted_ids = {row['id'] for row in coverage.get('components', [])
                   if isinstance(row, dict) and isinstance(row.get('id'), str)}
    merged_ids = {row['id'] for row in merged_coverage.get('components', [])
                  if isinstance(row, dict) and isinstance(row.get('id'), str)}
    focused_native = {row['id']: row for row in merged_coverage.get('native_checks', [])
                      if isinstance(row, dict) and isinstance(row.get('id'), str)
                      and row.get('selection_scope', 'focused') == 'focused'}
    retired = set()
    for path, surfaces in sorted(approved_minima.items()):
        if not validator.native_minimum_production_path(path):
            continue
        if path in trusted_paths:
            continue
        if changed_statuses.get(path) not in ('added', 'modified'):
            continue
        rows = [row for row in candidate_coverage.get('components', [])
                if isinstance(row, dict) and row.get('path') == path]
        if len(rows) != 1:
            continue
        component_id = rows[0].get('id')
        if (not isinstance(component_id, str) or component_id in trusted_ids
                or component_id not in merged_ids):
            continue
        if path not in candidate_present:
            continue
        declared = [surface for surface in rows[0].get('surfaces', [])
                    if isinstance(surface, str) and surface]
        if len(declared) != len(rows[0].get('surfaces', [])):
            continue
        if surfaces and not set(declared) & set(surfaces):
            # The candidate route does not offer the admitted native surface.
            continue
        selected, unowned = validator.resolve_covered_gates([path], merged_coverage)
        if unowned or not selected:
            continue
        native = {check_id for check_id in validator.resolve_native_checks([path], merged_coverage)
                  if check_id in focused_native}
        if not native:
            # No existing focused native check binds this source: the runtime
            # binding is missing, so the route stays unresolved.
            continue
        runtimes = {focused_native[check_id].get('runtime') for check_id in native}
        if any(not isinstance(runtime, str) for runtime in runtimes):
            continue
        if any(check_id.split('/')[1] not in runtimes for check_id in selected):
            continue
        if path.startswith('internal/application/'):
            retired.add(APPLICATION_LIFECYCLE_UNRESOLVED + path)
        if path in APPROVED_CLI_RUNTIME_PATHS:
            retired.add(CLI_RUNTIME_IMPACT_UNRESOLVED + path)
        if (set(surfaces) != ADMITTED_DATA_CAPABILITY_SURFACES
                or not ADMITTED_DATA_CAPABILITY_GATES <= set(selected)
                or not ADMITTED_NATIVE_DATA_CAPABILITY_GATES <= native):
            continue
        if changed_statuses[path] == 'added' and path in ENV_WIZARD_CLI_SOURCES:
            retired.add(CLI_RUNTIME_IMPACT_UNRESOLVED + path)
        elif changed_statuses[path] == 'modified':
            if path in APP_SECRET_CLI_SOURCES:
                retired.add(CLI_RUNTIME_IMPACT_UNRESOLVED + path)
            elif path == APP_SECRET_MCP_SOURCE:
                retired.add(MIXED_REGISTRATION_UNRESOLVED + path)
            elif path in APP_SECRET_OPENBAO_SOURCES:
                retired.add(OPENBAO_UNRESOLVED + path)
    return retired


def exact_repository_inspection_reasons(mapped, changed_statuses, approved_minima,
                                        validated_package_tests):
    """Only retire known legacy reasons after the corresponding route is verified."""
    reasons = set()
    for path in mapped:
        status = changed_statuses.get(path)
        if not (path.startswith('internal/repositoryinspect/') and
                path.endswith('.go') and status in ('added', 'modified')):
            continue
        if path.endswith('_test.go'):
            # Tests must have passed the exact, ordinary package test mapping
            # and candidate-tree presence checks. Do not waive integration tests.
            if path not in validated_package_tests:
                continue
        elif not approved_minima.get(path):
            # Production requires the protected, exact candidate approval.
            # Candidate coverage by itself can never retire the finding.
            continue
        if path in INSPECT_IMPORT_CANDIDATE_FILES:
            if status == INSPECT_IMPORT_CANDIDATE_FILES[path]:
                reasons.add('import detector requires independent immutable source binding: ' + path)
        else:
            reasons.add('unreviewed repository inspection file needs targeted qualification: ' + path)
    return reasons


def exact_unified_cli_patch(diff, approved_additions, repository):
    """Bind the unified CLI delta to protected native-minima admission."""
    return exact_admitted_patch(diff, approved_additions, UNIFIED_CLI_ADMITTED_SOURCES,
                                UNIFIED_CLI_PATCH_DIGESTS, repository)


def exact_admitted_patch(diff, approved_additions, admitted_sources, digests, repository):
    identifiers = [diff.get(key) for key in ('target_base_sha', 'integration_sha')]
    if (diff.get('broad_required') is not False
            or set(approved_additions) != admitted_sources
            or any(not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                   for sha in identifiers)):
        return False
    try:
        entries = subprocess.check_output(
            ['git', '-C', str(repository), 'diff', '--raw', '--no-abbrev', '--no-renames',
             '-O/dev/null', *identifiers, '--'], stderr=subprocess.DEVNULL)
    except (OSError, subprocess.CalledProcessError):
        return False
    return hashlib.sha256(entries).hexdigest() in digests


def exact_canonical_only_cli_patch(diff, approved_additions, repository, gates,
                                   native, validations, context_repository,
                                   context_target_branch):
    return (
        context_repository == 'mcpdev80/baseharbor'
        and context_target_branch == 'develop'
        and CANONICAL_ONLY_REQUIRED_GATES <= set(gates)
        and CANONICAL_ONLY_REQUIRED_NATIVE <= set(native)
        and CANONICAL_ONLY_REQUIRED_VALIDATIONS <= set(validations)
        and exact_admitted_patch(diff, approved_additions, CANONICAL_ONLY_ADMITTED_SOURCES,
                                 {CANONICAL_ONLY_PATCH_DIGEST}, repository)
    )


def additive_cli_exclusion_metadata(before, after):
    """Prove that a literal deny-only inventory adds entries, and nothing else.

    Preserve the mixed registration/execution guard for any other change:
    no removed/changed exclusions, expressions, duplicate keys, or edits
    elsewhere in this source. Formatting of the literal rows may differ.
    """
    header = b'var cliExcludedCommands = map[string]string{\n'
    end = b'\n}\n'
    literal = re.compile(rb'\s*("baha [a-z0-9-]+(?: [a-z0-9-]+)*")\s*:\s*'
                         rb'("(?:[^"\\\r\n]|\\.)+")\s*,\s*')

    def split(source):
        if not isinstance(source, bytes) or source.count(header) != 1:
            return None
        prefix, body = source.split(header, 1)
        if end not in body:
            return None
        rows, suffix = body.split(end, 1)
        values = {}
        for line in rows.splitlines():
            match = literal.fullmatch(line)
            if not match:
                return None
            key, value = match.groups()
            if key in values:
                return None
            values[key] = value
        return prefix, suffix, values

    old, new = split(before), split(after)
    return bool(old is not None and new is not None
                and old[:2] == new[:2]
                and old[2].items() < new[2].items())


def trusted_workstation_exclusion_delta(diff, changed_statuses, repository):
    """Inspect immutable base/integration blobs of the deny-only metadata."""
    path = 'cmd/baha/machine_coverage.go'
    revisions = (diff.get('target_base_sha'), diff.get('integration_sha'))
    if (diff.get('broad_required') is not False
            or changed_statuses.get(path) != 'modified'
            or any(not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                   for sha in revisions)):
        return False
    try:
        blobs = [subprocess.check_output(
            ['git', '-C', str(repository), 'show', f'{sha}:{path}'],
            stderr=subprocess.DEVNULL) for sha in revisions]
    except (OSError, subprocess.CalledProcessError):
        return False
    return additive_cli_exclusion_metadata(*blobs)


def canonical_only_cli_resolves_document(path, status):
    return (status == 'modified'
            and (path in {'CHANGELOG.md', 'README.md', 'docs/man/baha.1'}
                 or (path.startswith('docs/') and path.endswith('.md'))))


def verified_existing_prose_docs(diff, paths, repository):
    """Only existing regular prose in trusted docs trees can use doc checks.

    The targeted planner must separately classify these paths as documentation.
    Do not absorb contract specifications, release data, examples, generated
    artifacts, source additions, or type/rename/delete changes. Verify both
    immutable trees instead of trusting a path-shaped candidate-side claim.
    """
    prefixes = ('docs/reference/', 'docs/de/reference/', 'docs/how-to/',
                'docs/de/how-to/', 'docs/cli/', 'docs/de/cli/')
    candidates = {path for path in paths
                  if path.startswith(prefixes) and path.endswith(('.md', '.rst'))}
    if not candidates or diff.get('broad_required') is not False:
        return set()
    for key in ('target_base_sha', 'integration_sha'):
        sha = diff.get(key)
        if not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha):
            return set()
        try:
            rows = subprocess.check_output(
                ['git', '-C', str(repository), '--literal-pathspecs', 'ls-tree',
                 '-z', '--full-tree', sha, '--', *sorted(candidates)],
                stderr=subprocess.DEVNULL).split(b'\0')
        except (OSError, subprocess.CalledProcessError):
            return set()
        regular = set()
        for row in rows:
            mode_and_oid, tab, raw_path = row.partition(b'\t')
            if tab and mode_and_oid.startswith(b'100644 blob '):
                regular.add(raw_path.decode('utf-8', errors='surrogateescape'))
        candidates &= regular
        if not candidates:
            return set()
    return candidates


def plan(diff, requirements, mapping, repository='.', context_repository=None,
         context_target_branch=None, *, conservative_fallback=False, candidate_coverage=None,
         candidate_native_minima=None, trusted_native_minima=None):
    """Select only classified impact; leave unknown impact unresolved."""
    result = targeted_plan(diff, requirements, mapping, repository,
                           context_repository, context_target_branch)
    # The native impact planner consumes this target-base classification to
    # avoid inventing a second source-owner policy. Only paths that passed the
    # trusted package fallback below are eligible; catalog-owned and
    # path-specific sources remain in the native planner's normal route.
    result.setdefault('trusted_package_fallback_sources', [])
    approved_additions = {}
    approved_native_minima = None
    # Canonical unresolved reasons retired by an admitted additive minima
    # entry. Empty unless the protected approval and the complete candidate
    # runtime binding both hold, so every unrelated route stays fail-closed.
    admitted_reasons = set()
    if candidate_native_minima is not None:
        if candidate_coverage is None:
            raise ValueError('approved candidate native minima require candidate coverage')
        validator = _coverage_module()
        approved_native_minima = candidate_native_minima
        approved_additions = validator.approved_candidate_minima(
            (validator.load_native_source_minima() if trusted_native_minima is None
             else trusted_native_minima), candidate_native_minima,
            [row['path'] for row in diff['changes'] if isinstance(row.get('path'), str)])
        result['approved_native_minima_additions'] = approved_additions
    coverage_path = ROOT / 'pr-gate-coverage.json'
    if coverage_path.is_file():
        coverage = (_base_catalog_document(diff['target_base_sha'], repository)
                    if trusted_native_minima is not None else json.loads(coverage_path.read_text()))
        if trusted_native_minima is not None and coverage.get('release') != result['release']:
            raise ValueError('candidate advisory cannot load trusted base coverage')
        if coverage.get('release') == result['release']:
            paths = [change[key] for change in diff.get('changes', [])
                     for key in ('path', 'old_path', 'new_path') if key in change]
            if (context_repository == 'mcpdev80/baseharbor' and context_target_branch == 'develop'
                    and candidate_native_minima is None):
                candidate_coverage = _coverage_module().catalog_for_release_label_change(
                    coverage, candidate_coverage, paths)
            statuses = deletion_exemption(diff, coverage)
            # Rule (b) of the exemption contract: a deleted source no longer
            # in the checkout catalog qualifies only when the verified diff's
            # base catalog owns it (the row was removed in the same PR). That
            # read uses the trusted base checkout and the pr-diff-base-verified
            # target_base_sha, never candidate content.
            deleted = {change['path'] for change in diff.get('changes', [])
                       if isinstance(change.get('path'), str)
                       and change.get('status') == 'deleted'}
            pending = deleted - set(statuses)
            if pending:
                target_base = diff.get('target_base_sha')
                trusted_context = (context_repository == 'mcpdev80/baseharbor' and
                                   supported_pr_target_branch(context_target_branch))
                if trusted_context and isinstance(target_base, str) and len(target_base) == 40:
                    base_roots = _catalog_roots(
                        _base_catalog_document(target_base, repository))
                    statuses.update((p, 'deleted') for p in pending
                                    if _covered_by_catalog(p, base_roots))
            changed_statuses = {
                change.get(key): change.get('status')
                for change in diff.get('changes', [])
                if isinstance(change, dict)
                for key in ('path', 'new_path')
                if isinstance(change.get(key), str)
            }
            # The exact Core update sources below are owned by this trusted
            # policy, so the ordinary package fallback cannot absorb them
            # before their two-runtime gate mapping is selected.
            coverage = add_trusted_coreupdate_runtime_sources(
                coverage, changed_statuses)
            coverage = _pr1927_runtime_specific_coverage(
                coverage, candidate_coverage, changed_statuses, requirements)
            # Older trusted validator snapshots retain their existing policy.
            validator = _coverage_module()
            inherited_sources = set()
            if hasattr(validator, 'inherit_native_source_families'):
                family_candidates = [
                    path for path in set(paths) if changed_statuses.get(path) in ('added', 'modified')
                    and validator.trusted_native_family(path)
                ]
                coverage, inherited_sources = validator.inherit_native_source_families(
                    sorted(_candidate_tree_paths(
                        repository, diff.get('head_sha'), family_candidates)), coverage)
            # Start with exact trusted ownership. The package fallback applies
            # only to otherwise-unowned product sources that reached one of
            # the planner's generic catch-alls; it never overrides a catalog
            # row or a path-specific impact rule.
            _, initially_unowned = _coverage_module().resolve_covered_gates(
                paths, coverage, statuses)
            initial_source_unowned = _coverage_module().runtime_unowned(initially_unowned)
            auto_sources = {
                path for path in initial_source_unowned
                if auto_package_source(
                    path, status=changed_statuses.get(path),
                    target_base_sha=diff.get('target_base_sha'),
                    candidate_sha=diff.get('head_sha'),
                    repository=repository) and
                has_generic_planner_route(path, result['reasons'])
            }
            attachment_sources = set()
            if (context_repository == 'mcpdev80/baseharbor' and context_target_branch == 'develop'
                    and CLI_ATTACHMENT_SOURCES <= set(initial_source_unowned)
                    and exact_cli_attachment_patch(diff, changed_statuses, repository)):
                attachment_sources = CLI_ATTACHMENT_SOURCES
                auto_sources.update(attachment_sources)
            result['trusted_package_fallback_sources'] = sorted(auto_sources)
            if any(verified_new_go_package(path, diff.get('target_base_sha'),
                                           diff.get('head_sha'), repository)
                   for path in auto_sources):
                validation_ids = {row['id'] for row in result['required_validation_checks']}
                result['required_validation_checks'].extend(
                    check for check in CONSERVATIVE_CHECKS
                    if check['id'] in {'go-build', 'go-vet'} - validation_ids)

            catalog_paths = [path for path in paths if path not in auto_sources]
            covered, unowned = _coverage_module().resolve_covered_gates(
                catalog_paths, coverage, statuses)
            # Fail-loud: a changed SOURCE component (cmd/ or internal/) with no
            # declared catalog owner must never resolve to an empty/gray matrix
            # that passes the gate. Surface the precise next action and abort
            # here. The catalog owns source code; docs, release pins and other
            # legacy-handled paths stay out of this guard.
            source_unowned = _coverage_module().runtime_unowned(unowned)
            candidate_test_sources = []
            if candidate_coverage is not None:
                # Candidate additions may offer routes only for sources that
                # have no trusted-base owner; they cannot extend or replace
                # surfaces already assigned by the trusted catalog. Ordinary
                # package-discovered tests may opt into a native route when a
                # new exact candidate row maps that changed test in this PR.
                candidate_sources = [path for path in source_unowned
                                     if path in catalog_paths]
                # Preserve the existing additive validation path for every
                # source component. The extra eligibility/tree checks below
                # apply only to newly registered ordinary Go test mappings.
                merged_coverage = candidate_source_additions(
                    coverage, candidate_coverage, source_unowned, requirements,
                    candidate_sources, approved_additions,
                    trusted_native_minima=trusted_native_minima)
                # Card 0428-430: an additive Native-Minima entry may retire the
                # Application-Lifecycle-Unresolved reason of exactly the source
                # the protected approval admitted, but only when the merged
                # catalog actually binds it to a focused runtime and native
                # check. Without the approved minima file nothing is admitted,
                # and every unrelated reason is preserved untouched.
                if approved_native_minima is not None:
                    admitted_reasons = approved_lifecycle_reasons(
                        approved_additions, candidate_coverage, coverage,
                        merged_coverage, changed_statuses,
                        _candidate_tree_paths(repository, diff.get('head_sha'),
                                              sorted(approved_additions)))
                coverage = merged_coverage
                covered, unowned = _coverage_module().resolve_covered_gates(
                    catalog_paths, coverage, statuses)
                source_unowned = _coverage_module().runtime_unowned(unowned)
                trusted_component_paths = inherited_sources | {
                    row['path'] for row in coverage.get('components', [])
                    if isinstance(row, dict) and isinstance(row.get('path'), str)
                }
                candidate_added_paths = {
                    row['path'] for row in candidate_coverage['components']
                    if isinstance(row, dict) and isinstance(row.get('path'), str)
                    and row['path'] not in trusted_component_paths
                }
                ordinary_test_sources = {
                    path for path in unowned
                    if (path in catalog_paths
                        and path.startswith(('cmd/', 'internal/'))
                        and path.endswith('_test.go')
                        and not path.endswith(('_native_test.go',
                                               '_integration_test.go',
                                               '_acceptance_test.go'))
                        and path not in source_unowned
                        and changed_statuses.get(path) in ('added', 'modified'))
                }
                candidate_test_paths = {
                    path for path in candidate_added_paths
                    if path.startswith(('cmd/', 'internal/'))
                    and path.endswith('_test.go')
                    and not path.endswith(('_native_test.go',
                                           '_integration_test.go',
                                           '_acceptance_test.go'))
                }
                unmatched_test_paths = sorted(
                    candidate_test_paths - ordinary_test_sources)
                if unmatched_test_paths:
                    raise ValueError(
                        'invalid additive candidate coverage: source mappings must '
                        'match an added or modified unowned source in this candidate: '
                        + ', '.join(unmatched_test_paths))
                candidate_test_sources = sorted(candidate_test_paths)
                if candidate_test_sources:
                    candidate_present = _candidate_tree_paths(
                        repository, diff.get('head_sha'), candidate_test_sources)
                    missing_candidate_sources = sorted(
                        set(candidate_test_sources) - candidate_present)
                    if missing_candidate_sources:
                        raise ValueError(
                            'invalid additive candidate coverage: mapped test is '
                            'absent from the exact candidate tree: '
                            + ', '.join(missing_candidate_sources))
                    coverage = candidate_source_additions(
                        coverage, candidate_coverage, [], requirements,
                        candidate_test_sources)
                    covered, unowned = _coverage_module().resolve_covered_gates(
                        catalog_paths, coverage, statuses)
                    source_unowned = _coverage_module().runtime_unowned(unowned)
            mapped = set(paths) - set(unowned)
            unified_cli_patch = (
                context_repository == 'mcpdev80/baseharbor'
                and context_target_branch == 'develop'
                and UNIFIED_CLI_REQUIRED_GATES <= set(covered)
                and exact_unified_cli_patch(diff, approved_additions, repository)
            )
            canonical_only_cli_patch = exact_canonical_only_cli_patch(
                diff, approved_additions, repository, covered,
                _coverage_module().resolve_native_checks(catalog_paths, coverage),
                (row['id'] for row in result['required_validation_checks']),
                context_repository, context_target_branch,
            )
            workstation_exclusion_delta = (
                context_repository == 'mcpdev80/baseharbor'
                and context_target_branch == 'develop'
                and {'native/docker/onboarding', 'native/podman/workstation-onboarding'}
                    <= set(_coverage_module().resolve_native_checks(catalog_paths, coverage))
                and trusted_workstation_exclusion_delta(diff, changed_statuses, repository)
            )
            remote_attachment_patch = (
                context_repository == 'mcpdev80/baseharbor'
                and context_target_branch == 'develop'
                and 'integration/static/public-contracts' in covered
                and 'cmd/baha/onboarding_managed_service.go' in auto_sources
                and REMOTE_ATTACHMENT_NATIVE_GATES <= set(_coverage_module().resolve_native_checks(
                    [REMOTE_ATTACHMENT_SOURCE], coverage))
                and exact_admitted_patch(diff, approved_additions, {REMOTE_ATTACHMENT_SOURCE},
                                         {REMOTE_ATTACHMENT_PATCH_DIGEST}, repository)
            )
            # A source whose Application-Lifecycle-Unresolved reason the exact
            # approval retired is resolved by that verified route: it keeps its
            # catalog-selected gates and its package validation, and no longer
            # counts as an unowned source.
            admitted_sources = set()
            for reason in admitted_reasons:
                if reason.startswith(APPLICATION_LIFECYCLE_UNRESOLVED):
                    admitted_sources.add(reason[len(APPLICATION_LIFECYCLE_UNRESOLVED):])
                elif reason.startswith(CLI_RUNTIME_IMPACT_UNRESOLVED):
                    admitted_sources.add(reason[len(CLI_RUNTIME_IMPACT_UNRESOLVED):])
            mapped |= admitted_sources
            package_tests = {p for p in unowned if p.startswith(('cmd/', 'internal/'))
                             and p.endswith('_test.go') and p not in source_unowned}
            # The verified catalog owns runtime routing. The workflow discovers
            # ordinary Go tests by package. Preserve unrelated diff/catalog errors.
            resolved_paths = mapped | package_tests | auto_sources
            legacy_path_reasons = {'unknown impact for ' + path for path in resolved_paths}
            # Candidate-added CLI sources are not cleared by the legacy generic
            # mapped-path rule. They require the exact reason-scoped approval
            # emitted above; existing trusted CLI mappings retain their prior
            # resolution behavior.
            legacy_path_reasons.update(
                CLI_RUNTIME_IMPACT_UNRESOLVED + path
                for path in resolved_paths if path not in approved_additions)
            legacy_path_reasons.update(exact_repository_inspection_reasons(
                mapped, changed_statuses, approved_additions, candidate_test_sources))
            legacy_path_reasons.update(admitted_reasons)
            legacy_path_reasons.update(
                APPLICATION_LIFECYCLE_UNRESOLVED + path for path in inherited_sources)

            for test_path, source_path in APP_SECRET_OPENBAO_TESTS.items():
                if (changed_statuses.get(test_path) == 'modified' and test_path in resolved_paths
                        and OPENBAO_UNRESOLVED + source_path in admitted_reasons):
                    legacy_path_reasons.add(OPENBAO_UNRESOLVED + test_path)
            if attachment_sources:
                legacy_path_reasons.add(
                    'mixed registration/execution source needs independent diff review: '
                    'cmd/baha/mcp_adoption_tools.go')
                result['reasons'].append(
                    'Exact CLI attachment patch uses the existing required Go contract tests.')
            if (context_repository == 'mcpdev80/baseharbor' and context_target_branch == 'develop'
                    and exact_static_demo_fixture_patch(diff, changed_statuses, repository)):
                legacy_path_reasons.add(MIXED_REGISTRATION_UNRESOLVED + 'cmd/baha/mcp.go')
                result['reasons'].append(
                    'The exact static fixture patch keeps the existing test-only and runtime checks.')
            if (context_repository == 'mcpdev80/baseharbor' and context_target_branch == 'develop'
                    and exact_modified_blob_patch(diff, changed_statuses, repository,
                                                  MCP_SDK_ERROR_RESULT_PATCH)):
                legacy_path_reasons.update(MIXED_REGISTRATION_UNRESOLVED + path
                                           for path in MCP_SDK_ERROR_RESULT_PATCH)
                validations = {row['id'] for row in result['required_validation_checks']}
                result['required_validation_checks'].extend(
                    row for row in CLI_PACKAGE_CHECKS + CLI_CHECKS if row['id'] not in validations)
                result['reasons'].append(
                    'The exact MCP SDK error adapter patch retains CLI and both native lifecycle checks.')
            if (context_repository == 'mcpdev80/baseharbor'
                    and supported_pr_target_branch(context_target_branch)
                    and local_stdio_startup_only(diff, changed_statuses, repository)):
                legacy_path_reasons.add(MIXED_REGISTRATION_UNRESOLVED + 'cmd/baha/mcp.go')
                if changed_statuses.get('cmd/baha/mcp_stdio_test.go') == 'modified':
                    legacy_path_reasons.add(MIXED_REGISTRATION_UNRESOLVED + 'cmd/baha/mcp_stdio_test.go')
                validations = {row['id'] for row in result['required_validation_checks']}
                for row in CLI_PACKAGE_CHECKS + CLI_CHECKS:
                    if row['id'] not in validations:
                        result['required_validation_checks'].append(row)
                        validations.add(row['id'])
                result['reasons'].append(
                    'Local stdio startup changes retain MCP and both native coreless lifecycle checks.')
            if unified_cli_patch:
                legacy_path_reasons.update({
                    MIXED_REGISTRATION_UNRESOLVED + 'cmd/baha/mcp_environment_destroy.go',
                    MIXED_REGISTRATION_UNRESOLVED + 'cmd/baha/mcp_environment_destroy_test.go',
                    MIXED_REGISTRATION_UNRESOLVED + 'cmd/baha/mcp_lifecycle_extra.go',
                    CLI_RUNTIME_IMPACT_UNRESOLVED + 'cmd/baha/unified_cli.go',
                })
                result['reasons'].append(
                    'Exact unified CLI patch requires the existing MCP inventory and both native runtimes.')
            if workstation_exclusion_delta:
                legacy_path_reasons.add(MIXED_REGISTRATION_UNRESOLVED + 'cmd/baha/machine_coverage.go')
                checks = {row['id'] for row in result['required_validation_checks']}
                for check in CODE_CHECKS + CLI_CHECKS + CLI_PACKAGE_CHECKS + DOC_CHECKS:
                    if check['id'] not in checks:
                        result['required_validation_checks'].append(check)
                        checks.add(check['id'])
                result['reasons'].append(
                    'Additive deny-only CLI inventory retains both trusted workstation gates and normal validations.')
            if canonical_only_cli_patch:
                legacy_path_reasons.update(
                    reason + path
                    for reason, source_paths in CANONICAL_ONLY_EXACT_REASONS.items()
                    for path in source_paths
                )
                legacy_path_reasons.add('core-754 test source differs from exact reviewed candidate')
                required = {row['id'] for row in result['required_validation_checks']}
                result['required_validation_checks'].extend(
                    check for check in OPENBAO_CHECKS if check['id'] not in required
                )
                result['reasons'].append(
                    'Exact canonical-only CLI delta retains contract, workflow, documentation, and native checks.')
            if remote_attachment_patch:
                legacy_path_reasons.add(CLI_RUNTIME_IMPACT_UNRESOLVED + REMOTE_ATTACHMENT_SOURCE)
                result['reasons'].append(
                    'Exact remote attachment patch requires the public contract and both native onboarding checks.')
            base_target = diff.get('target_base_sha')
            base_coverage = _base_catalog_document(base_target, repository) if isinstance(base_target, str) else {}
            if (context_repository == 'mcpdev80/baseharbor'
                    and supported_pr_target_branch(context_target_branch)
                    and candidate_consent_adapter_only(diff, changed_statuses,
                                                       repository, base_coverage)
                    and CONSENT_ADAPTER_GATE_FLOOR <= set(covered)
                    and CONSENT_ADAPTER_NATIVE_FLOOR <= set(
                        _coverage_module().resolve_native_checks(catalog_paths, coverage))):
                legacy_path_reasons.update(MIXED_REGISTRATION_UNRESOLVED + path
                                           for path in (CONSENT_SCHEMA_SOURCE, CONSENT_TOOL_SOURCE))
                checks = {row['id'] for row in result['required_validation_checks']}
                result['required_validation_checks'].extend(
                    check for check in CODE_CHECKS + CLI_CHECKS + CLI_PACKAGE_CHECKS
                    if check['id'] not in checks)
                result['reasons'].append(
                    'Exact typed candidate-consent adapter retains MCP and both trusted runtime checks; '
                    'independent lifecycle qualification remains mandatory.')
            if (context_repository == 'mcpdev80/baseharbor'
                    and supported_pr_target_branch(context_target_branch)
                    and APP_LIST_CLI_GATES <= set(covered)
                    and app_list_cli_only(diff, changed_statuses, repository)):
                base_gates, unowned = _coverage_module().resolve_covered_gates(
                    [APP_LIST_CLI_SOURCE], base_coverage)
                if not unowned and APP_LIST_CLI_GATES <= set(base_gates):
                    legacy_path_reasons.add(MIXED_REGISTRATION_UNRESOLVED + APP_LIST_CLI_SOURCE)
                    checks = {row['id'] for row in result['required_validation_checks']}
                    result['required_validation_checks'].extend(
                        check for check in CLI_PACKAGE_CHECKS + CLI_CHECKS if check['id'] not in checks)
                    result['reasons'].append(
                        'The app-list CLI body retains both data-capability gates and public contracts.')
            scope_changes = (OPENBAO_APPLICATION_SCOPE_SOURCES | {OPENBAO_APPLICATION_SCOPE_TEST}) & set(changed_statuses)
            if (scope_changes & OPENBAO_APPLICATION_SCOPE_SOURCES
                    and context_repository == 'mcpdev80/baseharbor'
                    and supported_pr_target_branch(context_target_branch)):
                scope_reasons = trusted_openbao_application_scope_reasons(
                    base_coverage, changed_statuses,
                    _candidate_tree_paths(repository, diff.get('head_sha'), scope_changes), covered)
                if scope_reasons:
                    legacy_path_reasons.update(scope_reasons)
                    checks = {row['id'] for row in result['required_validation_checks']}
                    result['required_validation_checks'].extend(
                        check for check in OPENBAO_CHECKS if check['id'] not in checks)
            provider_paths = APPLICATION_PROVIDER_GATES.keys() & changed_statuses.keys()
            if (provider_paths and context_repository == 'mcpdev80/baseharbor'
                    and supported_pr_target_branch(context_target_branch)):
                legacy_path_reasons.update(trusted_application_provider_reasons(
                    base_coverage, changed_statuses,
                    _candidate_tree_paths(repository, diff.get('head_sha'), provider_paths), covered))
            # The advisory replans the candidate against this same target-base
            # policy, so the exact durable UI route is admitted only when the
            # candidate catalog declares it and both protected runtime anchors
            # remain intact. A generic integration suffix never gains authority.
            if (VALKEY_UI_INTEGRATION_TEST in changed_statuses
                    and context_repository == 'mcpdev80/baseharbor'
                    and supported_pr_target_branch(context_target_branch)
                    and VALKEY_UI_INTEGRATION_TEST in _regular_candidate_paths(
                        repository, diff.get('integration_sha'), {VALKEY_UI_INTEGRATION_TEST})
                    and verified_valkey_ui_execution(diff, repository)):
                legacy_path_reasons.update(trusted_valkey_ui_test_reasons(
                    candidate_coverage if candidate_coverage is not None else coverage,
                    changed_statuses, {VALKEY_UI_INTEGRATION_TEST}, covered))
            valkey_test_paths = set(VALKEY_TLS_TEST_COMPANIONS) | set(VALKEY_TLS_TEST_COMPANIONS.values())
            if (valkey_test_paths & changed_statuses.keys()
                    and context_repository == 'mcpdev80/baseharbor'
                    and supported_pr_target_branch(context_target_branch)
                    and verified_valkey_native_execution(diff, repository)):
                legacy_path_reasons.update(trusted_valkey_tls_test_reasons(
                    coverage, changed_statuses,
                    _regular_candidate_paths(repository, diff.get('head_sha'),
                                             valkey_test_paths & changed_statuses.keys()),
                    inherited_sources, covered))
            remaining = [reason for reason in result['unresolved_coverage']
                         if reason not in legacy_path_reasons]
            if remaining != result['unresolved_coverage']:
                result.update(unresolved_coverage=remaining,
                              coverage_status='unresolved' if remaining else 'resolved',
                              broad_required=bool(remaining))
            if any(p.endswith('.go') for p in resolved_paths):
                result['package_validation_required'] = True
            unowned = [p for p in unowned
                       if p not in package_tests and p not in auto_sources
                       and p not in admitted_sources]
            if source_unowned:
                raise ValueError(
                    'invalid trusted PR gate coverage catalog: '
                    + _coverage_module().unresolved_source_error(source_unowned))
            # Fail-loud for a declared source row that still selects a gate by
            # longest-prefix absorption while its declared file is absent from
            # the candidate tree: the row maps a missing/typo'd path into a
            # parent gate. Only forward-registration rows for a source in the
            # same candidate are valid; every other ghost row aborts.
            #
            # The base catalog (target_base_sha) is the authority here, never
            # the working-tree catalog: a row already on develop that names a
            # file absent on that same base is the ghost that must fail loud,
            # while a present source keeps selecting its declared gate.
            # A real base catalog is the only input that makes the presence
            # check meaningful: it lists which declared source rows were
            # forward-registered for a source the candidate does not contain.
            # A fake or unavailable base SHA (test fixtures, offline checks)
            # yields an empty base catalog, and comparing the working-tree
            # catalog against an arbitrary checkout root would falsely report
            # every present source as a ghost. In that case the guard is
            # redundant — an uncataloged/absent row is already caught by the
            # `unresolved` check above — so we defer to it rather than guess.
            if base_coverage.get('components'):
                # A deleted row (removed this PR) is governed by the
                # deletion-exemption logic above, not by presence: it is not
                # selecting a gate, so the candidate-tree check must not report
                # it. Skip deleted paths and only fail a still-live ghost.
                deleted = {c['path'] for c in diff.get('changes', [])
                           if isinstance(c.get('path'), str)
                           and c.get('status') == 'deleted'}
                candidate_paths = [
                    change.get('new_path') or change.get('path')
                    for change in diff.get('changes', [])
                    if isinstance(change, dict) and change.get('status') != 'deleted'
                ]
                candidate_paths = [path for path in candidate_paths
                                   if isinstance(path, str) and path and path not in deleted]
                candidate_present = _candidate_tree_paths(
                    repository, diff.get('head_sha'), candidate_paths)
                candidate_source_missing = sorted(
                    _coverage_module().candidate_source_missing(
                        candidate_paths, base_coverage, candidate_present))
                if candidate_source_missing:
                    raise ValueError(
                        'invalid trusted PR gate coverage catalog: '
                        + _coverage_module().unresolved_source_error(
                            candidate_source_missing))
            coverage_errors = _coverage_module().validate(coverage, requirements)
            if coverage_errors:
                raise ValueError('invalid trusted PR gate coverage catalog: ' + '; '.join(coverage_errors))
            legacy_selected = set(result['selected_gates'])
            required = {gate['id'] for gate in requirements.get('gates', [])
                        if result['release'] in gate.get('required_for', [])}
            missing = sorted(set(covered) - required)
            if missing:
                result = dict(result)
                result['coverage_status'] = 'unresolved'
                result['broad_required'] = True
                result['unresolved_coverage'] = list(result['unresolved_coverage']) + [
                    'declared coverage gates absent from trusted release catalog: ' + ', '.join(missing)]
            else:
                result = dict(result)
                # The catalog is the sole authority for runtime gate selection.
                # Legacy path heuristics below still choose package validations,
                # but must not add lifecycle, journey, or other runtime gates.
                #
                # The operator-auth seam requires both lifecycle gates. They
                # can replace data-capabilities selected solely for that seam.
                # Other changed sources keep their own catalog requirements.
                changed_seam = {p for p in paths
                                if p.split('/')[-1] in _SEAM_SOURCE_BASENAMES
                                and p.startswith('internal/operatorauth/')}
                changed_seam |= ({p for p in result['trusted_package_fallback_sources']
                                  if p in _OPERATORAUTH_SEAM_FILES} & set(paths))
                selected = set(covered)
                seam_lifecycle = {'atomic/docker/lifecycle', 'atomic/podman/lifecycle'}
                if changed_seam and seam_lifecycle <= legacy_selected:
                    independent_gates, _ = _coverage_module().resolve_covered_gates(
                        [path for path in catalog_paths if path not in changed_seam],
                        coverage, statuses)
                    selected -= ADMITTED_DATA_CAPABILITY_GATES - set(independent_gates)
                    selected.update(seam_lifecycle)
                    result['reasons'] = list(result['reasons']) + [
                        'Operator-auth seam requires both lifecycle gates for: '
                        + ', '.join(sorted(changed_seam))]
                result['selected_gates'] = sorted(selected)
                if covered:
                    result['reasons'] = list(result['reasons']) + [
                        'Declared coverage selected gates: ' + ', '.join(covered)]
                if unowned:
                    result['reasons'] = list(result['reasons']) + [
                        'No declared runtime gate owner for: ' + ', '.join(unowned)]
                    # CI policy inputs already carry their own trusted
                    # planner/executor validations. They do not need a
                    # product runtime owner merely because another changed
                    # source selected a runtime gate.
                    ci_routed = {
                        reason.rsplit(': ', 1)[0]
                        for reason in result['reasons']
                        if reason.endswith((': ci-executor', ': ci-planner'))
                    }
                    if attachment_sources or unified_cli_patch or remote_attachment_patch:
                        ci_routed.add('scripts/pr-go-unit-shard.py')
                    if canonical_only_cli_patch:
                        ci_routed.update(CANONICAL_ONLY_CHECKED_NON_RUNTIME_PATHS)
                        ci_routed.update(
                            reason.rsplit(': ', 1)[0] for reason in result['reasons']
                            if reason.endswith(': ci-workflow')
                        )
                    validation_ids = {check['id'] for check in result['required_validation_checks']}
                    doc_check_ids = {check['id'] for check in DOC_CHECKS}
                    qualified_reference_docs = PRODUCT_REFERENCE_DOCS | PRODUCT_GUIDE_DOCS
                    if workstation_exclusion_delta:
                        qualified_reference_docs |= {'docs/de/reference/cli-machine-coverage.md',
                                                     'docs/man/baha.1'}
                    if unified_cli_patch:
                        qualified_reference_docs |= UNIFIED_CLI_REFERENCE_DOCS
                    if remote_attachment_patch:
                        qualified_reference_docs |= {
                            'docs/spec/machine-http-v1.md', 'docs/de/spec/machine-http-v1.md',
                        }
                    docs_with_existing_checks = {
                        path for path in unowned
                        if path in qualified_reference_docs
                        and changed_statuses.get(path) == 'modified'
                        and doc_check_ids <= validation_ids
                    }
                    # Runtime ownership is selected by the trusted catalog.
                    # Existing, independently classified prose is validated by
                    # the complete trusted docs checks, not by an arbitrary
                    # unrelated runtime gate. Keep every selected gate and
                    # every existing unresolved reason intact.
                    if doc_check_ids <= validation_ids:
                        classified_prose = {
                            path for path in unowned
                            if changed_statuses.get(path) == 'modified'
                            and path + ': documentation' in result['reasons']
                        }
                        docs_with_existing_checks.update(
                            verified_existing_prose_docs(diff, classified_prose, repository))
                        docs_with_existing_checks.update(
                            path for path in unowned
                            if path + ': published-release-documentation' in result['reasons'])
                    if canonical_only_cli_patch:
                        docs_with_existing_checks.update(
                            path for path in unowned
                            if canonical_only_cli_resolves_document(path, changed_statuses.get(path))
                        )
                    if (RUNTIME_RESOURCE_OPENAPI in unowned
                            and changed_statuses.get(RUNTIME_RESOURCE_OPENAPI) == 'modified'
                            and 'source-contracts' in validation_ids
                            and 'integration/static/public-contracts' in result['selected_gates']):
                        docs_with_existing_checks.add(RUNTIME_RESOURCE_OPENAPI)
                    go_dependency_checks = {check['id'] for check in CODE_CHECKS + CLI_CHECKS}
                    dependencies_with_existing_checks = {
                        path for path in unowned
                        if (go_dependency_checks <= validation_ids
                            and changed_statuses.get(path) == 'modified'
                            and path + ': go-module-dependency' in result['reasons'])
                    }
                    runtime_unowned = [path for path in unowned
                                       if path not in ci_routed
                                       and path not in docs_with_existing_checks
                                       and path not in dependencies_with_existing_checks]
                    if legacy_selected and runtime_unowned:
                        result['coverage_status'] = 'unresolved'
                        result['broad_required'] = True
                        result['unresolved_coverage'] = list(result['unresolved_coverage']) + [
                            'legacy runtime impact has no declared gate coverage: ' +
                            ', '.join(runtime_unowned)]
    result = narrow_reviewed_sudo_tty_plan(diff, result, repository)
    # Unclassified impact must be resolved; never silently turn it into
    # repository-wide tests. The precise mapping belongs in the same PR.
    return deduplicate_cli_package_validations(result)


def ci_only_migration(diff, result):
    """Keep the actual CI and documentation checks in an approved policy migration."""
    paths = {row[key] for row in diff["changes"] for key in ("path", "old_path", "new_path")
             if key in row}
    administrative = {".github/actionlint.yaml", "AGENTS.md"}
    scopes = (".github/workflows/", "scripts/", "docs/")
    if (not paths or not all((path in administrative or path.startswith(scopes))
                             and not path.endswith((".go", ".sum", ".mod")) for path in paths)
            or result["coverage_status"] != "resolved"):
        raise ValueError("approved CI migration must be a resolved workflow, script or documentation change")
    checks = [row for row in result["required_validation_checks"]
              if row["id"] not in {"go-unit-tests", "go-vet", "go-build"}]
    if not checks or not {"ci-policy", "pr-planner-tests"} <= {row["id"] for row in checks}:
        raise ValueError("approved CI migration is missing its required policy regressions")
    return dict(result, selected_gates=[], required_validation_checks=checks,
                ci_policy_migration=True, reasons=result["reasons"] + [
                    "The repository approved this exact CI-only revision. "
                    "Workflow and routing regressions cover its change scope."
                ])


def immutable_native_minima(commit, repository='.'):
    if not isinstance(commit, str) or not re.fullmatch(r'[0-9a-f]{40}', commit):
        raise ValueError('invalid native minima commit')
    content = subprocess.check_output(
        ['git', '-C', str(repository), 'show', commit + ':scripts/pr-native-source-minima.json'])
    with tempfile.TemporaryDirectory(prefix='native-minima-snapshot-') as tmp:
        snapshot = Path(tmp) / 'minima.json'
        snapshot.write_bytes(content)
        return _coverage_module().load_native_source_minima(snapshot)


def advisory_native_minima(plan_path, diff, candidate_coverage, repository='.'):
    """Replay only the exact additions already admitted by the trusted PR plan."""
    plan = json.loads(Path(plan_path).read_text())
    identities = {'target_base_sha': 'BASE_SHA', 'head_sha': 'HEAD_SHA',
                  'integration_sha': 'INTEGRATION_SHA'}
    if plan.get('schema') != 'baseharbor.pr-gate-plan/v1' or plan.get('coverage_status') != 'resolved':
        raise ValueError('candidate advisory requires a resolved trusted PR plan')
    for key, env in identities.items():
        sha = diff.get(key)
        if (not isinstance(sha, str) or not re.fullmatch(r'[0-9a-f]{40}', sha)
                or plan.get(key) != sha or os.environ.get(env) != sha):
            raise ValueError('candidate advisory trusted identity mismatch: ' + key)
    path = 'scripts/pr-native-source-minima.json'
    delta = subprocess.run(['git', '-C', str(repository), 'diff', '--quiet',
                            diff['target_base_sha'], diff['integration_sha'], '--', path],
                           check=False, capture_output=True).returncode
    if delta not in (0, 1):
        raise ValueError('cannot determine exact native minima change')
    approved = plan.get('approved_native_minima_additions')
    if delta == 0:
        if approved:
            raise ValueError('trusted native minima approval does not match the candidate diff')
        return None, None
    if not isinstance(approved, dict) or not approved or candidate_coverage is None:
        raise ValueError('candidate advisory lacks exact trusted native minima approval')
    if subprocess.check_output(['git', '-C', str(repository), 'rev-parse', 'HEAD'],
                               text=True).strip() != diff['integration_sha']:
        raise ValueError('candidate advisory checkout is not the verified integration tree')
    validator = _coverage_module()
    trusted = immutable_native_minima(diff['target_base_sha'], repository)
    candidate = immutable_native_minima(diff['integration_sha'], repository)
    changes = [row['path'] for row in diff['changes'] if isinstance(row.get('path'), str)]
    if validator.approved_candidate_minima(trusted, candidate, changes) != approved:
        raise ValueError('candidate native minima differ from trusted PR plan approval')
    return trusted, candidate


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--diff', type=Path, required=True, help='JSON output from scripts/pr-diff-base.py')
    parser.add_argument('--requirements', type=Path, default=ROOT / 'release-requirements.json')
    parser.add_argument('--mapping', type=Path, default=ROOT / 'pr-gate-map-v1.json')
    parser.add_argument('--candidate-coverage', type=Path, help='Verified integration candidate catalog additions')
    parser.add_argument('--approved-ci-migration', action='store_true')
    parser.add_argument('--approved-candidate-native-minima', type=Path,
                        help='candidate snapshot admitted by protected exact-PR approval')
    args = parser.parse_args()
    diff = json.loads(args.diff.read_text())
    requirements = json.loads(args.requirements.read_text())
    mapping = json.loads(args.mapping.read_text())
    candidate = json.loads(args.candidate_coverage.read_text()) if args.candidate_coverage else None
    # Authenticated evaluation context comes from the runner, never from the
    # candidate PR. On GitHub Actions the runner sets GITHUB_REPOSITORY
    # (owner/name) and GITHUB_BASE_REF (target branch) in the pull_request
    # context; these cannot be altered by the PR author. A blank or unsupported
    # value means the authenticated context is unknown and must fail closed.
    context_repository = os.environ.get('GITHUB_REPOSITORY', '').strip()
    context_target_branch = os.environ.get('GITHUB_BASE_REF', '').strip()
    if (context_repository != 'mcpdev80/baseharbor' or
            not supported_pr_target_branch(context_target_branch)):
        raise SystemExit(
            'refusing to qualify without authenticated runner context: '
            'GITHUB_REPOSITORY=%r GITHUB_BASE_REF=%r'
            % (context_repository, context_target_branch))
    trusted_minima = None
    native_minima = (_coverage_module().load_native_source_minima(
        args.approved_candidate_native_minima) if args.approved_candidate_native_minima else None)
    if native_minima is not None:
        trusted_minima = immutable_native_minima(diff['target_base_sha'])
        if native_minima != immutable_native_minima(diff['integration_sha']):
            raise ValueError('approved input does not match immutable integration native minima')
    if os.environ.get('BASEHARBOR_ADVISORY_TRUSTED_PLAN'):
        if native_minima is not None:
            raise ValueError('candidate advisory cannot supply an independent minima override')
        trusted_minima, native_minima = advisory_native_minima(
            os.environ['BASEHARBOR_ADVISORY_TRUSTED_PLAN'], diff, candidate)
    result = plan(diff, requirements, mapping,
                  context_repository=context_repository,
                  context_target_branch=context_target_branch, conservative_fallback=True,
                  candidate_coverage=candidate,
                  candidate_native_minima=native_minima,
                  trusted_native_minima=trusted_minima)
    if args.approved_ci_migration:
        result = ci_only_migration(diff, result)
    print(json.dumps(result, indent=2, sort_keys=True))


if __name__ == '__main__':
    main()
