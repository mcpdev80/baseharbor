# Authentication, managed identity and operator access

BaseHarbor authenticates control-plane HTTP requests through OpenID Connect and resolves each verified external identity to exactly one tenant scope before authorization or application ownership checks run.

## Request trust chain

```text
Authorization: Bearer <ID token>
        ↓
OIDC discovery + JWKS verification
        ↓
identity.Principal { issuer, subject, audience }
        ↓
identity-scoped membership resolution
        ↓
tenancy.Context { tenant, external identity, roles }
        ↓
RBAC + application ownership + protected handler
```

Every step fails closed. A request never reaches a protected handler when token verification, identity resolution or tenant resolution is missing, invalid or ambiguous.

## OIDC verification

`internal/auth.OIDCVerifier` uses `github.com/coreos/go-oidc/v3/oidc` rather than implementing JWT cryptography in BaseHarbor.

Startup discovery resolves the provider metadata and JWKS endpoint from the configured HTTPS issuer. Token verification delegates signature, issuer, expiry and audience/authorized-party validation to the OIDC library.

BaseHarbor supports multiple configured audiences by constructing one upstream verifier per accepted audience. A token must pass the upstream verifier for at least one configured audience.

Successful verification produces only the provider-neutral identity fields required by BaseHarbor:

- issuer
- subject
- audience

Raw bearer tokens are not included in BaseHarbor errors, API responses, logs or persisted identity state.


## Managed application identity

Application-facing identity is separate from the control-plane tenant-resolution path above. When an application declares managed identity, BaseHarbor realizes standard OIDC/OAuth2 behavior through the selected provider and projects a standard application binding rather than a BaseHarbor authentication SDK.

The managed Keycloak reference provider creates an isolated application/environment identity scope and client, derives redirect/logout URIs from realized application exposure, configures portable authentication requirements and verifies the resulting provider state. External OIDC is supported as an authentication-only provider when provisioning is not available.

Applications consume standard issuer/discovery/JWKS/client metadata. When the issuer uses BaseHarbor-managed or explicitly configured private PKI, the identity binding also projects the trust bundle as a file. Compatibility environment variables include `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_SCOPES`, optional `OIDC_CLIENT_SECRET_FILE` and optional `OIDC_CA_FILE`. The same trust bundle is available in the Service Binding identity directory as `ca.crt`.

Applications are expected to use their normal OIDC/OAuth2 library and configure its HTTPS client with the supplied trust file when one is present. BaseHarbor does not replace the application's OIDC client library.

Provider administration credentials are never projected into the workload.

## Development management identity

Local development has a separate convenience boundary for browser-facing provider administration.

Each development Target owns one management account, default username `developer`, with a strong generated password. When managed application Identity is present, BaseHarbor reconciles that developer identity through managed OIDC as the central development identity. Provider UIs that cannot consume OIDC directly may receive the same Target-scoped credentials through a provider-native adapter.

This does not merge application-user identity, BaseHarbor operator identity and provider implementation credentials into one security domain. It is a local-development UX layer only:

- the credential is Target-scoped, not application-manifest state;
- normal status, doctor, plan, logs, audit and evidence never reveal the password;
- provider/runtime service credentials remain separate least-privilege credentials;
- test and prod never reuse the shared development credential.

Use `baha system credentials` only when the local development secret must be explicitly revealed or rotated.

The same Target owns one development domain, default `baha.localhost`. With the default shared Keycloak placement, browser-facing OIDC uses the canonical `https://auth.<domain>` issuer and `https://auth-admin.<domain>` administration surface through the local development gateway. An explicitly application-scoped Keycloak provider uses an application-qualified host. Workloads keep the appropriate internal provider endpoint and trust projection, so a `.localhost` browser name is never incorrectly used as a container-local network address. Public/browser discovery and workload discovery describe the same realm/client contract while using the correct network endpoint for each side.

## Operator authentication

BaseHarbor operator identity is a third boundary and is not interchangeable with application-user identity.

- Eligible local workload operations can use a verified runtime grant. Core startup requires an authenticated operator whose claims resolve to a permitted tenant membership. See [local Core startup](../cli/core.md#baha-platform-local-up).
- `test` and `prod` require a valid OIDC operator session scoped to the effective Target and Environment.
- The CLI uses Authorization Code + PKCE and stores only short-lived owner-only local session state.
- Managed Keycloak and external OIDC can provide the operator boundary.
- A physical IdP may serve both application and operator authentication, but their clients, scopes and logical identity domains remain separate.

Use `baha access login -e ENV`, `baha access whoami -e ENV` and `baha access logout -e ENV` for explicit session management.

Advanced BaseHarbor RBAC/JIT/approval/break-glass governance is separate from this minimum authenticated operator boundary.

### Trusting the managed CA without OS surgery

The managed operator issuer is served by Keycloak behind the installation's managed CA
("BaseHarbor Managed Service CA"), which the operating system's trust pool does not install.
The CLI therefore does not rely on the OS trust pool alone: it trusts the managed CA it just
bootstrapped on top of the system pool (additive only; the system pool is never replaced).

Trust is resolved in this order:

1. `--ca FILE` on the login command.
2. `BASEHARBOR_OPERATOR_OIDC_CA_FILE` (state-wide alias).
3. The state-dir default file `trust/managed-operator-ca.pem` written during Core bootstrap.

When none of these resolve to a certificate, discovery fails closed and the error names the
remedy path (install the managed CA or point `--ca`/`BASEHARBOR_OPERATOR_OIDC_CA_FILE` at it).

### Headless PKCE on non-browser hosts

On a fresh, ready local Core, opt in to managed Keycloak through the explicit tenant setup command.
Run the CLI on the owning Core and complete the printed authorization URL in a browser on your workstation.

```sh
code_file=$(mktemp)
printf 'Private code file: %s\n' "$code_file"
baha access tenant init -e dev --configure-managed-keycloak --no-input --no-browser --auth-code-file "$code_file"
rm -f -- "$code_file"
```

The workstation must reach the HTTPS issuer using the hostname and port in the URL. If the issuer is
bound to the Core's loopback, use authenticated SSH local forwarding for that port, retain the original
hostname for TLS, and trust the selected Target's CA in the workstation browser. A second SSH forward
for the printed loopback callback port lets the browser finish the same login directly.

If the browser cannot reach the callback, copy the complete callback URL from its address bar. In
a second SSH shell on the Core use `read -rs callback`, paste the URL, then use
`printf '%s\n' "$callback" > "$code_file"` with the exact path printed above. Clear the variable with
`unset callback`. The file must have mode `0600`. The CLI waits for up to five minutes for that login's
callback URL or code. A code from a different login cannot complete the current PKCE exchange.

Use `baha access login -e dev --no-browser --auth-code-file FILE` for subsequent logins.
`BASEHARBOR_OPERATOR_OIDC_AUTH_CODE_FILE` and `BASEHARBOR_NO_BROWSER=1` are the corresponding environment settings.

## Installation-owned first-operator tenant

The explicit first-owner command is `baha access tenant init -e dev` on a locally owned, ready Core. The [complete bootstrap and Connector flow](../cli/security-trust.md) documents its required PKCE login, first `default` tenant and `editor` membership, idempotent retry, denial of foreign takeovers, and operator API issuer/audience alignment. The initial bootstrap uses installation-authorized PostgreSQL over verified TLS and tenant RLS, not the runtime HTTP principal. Pending CI and native acceptance in Core PR #1437.

## Pre-tenant membership resolution

Tenant membership must be resolved before a `baseharbor.tenant_id` context exists. This is intentionally not implemented through a superuser connection or a PostgreSQL role with `BYPASSRLS`.

Migration `0004_identity_membership_resolution` adds a second row-level-security policy to `memberships` that is restricted to `FOR SELECT`.

The policy allows a row to be read only when its external identity matches the transaction-local, already verified claims:

```text
baseharbor.identity_issuer
baseharbor.identity_subject
```

`database.IdentityTenantResolver` opens a read-only transaction, sets those two values with transaction-local `set_config`, reads only the matching membership rows, and passes the result through `tenancy.Resolve`.

The resulting rules are:

- no matching membership -> `ErrNoMembership`
- memberships from one tenant -> one resolved tenant context
- multiple roles in the same tenant -> deduplicated resolved roles
- memberships spanning more than one tenant -> `ErrAmbiguousTenant`
- incomplete principal -> rejected before database lookup

The transaction-local identity claims disappear when the transaction ends and do not become persistent session state.

## RLS boundaries

The existing tenant policy and the identity-resolution policy serve different phases:

```text
pre-tenant request phase
    verified issuer + subject
    -> SELECT-only identity policy

post-resolution request phase
    resolved tenant_id
    -> normal tenant RLS policy
```

The identity policy does not grant INSERT, UPDATE or DELETE access. It is a narrow bootstrap path for determining tenant scope, not a second tenancy model.

## Network exposure

These authentication and tenant-resolution components complete the security dependencies required by the protected control-plane handler chain.

BaseHarbor still does not start a public control-plane network listener in this change. Listener address/TLS settings, OIDC runtime configuration, database wiring and startup verification must be assembled explicitly before network exposure is enabled.
