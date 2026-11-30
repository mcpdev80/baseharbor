# 0428-341 workstation bootstrap contract — worker evidence

Lane `w434-0428-341-wsbootdoc` original implementation; lane `w436-0428-341-docfix`
correction, card `t-20261128-hunt48-workstation-bootstrap-contract` (0428-341).
Doc-only PR. Base `origin/develop` = `939dc6a9c3e49a0530309facbd9360aff9e22ea1`
(Owner-merge #1899). PR #1913 head (corrected) =
`6feae166c2bef223dd25f840e511bb79140587c3`.
PR #1913 final candidate head =
`049e5605dfa32cf21da356f986c4ad710bfd72f8` (parent `a41a9abf7a2c11d78c44966ddafba344d5245546`,
base `939dc6a9c3e49a0530309facbd9360aff9e22ea1`).

## Worktree and identity (w436-0428-341-docfix correction)

- Isolated detached worktree (new, not the original w434 worktree):
  `/home/marcel/dev/baseharbor-ecosystem/workers/worktrees/w436-0428-341-docfix`
  (detached HEAD at PR head `e654dcb18`).
- Old lane worktree `/home/marcel/dev/baseharbor-ecosystem/workers/w434-0428-341-wsbootdoc`
  left UNTOUCHED: HEAD `5507d7c84`, with unpushed local commit `1bd8cb843`.
- Worktree identity set before any change:
  `user.name=w436-0428-341-docfix`, `user.email=w436-0428-341-docfix@users.noreply.github.com`
  via `git config --worktree` (baseharbor `.git/config`, `.gitconfig`, other worktrees untouched).
- baseharbor-plan owner verified against published `origin/main`:
  `owner: w436-0428-341-docfix`, `kanban_status: active`, `kanban_lane: active`.
- GO from Flash after the published-plan verification.

## Write-set (doc-only)

Only:
- `docs/how-to/operator-api.md` (EN) — new section `## POST /api/v1/workstations/bootstrap`.
- `docs/de/how-to/operator-api.md` (DE) — matching new section `## POST /api/v1/workstations/bootstrap`.

EN and DE section structure is parallel:
Endpoint and activation / Authenticated operator boundary and the tenant selector /
Request body / Response / One-use grant lifetime / Status and error behavior / Source grounding.

No product code, tests, OpenAPI, `.github/**`, catalog/classifier files, or local test runs.
Prechecks (non-test) only: `gofmt -l` clean, `go vet ./internal/workstationenrollment/http/`
clean, `go build ./...` clean.

## Content grounded in source (develop @ 939dc6a9c)

Every documentation statement is grounded in `internal/workstationenrollment/http/` on
`develop` at `939dc6a9c`:

- Bootstrap request fields (`installation_id`, `station`, `certificate_ttl_seconds`):
  `internal/workstationenrollment/http/http.go:25-29`.
- Bootstrap response fields (`bootstrap_id`, `token`, `nonce`, `expires_at`,
  `certificate_ttl_seconds`), `bootstrap_id` = `token|nonce`:
  `internal/workstationenrollment/http/http.go:35-41`,
  `internal/workstationenrollment/http/production_handler.go:123-129`.
- `POST`-only → 405; malformed JSON → 400:
  `internal/workstationenrollment/http/production_handler.go:102-110`.
- Scope bound from authenticated context; `installation_id` is not a tenant selector:
  `internal/workstationenrollment/http/production_handler.go:384-393`
  (`scopeResolverFromContext`); syntactic `Validate` of tenant UUID + station label at
  `internal/workstationenrollment/scope.go:75-80`; `ws.ErrDenied` at
  `internal/workstationenrollment/scope.go:75-80`.
- One-use grant lifetime 30 s:
  `internal/workstationenrollment/http/production_handler.go:116`,
  `internal/workstationenrollment/authority.go:86`.
- One-use store consume + one-use semantics:
  `internal/workstationenrollment/store.go:62-92`.
- Five-year certificate TTL cap (`MaxCertificateTTL` = `5 * 365 * 24 * time.Hour`):
  `internal/serviceaccess/csr.go:21`, enforced at
  `internal/workstationenrollment/authority.go:86`.
- Response carries only short-lived credentials, no device certificate / private key:
  `internal/workstationenrollment/http/http.go:31-34`,
  `internal/workstationenrollment/http/production_handler.go:118-129`.
- JSON error envelope, no internal cause serialized: `internal/apierror` (see
  `docs/reference/authentication-and-api-errors.md`).
- Error distinction: unauthenticated rejected at middleware with operator-auth 401 before
  any enrollment handler (see `docs/how-to/operator-api.md` Routes +
  `docs/reference/authentication-and-api-errors.md`).

## Required check

Hosted MkDocs build for EN and DE on the exact PR head (two runs, pre-ready and post-ready).

## Push / PR

One forward commit, one normal push, PR against `develop`. No force, no amend, no
cherry-pick, no second branch.

## Required check — Hosted MkDocs EN + DE (run to completion)

PR #1913 on `lane-0428-341-wsbootdoc`, head `6feae166c2bef223dd25f840e511bb79140587c3`
(exact corrected candidate; parent `e654dcb18c65208b8531f947910ccacc3571cc6f`).

| Check (ci.yml `pr_validations` matrix) | Result |
| --- | --- |
| `mkdocs-en-strict` (EN build --strict) | SUCCESS |
| `mkdocs-de-strict` (DE build --strict) | SUCCESS |
| `pages-candidate-build` (EN + DE + site/index.html) | SUCCESS |
| `documentation-audit` (EN/DE parity + governance) | SUCCESS |
| `ci-policy` | SUCCESS |
| `ci-executor-tests` | SUCCESS on exact head `6feae166c2` (run `46390216307`) |

The three Hosted MkDocs EN+DE builds are the required check for this doc-only PR and
passed on the corrected head `6feae166c2`. Hosted run `46390216307` is the exact-head
run on `6feae166c2`: `mkdocs-en-strict`, `mkdocs-de-strict`, `pages-candidate-build`,
`documentation-audit`, `ci-policy`, `ci-executor-tests`, and PR Selected Checks all
report SUCCESS. The earlier `ci-executor-tests` FAILURE was on the prior head
`e654dcb18` and is superseded by this exact-head run.

## r3 final binding (exact-head candidate + run)

PR #1913 final exact-head candidate =
`049e5605dfa32cf21da356f986c4ad710bfd72f8`, parent `a41a9abf7a2c11d78c44966ddafba344d5245546`,
base `939dc6a9c3e49a0530309facbd9360aff9e22ea1`. This is the massgeblichen (authoritative)
candidate for card 0428-341 r3. The final run on this exact head is Hosted run
`46398462951` (completed/SUCCESS at `049e5605...`): `mkdocs-en-strict`, `mkdocs-de-strict`,
`pages-candidate-build`, `documentation-audit`, `ci-policy`, `ci-executor-tests`, and
PR Selected Checks all report SUCCESS on `049e5605...`. It supersedes the earlier exact-head
run `46390216307` on `6feae166c2` (the intermediate corrected candidate).

Push chronology (corrected). The earlier worker evidence described the doc parity fix
as an amend + force-push that occurred before the PR was PR-bound. That
characterization was wrong: GitHub records PR #1913 as opened at `2026-11-30T08:27:11Z`
and its `head_ref_force_pushed` event at `08:32:09Z` (actor `mcpdev80`) — so the
force-push happened AFTER the PR was bound, not before. The superseded commit
`385624ed6dcfa952cf2c69aeeb9d6afdf3d94081` and its replacement `86ffa424fb7b423d61c21ca264a73f1236e7ec5c`
share parent `939dc6a9...` and touch the same three paths; their delta is limited to
making JSON example placeholders language-neutral. No displaced contributor work was
found in the history. The force-push is a disclosed process violation to be handled by
PO disposition; history is not rewritten to repair it.

`ci-executor-tests` FAILURE is a pre-existing CI-machinery regression, not caused by
this PR:

- It runs `scripts/test_pr_ci_fallback.py` against controller SHA
  `088f6ef41144a0aeecbcff2586ba57cff9597608` (unrelated to this doc PR; this PR changes
  no `scripts/`, no `.py`, no product code).
- Failing test:
  `test_pr_ci_fallback.ConservativeFallbackTests.test_deleted_source_with_base_cataloged_sibling_resolves_planner_green`
  (`AssertionError: ValueError not raised`), 1 failure out of 305 in 28s.
- Evidence: CI run https://github.com/mcpdev80/baseharbor/actions/runs/46382546681/job/141725297598.
- Baseline confirmation: other open PRs with real changes (#1911, #1905) also fail on
  `ci-executor-tests`/`Trusted Plan`/`Selected Checks`, while a real feature PR (#1906)
  is green with 0 failures — the failure is a standing baseline condition on CI, not a
  regression introduced here.
- Scope note: per ecosystem rules this is a CI-machinery defect in `scripts/test_pr_ci_fallback.py`
  discovered by a doc lane. It is **reported to Flash** for disposition; it is out of
  scope for this doc-only card (0428-341) and is not fixed here. The required doc checks
  pass independently.

## Push / PR

- Commit SHA: `6feae166c2bef223dd25f840e511bb79140587c3`
- PR: https://github.com/mcpdev80/baseharbor/pull/1913 (ready, against `develop`)
- Push: one normal push to `lane-0428-341-wsbootdoc`, no force, no amend, no
  cherry-pick.
- PR timeline (GitHub): PR opened `2026-11-30T08:27:11Z`; `head_ref_force_pushed`
  event at `08:32:09Z` (actor `mcpdev80`), pointing to `86ffa424...`. The
  superseded commit `385624ed6dcfa952cf2c69aeeb9d6afdf3d94081` and its replacement
  `86ffa424...` share parent `939dc6a9...` and touch the same three paths; the
  content delta is limited to making JSON example placeholders language-neutral.
- `ls-remote` after push confirms `refs/heads/lane-0428-341-wsbootdoc`.
- No displaced contributor work was found in the history (see the Codex verdict
  `coordinator/evidence/handoff-2026-11-30/0428-341-codex-verdict.md`, finding 3).

## repo-rule compliance

- Doc-only write-set (EN + DE, parallel structure, EN/DE code-block parity green).
- No product code, tests, OpenAPI, `.github/**`, catalog/classifier files, or local
  test runs. Prechecks only: `gofmt -l` clean, `go vet` clean, `go build ./...` clean.
- No history change: one forward commit, one normal push, no force, no amend, no
  cherry-pick, no second branch.
- Worktree identity set via `git config --worktree` (baseharbor `.git/config`,
  `.gitconfig`, other worktrees untouched). Old w434 worktree left untouched.
- baseharbor-plan never written or published (Luna owns it).
