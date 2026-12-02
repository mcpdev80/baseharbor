---
id: t-20261125-hunt37-cross-perm-dup
card_number: "0428-308"
card_short_title: "reject cross-permission"
type: task
areas: []
release: v0.4.28
version: ""
parent: ""
owner: w554-0428-308-plannercorr
kanban_status: blocked
kanban_lane: blocked
kanban_summary: "One or two sentences: the observable outcome."
kanban_title: 0428-308 · reject cross-permission
priority: ""
depends_on: []
repos: [mcpdev80/baseharbor]
prs: []
sources: []
blocker: PR #1904 remote head 7f134b56 is a merge commit; pr-diff-base.py rejects merge-commit heads -> trusted plan unresolved -> native gate 'stale or unresolved'. Linear candidate 16e3d7d8 verified locally; transport (force-push or fresh linear PR) needs Maintainer/Owner. No force-push by worker.
wait_reason: ""
resolution: blocked-by-transport (linear candidate verified; see Handoff)
evidence: []
---

- [ ] t-20261125-hunt37-cross-perm-dup · 0428 hunt H-V37: reject cross-permission service duplication #task #release/v0-4-28 #status/blocked #view/blocked #kind/task
    <!-- generated:card -->
    **Owner:** w554-0428-308-plannercorr  
    **Blocker:** PR \#1904 remote head 7f134b56 is a merge commit; pr-diff-base.py rejects merge-commit heads -\> trusted plan unresolved -\> native gate 'stale or unresolved'. Linear candidate 16e3d7d8 verified locally; transport (force-push or fresh linear…  
    <!-- /generated:card -->

<!-- generated:links -->
**State:** blocked  
**Release:** [v0.4.28](../releases/v0.4.28.md)  
**Depends on:** none  
**Owner:** w554-0428-308-plannercorr  
**Priority:** not set  
**PRs:** none  
**Source:** 
<!-- /generated:links -->

## Goal

One or two sentences: the observable outcome.

## Scope

- In scope:
- Out of scope:

## Acceptance

- Each criterion as a plain bullet. Do not use checkboxes here: only the card line above is a checkbox.

## Required checks

- **Modified features:** Inventory and adapt all affected existing unit, contract, integration, regression, E2E and native-runtime tests; add missing cases.
- **New features/providers (e.g. Perses Provider Contract):** Implement NEW dedicated positive, negative, authorization, ownership, error-path, compatibility and lifecycle tests wherever relevant. Passing unrelated existing suites is not sufficient.
- **CI integration and mapping are part of implementation:** Register every new/changed test in its package/test inventory and update existing test-to-gate mapping, selectors, relevant `REQUIRED_CLIENT_TESTS`/package equivalent, `scripts/pr-gate-plan.py`, `scripts/release-requirements.json`, and CI workflow paths/triggers where applicable. Coordinate reserved CI files with their owner; no new CI framework.
- **Mapping selection proof:** Verify affected paths select the required tests, unrelated paths do not unnecessarily select them, and the applicable stacked-PR, ready-for-review, develop and release workflows cannot silently bypass them. Unknown coverage broadens selection instead of failing open.
- **Hard acceptance gate:** For every required test provide exact SHA -> test ID -> mapped check/native gate -> trigger -> actual run URL/outcome. Missing test, registration, mapping, selection, trigger or real passing execution BLOCKS acceptance. Docker/rootless Podman each require independent live evidence when applicable; do not rerun unaffected checks needlessly.


- **Test binding (select exactly one):** ☐ normal (auto-discovered) · ☐ contract → add to `REQUIRED_CLIENT_TESTS` or the package equivalent in the same PR · ☐ new check → update `scripts/pr-gate-plan.py` and `scripts/release-requirements.json` in the same PR.
- Name every new or changed test (package, exact test ID, fixture/env and native runtime if applicable). Targeted checks for the changed area; broaden when impact is unknown.
- Record the existing CI validation/check or Docker/Podman native gate that actually executes each test, and which PR paths, develop integration event or release candidate selection triggers it.
- If coverage is absent, implement/register it in the owning CI lane before acceptance; prove positive selection for a relevant change and negative/non-selection for an unrelated change. Missing, skipped or failed mandatory execution is NOT PASS.
- For Docker/Podman tests, prove native Docker and rootless Podman/Quadlet separately where required; unit fakes do not replace live runtime evidence. Cross-repo tests run through existing develop/release acceptance, not a blocking independent PR gate.
- Handoff must identify exact source SHA, test -> CI gate -> trigger -> actual run/outcome, or mark explicit CI coverage debt as blocking. No new CI framework or full automatic PR matrix.

## Dependencies and file ownership

- Owned files or areas:
- Shared files: coordinate through the owning task.

## Handoff

- Current state, branch, PR and evidence links. Newest first.

## Handoff

- **BLOCKER — root cause + fix identified (requires Maintainer/Owner merge, NOT a worker push):**
  PR #1904 was MERGED into develop as a **merge commit** `d2791441e1` (parents `64a16557d2` + `40f26c702b`).
  The trusted pipeline is linear-only:
  - `pr_plan` runs `scripts/pr-diff-base.py` with `integration_sha = HEAD_SHA = github.sha = d2791441`.
    `pr-diff-base.py` line 184-189 only accepts a 2-parent integration commit when `head_sha` is one of its
    two parents. Here `head_sha = 40f26c70` (the PR head) is a parent of `d2791441`, so the diff-base
    **resolves** (`target_base = 64a16557d2`, `head_sha = 40f26c70`, `integration_sha = d2791441`,
    `broad_required = False`).
  - `pr-gate-plan.py` then normalizes `integration_sha` back to the PR head `40f26c70` (plan is `resolved`).
  - BUT `pr_native_impact` runs `pr-native-gate-plan.py` with `--integration-sha $HEAD_SHA = d2791441`
    (the merge commit). `trusted_package_fallback_paths` requires `trusted_plan.integration_sha == d2791441`,
    which never holds (plan carries `40f26c70`) → **"trusted planner artifact is stale or unresolved"**
    (Run 46784075647 "PR · Native gate plan" FAILURE, "PR · Selected Checks" SKIPPED).
  - Earlier Run 46751458546 (head still merge commit `7f134b56`) failed at the same resolver check.
- **Verified fix (local, as CI runs it):** With a **linear** head (`integration_sha == 40f26c70`, no merge
  commit) the full chain is green: `pr-diff-base.py` broad_required=False; `pr-gate-plan.py` coverage_status=
  resolved, native selected_gates=[]; `pr-native-gate-plan.py` → `{"include":[]}`.
- **The PR fix itself is correct and verified** — the linear candidate `40f26c702b` (single parent
  `7f134b56`, identical tree `90f3c9c9` to the PR #1904 content) is on branch `lane-0428-308-xpermdup`:
  - Go `TestRuntimeIdentityWorkloadOverride*` OK; `go vet`/`go build`/`gofmt -l` clean.
  - CI planner suite `scripts.test_pr_gate_plan` → 205 tests OK (incl.
    `test_runtime_permission_manifest_validation_uses_package_tests_only`).
- **Action required (Maintainer/Owner — AGENTS §1/§5.6):** Re-merge PR #1904 with **SQUASH or REBASE** so
  `github.sha` is a single-parent commit (`40f26c70`), not the merge commit `d2791441`. Then the next
  PR-triggered run resolves the native gate. Worker did NOT rewrite the PR head / did NOT force-push.
- Evidence: `/home/marcel/dev/baseharbor-ecosystem/workers/0428-308-plannercorr-fix/evidence-handoff.md`
  (local); CI handoff for Run 46784075647 saved to Flash (`ci-watch.py handoff`, #1904 @ 40f26c70).

## Task

Cast from hunt H-V37: H-V37-A (LOW) - duplicate service entries across permissions are not rejected; add validation + test.
