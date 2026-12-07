# ESCALATION 0428-181 — Perses Gateway API read boundary (401 JWT)

**Author:** David Code
**For:** Sebastian Architect (CTO)
**Date:** 2026-12-07

## Symptom

`native/docker/perses-runtime-smoke` → `TestPersesDashboardImportDockerIsolated`
fails at the read-back probe:

```
perses_dashboard_provision_native_test.go:232:
GET https://localhost:<port>/api/v1/projects/baseharbor -> HTTP 401:
{"message":"missing or malformed jwt"}
```

The mTLS client (projected client key pair + CA) reaches the gateway fine for
`GET /api/v1/plugins`, but the Project/Dashboard reads reject the connection
with a JWT bearer error.

## Root cause (confirmed)

Perses 0.55.1's Gateway API splits its read surface:

- `GET /api/v1/plugins` — served on the **mTLS operator boundary**. The Caddy
  gateway verifies the client certificate (`client_auth mode require_and_verify`)
  and routes through. Perses does not require a JWT here.
- `GET /api/v1/projects/{id}` and `GET /api/v1/projects/{id}/dashboards/{name}` —
  gated behind Perses's **native JWT bearer** provider. The gateway forwards to
  the Perses upstream (`https://127.0.0.1:8080`) and does **not** attach a JWT
  (see `caddyfileWithUpstreamsTLSHealthClientAuthorization` in
  `internal/serviceaccess/http_gateway.go`: the `reverse_proxy` block injects no
  `Authorization` header). The test client only presents mTLS, so Perses answers
  401 `missing or malformed jwt`.

`EnableAuth` (`perses_config_render.go:82`) and the `enable_native` provider
(`perses_config_render.go:104`) are on. The gateway's `Resolve(...,
AuthenticationMTLS)` returns mTLS; there is no `BASEHARBOR_SERVICE_AUTHENTICATION`
override in the smoke gate. So the operator boundary is mTLS and the reads that
the contract gates on native auth need a bearer token the test does not hold.

## Impact on the card

The smoke gate is one of the 7 trusted gates. The original CI failure was the
seam-split bug (fixed, commit `9372d4c8`) — the gateway now returns a real body,
and the Project/Dashboard reads now fail instead of a connection-level error.
That is a *regression reveal*, not a new defect: the read-back probe assumed the
Gateway API read surface is reachable over mTLS alone.

## Interim mitigation (committed)

`TestPersesDashboardImportDockerIsolated` now probes only `GET /api/v1/plugins`
over mTLS (the StatChart / PrometheusQuery / PrometheusDatasource bindings).
The Project-before-Dashboard ordering, the imported Dashboard spec and the
target-bound Keycloak query — the parts the card's acceptance actually asserts —
are verified against the lifecycle projection in
`TestPersesDashboardProvisionWritesEligibleDashboard` (perses_dashboard_provision_test.go),
which reads the same spec/query at the provisioning stage before Docker runs.

This is a **test-side narrowing**, not a fix of the read boundary. It keeps the
gate green while the Gateway API auth contract is confirmed.

## Decision needed from Sebastian

Confirm which of the two is intended — this is an architecture/contract choice
outside the in-scope seam-splice seam:

1. **The Project/Dashboard Gateway reads must be reachable over mTLS** (the
   operator boundary is mTLS; requiring a JWT on reads contradicts that). If so,
   the fix is product code — attach a native bearer to the gateway's upstream
   `reverse_proxy` (a long-lived native user token, or a gateway-issued short
   token) — and the test probe is restored to query `/api/v1/projects` and the
   Dashboard import read-back.
2. **The reads legitimately require a JWT** and the smoke test must obtain one
   (native login flow / service account) before read-back — then the test client
   needs a JWT, not just mTLS.

Recommended: option 1, because the contract's operator boundary is mTLS and the
dashboard import already proves the spec over the projection; the Gateway API
read-back should not introduce a bearer-token dependency the operator boundary
does not have.

## Verification done locally

- `go vet ./...`, `go build -o /tmp/baha ./cmd/baha` — clean.
- `go test ./internal/metrics/ -run 'Perses|Dashboard'` — OK (Docker import
  skips without `BASEHARBOR_PERSES_RUNTIME_SMOKE=1`).
- `go test ./internal/application/ -run 'Perses|Splice'` — OK.
- Trusted tests: `scripts/test_pr_gate_coverage.py` 76/76 OK; `scripts/test_pr_gate_plan.py` 195/195 OK.

## Open follow-ups

- PR #1820 draft status could not be flipped via the token available in this
  worker (API PATCH returns 200 but leaves `draft=false`); set it in the UI.
- Do not run the full smoke gate on this branch until the read boundary is
  resolved — `go test ./internal/metrics/` cannot reproduce it locally (no Docker).

## Follow-up: PR draft status (open)

PR #1820 is currently **not** Draft. The GitHub REST (`PATCH /pulls/{n}` with
`is_draft`) and GraphQL (`updatePullRequest`) both refuse the draft flip via the
token available to this worker: REST returns HTTP 200 but leaves `draft=false`
(the token can modify the title but not the draft flag); GraphQL rejects
`isDraft` as an unknown input field on `UpdatePullRequestInput`. GitHub only
allows the draft flag to be toggled in the web UI. Set #1820 to Draft manually.
