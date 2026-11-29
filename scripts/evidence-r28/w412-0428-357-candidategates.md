# Card 0428-357 — candidate-only PR gates as blocking checks

Owner: `w412-0428-357-candidategates`
Branch: `lane-0428-357-candidategates`
Base head: `3e89acf29f36e23d1c6ee30686c300289d74c700` (origin/develop + codex/pr-ci-together-20261129)
Commit: `be2b8efb9` (local, unpushed — Owner integrates in Draft #1894)

## Contract
Card `tasks/t-20261129-candidate-only-pr-gates.md` (baseharbor-plan main). Candidate-only gates
run as real blocking checks on that same PR, additive to every trusted base-plan obligation.
Manifest-driven, fail-closed.

## File ownership
- Owned (implemented here):
  - `scripts/pr-candidate-advisory.py` — rewrite: drives candidate gates blocking through the manifest.
  - `scripts/pr-candidate-gate-checks.json` — candidate manifest, bootstrap `{id, runtime, checks}`.
  - `scripts/test_pr_candidate_advisory.py` — selection, executor mapping, output contract, fail-closed.
  - `scripts/pr-candidate-gate-dispatch.py` — typed dispatch helper (imported by advisory), in scope.
- NOT edited (Owner integration in same PR, per card): `scripts/pr-required-final.py`, `.github/**`.
  - `pr-required-final.py` change was reverted (scope halt Flash); `required-final`/`ci.yml` stay Owner-owned.
  - `required_validation_checks` unchanged (card: "not changed by this card").
- Adapted existing tests to the superseded-contract change: `scripts/test_pr_ci_fallback.py` (2 tests).

## Fail-closed rules enforced
- Manifest check kinds limited to `go_test`, `python_unittest`, `workflow_job`.
- Each check is a bounded typed Go package (`./path`) / Python `.py` module / concrete workflow-job ID.
- Dispatcher builds fixed arg vectors, validates package/module paths and exact test IDs, confirms each
  declared test exists and can run. Never evaluates candidate shell text.
- A gate first introduced by the PR has no base-registry entry by definition; not rejected for that reason.
- Missing target-base manifest = empty only for the one-time bootstrap. Malformed/duplicate/empty
  declarations, unsupported runtimes, missing tests, unmatched IDs fail closed.
- Base/union IDs de-duplicated in execution but remain in the exact required final set.

## Local regression evidence (run on commit `be2b8efb9`)
- Run 1 (`test_pr_ci_fallback` + `test_pr_candidate_advisory`): `Ran 42 tests ... OK` — 2 terminal runs.
- Run 2 (`test_ci_check_routes`): `Ran 17 tests ... OK`.
- Run 3 (`test_pr_gate_plan`): running terminal (100+ dots, no FAIL/ERROR); slow suite (go subprocess per test).

## CI routing (Owner wires in #1894)
- `test_pr_candidate_advisory.py` executes in `PR · Focused Python` and `PR · Validation · pr-planner-tests`
  (per card Required checks).
- Owner-integrated workflow/final-check jobs must require each candidate-only job on the exact head.
- `.github/**` wiring is Owner scope; lane reports the needed change to Flash (not implemented here).

## Outstanding / repo-rule compliance
- Branch not pushed; no PR yet — Owner integrates in Draft #1894.
- No Hosted-CI run yet (Owner triggers/observes; Eigenes-Run-Pflicht applies to Owner merge).
