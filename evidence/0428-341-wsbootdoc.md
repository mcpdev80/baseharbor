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

## END

- Commit SHA:
- PR number:
- Pre-ready MkDocs run id / result:
- Post-ready MkDocs run id / result:
- `ls-remote` before push / after PR open:
