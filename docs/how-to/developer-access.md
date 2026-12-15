# Developer access

BaseHarbor provides a trusted-local developer access layer for day-to-day Compose workflows. The goal is to use logical application resource and workload names instead of generated ports, container names or OpenBao internals.

## Canonical development URLs

Each local development Target owns one development domain. The default is:

```text
baha.localhost
```

The guided setup asks for this value once. Change or inspect it later with:

```bash
baha system domain
baha system domain dev.example.internal
```

BaseHarbor derives browser-facing names automatically; applications do not carry these local names in `baseharbor.yaml`.

```text
<app>.<domain>
<app>-<service>.<domain>

pgadmin.<domain>
cache.<domain>
storage.<domain>
auth.<domain>
auth-admin.<domain>
secrets.<domain>
metrics.<domain>
```

A Target-scoped local HTTPS gateway owns the canonical browser entry points and routes to the already verified application/provider endpoints. The gateway certificate contains the active canonical hosts as DNS SANs and backend TLS is verified against BaseHarbor-managed trust. Docker uses the normal local HTTPS port 443. Rootless Podman uses the deterministic unprivileged port 8443, so the canonical URL is `https://<host>:8443` without requiring a host-wide privileged-port sysctl. Random provider loopback ports remain runtime implementation details.

For an unambiguous repository workload with one selected service and one detected HTTP port, BaseHarbor automatically publishes the canonical `<app>.<domain>` route. Ambiguous workloads are not guessed and require explicit exposure intent.

The developer owns the workload transport. If a Compose workload serves HTTPS internally, declare that explicitly on the workload service:

```yaml
services:
  api:
    labels:
      io.baseharbor.workload.protocol: "https"
```

Supported values are `http` and `https`. An invalid declared value fails closed. For `https`, the development gateway uses the BaseHarbor-projected workload CA and the Compose service name as TLS SNI; it never disables certificate verification. Omitting the label preserves the conventional HTTP workload default. BaseHarbor-managed provider and control-plane services are unaffected by this workload choice and keep their mandatory TLS boundaries.

`baha app status`, `baha app doctor` and structured status output use canonical browser URLs in development. Internal loopback ports remain available only to lifecycle/readiness internals and verbose diagnostics.

## Development management login

A development Target/environment owns one management login when Identity or a management UI is selected. The default username is `developer`, but it is only a default. BaseHarbor generates a strong password unless the guided setup receives an explicit password.

```bash
baha system credentials
baha system credentials --username USER
baha system credentials --reset
```

Changing the username or password updates the Target/environment development credential used by compatible shared management surfaces. Later applications in the same Target/environment reuse that identity instead of creating per-application UI credentials.

The same development identity is reconciled through managed OIDC when Identity is present. Provider UIs that require native authentication receive a provider-specific adapter using the same development credentials. Database passwords, S3 credentials, runtime identities and other service credentials remain separate least-privilege credentials.

This convenience boundary applies only to `dev`. Test/prod continue to require individual operator OIDC identities and environment policy.

## Database and cache shells

Inside an application repository:

```bash
baha app data sql
baha app data cache
```

If an application declares multiple logical instances, select one explicitly:

```bash
baha app data sql primary
baha app data sql analytics
baha app data cache cache
baha app data cache sessions
```

`psql` uses the materialized owner-only PostgreSQL binding and passes the password through the child-process environment rather than a command-line argument. `redis` prefers `valkey-cli` and falls back to `redis-cli`; authentication is likewise supplied through the client environment.

The required client must be installed locally. BaseHarbor does not hide a missing client by opening an unrelated container shell.

For stored application state outside a repository, select the application explicitly:

```bash
baha app data sql --app mailflow
baha app data cache cache --app mailflow
```

## Connection metadata

Connection metadata is masked by default:

```bash
baha app data services postgres
baha app data services valkey cache
```

Output includes resource, instance, host, port and non-secret database/user metadata. Password and credential-bearing URI remain masked.

Explicit reveal is a separate action:

```bash
baha app data services postgres --reveal
```

Unconfigured `dev` remains trusted-local without `baha access login`. After the optional first-owner initialization via `baha access tenant init -e dev`, regular login uses the stored OIDC boundary; see [operator bootstrap](../cli/security-trust.md). The same application operations against `test` or `prod` require the configured Target/Environment OIDC operator boundary. Use `baha access login -e test`, `baha access whoami -e test` and `baha access logout -e test` explicitly when needed. Advanced RBAC/JIT/break-glass governance remains a later platform-access layer.

## Workload logs

```bash
baha app logs
baha app logs api
baha app logs api --follow
```

These commands operate on the application-owned Compose workload selected by `baseharbor.yaml`. Developers do not need to know the generated Compose project or container name.

## Workload shell and exec

Open a shell in a selected workload service:

```bash
baha app shell api
```

Run a non-interactive command:

```bash
baha app exec api env
baha app exec worker ./bin/worker --version
```

Workload commands are routed through BaseHarbor's Compose runtime boundary and use the same materialized workload overlays/bindings as lifecycle operations. BaseHarbor never rewrites the application's source Compose file for developer access.

## Safety model

- Resource access resolves logical application/instance names first.
- Generated host ports and container names remain implementation details.
- Database/cache passwords are not placed in client command arguments.
- Credential values are hidden by default.
- Explicit reveal is separate from normal connect/use actions.
- Workload access is limited to services selected by the application contract.
- Missing or ambiguous resource instances fail clearly instead of guessing.
- Test/prod require the configured OIDC operator boundary; trusted-local dev does not. Advanced approval, JIT elevation and break-glass governance remain future policy layers.


### Next.js upstream port mismatch (P0 #844)

A generated Next.js application declares `exposure.http.port: 8080`. The Compose workload must also listen on `PORT=8080`, publish `8080:8080`, declare `EXPOSE 8080` and probe `http://127.0.0.1:8080/healthz`. A healthy container on port 3000 does not prove the declared upstream on port 8080 is reachable. HTTP 502/503/504 from the canonical development gateway means the application upstream is unavailable, not necessarily that its HTTPS hostname or gateway route is missing. Check listener, declared exposure and Target network before modifying route state. Do not expose internal Caddyfile or gateway state paths in user-visible diagnostics.

For shared managed development Identity, the account and administration GUI
links select the development operator realm containing this login. They do not
send that user to the unrelated master-realm login. Both canonical and direct-IP
links retain the provider's realm-specific landing path. This grants no new
master-administrator or application-database privileges.

When moving canonical development routes from loopback to the owning Core's LAN
address, BaseHarbor selects a port on that actual address before committing
identity/application URLs. A retained loopback gateway does not own the Core API's
LAN port. A stopped/failed gateway also does not prove listener ownership.
Existing device connections keep their enrolled Core API endpoint unchanged.

The managed development operator realm does not require first/last-name profile
claims before opening its account/admin console: its configured login is the
chosen username/password. Username/email requirements and other profile policy
remain intact; this does not change installation, application or test/prod realms.
Keycloak keeps one fixed realm frontend authority. IP GUI entry points may
continue authentication on the canonical name; the optional workstation hosts
setup supplies that name without an external DNS service.
