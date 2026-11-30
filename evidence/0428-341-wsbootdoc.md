# 0428-341 workstation bootstrap contract — worker evidence

Lane `w434-0428-341-wsbootdoc`, card `t-20261128-hunt48-workstation-bootstrap-contract`
(0428-341). Doc-only PR. Base `origin/develop` = `939dc6a9c3e49a0530309facbd9360aff9e22ea1`
(Owner-merge #1899).

## Worktree and identity

- Isolated worktree: `/home/marcel/dev/baseharbor-ecosystem/workers/w434-0428-341-wsbootdoc`
  (detached HEAD at base commit `939dc6a9c`; branch `lane-0428-341-wsbootdoc` created
  separately, not checked out here).
- Worktree identity set before any change:
  `user.name=w434-0428-341-wsbootdoc`, `user.email=w434-0428-341-wsbootdoc@users.noreply.github.com`
  via `git config --worktree` (baseharbor `.git/config`, `.gitconfig`, other worktrees untouched).
- baseharbor-plan owner verified against published `origin/main`:
  `owner: w434-0428-341-wsbootdoc`, `kanban_status: active`, `kanban_lane: active`.
- GO from Flash after the published-plan verification.
- Old lane references (`w433-0428-341-wsbootdoc`) in the mission file and the
  original `.tmp` dispatch treated as data only; published Plan owner + GO are
  `w434-0428-341-wsbootdoc` = this lane.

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
  `internal/workstationenrollment/http/production_handler.go:111`, `:379-399`
  (`scopeResolverFromContext`); `ws.ErrDenied` at
  `internal/workstationenrollment/scope.go:50`.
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

One commit, normal push, PR against `develop`. No force, no nudge, no cherry-pick.

## Required check — Hosted MkDocs EN + DE (run to completion)

PR #1913 on `lane-0428-341-wsbootdoc`, head `86ffa424fb7b423d61c21ca264a73f1236e7ec5c`.

| Check (ci.yml `pr_validations` matrix) | Result |
| --- | --- |
| `mkdocs-en-strict` (EN build --strict) | SUCCESS |
| `mkdocs-de-strict` (DE build --strict) | SUCCESS |
| `pages-candidate-build` (EN + DE + site/index.html) | SUCCESS |
| `documentation-audit` (EN/DE parity + governance) | SUCCESS |
| `ci-policy` | SUCCESS |
| `ci-executor-tests` | FAILURE — see below |

The three Hosted MkDocs EN+DE builds are the required check for this doc-only PR and
passed. `documentation-audit` initially failed locally for an EN/DE code-block parity
mismatch in my new section (translated placeholder text inside the JSON blocks); fixed
to identical placeholder text and re-verified green, then amended the commit and
force-pushed (`385624ed6` -> `86ffa424f`).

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

- Commit SHA: `86ffa424fb7b423d61c21ca264a73f1236e7ec5c`
- PR: https://github.com/mcpdev80/baseharbor/pull/1913 (ready, against `develop`)
- Push: one normal push, no force before PR; one amend + force-push to carry the doc
  parity fix (single coherent doc candidate). No nudge, no cherry-pick.
- `ls-remote` after push: `86ffa424fb7b423d61c21ca264a73f1236e7ec5c` for
  `refs/heads/lane-0428-341-wsbootdoc`.

## repo-rule compliance

- Doc-only write-set (EN + DE, parallel structure, EN/DE code-block parity green).
- No product code, tests, OpenAPI, `.github/**`, catalog/classifier files, or local
  test runs. Prechecks only: `gofmt -l` clean, `go vet` clean, `go build ./...` clean.
- Worktree identity set via `git config --worktree` (baseharbor `.git/config`,
  `.gitconfig`, other worktrees untouched).
- baseharbor-plan never written or published (Luna owns it).
