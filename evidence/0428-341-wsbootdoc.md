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

## r3 final binding (exact-head candidate + run)

PR #1913 final exact-head candidate =
`049e5605dfa32cf21da356f986c4ad710bfd72f8`, parent `a41a9abf7a2c11d78c44966ddafba344d5245546`,
base `939dc6a9c3e49a0530309facbd9360aff9e22ea1`. This is the massgeblichen (authoritative)
candidate for card 0428-341 r3. The final run on this exact head is Hosted run
`46398462951` (completed/SUCCESS at `049e5605...`): `mkdocs-en-strict`, `mkdocs-de-strict`,
`pages-candidate-build`, `documentation-audit`, `ci-policy`, `ci-executor-tests`, and
PR Selected Checks all report SUCCESS on `049e5605...`. It supersedes the earlier exact-head
run `46390216307` on `6feae166c2` (the intermediate corrected candidate).

## r5 final correction (exact-head candidate + run)

Lane `w443-0428-341-finalfix` (Luna-Disposition h802). Doc-only DE correction on the
existing PR #1913 branch `lane-0428-341-wsbootdoc`, exact head
`2ed97ac7a459b1abba35937e6be415f79c3fa8d1` (parent `ba5fa6fbd`, base `939dc6a9c3`).
This is a forward commit on top of the r3 candidate `049e5605...`, i.e. the r3 pair
below remains the r3 binding and is untouched.

Exact-head candidate = `2ed97ac7a459b1abba35937e6be415f79c3fa8d1`, base
`939dc6a9c3e49a0530309facbd9360aff9e22ea1`. The r5 forward commit is
`6893835e6840cfbc887c537f88ab00d20f40ccb7` on top of `2ed97ac7a4`. The final run on
this exact r5 head is Hosted run `46416442749` (completed/SUCCESS at `6893835e6...`):
`mkdocs-en-strict`, `mkdocs-de-strict`, `pages-candidate-build`, `documentation-audit`
all SUCCESS on `6893835e6...` (run https://github.com/mcpdev80/baseharbor/actions/runs/46416442749).
The pre-correction exact-head run `46408846731` (completed/SUCCESS on `2ed97ac7a4`) is the
r4 binding and remains valid; it does not cover the r5 text corrections.

Write-set (DE only, two files):
- `docs/de/how-to/operator-api.md` — r5 corrections D1–D5 from the Codex verdict
  `coordinator/evidence/handoff-2026-11-30/0428-341-codex-verdict-r5.md`:
  - D1 ~L318: `nicht-authenziierte` → `nicht authenziierte` (Getrenntschreibung).
  - D2 ~L218-219: `hinter dem … Tenant-Middleware` → `hinter der … Tenant-Middleware`
    (correct feminine article for `die Middleware`).
  - D3 ~L222-223: redundant `Managed-Core-Standardsetzung setzt` →
    `Managed-Core-Standardsetzung betrifft`.
  - D4 ~L292-293: `erneute Vorstellung des Grants` → `erneute Einlösung des Grants`
    (idiomatic redemption phrasing).
  - D5 ~L316: `Einlösung von Scope- oder Grant-Autorisierung` →
    `Einlösung der Scope- oder Grant-Autorisierung`.
  - Plus a full German-language pass (no content change).
- `evidence/0428-341-wsbootdoc.md` — this file (r3 pair preserved verbatim; r5 section added).

## r6 final binding (exact-head candidate + run)

Lane `w445-0428-341-bundle` (Luna-Disposition h825). Doc-only DE + evidence
correction on the existing PR #1913 branch `lane-0428-341-wsbootdoc`, exact head
`4904ad2d599055463998f718ba4c084c69c28b47` (parent `6893835e6...`, base `939dc6a9c3`).
This is a forward commit on top of the r5 candidate `6893835e6...`, i.e. the r3 and
r5 pairs below remain untouched and stay as their respective bindings.

Exact-head candidate = `4904ad2d599055463998f718ba4c084c69c28b47`, base
`939dc6a9c3e49a0530309facbd9360aff9e22ea1`. The final run on this exact r6 head is
Hosted run `46417823427` (completed/SUCCESS at `4904ad2d5...`): `mkdocs-en-strict`,
`mkdocs-de-strict`, `pages-candidate-build`, `documentation-audit`, `ci-policy`,
`ci-executor-tests`, and `PR Selected Checks` all report SUCCESS on
`4904ad2d5...`. The r6 correction fixes the evidence typo `nicht authenfzierte` ->
`nicht authentifizierte` (r6 finding 2), adds the managed-Core start sets the activation
variable (r6 finding 3), and makes the scope/grant redemption unambiguous (r6 finding
3), while the historical r3 pair `049e5605...`/Run `46398462951` and r5 pair
`6893835e6...`/Run `46416442749` remain standing.

## r7 final binding (exact-head candidate + run)

Lane `w448-0428-341-finalr7` (Luna-Disposition h864 zu r7). Doc-only DE + evidence
correction on the existing PR #1913 branch `lane-0428-341-wsbootdoc`, exact head
`c5a54b5d0f8aa228ec73d0ce1aad064a82d31d70` (base `939dc6a9c3`). This is a forward
commit on top of the r6 candidate `4904ad2d5...`, i.e. the r3, r5 and r6 pairs below
remain untouched and stay as their respective bindings.

Exact-head candidate = `c5a54b5d0f8aa228ec73d0ce1aad064a82d31d70`, base
`939dc6a9c3e49a0530309facbd9360aff9e22ea1`. The final run on this exact r7 head is
Hosted run `46423107106` (completed/SUCCESS at `c5a54b5d0...`): `mkdocs-en-strict`,
`mkdocs-de-strict`, `pages-candidate-build`, `documentation-audit`, `ci-policy`,
`ci-executor-tests`, and `PR Selected Checks` all report SUCCESS on
`c5a54b5d0...`. The r7 correction fixes the evidence typo result `nicht authenfzierte`
-> `nicht authentifizierte` (r7 finding 1), makes the scope/grant failure unambiguous as
"scope resolution fails or grant creation fails" (r7 finding 2), removes the redundant
"Managed-Core-Standardsetzung betrifft" lead-in at the DE activation bullet (r7 finding
2), and translates the English "Persistence der Instanz" into the German "Datenpersistenz
der Instanz" (r7 finding 2), while the historical r3/r5/r6 pairs and the
force-push chronology remain standing. The final SHA->required-run pair is documented in
plan and the next r8 verdict; there is no evidence-only follow-up commit for this
worker's own new head (r7 finding 4).

## Push / PR

- R5 forward-commit SHA: `6893835e6840cfbc887c537f88ab00d20f40ccb7`
  (on top of r4 head `2ed97ac7a459b1abba35937e6be415f79c3fa8d1`, base `939dc6a9c`).
- PR: https://github.com/mcpdev80/baseharbor/pull/1913 (ready, against `develop`)
- Push: one normal push to `lane-0428-341-wsbootdoc` (2ed97ac7a..6893835e6), no
  force, no amend, no cherry-pick. `ls-remote` after push confirms
  `refs/heads/lane-0428-341-wsbootdoc` = `6893835e6...`.
- CI run on the exact r5 head `6893835e6`: Hosted run `46416442749` (completed/SUCCESS):
  `mkdocs-en-strict`, `mkdocs-de-strict`, `pages-candidate-build`, `documentation-audit`,
  `ci-executor-tests`, `ci-policy`, `native/docker/onboarding`,
  `native/podman/workstation-onboarding`, `PR Selected Checks` all SUCCESS.
  https://github.com/mcpdev80/baseharbor/actions/runs/46416442749
- PR timeline (GitHub): PR opened `2026-11-30T08:27:11Z`; `head_ref_force_pushed`
  event at `08:32:09Z` (actor `mcpdev80`), pointing to `86ffa424...`. The
  superseded commit `385624ed6dcfa952cf2c69aeeb9d6afdf3d94081` and its replacement
  `86ffa424...` share parent `939dc6a9...` and touch the same three paths; the
  content delta is limited to making JSON example placeholders language-neutral.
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
