# Evidence — 0428-309 · H-V38: pin unpinned Go base image in build-stage Dockerfile

- Card: `t-20261125-hunt38-go-base-pin-build-stage` (0428-309)
- Release: v0.4.28
- Repo: mcpdev80/baseharbor
- Lane: `w414-0428-309-gobasepin`
- Branch: `lane-0428-309-gobasepin`
- PR: **#1898** (base `develop`) — https://github.com/mcpdev80/baseharbor/pull/1898
- Hosted CI: `ci.yml` (CI · Source & Quality), PR-triggered against `develop`

## Change

File `deploy/control-plane/Dockerfile:1` — the only unpinnded image in the repo.
Pinned the Go build-stage base image to explicit tag + digest, matching the repo's
existing digest-pinning convention (all other runtime images already use `@sha256`).

```
- FROM golang:1.27-alpine AS build
+ FROM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
```

Build behavior unchanged: `go.mod/go.sum` copied, `go mod download`, then the same
`CGO_ENABLED=0 go build -trimpath ... ./cmd/baha`. Verified via local `docker build` (success).

## Digest source (reproducible)

`golang:1.27-alpine` manifest-list digest resolved from Docker Hub registry
`registry-1.docker.io/v2/library/golang/manifests/1.27-alpine` (anonymous token auth at
`https://auth.docker.io/token?service=registry.docker.io&repository=library/golang`),
confirmed by `docker pull golang:1.27-alpine` which reported

```
Digest: sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280
```

and the local image ID after pull is `sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280`.

Candidate base image for existing image regression is `golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280`.

## Required checks (Hosted CI) — exact SHA → check → trigger → run → outcome

**Authoritative head (current remote HEAD, `ls-remote` == HEAD):** `c2886fe2a1988fb63dc616f4cd89891d9cf4e534`

| SHA | Check / gate | Trigger | Run ID | Outcome |
|-----|--------------|---------|--------|---------|
| c2886fe2a198 (authoritative head) | ci.yml — PR · Go unit (cli-0/1/2/3, packages, owner) | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Validation · go-build | PR #1898 to `develop` | 46306891178 / job 141484340078 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Validation · go-vet | PR #1898 to `develop` | 46306891178 / job 141484340046 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Validation · ci-executor-tests | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Validation · ci-policy | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Validation · pr-planner-tests | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Validation · receipt-execution-tests | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Native gate plan | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Source format | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Trusted Plan | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR · Focused Python | PR #1898 to `develop` | 46306891178 | SUCCESS |
| c2886fe2a198 (authoritative head) | ci.yml — PR Selected Checks (aggregate) | PR #1898 to `develop` | 46306891178 | SUCCESS |

Run `46306891178` (head `c2886fe2a1988fb63dc616f4cd89891d9cf4e534`) is terminal
`completed`/`success`; zero failures, zero blockages. `ls-remote origin lane-0428-309-gobasepin`
== `c2886fe2a1988fb63dc616f4cd89891d9cf4e534`.

**Non-final historical runs (not authoritative; superseded by `46306891178`):**
Run `46305337413` (head `050ce68c33811d4b3bbdff1220b89432a10c62b3`) and run
`46306114523` (head `c0363072d`) both completed SUCCESS at the time, but their heads are
no longer the PR head and are not cited as the final candidate here.

## Test binding (select exactly one)

**normal (auto-discovered).** The change is a single Dockerfile `FROM` pin; there is
no Go product code. Affected Go unit/validation tests (`go-build`, `go-vet`,
`PR · Go unit *`) are package-discovered by CI `ci.yml` and ran green on the exact
candidate head. No new test, `REQUIRED_CLIENT_TESTS` entry, or check/catalog change is
introduced, and no CI workflow path/trigger or `scripts/pr-gate-plan.py` /
`scripts/release-requirements.json` is modified. No new CI framework.

## Scope compliance

In scope only: `deploy/control-plane/Dockerfile`. No `.github/**`, no `ci.yml`, no
product logic, no release files. Verified by `git diff` — single line change in one
Dockerfile.

## Commit identity / branch

Branch `lane-0428-309-gobasepin`, commit `050ce68c33` authored by
`w414-0428-309-gobasepin <w414-0428-309-gobasepin@users.noreply.github.com>`.
Branch pushed to remote `mcpdev80/baseharbor` (origin). No force-push of others' work.

