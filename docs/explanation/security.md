# Security

BaseHarbor treats security as behavior, not a profile name.

Core rules:

- fail closed on ambiguity;
- least privilege;
- explicit ownership;
- secrets never enter normal output;
- generated credentials remain protected state;
- provider and runtime boundaries remain isolated;
- mutation is preceded by plan and preflight;
- success requires verification.

Development may be convenient, but convenience must not disable isolation, ownership checks or secret safety.

Human identity, workload identity and provider-administration credentials are different concerns and must not be reused as one another.

For normative requirements, see [Security invariants](../spec/security-invariants.md).

## Shared database administration boundary

Shared infrastructure does not create shared credentials.

For the managed shared PostgreSQL provider, `baseharbor_admin` is an internal control-plane credential only. Workloads receive only their application-specific role/password and database binding. Provider-admin credentials are protected provider state and are never exposed through application bindings, environment contracts, status, doctor, evidence or normal diagnostics.

Destructive shared-provider operations are registry/state driven and fail closed. BaseHarbor must prove that a database and role belong to the exact Application + Environment + SQL instance registration before dropping them. Reconstructed names or naming heuristics alone never authorize deletion.

## Exposure and attack surfaces

Loopback and internal networks are defense in depth, not authentication. The inventory below records the actual bind and ownership boundaries from current source. Application-facing authorization and input validation stay with the application.

| Surface | Actual bind and ownership | Source |
| --- | --- | --- |
| Managed HTTP exposure | `public` routes bind `0.0.0.0` on the published port, `internal` routes bind `127.0.0.1`; BaseHarbor owns the bind choice, the application/provider owns request authorization, host firewall and upstream protection stay with the operator | `internal/exposure/caddy.go`, `choosePublishedPort` |
| Core API / machine HTTP | The default listener binds `127.0.0.1:8443`; plaintext is rejected with `426`, a TLS request without a verified operator identity with `401`, denied selectors or operations with `403` | `internal/controlplaneruntime/server.go`, [Protected Machine HTTP v1](../spec/machine-http-v1.md) |
| Operator login / OIDC | The login callback binds loopback `127.0.0.1` on an ephemeral or fixed port; credentials never enter URLs or redirects; the managed issuer is Keycloak with one native loopback HTTPS listener | `internal/operatorauth/login.go`, [Service-access inventory](../spec/service-access-inventory.md) |
| MCP | Local stdio server only (`baha system mcp serve`); no network listener and no generic shell, Docker, Compose or Podman execution | [MCP reference](../reference/mcp.md) |
| Console | Separate-repository browser client that uses the Core TLS management listener; it has no independent public listener | Console main architecture |
| Connector | The Connector initiates outbound sessions; the optional Core listener requires TLS 1.3, mutual TLS and one active Core SPIFFE identity, with bounded handshake concurrency and per-scope capacity | `internal/controlplaneruntime/connector_transport.go`, `internal/targetsession/pool.go` |
| Managed services | Databases, caches, identity and observability endpoints bind provider networks plus host loopback; management UIs are restricted and non-public by default | [Service-access inventory](../spec/service-access-inventory.md) |
| Runtime executor | Internal-only compose network with no host-published port, mutual TLS, read-only root filesystem and dropped capabilities | `internal/runtimeexecutor/compose.go` |
| Development gateway | Binds loopback `127.0.0.1`; direct-IP management listeners exist only with an explicit non-loopback IPv4 configuration | `internal/devgateway/gateway.go`, `internal/devgateway/gateway_ip_access.go` |
| Provider/admin | `baseharbor_admin` and object-storage container-admin credentials are protected provider state; admin UIs keep dedicated access policies and never appear as application bindings | Service-access inventory and the shared-database boundary above |

## Threat, control and owner matrix

| Surface | Threat | Control and owner | Evidence | Limit |
| --- | --- | --- | --- | --- |
| Public exposure | Unauthorized or abusive requests to published routes | Verified-operator and per-selector authorization on management routes (BaseHarbor); application authorization stays with the application; host firewall and upstream protection stay with the operator | Focused machine-HTTP tests for `426`, `401` and `403`; exposure bind behavior in `internal/exposure/caddy_test.go` | The gateway is not a WAF and adds no volumetric protection claim |
| Core API | Unauthenticated or over-privileged access | Mutual TLS, verified operator identity and effective policy checks (BaseHarbor) | Protected Machine HTTP v1 contract and focused handler tests | The default bind is loopback; non-loopback exposure is an operator decision with host/firewall responsibility |
| Login / OIDC | Credential phishing and redirect theft | Loopback-only callback, no credentials in URLs or redirects, foreign browser origins rejected (BaseHarbor) | Focused source and real-browser checks of the operator and terminal boundary | The full integration remains unqualified; partial proofs are no release claim |
| MCP / local CLI | Local agent abuse | stdio-only local process, typed semantic tools, approval required for destructive operations (BaseHarbor) | Generated MCP registry and approval-lifetime tests | Local process boundary; there is no network surface to protect |
| Connector | Forged or man-in-the-middle nodes | TLS 1.3, mutual TLS, SPIFFE Core identity, live trust checks, bounded handshake concurrency and per-scope capacity (BaseHarbor) | Focused target-session tests | Capacity bounds are session controls, not volumetric DDoS protection |
| Service access | Anonymous access or silent downgrade | Native TLS plus credentials where providers support them; justified TLS proxies only for demonstrated functions such as fixed endpoints and access protection (provider/BaseHarbor) | Service-access inventory and focused provider tests | Loopback and internal networks are defense in depth, not authentication; proxies are not removed without replacement |
| Provider/admin | Accidental public administration | Protected provider state, registry/state-driven destructive operations, no admin credentials in bindings, status or diagnostics (BaseHarbor) | The shared-database boundary above and focused shared-provider tests | Provider-admin access must never become a public listener |
| Uplink and network | Volumetric DDoS | Upstream protection through hoster, ISP, scrubbing or CDN per protocol (operator/hoster) | The documented responsibility boundary below | BaseHarbor cannot repair saturated upstream bandwidth locally |

## Upstream DDoS boundary

BaseHarbor enforces host-local controls: bind choices, TLS/mTLS, verified identities, timeouts and bounded session capacity. These do not protect a saturated path to the Target.

- Large volumetric DDoS must be mitigated before the Target's own uplink (hoster, ISP, scrubbing or CDN, per protocol). That is an operator/hoster responsibility; no specific external provider is mandated.
- Caddy and HAProxy gateways are not automatically a WAF or complete DDoS protection. Additional components or modules require concrete need, verified maintainability and clear ownership.
- BaseHarbor never asserts a WAF or DDoS guarantee. No real DDoS, production or external load tests are performed; where verification is required, only bounded, local, disposable negative cases are used.

