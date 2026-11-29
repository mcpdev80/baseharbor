#!/usr/bin/env python3
"""Machine-readable impact map for card 0428-356 (impact-only policy h263).

Inventory basis: the complete changed-file list of Draft PR #1894 at head
d1f3c3233b65d4babe38c326e029c0d5928a1097 (`gh pr diff 1894 --name-only`, 21
paths, verified 2026-11-29).  Every changed path is grouped by behavior and
mapped to its directly affected focused tests, the actual blocking PR
check/context, the trusted requirement source, the trigger, and the
rationale.  This file carries no executable selection logic; it is the
reviewable record required by the card.  Unrelated Area, Native, release and
journey checks are excluded, and no catalog-wide (58+15) fallback is used.
Owner-owned workflow/final-check paths are listed for analysis without the
worker taking ownership of or editing them.
"""
PR_HEAD = "d1f3c3233b65d4babe38c326e029c0d5928a1097"

IMPACT_MAP = [
    {
        "behavior": "union candidate-advisory gate claim validation",
        "paths": ["scripts/pr-candidate-advisory.py"],
        "tests": [
            "scripts.test_pr_ci_fallback.test_advisory_delta_runs_new_or_changed_commands_not_owner_text",
            "scripts.test_pr_ci_fallback.test_candidate_advisory_executes_and_reports_each_candidate_command",
        ],
        "checks": ["PR · Focused Python", "PR · Validation · pr-planner-tests"],
        "source": "ci-fast-check.sh unittest list (scripts.test_pr_ci_fallback)",
        "trigger": "candidate diff touches scripts/pr-candidate-advisory.py",
        "rationale": "Advisory delta stays claim-only and executes candidate commands per candidate run; covered by the named planner regressions.",
    },
    {
        "behavior": "diff-base selection for stacked/lane targets",
        "paths": ["scripts/test_pr_diff_base.py"],
        "tests": ["scripts.test_pr_diff_base"],
        "checks": ["PR · Focused Python"],
        "source": ".github/workflows/ci.yml pr_focused step list (Owner-owned)",
        "trigger": "candidate diff touches scripts/pr-diff-base.py or scripts/test_pr_diff_base.py",
        "rationale": "The stacked-target coverage is itself the regression for its selector behavior.",
    },
    {
        "behavior": "focused union executor registry, stage and matrix",
        "paths": [
            "scripts/pr-union-executors.py",
            "scripts/pr-stage-boundary.py",
            "scripts/pr-selected-runtime-matrix.py",
            "scripts/pr-focused-union-gate.sh",
            "scripts/pr-union-adoption-legacy-guard.sh",
            "scripts/test_pr_focused_union_gate.py",
            "scripts/test_pr_stage_boundary.py",
            "scripts/test_pr_selected_runtime_matrix.py",
        ],
        "tests": [
            "scripts.test_pr_focused_union_gate",
            "scripts.test_pr_stage_boundary",
            "scripts.test_pr_selected_runtime_matrix",
            "scripts.test_pr_focused_union_gate.test_union_executor_matrix_emits_extra_include_schema",
        ],
        "checks": ["PR · Focused Python", "PR · Validation · pr-planner-tests"],
        "source": "scripts/ci-fast-check.sh unittest list; .github/workflows/ci.yml pr_focused (Owner-owned)",
        "trigger": "candidate diff touches scripts/pr-union*|pr-stage-boundary*|pr-selected-runtime-matrix*|pr-focused-union-gate*|test_pr_focused_union_gate*",
        "rationale": "Selector, stage, matrix and runner behavior is proven by its own regressions; the adopted runtime-matrix fixture fix (7e421f3ae) keeps the trusted-registry load path covered. The removed --union 58+15 mass-selection route and the retained extra_include handoff (Owner h263/h293 impact-only decision) are covered by the extra_include schema test. No area/native matrix is selected by these files.",
    },
    {
        "behavior": "planner, candidate advisory and native floor",
        "paths": [
            "scripts/pr-gate-plan.py",
            "scripts/validate-pr-gate-coverage.py",
            "scripts/pr-native-gate-plan.py",
            "scripts/test_pr_ci_fallback.py",
            "scripts/test_pr_native_gate_plan.py",
            "scripts/test_ci_check_routes.py",
        ],
        "tests": [
            "scripts.test_pr_ci_fallback",
            "scripts.test_pr_native_gate_plan",
            "scripts.test_ci_check_routes",
        ],
        "checks": ["PR · Focused Python", "PR · Validation · pr-planner-tests"],
        "source": "Owner-owned planner/validator files (out of worker scope); ci-fast-check.sh + ci.yml pr_focused define the contexts",
        "trigger": "same candidate diff (scripts/** planner and route files)",
        "rationale": "Planner/native-floor/advisory regressions run in the focused Python contexts; test_ci_check_routes.py covers the new union-route table entries. Catalog-wide fallback is intentionally not selected (h263).",
    },
    {
        "behavior": "final acceptance verification",
        "paths": [
            "scripts/pr-required-final.py",
            "scripts/test_pr_required_final.py",
        ],
        "tests": ["scripts.test_pr_required_final", "scripts.test_pr_diff_base"],
        "checks": ["PR · Focused Python", "PR · Validation · pr-planner-tests", "PR Selected Checks"],
        "source": "Owner-owned final verifier (.github/workflows/ci.yml pr_selected_final); required-context list is Owner-confirmed",
        "trigger": "candidate diff touches scripts/pr-required-final.py|scripts/test_pr_*",
        "rationale": "Final-check behavior (expected_executors/union floor enforcement) is proven by its regressions; PR Selected Checks blocks on the integrated head once non-draft.",
    },
    {
        "behavior": "workflow wiring and documentation",
        "paths": [
            ".github/workflows/ci.yml",
            "docs/DEVELOPMENT_GUIDELINES.md",
            "docs/de/DEVELOPMENT_GUIDELINES.md",
        ],
        "tests": [],
        "checks": ["Workflow policy", "PR · Source format"],
        "source": ".github/** is Owner-owned; docs require only format/parity checks (ci-workflow-policy.sh, source format job)",
        "trigger": "workflow/docs paths in candidate diff",
        "rationale": "No worker-owned regression applies: the Owner wires and proves the blocking jobs; docs changes are covered by the source-format policy check only (no direct test file exists for these paths; mapping is by check, not by invented test).",
    },
    {
        "behavior": "this impact map itself",
        "paths": ["scripts/pr-union-impact-map.py"],
        "tests": [],
        "checks": ["PR · Focused Python"],
        "source": "card 0428-356 acceptance: machine-readable reviewable map file",
        "trigger": "documentation-only file; executed nowhere in CI",
        "rationale": "Reviewed as data; the focused Python context runs it only when a future selector consumes it (none today). No direct regression exists; the map is the audit artifact itself.",
    },
]

UNRESOLVED_GAPS = [
    "integration/{docker,podman}/remote-target and integration/static/live-console: "
    "required_for lists v0.4.23-v0.4.26 only (scripts/release-requirements.json); "
    "not active for v0.4.27/28; no trusted source->gate coverage rows and no PR-safe "
    "executor exist. Reported fail-closed as a gap per the card; never selected as "
    "PR evidence and no coverage rows added.",
    "Blocking workflow wiring for the pr_focused_union_gate/expected_executors "
    "contexts on the exact non-Draft head: Owner-owned (.github/**). Hosted matrix "
    "remains off until the Owner integrates #1894 as non-draft (h293).",
]


def main():
    print("PR head:", PR_HEAD)
    for entry in IMPACT_MAP:
        print("group:", entry["behavior"])
        for path in entry["paths"]:
            print("  path:", path)
        for test in entry["tests"]:
            print("  test:", test)
        for check in entry["checks"]:
            print("  check:", check)
    for gap in UNRESOLVED_GAPS:
        print("gap:", gap)


if __name__ == "__main__":
    main()

