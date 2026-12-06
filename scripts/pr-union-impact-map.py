#!/usr/bin/env python3
"""Machine-readable impact map for the exact PR #1894 diff (card 0428-356).

Review finding 0428-356 (independent review of merged PR #1894 at head
93c7d1562563...) requires a complete, reviewable mapping of all 52 changed
paths to behavior, directly affected test IDs, real required checks/contexts,
the trusted requirement source, the trigger and the rationale. Owner-managed
paths (.github/**, trusted planners/validators, catalogs and final verifiers)
are analysed without ownership takeover.

Trust model
-----------
The map is pinned to the exact merged diff: base 6944e8761af6..., head
93c7d1562563..., merge 5d7386ffed45..., integration 0bb1b1daa089...
(The full SHAs are the constants below.) Per-path routing was replayed with
the very inputs hosted run 46307028736 used: the integrated head planner with
the effective-base requirements/mapping, the integration candidate catalog,
authenticated context mcpdev80/baseharbor/develop and conservative fallback.
That run applied the approved CI-only migration transform
(ci_policy_migration=true): the go-* broad checks were removed and
selected_gates were zeroed, so the runtime/integration matrix jobs were
legitimately skipped; the map records both the pre-migration gate selection
and the run-level migration fact instead of claiming a broad matrix.

Usage
-----
    python3 scripts/pr-union-impact-map.py            # self-check + summary
    python3 scripts/pr-union-impact-map.py --emit     # print the JSON map
    python3 scripts/pr-union-impact-map.py --diff-file FILE
        # compare the path set against a newline-separated PR file list
    python3 scripts/pr-union-impact-map.py --verify-git BASE HEAD
        # recompute `git diff --name-only BASE HEAD` and compare
    python3 scripts/pr-union-impact-map.py --verify-head-tests
        # re-derive the changed test files' method IDs from the pinned head
        # via git and compare them with the embedded list (requires the
        # head object in the local repository)

The check exits non-zero on any invariant violation; it never silently
passes. This script is analysis evidence for card 0428-356 and does not
alter any selection or gate behavior.
"""
from __future__ import annotations

import argparse
import ast
import json
from pathlib import Path
import subprocess
import sys

SCHEMA = "baseharbor.pr-union-impact-map/v1"
REPOSITORY = "mcpdev80/baseharbor"
PULL_REQUEST = 1894
BASE_SHA = "6944e8761af6f07b801f55e39bb9a5409226c10b"
HEAD_SHA = "93c7d15625639fbdc7e52d056b4efb4cbad2368c"
MERGE_SHA = "5d7386ffed4531afe264a4195271cd19f9c5cb73"
INTEGRATION_SHA = "0bb1b1daa089ce914aecab53e012d17f15135196"
HOSTED_RUN_ID = 46307028736
HOSTED_RUN_URL = "https://github.com/mcpdev80/baseharbor/actions/runs/46307028736"

BEHAVIOR_GROUPS = json.loads(r"""
{
  "owner-workflow-surfaces": "Owner-managed GitHub workflow and lint surfaces; analysis only, no ownership taken over.",
  "ci-governance-documents": "CI governance documentation read by contributors and CI policy; analysis only where Owner-managed.",
  "ci-receipt-documents": "Minimal-CI receipt policy documentation (EN/DE); documentation qualifications only.",
  "release-qualification-documents": "Release and pre-release qualification documentation (EN/DE) and the internal documentation audit contract.",
  "trusted-gate-planning": "Trusted gate planning, validation, catalog and final-verifier scripts owned by the repository Owner.",
  "candidate-gate-execution": "Same-PR candidate gate advisory, manifest, dispatch and Go draft packaging chain.",
  "pre-release-qualification": "Pre-release qualification planning, runtime impact, reuse and test-scope machinery.",
  "release-operations": "Release operation scripts for hotfix publication and the historical HA acceptance run.",
  "ci-regression-suites": "Changed regression suites; the suite itself is the directly affected test, executed by its routed CI check."
}
""")

RUN_LEVEL = {
    "event": "pull_request",
    "controller": "integration tree 0bb1b1daa089... (approved CI-only migration)",
    "ci_policy_migration": True,
    "planner_inputs": {
        "planner_validator_coverage": "integrated head tree (0bb1b1daa089...)",
        "requirements_mapping": "effective base (6944e8761af6...)",
        "candidate_catalog": "integration tree (0bb1b1daa089...)",
        "authenticated_context": "mcpdev80/baseharbor + develop",
        "conservative_fallback": True,
    },
    "migration_effect": "go-unit-tests/go-vet/go-build removed and selected_gates "
                        "zeroed by ci_only_migration; runtime/integration matrix "
                        "jobs legitimately skipped for this run",
    "hosted_run_jobs_successful": [
        "Workflow policy", "PR · Trusted Plan", "PR · Source format",
        "PR · Candidate-added checks", "PR · Native gate plan", "PR · Focused Python",
        "PR · Validation · documentation-audit", "PR · Validation · ci-actionlint",
        "PR · Validation · mkdocs-en-strict", "PR · Validation · pr-planner-tests",
        "PR · Validation · ci-policy", "PR · Validation · mkdocs-de-strict",
        "PR · Validation · ci-executor-tests",
        "PR · Validation · receipt-execution-tests",
        "PR · Validation · pages-candidate-build", "PR · Candidate workflow results",
        "Candidate gate · candidate_same_pr_gate_contract", "PR Selected Checks",
    ],
}

REQUIRED_CHECK_IDS = {
    "ci-actionlint", "ci-executor-tests", "ci-policy", "documentation-audit",
    "mkdocs-de-strict", "mkdocs-en-strict", "pages-candidate-build",
    "pr-planner-tests", "receipt-execution-tests",
}

REQUIRED_GATE_IDS = {
    "atomic/docker/connectivity", "atomic/docker/failure", "atomic/docker/full-destroy",
    "atomic/docker/guided", "atomic/docker/lifecycle", "atomic/docker/policy",
    "atomic/docker/reconciliation", "atomic/podman/connectivity",
    "atomic/podman/failure", "atomic/podman/full-destroy", "atomic/podman/guided",
    "atomic/podman/lifecycle", "atomic/podman/policy", "atomic/podman/reconciliation",
    "integration/docker/coreless-lifecycle", "integration/podman/coreless-lifecycle",
}

OWNER_MANAGED_NOTE = (
    "Owner-managed path: analysed for behavior, tests, checks, authority, trigger "
    "and rationale only; this map takes no ownership and edits nothing here.")

PATHS = json.loads(r"""
[
  {
    "path": ".github/actionlint.yaml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "validation:ci-actionlint"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "the actionlint configuration directly governs the ci-actionlint validation run over every workflow YAML; Owner-managed lint surface, analysed without ownership takeover"
  },
  {
    "path": ".github/workflows/artifact-gc.yml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_artifact_gc.py",
      "validation:ci-actionlint",
      "validation:ci-policy"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "the artifact GC workflow is covered by its dedicated regression suite executed inside ci-executor-tests"
  },
  {
    "path": ".github/workflows/ci.yml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_pr_registration_ci.py",
      "scripts/test_pr_diff_base.py",
      "scripts/test_pr_gate_plan.py",
      "scripts/test_pr_required_final.py",
      "scripts/test_pr_gate_coverage.py",
      "validation:ci-actionlint",
      "validation:ci-policy"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "the central PR pipeline wires planner, validation matrix, candidate gate jobs and the focused Python discovery; CI machinery changes exercise the existing routing-contract suites selected by PR · Focused Python plus the registration regression"
  },
  {
    "path": ".github/workflows/pre-release-runtime-suite.yml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_pr_runtime_workflow_shape.py",
      "scripts/test_ci_check_routes.py",
      "scripts/test_pre_release_check_plan.py",
      "scripts/test_pre_release_integration.py",
      "scripts/test_pre_release_runtime_reuse.py",
      "validation:ci-actionlint",
      "validation:ci-policy"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [
      "atomic/docker/connectivity",
      "atomic/docker/failure",
      "atomic/docker/full-destroy",
      "atomic/docker/guided",
      "atomic/docker/lifecycle",
      "atomic/docker/policy",
      "atomic/docker/reconciliation",
      "atomic/podman/connectivity",
      "atomic/podman/failure",
      "atomic/podman/full-destroy",
      "atomic/podman/guided",
      "atomic/podman/lifecycle",
      "atomic/podman/policy",
      "atomic/podman/reconciliation"
    ],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests",
      "runtime/integration gate execution via the reusable workflow surfaces (release-window qualification; zeroed for this run by the approved CI-only migration)"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "the reusable runtime suite workflow schedules the native gate job; its shape and routing are covered by the dedicated workflow-shape and pre-release regressions"
  },
  {
    "path": ".github/workflows/pre-release.yml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_ci_check_routes.py",
      "scripts/test_develop_targeted_workflow.py",
      "scripts/test_ecosystem_release_pins.py",
      "scripts/test_frozen_candidate_promotion.py",
      "validation:ci-actionlint",
      "validation:ci-policy"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [
      "integration/docker/coreless-lifecycle",
      "integration/podman/coreless-lifecycle"
    ],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests",
      "runtime/integration gate execution via the reusable workflow surfaces (release-window qualification; zeroed for this run by the approved CI-only migration)"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "the release/pre-release workflow consumes the trusted pins, the qualification plan and the frozen-candidate promotion contracts; the named suites reference and validate this workflow surface"
  },
  {
    "path": ".github/workflows/release.yml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_ci_check_routes.py",
      "scripts/test_develop_targeted_workflow.py",
      "scripts/test_ecosystem_release_pins.py",
      "scripts/test_frozen_candidate_promotion.py",
      "validation:ci-actionlint",
      "validation:ci-policy"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "the release/pre-release workflow consumes the trusted pins, the qualification plan and the frozen-candidate promotion contracts; the named suites reference and validate this workflow surface"
  },
  {
    "path": ".github/workflows/runtime-image.yml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "validation:ci-actionlint",
      "validation:ci-policy"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "no dedicated regression suite references this workflow; the blocking qualification at the exact head is the actionlint YAML validation and the fixed workflow-surface policy"
  },
  {
    "path": ".github/workflows/targeted-demo-acceptance.yml",
    "status": "modified",
    "behavior": "owner-workflow-surfaces",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_develop_targeted_workflow.py",
      "scripts/test_targeted_gate_ref.py",
      "validation:ci-actionlint",
      "validation:ci-policy"
    ],
    "required_checks": [
      "ci-actionlint",
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-actionlint",
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": ".github/workflows/ci.yml job wiring, scripts/ci-workflow-policy.sh (fixed workflow allowlist and gate-catalog consistency) and scripts/release-requirements.json (validation catalog)",
    "trigger": "pull_request event on the protected target branch: the Workflow policy job enforces the fixed workflow allowlist, ci-actionlint validates the YAML against the actionlint configuration, and the trusted planner routes the changed workflow path to the CI policy regressions",
    "rationale": "the targeted Demo acceptance workflow resolves its gate reference through the trusted targeted-gate ref contract covered by the named suites"
  },
  {
    "path": "AGENTS.md",
    "status": "modified",
    "behavior": "ci-governance-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the governance document defines the CI process contributors and the CI policy checks enforce; its documentation consistency is qualified by the documentation audits, and the trusted planner additionally routes it to the CI policy regressions"
  },
  {
    "path": "docs/DEVELOPMENT_GUIDELINES.md",
    "status": "modified",
    "behavior": "ci-governance-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "documentation-audit",
      "mkdocs-de-strict",
      "mkdocs-en-strict",
      "pages-candidate-build"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · documentation-audit",
      "PR · Validation · mkdocs-de-strict",
      "PR · Validation · mkdocs-en-strict",
      "PR · Validation · pages-candidate-build"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the governance document defines the CI process contributors and the CI policy checks enforce; its documentation consistency is qualified by the documentation audits, and the trusted planner additionally routes it to the CI policy regressions"
  },
  {
    "path": "docs/de/DEVELOPMENT_GUIDELINES.md",
    "status": "modified",
    "behavior": "ci-governance-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "documentation-audit",
      "mkdocs-de-strict",
      "mkdocs-en-strict",
      "pages-candidate-build"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · documentation-audit",
      "PR · Validation · mkdocs-de-strict",
      "PR · Validation · mkdocs-en-strict",
      "PR · Validation · pages-candidate-build"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the governance document defines the CI process contributors and the CI policy checks enforce; its documentation consistency is qualified by the documentation audits, and the trusted planner additionally routes it to the CI policy regressions"
  },
  {
    "path": "docs/de/development/minimal-ci-receipts.md",
    "status": "modified",
    "behavior": "ci-receipt-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "documentation-audit",
      "mkdocs-de-strict",
      "mkdocs-en-strict",
      "pages-candidate-build"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · documentation-audit",
      "PR · Validation · mkdocs-de-strict",
      "PR · Validation · mkdocs-en-strict",
      "PR · Validation · pages-candidate-build"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the minimal-CI receipt policy is published documentation in both languages; strict mkdocs builds and the documentation audit are the blocking qualifications for its EN/DE consistency"
  },
  {
    "path": "docs/de/reference/releases.md",
    "status": "modified",
    "behavior": "release-qualification-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "documentation-audit",
      "mkdocs-de-strict",
      "mkdocs-en-strict",
      "pages-candidate-build"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · documentation-audit",
      "PR · Validation · mkdocs-de-strict",
      "PR · Validation · mkdocs-en-strict",
      "PR · Validation · pages-candidate-build"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "release and pre-release qualification documentation plus the internal documentation audit contract are published surfaces; strict mkdocs builds and the documentation audit are the blocking qualifications"
  },
  {
    "path": "docs/development/minimal-ci-receipts.md",
    "status": "modified",
    "behavior": "ci-receipt-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "documentation-audit",
      "mkdocs-de-strict",
      "mkdocs-en-strict",
      "pages-candidate-build"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · documentation-audit",
      "PR · Validation · mkdocs-de-strict",
      "PR · Validation · mkdocs-en-strict",
      "PR · Validation · pages-candidate-build"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the minimal-CI receipt policy is published documentation in both languages; strict mkdocs builds and the documentation audit are the blocking qualifications for its EN/DE consistency"
  },
  {
    "path": "docs/internal/pre-release-documentation-audit.md",
    "status": "modified",
    "behavior": "release-qualification-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "documentation-audit",
      "mkdocs-de-strict",
      "mkdocs-en-strict",
      "pages-candidate-build"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · documentation-audit",
      "PR · Validation · mkdocs-de-strict",
      "PR · Validation · mkdocs-en-strict",
      "PR · Validation · pages-candidate-build"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "release and pre-release qualification documentation plus the internal documentation audit contract are published surfaces; strict mkdocs builds and the documentation audit are the blocking qualifications"
  },
  {
    "path": "docs/reference/releases.md",
    "status": "modified",
    "behavior": "release-qualification-documents",
    "owner_owned": false,
    "affected_tests": [
      "validation:documentation-audit",
      "validation:mkdocs-en-strict",
      "validation:mkdocs-de-strict",
      "validation:pages-candidate-build"
    ],
    "required_checks": [
      "documentation-audit",
      "mkdocs-de-strict",
      "mkdocs-en-strict",
      "pages-candidate-build"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · documentation-audit",
      "PR · Validation · mkdocs-de-strict",
      "PR · Validation · mkdocs-en-strict",
      "PR · Validation · pages-candidate-build"
    ],
    "authority": "scripts/documentation-audit.sh and the mkdocs strict builds wired by scripts/pr-gate-plan.py DOC_CHECKS; executed by the PR · Validation documentation matrix jobs",
    "trigger": "trusted planner classifies the changed documentation path at the exact head and emits the documentation checks; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "release and pre-release qualification documentation plus the internal documentation audit contract are published surfaces; strict mkdocs builds and the documentation audit are the blocking qualifications"
  },
  {
    "path": "scripts/ci-workflow-policy.sh",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "validation:ci-policy",
      "validation:ci-executor-tests",
      "validation:pr-planner-tests",
      "validation:receipt-execution-tests"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the ci-policy validation executes this script itself; the changed policy logic is therefore directly exercised by its own blocking PR · Validation · ci-policy job plus the CI regression suites"
  },
  {
    "path": "scripts/pr-candidate-advisory.py",
    "status": "modified",
    "behavior": "candidate-gate-execution",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_candidate_advisory.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the same-PR candidate gate chain is executed by the Candidate gate job and the CI regression suites; the typed manifest and dispatch contracts are covered by the CandidateGateTests regression suite"
  },
  {
    "path": "scripts/pr-candidate-gate-checks.json",
    "status": "added",
    "behavior": "candidate-gate-execution",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_candidate_advisory.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the same-PR candidate gate chain is executed by the Candidate gate job and the CI regression suites; the typed manifest and dispatch contracts are covered by the CandidateGateTests regression suite"
  },
  {
    "path": "scripts/pr-candidate-gate-dispatch.py",
    "status": "added",
    "behavior": "candidate-gate-execution",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_candidate_advisory.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the same-PR candidate gate chain is executed by the Candidate gate job and the CI regression suites; the typed manifest and dispatch contracts are covered by the CandidateGateTests regression suite"
  },
  {
    "path": "scripts/pr-draft-go-packages.py",
    "status": "modified",
    "behavior": "candidate-gate-execution",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_draft_go_packages.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the same-PR candidate gate chain is executed by the Candidate gate job and the CI regression suites; the typed manifest and dispatch contracts are covered by the CandidateGateTests regression suite"
  },
  {
    "path": "scripts/pr-gate-map-v1.json",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_ci_v0427_gate_catalog.py",
      "scripts/test_pr_registration_ci.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "Owner-managed trusted planning/validation/catalog machinery: the dedicated regression suite and the routed CI policy regressions qualify the changed behavior; analysed without ownership takeover in this map"
  },
  {
    "path": "scripts/pr-gate-plan.py",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_pr_gate_plan.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "Owner-managed trusted planning/validation/catalog machinery: the dedicated regression suite and the routed CI policy regressions qualify the changed behavior; analysed without ownership takeover in this map"
  },
  {
    "path": "scripts/pr-native-gate-plan.py",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_pr_native_gate_plan.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "Owner-managed trusted planning/validation/catalog machinery: the dedicated regression suite and the routed CI policy regressions qualify the changed behavior; analysed without ownership takeover in this map"
  },
  {
    "path": "scripts/pr-required-final.py",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_pr_required_final.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "Owner-managed trusted planning/validation/catalog machinery: the dedicated regression suite and the routed CI policy regressions qualify the changed behavior; analysed without ownership takeover in this map"
  },
  {
    "path": "scripts/pr-stage-boundary.py",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_stage_boundary.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the dedicated regression suite for this script and the routed CI policy regressions qualify the changed behavior at the exact head"
  },
  {
    "path": "scripts/pr-unit-database.sh",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_pr_unit_database_route.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "Owner-managed trusted planning/validation/catalog machinery: the dedicated regression suite and the routed CI policy regressions qualify the changed behavior; analysed without ownership takeover in this map"
  },
  {
    "path": "scripts/pre-release-check-plan.py",
    "status": "modified",
    "behavior": "pre-release-qualification",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_check_plan.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "pre-release qualification machinery: the dedicated suites and the routed CI regressions qualify the changed planning, reuse, impact and reporting behavior"
  },
  {
    "path": "scripts/pre-release-demo-reporting.sh",
    "status": "added",
    "behavior": "pre-release-qualification",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_check_plan.py",
      "scripts/test_ecosystem_release_pins.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "pre-release qualification machinery: the dedicated suites and the routed CI regressions qualify the changed planning, reuse, impact and reporting behavior"
  },
  {
    "path": "scripts/pre-release-integration.py",
    "status": "modified",
    "behavior": "pre-release-qualification",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_integration.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [
      "integration/docker/coreless-lifecycle",
      "integration/podman/coreless-lifecycle"
    ],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests",
      "runtime/integration gate execution via the reusable workflow surfaces (release-window qualification; zeroed for this run by the approved CI-only migration)"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "pre-release qualification machinery: the dedicated suites and the routed CI regressions qualify the changed planning, reuse, impact and reporting behavior"
  },
  {
    "path": "scripts/pre-release-runtime-impact.json",
    "status": "modified",
    "behavior": "pre-release-qualification",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_check_plan.py",
      "scripts/test_pre_release_runtime_reuse.py",
      "scripts/test_pre_release_test_scope.py",
      "scripts/test_pr_gate_coverage.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "pre-release qualification machinery: the dedicated suites and the routed CI regressions qualify the changed planning, reuse, impact and reporting behavior"
  },
  {
    "path": "scripts/pre-release-runtime-reuse.py",
    "status": "modified",
    "behavior": "pre-release-qualification",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_runtime_reuse.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "pre-release qualification machinery: the dedicated suites and the routed CI regressions qualify the changed planning, reuse, impact and reporting behavior"
  },
  {
    "path": "scripts/pre-release-test-scope.py",
    "status": "added",
    "behavior": "pre-release-qualification",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_test_scope.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "pre-release qualification machinery: the dedicated suites and the routed CI regressions qualify the changed planning, reuse, impact and reporting behavior"
  },
  {
    "path": "scripts/publish-four-part-hotfix.sh",
    "status": "modified",
    "behavior": "release-operations",
    "owner_owned": false,
    "affected_tests": [
      "validation:ci-policy",
      "validation:ci-executor-tests",
      "validation:pr-planner-tests",
      "validation:receipt-execution-tests"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "no dedicated regression suite exists for the hotfix publication script; the .github/workflows/pre-release.yml surface consumes it and the blocking qualification at the exact head is the routed CI policy and regression set"
  },
  {
    "path": "scripts/release-requirements.json",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_ci_v0427_gate_catalog.py",
      "scripts/test_pr_check_runner.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "Owner-managed trusted planning/validation/catalog machinery: the dedicated regression suite and the routed CI policy regressions qualify the changed behavior; analysed without ownership takeover in this map"
  },
  {
    "path": "scripts/test_ci_check_routes.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_migration_controller_is_an_immutable_commit",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_stacked_lane_prs_trigger_the_full_pr_check_graph",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_named_cli_and_worker_stack_bases_trigger_and_select_pr_checks",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_release_corrections_and_promotion_have_separate_routes",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_publication_queues_only_the_shared_write_job",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_verified_oras_precedes_runtime_bootstrap_tests",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_docker_dispatch_uses_selected_ref_and_receipt_check_only_runs_after_tests",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_candidate_checks_are_required_and_keep_the_trusted_base_plan",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_versionless_release_qualification_job_names",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_every_declared_check_has_registry_and_workflow_executor",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_planner_validation_executes_runtime_reuse_regressions",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_planner_validation_route_includes_planner_and_coverage_suites",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_named_go_profiles_match_real_test_functions",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_selective_identity_source_routes_to_exact_pr_runtime_test",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_pr_selected_gates_have_native_or_contract_jobs",
      "scripts/test_ci_check_routes.py::CheckRoutingTests.test_complete_release_catalog_has_executor_and_consumer_classification"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_ci_v0427_gate_catalog.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_ci_v0427_gate_catalog.py::V0427GateCatalogTests.test_v0427_is_registered_as_candidate_release",
      "scripts/test_ci_v0427_gate_catalog.py::V0427GateCatalogTests.test_v0427_requires_every_active_scope_gate",
      "scripts/test_ci_v0427_gate_catalog.py::V0427GateCatalogTests.test_full_v0427_catalog_selects_without_gap",
      "scripts/test_ci_v0427_gate_catalog.py::V0427GateCatalogTests.test_v0427_targeted_selection_is_exact",
      "scripts/test_ci_v0427_gate_catalog.py::V0427GateCatalogTests.test_v0427_release_catalog_feeds_pr_gate_planner_catalog",
      "scripts/test_ci_v0427_gate_catalog.py::V0427PrGateDedupRegression.test_reviewed_cli_candidate_resolves_under_v0427",
      "scripts/test_ci_v0427_gate_catalog.py::V0427PrGateDedupRegression.test_unknown_path_selects_conservative_fallback_under_v0427"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_ecosystem_release_pins.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_ecosystem_release_pins.py::EcosystemPinsTests.test_one_candidate_binds_all_consumers_and_reuses_the_complete_browser_origin",
      "scripts/test_ecosystem_release_pins.py::EcosystemPinsTests.test_v0425_requires_matching_consumer_release_and_exact_core",
      "scripts/test_ecosystem_release_pins.py::EcosystemPinsTests.test_mixed_core_demo_console_or_release_cannot_generate_source_pins",
      "scripts/test_ecosystem_release_pins.py::EcosystemPinsTests.test_v0426_complete_immutable_consumer_graph",
      "scripts/test_ecosystem_release_pins.py::EcosystemPinsTests.test_v0426_rejects_mutable_missing_mismatched_and_cyclic_consumer_pins",
      "scripts/test_ecosystem_release_pins.py::EcosystemPinsTests.test_historical_release_output_is_unchanged",
      "scripts/test_ecosystem_release_pins.py::ReleaseWorkflowPinsTests.test_final_check_waits_for_every_required_test_job",
      "scripts/test_ecosystem_release_pins.py::ReleaseWorkflowPinsTests.test_current_scheduler_results_fail_on_missing_failed_or_skipped_required_job",
      "scripts/test_ecosystem_release_pins.py::ReleaseWorkflowPinsTests.test_standalone_greenfield_workflow_has_eight_real_cli_cells",
      "scripts/test_ecosystem_release_pins.py::ReleaseWorkflowPinsTests.test_greenfield_apply_requests_typed_plan_and_binds_consent",
      "scripts/test_ecosystem_release_pins.py::ReleaseWorkflowPinsTests.test_release_does_not_make_standalone_greenfield_a_required_job",
      "scripts/test_ecosystem_release_pins.py::ReleaseWorkflowPinsTests.test_release_reuses_only_exact_qualified_artifacts"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pr_candidate_advisory.py",
    "status": "added",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_candidate_advisory.py::CandidateGateTests.test_bootstrap_and_later_source_change_select_the_gate",
      "scripts/test_pr_candidate_advisory.py::CandidateGateTests.test_cannot_remove_trusted_requirement_or_skip_new_gate",
      "scripts/test_pr_candidate_advisory.py::CandidateGateTests.test_duplicate_or_shell_expression_is_rejected",
      "scripts/test_pr_candidate_advisory.py::CandidateGateTests.test_go_success_requires_the_exact_pass_event",
      "scripts/test_pr_candidate_advisory.py::CandidateGateTests.test_python_executor_requires_one_real_passing_test"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pr_ci_fallback.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_advisory_delta_runs_new_or_changed_commands_not_owner_text",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_candidate_advisory_executes_and_reports_each_candidate_command",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_candidate_advisory_main_replans_exact_diff_and_reports_empty_delta",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_cataloged_go_change_uses_its_package_and_runtime_checks",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_same_pr_coverage_adds_a_precise_source_route",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_unknown_product_is_rejected_not_falled_back",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_unknown_metadata_does_not_trigger_go_or_runtime_tests",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_v0427_demo_pin_uses_only_exact_source_validation",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_v0427_demo_pin_rename_or_mixed_change_stays_conservative",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_invalid_source_and_missing_catalog_checks_remain_errors",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_uncataloged_source_is_rejected_by_the_planner_cli",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_deleted_source_with_base_cataloged_sibling_resolves_planner_green",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_lone_deleted_uncataloged_source_still_fails_loud",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_deleted_ordinary_go_test_keeps_package_validation",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_format_checks_changed_files_without_blocking_on_unchanged_debt",
      "scripts/test_pr_ci_fallback.py::ConservativeFallbackTests.test_workflow_tests_ready_updates_without_duplicate_develop_push"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pr_diff_base.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_diff_base.py::GitFixture.test_normal_pr_uses_real_merge_base_and_reports_distinct_shas",
      "scripts/test_pr_diff_base.py::GitFixture.test_advanced_target_branch_does_not_enter_pr_diff",
      "scripts/test_pr_diff_base.py::GitFixture.test_rename_and_delete_are_explicit",
      "scripts/test_pr_diff_base.py::GitFixture.test_missing_history_requires_broad_checks_with_reason",
      "scripts/test_pr_diff_base.py::GitFixture.test_unavailable_fetched_target_tip_fails_closed",
      "scripts/test_pr_diff_base.py::GitFixture.test_conflict_requires_broad_checks",
      "scripts/test_pr_diff_base.py::GitFixture.test_multiple_best_merge_bases_require_broad_checks",
      "scripts/test_pr_diff_base.py::GitFixture.test_exact_integration_is_accepted",
      "scripts/test_pr_diff_base.py::GitFixture.test_descendant_of_exact_integration_is_rejected",
      "scripts/test_pr_diff_base.py::GitFixture.test_expected_integration_parents_with_modified_tree_is_rejected",
      "scripts/test_pr_diff_base.py::GitFixture.test_stale_integration_sha_requires_broad_checks",
      "scripts/test_pr_diff_base.py::GitFixture.test_stale_event_base_proceeds_to_tree_check_and_normal_restores_diff",
      "scripts/test_pr_diff_base.py::GitFixture.test_legacy_no_tip_accepts_forward_parent_with_same_tree",
      "scripts/test_pr_diff_base.py::GitFixture.test_advanced_base_must_belong_to_fetched_target_branch",
      "scripts/test_pr_diff_base.py::GitFixture.test_advanced_base_requires_exact_clean_integration_tree",
      "scripts/test_pr_diff_base.py::GitFixture.test_workflow_replans_using_verified_advanced_base_policy",
      "scripts/test_pr_diff_base.py::GitFixture.test_final_check_rederives_base_instead_of_trusting_plan_output",
      "scripts/test_pr_diff_base.py::GitFixture.test_final_check_uses_stacked_pr_target_not_develop",
      "scripts/test_pr_diff_base.py::GitFixture.test_final_linear_candidate_allows_verified_target_advance",
      "scripts/test_pr_diff_base.py::GitFixture.test_reversed_exact_parents_accepted_order_agnostic",
      "scripts/test_pr_diff_base.py::GitFixture.test_extra_parent_rejected_even_with_clean_tree",
      "scripts/test_pr_diff_base.py::GitFixture.test_linear_rebased_head_resolves_with_base_tip",
      "scripts/test_pr_diff_base.py::GitFixture.test_develop_forward_moved_merge_ref_resolves_with_fetched_tip",
      "scripts/test_pr_diff_base.py::GitFixture.test_third_parent_on_integration_still_fails_closed",
      "scripts/test_pr_diff_base.py::GitFixture.test_head_missing_from_integration_still_fails_closed"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pr_draft_go_packages.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_draft_go_packages.py::DraftPackageSelectionTests.test_changed_leaf_only",
      "scripts/test_pr_draft_go_packages.py::DraftPackageSelectionTests.test_shared_library_also_selects_dependents",
      "scripts/test_pr_draft_go_packages.py::DraftPackageSelectionTests.test_test_only_selects_the_owning_package",
      "scripts/test_pr_draft_go_packages.py::DraftPackageSelectionTests.test_multiple_changed_packages_are_deduplicated",
      "scripts/test_pr_draft_go_packages.py::DraftPackageSelectionTests.test_unknown_or_deleted_last_package_fails_closed",
      "scripts/test_pr_draft_go_packages.py::DraftPackageSelectionTests.test_unrelated_external_test_variant_does_not_select_package"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pr_gate_coverage.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_runtime_neutral_package_fallback_uses_docker_representative",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_podman_only_component_selects_exact_podman_gate",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_shared_and_podman_only_changes_keep_their_own_smallest_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_exact_runtime_neutral_component_uses_docker_representative",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_podman_container_identity_changes_select_only_podman_data_gate",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_podman_pinned_service_stop_selects_only_podman_lifecycle",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_selective_identity_runtime_test_has_both_executable_lifecycle_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_perses_runtime_smoke_selects_only_its_docker_native_check",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_application_observability_source_and_test_select_both_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_deleted_source_without_catalog_row_resolves_by_deletion",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_deleted_source_selects_nothing_even_with_remaining_catalog_row",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_status_map_never_exempts_non_deletion_statuses",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_planner_deletion_exemption_contract",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_coreless_backend_baseline_has_both_integration_gate_owners_and_test_anchor",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_environment_destroy_native_test_selects_both_coreless_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_shared_backend_helper_maps_to_both_coreless_integration_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_application_backend_coreless_acceptance_is_anchored_to_both_integration_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_coreless_executor_and_workflows_select_both_runtime_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_runtime_suite_workflow_selects_docker_and_podman_light_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_coreless_fixture_acceptance_files_are_anchored_to_both_integration_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_service_stop_maps_to_podman_lifecycle_and_executor_runs_test_anchor",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_trusted_pr_plan_simulates_both_coreless_and_podman_lifecycle_routes",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_unknown_package_is_returned_for_conservative_fallback",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_unrelated_changes_do_not_select_runtime_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_podman_native_check_is_runtime_specific",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_second_target_conflict_selects_only_its_runtime_check",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_workstation_onboarding_selects_docker_and_podman_for_docs_and_test_changes",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_runtime_neutral_native_checks_use_docker_representative",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_mixed_neutral_and_podman_native_sources_keep_both_scoped_checks",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_catalog_accounts_for_every_active_release_gate",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_future_only_catalog_entry_passes_as_release_only",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_missing_current_required_gate_still_fails",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_release_field_stays_hard_required",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_current_required_gate_still_fails_when_future_gate_missing",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_repo_core_paths_preserve_legacy_release_gate_coverage",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_shared_openbao_login_change_uses_docker_pr_representative",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_package_surface_without_gate_owner_is_rejected",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_unknown_gate_and_path_traversal_are_rejected",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_pr_plan_routes_podman_identity_to_its_runtime_gate",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_pr_plan_routes_podman_container_identity_to_podman_gate",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_trusted_workflow_copies_gate_coverage_beside_planner",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_copied_trusted_planner_keeps_runtime_coverage",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_legacy_app_core_requirement_keeps_only_declared_narrow_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_podman_doctor_change_selects_only_podman_lifecycle",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_unreviewed_runtime_file_is_rejected_not_falled_back",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_unknown_source_is_rejected_not_falled_back",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_runtime_hint_without_catalog_owner_is_rejected",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_app_broker_catalog_entry_resolves_to_data_capabilities_gates",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_planner_catalogs_app_broker_as_resolved",
      "scripts/test_pr_gate_coverage.py::CoverageCatalogTests.test_uncataloged_source_is_rejected_with_precise_next_action",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionTests.test_v0428_demo_ref_selects_exact_pin_validator",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionTests.test_v0427_demo_ref_still_selects_exact_pin_validator",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionTests.test_demo_ref_release_must_match_mapping_release",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionRegression.test_each_active_release_demo_ref_resolves_to_source_validation",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionRegression.test_v0427_demo_pin_is_resolved",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionRegression.test_v0428_demo_pin_is_resolved",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionRegression.test_non_pin_release_metadata_stays_fallback",
      "scripts/test_pr_gate_coverage.py::ReleaseDemoPinSelectionRegression.test_demo_pin_mixed_with_other_change_is_unresolved"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pr_gate_plan.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_gate_plan.py::AppIDFixtureExactQualificationTests.test_only_exact_reviewed_fixture_source_qualifies",
      "scripts/test_pr_gate_plan.py::AppIDEnvRobustTestExactQualificationTests.test_only_exact_reviewed_test_only_source_qualifies",
      "scripts/test_pr_gate_plan.py::Core751ImportCoverageProposalTests.test_candidate_selects_real_checks_but_fails_closed_without_source_binding",
      "scripts/test_pr_gate_plan.py::Core751ImportCoverageProposalTests.test_extra_rename_delete_and_unreviewed_content_stay_unresolved",
      "scripts/test_pr_gate_plan.py::Core917ExactQualificationTests.test_exact_source_and_real_clean_trusted_merge_require_all_checks",
      "scripts/test_pr_gate_plan.py::Core917ExactQualificationTests.test_same_paths_changed_content_and_forged_merge_are_rejected",
      "scripts/test_pr_gate_plan.py::Core917ExactQualificationTests.test_extra_renamed_deleted_paths_and_status_mismatch_are_rejected",
      "scripts/test_pr_gate_plan.py::Core917ExactQualificationTests.test_invalid_or_missing_integration_and_missing_gate_fail_closed",
      "scripts/test_pr_gate_plan.py::Pr1272RegistrationMixedExactQualificationTests.test_exact_source_and_clean_trusted_merge_select_both_lifecycle_gates",
      "scripts/test_pr_gate_plan.py::Pr1272RegistrationMixedExactQualificationTests.test_wrong_head_stays_unresolved",
      "scripts/test_pr_gate_plan.py::Pr1272RegistrationMixedExactQualificationTests.test_extra_renamed_deleted_paths_and_status_mismatch_stay_unresolved",
      "scripts/test_pr_gate_plan.py::Pr1272RegistrationMixedExactQualificationTests.test_missing_or_wrong_lifecycle_gate_fails_closed",
      "scripts/test_pr_gate_plan.py::Core921ProductionRegistrationCoverageTests.test_exact_reviewed_bundle_resolves_with_full_check_set",
      "scripts/test_pr_gate_plan.py::Core921ProductionRegistrationCoverageTests.test_changed_status_and_extra_path_do_not_resolve",
      "scripts/test_pr_gate_plan.py::Core921ProductionRegistrationCoverageTests.test_mutated_status_and_extra_missing_path_do_not_resolve",
      "scripts/test_pr_gate_plan.py::Core921ProductionRegistrationCoverageTests.test_real_unreviewed_commit_on_reviewed_bundle_fails_real_verifier",
      "scripts/test_pr_gate_plan.py::Core921ProductionRegistrationCoverageTests.test_extra_missing_path_and_wrong_status_do_not_resolve",
      "scripts/test_pr_gate_plan.py::Core921ProductionRegistrationCoverageTests.test_wrong_status_only_stays_unresolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_internal_json_selects_documentation_checks",
      "scripts/test_pr_gate_plan.py::MappingTests.test_unrelated_json_does_not_select_documentation_checks",
      "scripts/test_pr_gate_plan.py::MappingTests.test_nested_internal_json_selects_documentation_checks",
      "scripts/test_pr_gate_plan.py::MappingTests.test_documentation_example_workflow_yaml_selects_documentation_checks",
      "scripts/test_pr_gate_plan.py::MappingTests.test_documentation_example_workflow_yml_extension_selects_documentation_checks",
      "scripts/test_pr_gate_plan.py::MappingTests.test_unrelated_yaml_does_not_select_documentation_checks",
      "scripts/test_pr_gate_plan.py::MappingTests.test_edit_navigation_uses_actual_sql_new_edit_gates",
      "scripts/test_pr_gate_plan.py::MappingTests.test_documentation_requires_validation_but_zero_release_gates",
      "scripts/test_pr_gate_plan.py::MappingTests.test_changelog_plus_docs_paths_classify_as_documentation",
      "scripts/test_pr_gate_plan.py::MappingTests.test_code_picks_contract_without_private_consumers",
      "scripts/test_pr_gate_plan.py::MappingTests.test_cli_requires_compilation_and_real_targeted_tests",
      "scripts/test_pr_gate_plan.py::MappingTests.test_mutating_cli_cannot_claim_readonly_coverage",
      "scripts/test_pr_gate_plan.py::MappingTests.test_documentation_workflow_has_validation_without_native_gates",
      "scripts/test_pr_gate_plan.py::MappingTests.test_capability_allowlist_runs_package_own_tests",
      "scripts/test_pr_gate_plan.py::MappingTests.test_capability_implementation_reviewed_files_resolve",
      "scripts/test_pr_gate_plan.py::MappingTests.test_unreviewed_capability_implementation_stays_fail_closed",
      "scripts/test_pr_gate_plan.py::MappingTests.test_testdata_adoption_parity_fixtures_resolve",
      "scripts/test_pr_gate_plan.py::MappingTests.test_other_testdata_stays_unresolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_reconcile_source_runs_focused_inspect_checks_resolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_inspect_projection_allowlist_runs_focused_inspect_checks_resolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_unreviewed_inspect_production_stays_fail_closed",
      "scripts/test_pr_gate_plan.py::MappingTests.test_runtimebroker_package_binds_existing_lifecycle_gates_resolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_resolver_routing_allowlist_runs_focused_resolver_checks_resolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_unreviewed_resolver_routing_stays_fail_closed",
      "scripts/test_pr_gate_plan.py::MappingTests.test_reconcile_with_other_package_source_stays_fail_closed",
      "scripts/test_pr_gate_plan.py::MappingTests.test_non_reconcile_inspect_source_remains_unresolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_application_and_capability_production_remain_unresolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_docker_deployment_scripts_cannot_claim_lifecycle_only_coverage",
      "scripts/test_pr_gate_plan.py::MappingTests.test_ci_evidence_selects_policy_planner_executor_verifier",
      "scripts/test_pr_gate_plan.py::MappingTests.test_deleted_source_with_removed_catalog_row_resolves_planner_green",
      "scripts/test_pr_gate_plan.py::MappingTests.test_unknown_never_auto_selects_full_release_catalog",
      "scripts/test_pr_gate_plan.py::MappingTests.test_rename_and_delete_paths_are_not_lost",
      "scripts/test_pr_gate_plan.py::MappingTests.test_invalid_and_empty_inputs_fail_closed_without_matrix",
      "scripts/test_pr_gate_plan.py::MappingTests.test_immutable_diff_inputs_and_optional_integration",
      "scripts/test_pr_gate_plan.py::MappingTests.test_missing_mapped_catalog_gate_is_unresolved",
      "scripts/test_pr_gate_plan.py::MappingTests.test_actual_repository_release_catalog",
      "scripts/test_pr_gate_plan.py::MappingTests.test_consumer_contract_is_fail_closed",
      "scripts/test_pr_gate_plan.py::MappingTests.test_first_wave_wizard_files_select_exact_hosted_profiles",
      "scripts/test_pr_gate_plan.py::MappingTests.test_wizard_profile_accepts_ordinary_trusted_target_integration",
      "scripts/test_pr_gate_plan.py::MappingTests.test_wizard_unknown_nested_and_boundary_mutations_fail_closed",
      "scripts/test_pr_gate_plan.py::MappingTests.test_later_mutating_wizard_wiring_selects_only_targeted_lifecycle_gates",
      "scripts/test_pr_gate_plan.py::MappingTests.test_later_readonly_profiles_remain_runtime_free",
      "scripts/test_pr_gate_plan.py::PodmanHealthPackageBindingTests.test_direct_package_paths_require_fixed_tests_and_lifecycles",
      "scripts/test_pr_gate_plan.py::PodmanHealthPackageBindingTests.test_unreviewed_package_scope_and_type_change_remain_blocked",
      "scripts/test_pr_gate_plan.py::NativeIntegrationSourceTests.test_native_sources_select_real_lifecycle_gates",
      "scripts/test_pr_gate_plan.py::LogsRenderingBindingTests.test_render_requires_package_and_native_observability",
      "scripts/test_pr_gate_plan.py::LogsRenderingBindingTests.test_provider_journal_test_runs_existing_package_and_native_checks",
      "scripts/test_pr_gate_plan.py::LogsRenderingBindingTests.test_other_logs_files_remain_unresolved",
      "scripts/test_pr_gate_plan.py::LogsRenderingBindingTests.test_executor_rejects_failure_and_empty_test_run",
      "scripts/test_pr_gate_plan.py::CliGofmtTestBindingTests.test_generic_cmd_baha_test_file_selects_cli_gofmt",
      "scripts/test_pr_gate_plan.py::CliGofmtTestBindingTests.test_generic_cmd_baha_test_file_not_bundled_with_unreviewed",
      "scripts/test_pr_gate_plan.py::CliGofmtTestBindingTests.test_mcp_and_registration_source_stays_unresolved",
      "scripts/test_pr_gate_plan.py::RuntimeDockerEngineMappingTests.test_podman_pinned_service_stop_selects_exact_podman_lifecycle",
      "scripts/test_pr_gate_plan.py::RuntimeDockerEngineMappingTests.test_docker_engine_path_classifies_to_lifecycle_gate",
      "scripts/test_pr_gate_plan.py::RuntimeDockerEngineMappingTests.test_openbao_runtime_prepare_selects_same_lifecycle_gate",
      "scripts/test_pr_gate_plan.py::RuntimeDockerEngineMappingTests.test_docker_engine_test_file_executes_its_package",
      "scripts/test_pr_gate_plan.py::RuntimeDockerEngineMappingTests.test_docker_engine_bundled_with_unreviewed_stays_unresolved",
      "scripts/test_pr_gate_plan.py::RuntimeDockerEngineMappingTests.test_resolver_files_remain_separate_and_unresolved",
      "scripts/test_pr_gate_plan.py::CliEngineMappingTests.test_cli_docker_engine_selects_both_lifecycle_gates",
      "scripts/test_pr_gate_plan.py::CliEngineMappingTests.test_cli_docker_engine_podman_test_runs_actual_unit_tests",
      "scripts/test_pr_gate_plan.py::CliEngineMappingTests.test_cli_docker_engine_bundled_with_unreviewed_stays_unresolved",
      "scripts/test_pr_gate_plan.py::CliEngineMappingTests.test_cli_engine_other_files_not_glob_resolved",
      "scripts/test_pr_gate_plan.py::CliEngineMappingTests.test_cli_engine_missing_lifecycle_gate_fails_closed",
      "scripts/test_pr_gate_plan.py::RestartIntegrationMappingTests.test_runtime_restart_integration_test_maps_both_recovery_gates",
      "scripts/test_pr_gate_plan.py::RestartIntegrationMappingTests.test_restart_integration_bundled_with_unreviewed_stays_unresolved",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_shared_backends_maps_to_existing_lifecycle_gate",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_shared_backend_dependency_sister_maps_to_lifecycle_gate",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_shared_backend_state_sister_maps_to_lifecycle_gate",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_shared_backends_bundled_with_unreviewed_stays_unresolved",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_unrelated_application_file_stays_unresolved",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_gatemap_r4_manifest_paths_bind_lifecycle_gates",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_gatemap_r4_other_application_file_stays_unresolved",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_shared_backend_missing_lifecycle_gate_fails_closed",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_app_observability_acceptance_maps_both_observability_gates",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_application_observability_source_and_regression_select_both_gates",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_application_observability_mapping_does_not_hide_unreviewed_paths",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_perses_runtime_files_select_only_docker_observability",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_app_observability_acceptance_bundled_with_unreviewed_stays_unresolved",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_app_observability_acceptance_missing_gate_fails_closed",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_unrelated_cli_test_file_stays_unresolved",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_dependabot_only_go_mod_go_sum_resolves_with_go_build_test_checks",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_go_mod_go_sum_bundled_with_unreviewed_stays_unresolved",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_go_mod_alone_still_resolves",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_go_sum_alone_still_resolves",
      "scripts/test_pr_gate_plan.py::SharedBackendResolutionMappingTests.test_dependabot_go_mod_go_sum_missing_gate_fails_closed",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneMappingTests.test_receipt_control_plane_script_maps_to_ci_class",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneMappingTests.test_receipt_control_plane_test_script_maps_to_ci_class",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneMappingTests.test_receipt_control_plane_workflow_maps_ci_and_actionlint",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneMappingTests.test_ci_workflow_policy_script_maps_to_ci_class",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneMappingTests.test_extra_unrelated_change_fails_closed",
      "scripts/test_pr_gate_plan.py::WorkflowPolicyRegistrationTests.test_new_planner_id_requires_catalog_update",
      "scripts/test_pr_gate_plan.py::WorkflowPolicyRegistrationTests.test_new_runner_registration_requires_planner_and_catalog",
      "scripts/test_pr_gate_plan.py::WorkflowPolicyRegistrationTests.test_new_ci_dispatch_registration_requires_planner_and_catalog",
      "scripts/test_pr_gate_plan.py::WorkflowPolicyRegistrationTests.test_catalog_and_planner_co_update_allows_new_registration",
      "scripts/test_pr_gate_plan.py::WorkflowPolicyRegistrationTests.test_unrelated_existing_file_edits_do_not_require_catalog_update",
      "scripts/test_pr_gate_plan.py::Core918TrustedCoverageTests.test_unmodified_reviewed_source_and_clean_develop_merge_resolve",
      "scripts/test_pr_gate_plan.py::Core918TrustedCoverageTests.test_followup_change_is_not_qualified",
      "scripts/test_pr_gate_plan.py::Core918TrustedCoverageTests.test_renamed_deleted_extra_and_missing_file_are_denied",
      "scripts/test_pr_gate_plan.py::Core918TrustedCoverageTests.test_missing_native_gate_cannot_resolve",
      "scripts/test_pr_gate_plan.py::Core754ExecutionWithoutQualificationTests.test_exact_candidate_selects_both_tests_but_remains_unresolved",
      "scripts/test_pr_gate_plan.py::Core754ExecutionWithoutQualificationTests.test_actual_normal_develop_merge_retains_execution_only",
      "scripts/test_pr_gate_plan.py::Core754ExecutionWithoutQualificationTests.test_clean_develop_merge_keeps_execution_unresolved",
      "scripts/test_pr_gate_plan.py::Core754ExecutionWithoutQualificationTests.test_changed_candidate_and_statuses_cannot_get_qualified",
      "scripts/test_pr_gate_plan.py::OpenBaoValidationTests.test_openbao_package_tests_is_a_known_check",
      "scripts/test_pr_gate_plan.py::OpenBaoValidationTests.test_any_unreviewed_openbao_path_stays_fail_closed",
      "scripts/test_pr_gate_plan.py::OpenBaoValidationTests.test_openbao_add_delete_rename_stay_unresolved",
      "scripts/test_pr_gate_plan.py::ApprovedCIMigrationTests.test_preserves_affected_ci_and_docs_without_runtime_fallback",
      "scripts/test_pr_gate_plan.py::MainRunnerContextEntrypointTests.test_matching_runner_context_resolves",
      "scripts/test_pr_gate_plan.py::MainRunnerContextEntrypointTests.test_stack_and_release_contexts_keep_classified_go_checks_focused",
      "scripts/test_pr_gate_plan.py::MainRunnerContextEntrypointTests.test_empty_context_fails_closed",
      "scripts/test_pr_gate_plan.py::MainRunnerContextEntrypointTests.test_empty_repository_fails_closed",
      "scripts/test_pr_gate_plan.py::MainRunnerContextEntrypointTests.test_empty_target_branch_fails_closed",
      "scripts/test_pr_gate_plan.py::MainRunnerContextEntrypointTests.test_wrong_repository_fails_closed",
      "scripts/test_pr_gate_plan.py::MainRunnerContextEntrypointTests.test_empty_lane_name_fails_closed",
      "scripts/test_pr_gate_plan.py::RuntimeRetirementExecutionTests.test_exact_regression_and_safety_families_must_execute_and_pass",
      "scripts/test_pr_gate_plan.py::OpenBaoExactRetryRouteTests.test_actual_workflow_route_runs_trusted_helper_and_rejects_missing_or_skipped_tests",
      "scripts/test_pr_gate_plan.py::OpenBaoExactRetryRouteTests.test_strict_discovery_execution_and_existing_safety_names",
      "scripts/test_pr_gate_plan.py::OpenBaoExactRetryRouteTests.test_real_git_frozen_source_forward_merge_and_rejections",
      "scripts/test_pr_gate_plan.py::PinsDataCanonicalExecutionTests.test_real_cli_accepts_canonical_and_historical_metadata",
      "scripts/test_pr_gate_plan.py::PinsDataCanonicalExecutionTests.test_real_cli_rejects_inconsistent_graph_gates_and_origins",
      "scripts/test_pr_gate_plan.py::PinsDataCanonicalExecutionTests.test_exact_workflow_route_uses_trusted_modules_and_propagates_failure",
      "scripts/test_pr_gate_plan.py::ReleasePreflightSelectionTests.test_actual_git_blob_requires_complete_trusted_non_journey_catalog",
      "scripts/test_pr_gate_plan.py::SQLPreviewQualificationTests.test_exact_source_clean_integration_and_authority_failures",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneExecutionTests.test_complete_control_plane_inventory_resolves",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneExecutionTests.test_unknown_product_path_stays_unresolved",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneExecutionTests.test_native_workflow_changes_select_normal_ci_checks",
      "scripts/test_pr_gate_plan.py::ReceiptControlPlaneExecutionTests.test_receipt_execution_check_actually_runs_receipt_suites",
      "scripts/test_pr_gate_plan.py::RuntimeProjectionPathMappingTests.test_exact_projection_source_resolves_under_source_contracts",
      "scripts/test_pr_gate_plan.py::RuntimeProjectionPathMappingTests.test_unknown_application_source_stays_unresolved",
      "scripts/test_pr_gate_plan.py::PodmanDoctorRuntimeImpactMappingTests.test_three_podman_doctor_files_resolve_on_both_lifecycle_gates",
      "scripts/test_pr_gate_plan.py::PodmanDoctorRuntimeImpactMappingTests.test_unrelated_new_cmd_baha_file_stays_unresolved",
      "scripts/test_pr_gate_plan.py::NormalCISelectionTests.test_ci_source_add_modify_delete_rename_run_normal_checks",
      "scripts/test_pr_gate_plan.py::NormalCISelectionTests.test_ci_source_cannot_hide_unknown_product_impact",
      "scripts/test_pr_gate_plan.py::NormalCISelectionTests.test_changed_cli_unit_tests_run_package_tests",
      "scripts/test_pr_gate_plan.py::NormalCISelectionTests.test_delivery_package_source_and_tests_use_normal_package_executor",
      "scripts/test_pr_gate_plan.py::NormalCISelectionTests.test_authority_package_routes_to_tests_without_native_matrix",
      "scripts/test_pr_gate_plan.py::DeploymentPackageRoutingTests.test_state_changes_run_package_consumers_and_both_lifecycles",
      "scripts/test_pr_gate_plan.py::DeploymentPackageRoutingTests.test_test_only_changes_execute_package_without_native_matrix",
      "scripts/test_pr_gate_plan.py::DeploymentPackageRoutingTests.test_rename_cannot_hide_production_or_unknown_nested_package",
      "scripts/test_pr_gate_plan.py::AuthorityPackageCompletenessTests.test_each_known_authority_package_covers_new_direct_source_and_tests",
      "scripts/test_pr_gate_plan.py::AuthorityPackageCompletenessTests.test_unknown_nested_authority_package_stays_unresolved",
      "scripts/test_pr_gate_plan.py::AuthorityPackageCompletenessTests.test_serviceaccess_policy_files_skip_unrelated_cli_runtime_tests",
      "scripts/test_pr_gate_plan.py::AuthorityPackageCompletenessTests.test_operatorauth_source_and_tests_select_real_package_runner",
      "scripts/test_pr_gate_plan.py::AuthorityPackageCompletenessTests.test_workload_security_policy_files_run_application_package_tests",
      "scripts/test_pr_gate_plan.py::RuntimePackageCompletenessTests.test_nested_runtime_tests_are_actually_selected_without_native_matrix",
      "scripts/test_pr_gate_plan.py::RuntimePackageCompletenessTests.test_shared_quadlet_production_requires_both_runtime_checks",
      "scripts/test_pr_gate_plan.py::ConcreteUnitTestExecutionTests.test_broker_unit_changes_execute_the_broker_package",
      "scripts/test_pr_gate_plan.py::ConcreteUnitTestExecutionTests.test_cli_engine_name_regression_executes_instead_of_guided_only",
      "scripts/test_pr_gate_plan.py::CurrentProductSeamRoutingTests.test_openbao_manager_login_paths_resolve_package_tests",
      "scripts/test_pr_gate_plan.py::CurrentProductSeamRoutingTests.test_mixed_cli_tests_run_with_deployment_owner_implementation",
      "scripts/test_pr_gate_plan.py::CurrentProductSeamRoutingTests.test_issuer_bridge_runs_authority_openbao_and_cli_consumers",
      "scripts/test_pr_gate_plan.py::CurrentProductSeamRoutingTests.test_native_backup_source_runs_its_own_existing_gates",
      "scripts/test_pr_gate_plan.py::CLISelectedCheckDeduplicationTests.test_mixed_cli_unit_and_source_runs_guided_only_through_package",
      "scripts/test_pr_gate_plan.py::CLISelectedCheckDeduplicationTests.test_test_only_change_keeps_one_package_owner_without_native_suite",
      "scripts/test_pr_gate_plan.py::CLISelectedCheckDeduplicationTests.test_guided_check_is_retained_when_no_full_package_selected",
      "scripts/test_pr_gate_plan.py::CLISelectedCheckDeduplicationTests.test_deduplication_does_not_change_unresolved_coverage_or_gate_scope",
      "scripts/test_pr_gate_plan.py::ReviewedSudoTTYGateSelectionTests.test_exact_reviewed_terminal_change_has_full_go_proof_without_docker_core",
      "scripts/test_pr_gate_plan.py::ReviewedSudoTTYGateSelectionTests.test_reviewed_descendant_with_unchanged_blobs_avoids_duplicate_docker_run",
      "scripts/test_pr_gate_plan.py::ReviewedSudoTTYGateSelectionTests.test_descendant_with_changed_blob_or_missing_ancestry_stays_native",
      "scripts/test_pr_gate_plan.py::ReviewedSudoTTYGateSelectionTests.test_other_heads_and_other_source_changes_keep_real_runtime_gate",
      "scripts/test_pr_gate_plan.py::IdentityProviderPackageRoutingTests.test_keycloak_test_only_selects_one_package_not_broad_fallback",
      "scripts/test_pr_gate_plan.py::IdentityProviderPackageRoutingTests.test_identity_implementation_requires_native_lifecycle_both_runtimes",
      "scripts/test_pr_gate_plan.py::IdentityProviderPackageRoutingTests.test_unrelated_unknown_code_remains_unresolved",
      "scripts/test_pr_gate_plan.py::EnvironmentDestroyNativeGateRoutingTests.test_complete_env_destroy_candidate_selects_both_coreless_gates",
      "scripts/test_pr_gate_plan.py::EnvironmentDestroyNativeGateRoutingTests.test_registration_paths_alone_remain_unresolved",
      "scripts/test_pr_gate_plan.py::NativeTestGateAdmissionTests.test_operator_seams_and_shared_runtime_test_context_select_native_gates",
      "scripts/test_pr_gate_plan.py::NativeTestGateAdmissionTests.test_unmapped_cli_source_remains_fail_closed",
      "scripts/test_pr_gate_plan.py::PRGateCoverageGuardianDiscoveryTests.test_coverage_guardian_suite_runs"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pr_unit_database_route.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pr_unit_database_route.py::PRUnitDatabaseRouteTests.test_go_unit_check_uses_ephemeral_db_only_in_selected_check",
      "scripts/test_pr_unit_database_route.py::PRUnitDatabaseRouteTests.test_database_script_preserves_real_test_failure_and_cleans_up",
      "scripts/test_pr_unit_database_route.py::PRUnitDatabaseRouteTests.test_owner_shard_does_not_repeat_cli_shard_tests"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pre_release_check_plan.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_missing_selection_is_not_a_full_run",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_new_release_can_inherit_affected_gate_catalog_without_own_gates",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_release_docs_change_does_not_select_runtime",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_browser_and_ha_follow_concrete_inputs",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_ha_observability_provider_inputs_are_exact",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_perses_smoke_replacement_uses_its_declared_native_source",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_demo_reporting_requires_the_reporter_input",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_unknown_runtime_source_fails_closed_without_runtime_fallback",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_actionlint_config_requires_workflow_ci",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_unchanged_provider_tests_are_not_added_to_other_provider_checks",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_core_bootstrap_runtime_test_selects_its_own_workflow_both_engines",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_reviewed_workflow_transition_matches_real_release_blobs",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_core_review_excludes_the_workflow_source_only",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_reviewed_demo_reporting_transition_does_not_select_runtime",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_ci_sources_do_not_select_duplicate_runtime_gate",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_targeted_selection_runs_only_requested_checks",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_v0428_adds_only_fast_check_and_moves_no_other_gate",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_uncatalogued_static_gate_fails_with_id_and_fix",
      "scripts/test_pre_release_check_plan.py::ReleaseCheckPlanTests.test_missing_duplicate_or_unknown_selection_cannot_pass"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pre_release_integration.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_coreless_baseline_test_anchor_is_bound_to_both_runtime_executors",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_public_contracts_require_aggregate_provider_transport_authority",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_candidate_label_cannot_qualify_changed_or_untracked_source",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_native_gate_rejects_foreign_or_unprepared_runtime",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_native_gate_enables_all_required_runtime_regressions",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_core_bootstrap_gate_keeps_both_machine_roles_on_both_runtimes",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_coreless_gates_require_selected_runtime_and_enable_real_tests",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_release_proof_requires_each_selective_fixture_on_both_engines",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_coreless_shards_partition_every_runtime_test_exactly_once",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_environment_destroy_is_added_to_native_gates_when_product_source_arrives",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_registry_is_an_explicit_owned_resource_and_not_an_inventory_filter",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_native_followups_republish_candidate_registry_after_runtime_reset",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_coreless_shard_catalog_rejects_unknown_or_misapplied_shards",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_release_coreless_shards_preserve_aggregate_gate_jobs",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_backend_subcase_skip_rejects_otherwise_passing_native_proof",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_zero_exit_without_tests_is_rejected",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_skipped_required_checks_cannot_produce_success",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_partial_pass_before_process_failure_is_rejected",
      "scripts/test_pre_release_integration.py::ContractCheckTests.test_passed_checks_retain_names_and_original_log_binding"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pre_release_runtime_reuse.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_seven_day_ttl_has_inclusive_edge_and_expires_after",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_incomplete_api_response_retries_before_parsing",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_exhausted_incomplete_api_retries_fail_closed_as_url_error",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_only_successful_exact_evidence_is_reused",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_release_push_is_eligible_only_for_exact_tag_branch",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_unavailable_or_missing_catalog_evidence_is_never_reused",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_exact_gate_input_fingerprint_is_required",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_workflow_and_catalog_version_must_match",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_stale_artifact_cannot_be_rescued_by_fresh_manifest_timestamp",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_missing_and_unparseable_timestamps_fail_closed",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_artifact_identity_expiration_and_order_are_verified",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_known_changed_path_invalidates_only_mapped_gates",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_current_app_planning_changes_map_to_their_runtime_gates",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_unknown_changed_path_invalidates_all",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_main_pr_ci_and_reuse_policy_edits_are_safe_for_runtime_evidence",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_coreless_runtime_acceptance_fixes_invalidate_both_engine_gates",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_openbao_manager_login_changes_invalidate_recovery_on_both_engines",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_demo_consent_fix_invalidates_affected_gate_families_only",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_legacy_green_evidence_survives_policy_only_changes_but_not_executor_edits",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_execution_contract_digest_excludes_reuse_policy_files",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_production_targets_require_exact_head_pre_release_qualification",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_wrong_manifest_run_and_wrong_artifact_name_are_rejected",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_copy_forward_manifest_can_qualify_a_later_run",
      "scripts/test_pre_release_runtime_reuse.py::RuntimeReuseTests.test_run_and_artifact_ttl_are_measured_against_actual_planner_time",
      "scripts/test_pre_release_runtime_reuse.py::CoreRuntimeGateMapPairingTests.test_native_test_gate_admission_matches_pre_release_impact",
      "scripts/test_pre_release_runtime_reuse.py::CoreRuntimeGateMapPairingTests.test_native_test_source_components_have_exact_two_way_gate_admission",
      "scripts/test_pre_release_runtime_reuse.py::CoreRuntimeGateMapPairingTests.test_native_gate_catalog_selects_runtime_checks_and_executor_cases"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_pre_release_test_scope.py",
    "status": "added",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_bootstrap_installation_change_does_not_select_templates",
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_bootstrap_template_change_selects_template_case_only",
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_coreless_change_selects_affected_test_in_its_shard",
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_ha_change_selects_only_matching_provider",
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_loki_and_otel_changes_select_only_their_provider",
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_profile_identity_changes_when_impact_catalog_changes",
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_observability_provider_can_be_omitted_when_unaffected",
      "scripts/test_pre_release_test_scope.py::ProfileSelectionTests.test_selected_gate_without_affected_profile_fails_closed"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/test_targeted_gate_ref.py",
    "status": "modified",
    "behavior": "ci-regression-suites",
    "owner_owned": false,
    "affected_tests": [
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_bare_short_sha_expands_to_full_commit",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_short_hex_matching_branch_name_stays_a_branch",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_unresolvable_short_sha_fails_fast_with_recipe_message",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_existing_full_sha_passes_through",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_nonexistent_full_sha_fails_fast",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_branch_and_tag_names_are_qualified",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_unknown_name_fails_fast",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_explicit_ref_path_passes_through_without_api",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_empty_ref_fails_fast",
      "scripts/test_targeted_gate_ref.py::ResolverClassification.test_cli_fail_fast_exit_code_and_stderr",
      "scripts/test_targeted_gate_ref.py::GhEndpointWiring.test_resolver_uses_expected_api_endpoints",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_resolve_job_normalizes_dispatch_ref_and_has_tooling_on_all_events",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_suite_validates_ref_before_checkout_and_gates_evidence_uploads",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_observability_gate_executes_fullstack_and_rejects_skip_or_failure",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_lifecycle_native_test_source_changes_execute_real_tests",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_podman_doctor_smoke_is_fail_closed",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_changed_backup_fixture_executes_required_native_test",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_control_plane_recovery_executes_both_required_tests",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_follow_up_base_selects_release_qualification_or_pr_base",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_observability_scope_detects_git_rename_and_delete",
      "scripts/test_targeted_gate_ref.py::WorkflowWiring.test_suite_inline_guard_fails_fast_on_bare_short_sha"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "the suite file itself at the pinned head plus the check registry that executes it: scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "directly changed scripts/test_*.py file: discovered from the verified source diff and executed by its routed check (PR · Focused Python direct discovery or the PR · Validation · <id> suite command); the Candidate gate job executes the same-PR gate suite separately",
    "rationale": "the changed file is the regression evidence for its subject; every test method listed here is directly affected by this diff and must execute green at the exact head through its routed check"
  },
  {
    "path": "scripts/v0.4.21-ha-acceptance.sh",
    "status": "modified",
    "behavior": "release-operations",
    "owner_owned": false,
    "affected_tests": [
      "validation:ci-policy",
      "validation:ci-executor-tests",
      "validation:pr-planner-tests",
      "validation:receipt-execution-tests"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "the historical HA acceptance script is consumed by the CI and pre-release workflow surfaces; no dedicated suite references it, so the routed CI policy and regression set is its blocking qualification at the exact head"
  },
  {
    "path": "scripts/validate-pr-gate-coverage.py",
    "status": "modified",
    "behavior": "trusted-gate-planning",
    "owner_owned": true,
    "affected_tests": [
      "scripts/test_pr_gate_coverage.py"
    ],
    "required_checks": [
      "ci-executor-tests",
      "ci-policy",
      "pr-planner-tests",
      "receipt-execution-tests"
    ],
    "required_gates": [],
    "blocking_contexts": [
      "PR · Validation · ci-executor-tests",
      "PR · Validation · ci-policy",
      "PR · Validation · pr-planner-tests",
      "PR · Validation · receipt-execution-tests"
    ],
    "authority": "scripts/release-requirements.json (active release gate catalog), the scripts/pr-gate-plan.py check registry and the scripts/pr-check-runner.py VALIDATIONS whitelist; executed by .github/workflows/ci.yml PR · Validation jobs",
    "trigger": "trusted planner classifies the changed path at the exact head (authenticated context mcpdev80/baseharbor/develop, conservative fallback) and emits the validation IDs; each ID executes as its PR · Validation · <id> matrix job in .github/workflows/ci.yml on pull_request",
    "rationale": "Owner-managed trusted planning/validation/catalog machinery: the dedicated regression suite and the routed CI policy regressions qualify the changed behavior; analysed without ownership takeover in this map"
  }
]
""")


def build_map() -> dict:
    return {
        "schema": SCHEMA,
        "repository": REPOSITORY,
        "pull_request": PULL_REQUEST,
        "base_sha": BASE_SHA,
        "head_sha": HEAD_SHA,
        "merge_sha": MERGE_SHA,
        "integration_sha": INTEGRATION_SHA,
        "hosted_run": {"id": HOSTED_RUN_ID, "url": HOSTED_RUN_URL},
        "run_level": RUN_LEVEL,
        "paths": PATHS,
    }


def _changed_test_ids_at_head() -> dict[str, list[str]]:
    """Re-derive the changed test files' method IDs from the pinned head."""
    derived = {}
    for entry in PATHS:
        path = entry["path"]
        if entry["behavior"] != "ci-regression-suites":
            continue
        source = subprocess.run(
            ["git", "show", f"{HEAD_SHA}:{path}"], capture_output=True, check=True).stdout
        tree = ast.parse(source)
        ids = []
        for node in ast.walk(tree):
            if isinstance(node, ast.ClassDef):
                for sub in node.body:
                    if (isinstance(sub, (ast.FunctionDef, ast.AsyncFunctionDef))
                            and sub.name.startswith("test")):
                        ids.append(f"{path}::{node.name}.{sub.name}")
        derived[path] = ids
    return derived


def check_map(diff_paths: list[str] | None = None,
              verify_head_tests: bool = False) -> list[str]:
    errors: list[str] = []
    impact = build_map()
    if impact["schema"] != SCHEMA:
        errors.append("impact map schema mismatch")
    entries = impact["paths"]
    paths = [entry["path"] for entry in entries]
    if len(paths) != len(set(paths)):
        errors.append("duplicate paths in the impact map")
    if len(entries) != 52:
        errors.append(f"expected 52 mapped paths, found {len(entries)}")
    expected = set(paths)
    if diff_paths is not None and set(diff_paths) != expected:
        missing = sorted(expected - set(diff_paths))
        extra = sorted(set(diff_paths) - expected)
        errors.append("path set mismatch against the compared file list: "
                      f"missing={missing} extra={extra}")
    for entry in entries:
        path = entry["path"]
        if entry.get("behavior") not in BEHAVIOR_GROUPS:
            errors.append(f"{path}: unknown behavior group {entry.get('behavior')!r}")
        if not isinstance(entry.get("owner_owned"), bool):
            errors.append(f"{path}: owner_owned must be boolean")
        for field in ("affected_tests", "required_checks", "blocking_contexts"):
            value = entry.get(field)
            if not isinstance(value, list) or not value or any(
                    not isinstance(item, str) or not item.strip() for item in value):
                errors.append(f"{path}: {field} must be a non-empty string list")
        for field in ("authority", "trigger", "rationale"):
            value = entry.get(field)
            if not isinstance(value, str) or not value.strip():
                errors.append(f"{path}: {field} must be a non-empty string")
        for check in entry.get("required_checks", []):
            if check not in REQUIRED_CHECK_IDS:
                errors.append(f"{path}: unknown required check {check!r}")
        for gate in entry.get("required_gates", []):
            if gate not in REQUIRED_GATE_IDS:
                errors.append(f"{path}: unknown required gate {gate!r}")
    if verify_head_tests:
        derived = _changed_test_ids_at_head()
        embedded = {entry["path"]: entry["affected_tests"] for entry in entries
                    if entry["behavior"] == "ci-regression-suites"}
        if set(derived) != set(embedded):
            errors.append("changed-test file set differs from the pinned head derivation")
        for path, ids in derived.items():
            if path in embedded and embedded[path] != ids:
                errors.append(f"{path}: embedded test IDs differ from the head derivation")
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--emit", action="store_true",
                        help="print the machine-readable map as JSON")
    parser.add_argument("--diff-file", type=Path,
                        help="newline-separated changed-path list to compare against")
    parser.add_argument("--verify-git", nargs=2, metavar=("BASE", "HEAD"),
                        help="compare against git diff --name-only BASE HEAD")
    parser.add_argument("--verify-head-tests", action="store_true",
                        help="re-derive changed test IDs from the pinned head via git")
    args = parser.parse_args(argv)
    diff_paths = None
    if args.diff_file is not None:
        diff_paths = [line.strip() for line in args.diff_file.read_text().splitlines()
                      if line.strip()]
    elif args.verify_git is not None:
        base, head = args.verify_git
        result = subprocess.run(["git", "diff", "--name-only", base, head],
                                capture_output=True, check=True, text=True)
        diff_paths = [line for line in result.stdout.splitlines() if line]
    errors = check_map(diff_paths, verify_head_tests=args.verify_head_tests)
    if args.emit:
        print(json.dumps(build_map(), indent=2, sort_keys=True))
    if errors:
        print("\n".join(errors), file=sys.stderr)
        return 1
    if not args.emit:
        impact = build_map()
        groups: dict[str, int] = {}
        for entry in impact["paths"]:
            groups[entry["behavior"]] = groups.get(entry["behavior"], 0) + 1
        owner = sum(1 for entry in impact["paths"] if entry["owner_owned"])
        tests = sum(len(entry["affected_tests"]) for entry in impact["paths"])
        print(f"PR #{PULL_REQUEST} impact map is valid: {len(impact['paths'])} paths, "
              f"{len(groups)} behavior groups, {owner} owner-managed (analysis only), "
              f"{tests} affected test references")
        for name in sorted(groups):
            print(f"  {name}: {groups[name]}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
