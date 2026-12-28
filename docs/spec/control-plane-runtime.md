# Control-plane runtime

BaseHarbor exposes its protected control-plane API through the `baha platform local serve` process. The server is deliberately separate from application service protocols: PostgreSQL, Valkey, OpenBao and future S3-compatible services remain directly consumable through their native interfaces.

## Startup contract

`baha platform local serve` fails closed before opening the listener unless all required runtime dependencies can be constructed:

- the control-plane PostgreSQL DSN is configured and reachable
- the configured OIDC issuer is HTTPS and discovery succeeds
- at least one OIDC audience is configured
- the TLS certificate and private key are both present and form a usable key pair
- authentication, tenant resolution, RBAC, application ownership and application-secret handlers can be composed

The server never falls back to an unauthenticated or plaintext API listener when one of these requirements is missing.

## Configuration

The current runtime configuration is explicit process configuration:

```text
BASEHARBOR_API_DATABASE_URL
BASEHARBOR_API_OIDC_ISSUER
BASEHARBOR_API_OIDC_AUDIENCES
BASEHARBOR_API_TLS_CERT_FILE
BASEHARBOR_API_TLS_KEY_FILE
BASEHARBOR_API_LISTEN_ADDR
BASEHARBOR_MAX_REQUEST_BODY_BYTES
BASEHARBOR_MAX_CONCURRENT_REQUESTS
BASEHARBOR_REQUEST_TIMEOUT
```

`BASEHARBOR_API_OIDC_AUDIENCES` is a comma-separated list. `BASEHARBOR_API_LISTEN_ADDR` defaults to `127.0.0.1:8443` when omitted.

Secret-bearing database URLs must be injected through the runtime environment or another trusted process boundary and must not be committed to source control.

### Resource bounds

Optional environment variables constrain the control-plane request handling without weakening authentication or TLS:

- `BASEHARBOR_MAX_REQUEST_BODY_BYTES` – maximum request body size in bytes (integer). When omitted or zero, per-handler defaults apply. Negative values are rejected at startup.
- `BASEHARBOR_MAX_CONCURRENT_REQUESTS` – maximum number of concurrent in-flight requests (integer). When omitted or zero, there is no explicit limit. Negative values are rejected at startup.
- `BASEHARBOR_REQUEST_TIMEOUT` – per-request timeout as a Go duration string (e.g. `30s`, `2m`). When omitted or zero, server-level timeouts apply. Negative values are rejected at startup.

Invalid values (non-integer, negative) cause `baha platform local serve` to fail closed before opening the listener. The mandatory security chain itself remains unchanged: authentication, authorization and ownership policies are never weakened or bypassed by resource bounds.

**Important bounds behavior:**

- Under concurrency saturation, a request may receive `429 Too Many Requests` **before** authentication runs. The bounds middleware checks the concurrency budget before delegating to the security chain.
- The body-size limit is enforced when the handler reads the request body via `http.MaxBytesReader`. The bounds middleware wraps the body, but the actual rejection occurs when the protected handler attempts to read beyond the limit. The `ReadTimeout` of 30 seconds applies to the entire body read phase.
- The per-request timeout sets a context deadline. It requires cooperative processing: a handler must check `r.Context().Done()` or perform blocking operations that respect context cancellation. A handler that ignores context cancellation will not be interrupted by the timeout.

The effective request order follows from `newControlPlaneServer`, which terminates TLS on the listener, and `buildServerHandler`, which composes the handlers below it:

```text
TLS termination (server TLSConfig)
  -> resource bounds (body size, concurrency, per-request timeout)
  -> authentication, tenant resolution, RBAC, application ownership
  -> protected application API
```

Bounds are therefore enforced **after** TLS termination has completed and **before** the protected route's authentication, authorization and ownership checks.

**429 before authentication:** Under concurrency saturation, a request may receive `429 Too Many Requests` before authentication runs. The bounds middleware checks the concurrency budget before delegating to the security chain.

**401 on the protected route (free slot):** When the concurrency budget is free and the request passes the bounds middleware, an unauthenticated oversized request to a protected route is still refused by the security chain with `401`; bounds never answer on its behalf and never grant access.

### Server-level HTTP budgets

The underlying `http.Server` applies these fixed timeouts to all connections (both the main control-plane listener and the runtime documentation listener):

- `ReadHeaderTimeout`: 5 seconds – time to read request headers
- `ReadTimeout`: 30 seconds – time to read the entire request (including body)
- `WriteTimeout`: 30 seconds – time to write the response
- `IdleTimeout`: 60 seconds – time to wait for the next request on a keep-alive connection

These server-level budgets operate independently from the optional resource-bounds configuration:

- **Header read phase:** `ReadHeaderTimeout: 5 seconds` applies before the bounds middleware runs. A request that exceeds this timeout is terminated by the HTTP server itself.
- **Body read and response write phases:** The bounds middleware passes through to the protected handler. During body reads (`http.MaxBytesReader`) and response writes, the server-level `ReadTimeout` (30 seconds) and `WriteTimeout` (30 seconds) apply directly to the handler. These server timeouts fire during handler execution, **before** the per-request bounds timeout would reject the request, because the handler is actively reading or writing.

The per-request bounds timeout (`BASEHARBOR_REQUEST_TIMEOUT`) sets a context deadline that the handler must respect cooperatively. It does not interrupt handler execution; it only cancels the context for handlers that check `r.Context().Done()`.

MCP (Model Context Protocol) transport remains stdio-only; it is not subject to these HTTP server budgets or the resource-bounds middleware.

Two explicit exceptions and limits:

- `GET /healthz` and `GET /readyz` bypass bounds entirely, so orchestrator probes cannot be rejected with `429` during load or resource exhaustion. `GET /healthz` returns `{"status":"ok"}` and does not expose configuration or dependency details. `GET /readyz` checks dependencies (database, OpenBao, runtime executor) and on failure returns HTTP 503 with the name of the affected dependency (e.g., `"dependency": "database"`) and, when configured, optional build metadata (`"version"` and `"commit"`). Both probes remain unauthenticated and are still subject to the server-level HTTP timeouts (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`).
- Bounds apply to every path the composed handler serves except those two probes: the protected `/api/` routes, the one-use Connector bootstrap enrollment exchange, `/runtime/` and `GET /metrics` on a bound runtime broker. The separate runtime documentation listener (`BASEHARBOR_RUNTIME_DOCS_LISTEN_ADDR`) is an independent server and is not subject to these bounds. None of these is a new public listener or a new exposure.
- The header budget (`ReadHeaderTimeout: 5 seconds`) uses the standard `net/http` default for `MaxHeaderBytes`; it is not separately configurable through environment variables.
- The per-request body limit is an additional `http.MaxBytesReader`, not a replacement. Handler-specific limits (for example the application-secret and runtime APIs) remain authoritative for their own endpoints; the effective bound on such an endpoint is the stricter of the two.

## HTTP boundaries

The runtime exposes:

```text
GET /healthz
/api/v1/...
```

`/healthz` is an unauthenticated process-liveness endpoint and does not expose configuration or dependency details.

Every `/api/` request passes through the mandatory security chain:

```text
TLS
  -> bearer token parsing
  -> OIDC discovery/JWKS-backed token verification
  -> identity-scoped membership resolution under PostgreSQL RLS
  -> tenant context
  -> RBAC
  -> authoritative application ownership
  -> protected application API
```

The current protected API surface contains the application-secret endpoints. Secret values are never exposed through a reveal endpoint.

## Explicit LAN development gateway

A core-only installation can bootstrap the managed operator Keycloak realm
without first deploying an application. The shared Keycloak gateway route is
created by the first-owner onboarding path before canonical OIDC discovery.

By default the development gateway stays on `127.0.0.1`, and canonical
`*.baha.localhost` names are **not** valid from another workstation. For an
intentional LAN setup, the owner must:

1. Configure a real DNS domain for the **Core target** with
   `baha system domain DOMAIN` before first-owner OIDC onboarding. In particular,
   `auth.DOMAIN` must resolve to the Core host from both hosts.
2. Set `BASEHARBOR_DEV_GATEWAY_BIND_ADDRESS` to the Core host's **actual
   non-loopback IPv4 address** for the `baha access tenant init` process (and
   subsequent gateway reconcile processes). An empty value retains the
   loopback-only default. Wildcard addresses and `*.localhost` routes fail
   closed for a LAN listener.
3. Trust the **actual** managed Core CA on the workstation through the
   documented operator trust / HTTPS connection-profile boundaries. Never
   disable TLS verification and never generate a fake operator session.
4. Start `baha platform local serve` with a real CA-signed HTTPS API and connector keypair
   that both cover the advertised LAN host/IP in their SANs, and set the
   explicit API/connector listener and public addresses. `node add`
   consumes the resulting verified `node-authority-profile.json`.

`baha platform local serve` verifies the operator OIDC issuer through the same managed trust
resolution as `baha access login`: an explicit `BASEHARBOR_OPERATOR_OIDC_CA_FILE`
(missing or non-certificate content fails closed), then the managed CA the
bootstrap wrote for the owned Core Target, then the state-wide default. The
managed CA is added on top of the system trust pool only; no OS system-trust
installation is required and verification is never weakened.

The gateway's service certificate is issued by the existing OpenBao-backed
service PKI for the configured DNS route. The control-plane API and connector server normally use separately prepared
keypairs. For an explicitly managed LAN setup, setting
`BASEHARBOR_MANAGED_CORE_TLS=true`, `BASEHARBOR_API_PUBLIC_URL` and
`BASEHARBOR_CONNECTOR_PUBLIC_ADDRESS`, together with concrete matching
`BASEHARBOR_API_LISTEN_ADDR` and `BASEHARBOR_CONNECTOR_LISTEN_ADDR`, enables
`baha platform local serve` to issue both serving certificates from the **existing READY**
OpenBao service issuer. This is a dev-only opt-in, not a new CA, implicit
exposure, ACME, generic PKI management or certificate renewal daemon.
The private serving material stays under the owned Core target's
`managed-serving/` state directory; certificate SANs match advertised hosts.
When `BASEHARBOR_API_DATABASE_URL` is omitted in this explicit managed Core
mode, the operator API reuses the locally owned Core's protected PostgreSQL
connection and existing verified database CA; it never copies bootstrap
credentials to a remote Target. Any explicit BYOC serving certificate
configuration remains authoritative. A DNS name and a gateway bind setting do
not automatically publish `baha platform local serve` or authorize tenant/connector access.

## TLS scope

This runtime consumes an already prepared certificate/key pair. Certificate issuance, ACME, internal PKI, BYOC discovery, chain construction and renewal belong to the dedicated certificate-management milestone and are intentionally not implemented here.

The server requires TLS and uses TLS 1.2 or newer. A missing or invalid certificate/key pair prevents startup.
The machine API additionally refuses startup when the execution journal has no durable operations directory.
See the [operator API runbook](../how-to/operator-api.md) for the exact messages and the verified startup behavior.

## Shutdown

The main `baha` process converts SIGINT and SIGTERM into context cancellation. `baha platform local serve` then performs a bounded graceful HTTP shutdown before closing its PostgreSQL pool.

## Authority boundary (server vs local execution)

The control-plane server is a remote boundary. It addresses the selected
installation authority, which owns authoritative deployment, provider, identity,
consent-revision and mutation state for its admitted Targets.

Local direct execution is independent from the server being present or reachable:
it reuses the same semantic Core (`internal/coreinstallation`,
`internal/deployment`) without mandating the OIDC/PostgreSQL/operator boundary the
remote API requires. A remote client that cannot reach the selected installation
addressing through its management connection fails closed; it never substitutes
local execution for a missing foreign or expired remote authority, and a cached
last-known state is a stale `observed-at` observation, never current `READY`.

See [ADR 0021](../decisions/0021-one-installation-authority.md).
