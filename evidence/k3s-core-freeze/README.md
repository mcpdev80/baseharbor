# Kubernetes architecture proof for the Core freeze

**FREEZE BLOCKED.** The sampled intent can be realized on K3s with the current
portable application vocabulary and Target shape. The documented Runtime
Provider protocol cannot distinguish two stable Deployments of the same
Application in the same Environment and resolved scope. The lab adapter had to
carry the existing DeploymentID separately for safe ownership. Preserve the
portable Application Contract and prove the runtime ownership handoff before
freezing it.

## Sources and disposition

| Input | Inspected revision |
| --- | --- |
| Core `develop` | `c10187052dc88f6b3268ceba457980a353cbe758` |
| Plan `main` | `c99b8e96153e0308bfa88c212c544d5eb06e9300` |
| Demo `main` | `7dc361ec559a3c44a40c40bf85910d4adaa6dfb3` |
| Historical #616 | `875dc5edd5efd56799fd61ba40a75fe69a513e7b` |

The [v0.4.31 acceptance](https://github.com/mcpdev80/baseharbor-plan/blob/c99b8e96153e0308bfa88c212c544d5eb06e9300/releases/v0.4.31.md#boundaries-to-prove)
requires an explicit disposition of #616. The [v0.5 gate](https://github.com/mcpdev80/baseharbor-plan/blob/c99b8e96153e0308bfa88c212c544d5eb06e9300/releases/v0.5.x.md#pre-freeze-architecture-gate)
requires current evidence for the boundaries. The [focused card](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261226-r31-runtime-deployment-ownership.md)
tracks the runtime ownership gap.

Supersede [#616](https://github.com/mcpdev80/baseharbor/pull/616) for this
assessment. It was closed without merge during consolidation on
[#837](https://github.com/mcpdev80/baseharbor/pull/837). A later comment points
to `cb7d8213` and [#1138](https://github.com/mcpdev80/baseharbor/pull/1138).
The final #616 head is an ancestor of neither commit. `git merge-base HEAD
875dc5ed` returned `287e75e9d12e5e8eec4b5657ef7e69f7d8c5af57`. The #1138
head `8a25f4a0` is also outside current ancestry. The successor
[#1147](https://github.com/mcpdev80/baseharbor/pull/1147) merge
`b53632aaaee6067397c27000c229f34736ec2155` is in current ancestry. Current
content retains Kubernetes source inspection and the runtime-neutral
model/protocol foundation from #677, while the historical
`internal/providers/runtime/kubernetes` tree is absent. The historical adapter
applies via shell `kubectl` and destroys by labels derived from application and
environment. Its source and old CI results cannot qualify current ownership.

The pinned Demo Compose source exercises SQL, Valkey, S3, workload state and
managed credentials. This proof uses a reduced cache-backed application with
current manifest syntax and an independent pinned OCI image. Its authenticated
cache check represents one Demo dependency. The Demo application, its built
image and its full journey remain unverified here.

## Three evidence layers

All runs below use the pinned Core source plus the proof files in this PR.
`PASS` applies only to the listed layer. `FAIL` identifies an observed
contract mismatch. `UNVERIFIED` marks an unexecuted or unproved requirement.
`setup inspect` is a read-only source operation.

| Layer | Exact operation | Result |
| --- | --- | --- |
| Source inspection | `baha app setup inspect testdata/adoption-parity/{compose,quadlet,kubernetes} --json`, one invocation per directory | **PASS.** Each selected its own source kind and projected `api, cache, db, storage, worker`. The corpus and `TestWorkloadSourceCrossSourceSemanticParity` concern source evidence. No cluster lifecycle is exercised by these checks. |
| Core contract probe | `go run ./evidence/k3s-core-freeze <intent> <scope> <image>` | **PASS** for one parsed portable intent and validated fixture handoffs through current Core APIs. **FAIL** for runtime ownership identity. This probe assembles the WorkloadPlan from existing types. Product `baha app plan` through a registered Kubernetes adapter is **UNVERIFIED**. |
| Docker execution | `python3 evidence/k3s-core-freeze/compose_reference.py <handoff> <cache-image>` | **PASS** for local rootless Docker 29.6.0 with Compose 5.1.4. The web container became healthy after HTTP and authenticated cache verification. Compose cleanup and final container inventory returned successfully. |
| Podman execution | Reviewed current resolver and Quadlet source projection | **UNVERIFIED** for execution of this fixture. [Rootless Podman Core CI](https://github.com/mcpdev80/baseharbor/actions/runs/51944072294) and [Docker Core CI](https://github.com/mcpdev80/baseharbor/actions/runs/51944072371) passed at the exact source SHA. They are separate reference runs and do not execute this fixture. |
| K3s execution | `python3 evidence/k3s-core-freeze/smoke.py <handoff> <cache-image> <kubectl-prefix>` | See the live receipt below. The lab adapter exercises native Kubernetes API behavior through a CLI test driver. The product resolver is unchanged. |

## Contract matrix

The source SHA for all Core rows is `c10187052dc88f6b3268ceba457980a353cbe758`.
The two executable drivers above are the exact smoke entry points.

| Contract and source | Result and witness | Required correction or remaining verification |
| --- | --- | --- |
| Portable intent, [Application Contract v1](../../docs/spec/application-contract-v1.md) | **PASS** for the cache intent. The probe parses one manifest and produces one portable projection. Docker and K3s consume the same logical component and OCI digest. The Podman handoff validates. | Exercise the final acceptance corpus and same-input Podman runtime path. |
| Runtime, Capability, Delivery and Workload Source, [Provider v1](../../docs/spec/provider-contract-v1.md), [Delivery v1](../../docs/spec/delivery-provider-contract-v1.md) | **PASS** for the boundary shape. Inspect selects three source families. The handoff validates scopes independently of the cache provider choice and validates direct and delegated ownership modes. | **UNVERIFIED** for Kubernetes delegated delivery, drift and live provider switch. |
| Target / Access / Scope, [Target Access v1](../../docs/spec/target-access-v1.md) | **PASS** for `Config.Validate` and `ResolveTarget`. The operator-selected opaque scope names the disposable namespace. K3s actions use the test namespace and its RBAC. | **UNVERIFIED** for a production native-access implementation, peer/cluster fingerprint attestation and context-switch failure before mutation. |
| Stable ApplicationID and DeploymentID, [ADR 0017](../../docs/decisions/0017-stable-application-and-deployment-identity.md), [Runtime Provider protocol](../../spec/runtime-provider/v1/runtime_provider.proto) | **PASS** for distinct Core UUIDs independent of native names. **FAIL** at the runtime handoff. Two distinct DeploymentIDs collapse to the same current Observe/Destroy selector even with ApplicationID as `application`. | Project the existing DeploymentID in the semantic handoff and every ownership-sensitive lifecycle request, or prove an equivalent stable binding across all calls. |
| Resolved OCI and capability compatibility, [runtime handoff](../../internal/runtime/model/plan.go), [capability resolver](../../internal/capability/domain.go) | **PASS** for the same resolved OCI ref, two independent pure resolutions for `cache.key-value/default` and rejection of the incompatible SQL provider. The alternate RESP provider is a declaration used by the pure resolution call. | **UNVERIFIED** for live changeover, non-default feature negotiation and SQL/S3 semantic conformance. |
| Service Bindings and Secrets, [secure binding v1](../../spec/bindings/secure/v1.md) | **PASS** for the fixture projection of `host`, `port` and opaque `password` reference. The workload authenticates to cache in both executions. K3s operator API reads of the Secret return Forbidden. | **UNVERIFIED** for BaseHarbor-managed credential issue/rotation, broker projection, trust distribution and binding-root file access. |
| Workload, human and provider identity, [runtime identity](../../docs/spec/application-runtime-identity.md), [credential access](../../docs/spec/credential-access-v1.md) | **PASS** for distinct fixture lifecycle and workload identities and disabled workload token automount. | **UNVERIFIED** for broker identity, OIDC, rotation, human policy and production access. |
| Policy, TLS, networking, exposure, [security invariants](../../docs/spec/security-invariants.md), [service access](../../docs/spec/service-access.md) | **PASS** for namespace-scoped API access and consumer-to-cache Service DNS on K3s. The fixture runs under Restricted Pod Security. | **UNVERIFIED** for NetworkPolicy or egress isolation, traffic authorization, TLS/mTLS, trust failure and ingress/Gateway/Route. Namespace RBAC controls API access. |
| Storage and ownership, [reconciliation v1](../../docs/spec/reconciliation-v1.md) | **PASS** for the proof driver’s UID-preconditioned owned removal and presence of the external PVC and Service. **FAIL** for native ownership identification through the current portable runtime request without the extra DeploymentID. | Bind ownership to the runtime handoff. **UNVERIFIED** for bound storage, retention policies, restore, persistent workloads and concurrent external changes. |
| Readiness and verification, [runtime lifecycle](../../docs/spec/runtime-provider-contract-v1.md) | **PASS** for live Deployment generation/ready replica, digest and app-local HTTP plus authenticated cache checks. These probes are supplied by the fixture. The current WorkloadPlan has no probe field. | **UNVERIFIED** for how required workload health and verification are supplied through the registered runtime/provider boundary, drift/repair and BaseHarbor READY. |
| Plan/Preflight, Status/Doctor, Reconcile/Verify, removal and audit, [reconciliation v1](../../docs/spec/reconciliation-v1.md), [evidence v1](../../docs/spec/audit-evidence-v1.md) | **PASS** for read-only K3s permission preflight, denied dry-run, observed readiness and safety in the test driver. Core `reconciliation.Evaluate` returned `foreign_ownership / blocked`. | **UNVERIFIED** for the integrated BaseHarbor lifecycle, convergence/idempotence, audit and actionable verification result on K3s. |
| Typed failures and CLI / JSON / MCP, [machine interface v1](../../docs/spec/machine-interface-v1.md) | **PASS** for machine-readable source inspection and Kubernetes Forbidden with restricted identity. Current registry intentionally registers Docker and Podman only. The driver validates the kubectl Forbidden result. | **UNVERIFIED** for runtime mapping to the shared machine error model and equivalent CLI/JSON/MCP lifecycle. Revalidate unsupported, denied, conflict, degraded and failed verification before closing. |
| OpenShift | **UNVERIFIED.** There is an architectural fit for Project/namespace, OCI, Service, Secret and ownership mapping below the same boundaries. | Prove admission-assigned arbitrary UID, filesystem/binding access, Security Context Constraints, RBAC, Routes or Gateway, policies, storage and pull credentials on an actual target. The K3s fixture uses a fixed non-root UID and carries no OpenShift qualification. |

## Smallest ownership correction

`DeploymentIdentity` already contains both UUIDs. The external
`WorkloadPlan`, `ObserveRequest`, `LogsRequest`, `ExecRequest` and
`DestroyRequest` cannot carry a separate DeploymentID. The in-process seam
similarly keys observation and removal by application, environment and scope.
The same native access endpoint and scope can be selected by more than one Core
Target. A mutation idempotency key cannot disambiguate read requests. This issue
is independent of the namespace string or the Kubernetes object's naming
scheme.

Reuse the stable DeploymentID as the runtime ownership discriminator. Keep
Target access and scope opaque and keep native object UID checks in the
adapter. Qualify two deployments of the same application and environment in the
same scope, then verify observation and deletion of one preserve the other.
The precise wire change and tests belong to the focused card.

## Replay

Run the K3s driver only against an authorized disposable namespace with your
established lease and pinned cluster access. The fixture controller creates a
new namespace and temporary accounts and removes only its disposable scope by
UID. Lifecycle requests use API impersonation of namespace-scoped ServiceAccounts.
The namespace, cache, secret reference and pending PVC are platform fixtures
from the workload owner's perspective. The namespace deletion is a separate
harness operation after the lifecycle safety check. Use a fresh handoff each run.

```bash
proof=evidence/k3s-core-freeze
scope=baha-freeze-$(openssl rand -hex 6)
app=docker.io/library/python@sha256:2dafa4c95926379dcc636436837cce19e084c7c42cf65f141e011529febca06e
cache=docker.io/valkey/valkey@sha256:082126f460d612af52b7266ca1b20e870a2f03487c680fabd1d6c053f6d2d6b1
handoff=$(mktemp)
go run "./$proof" "$proof/intent.yaml" "$scope" "$app" > "$handoff"
python3 "$proof/compose_reference.py" "$handoff" "$cache"
python3 "$proof/smoke.py" "$handoff" "$cache" kubectl --context "$PROOF_CONTEXT"
```

The acceptance boundary remains the final v0.4.31 source. This work is a
technical self-review of a pre-freeze snapshot. The final source, full native
journeys and broader release acceptance still require their existing gates.

## Live receipt

The final K3s v1.36.4+k3s1 and rootless Docker fixture executions on 2026-12-26
used the same handoff. Intent SHA-256 was
`203c5d0417d0616a876ec7010713e70a3c36f1cbebd24fde5c755648ab47a11c`.
The namespace was `baha-freeze-f59edcdd6edf`, ApplicationID
`08189c90-eeb9-46f5-89b8-678846dfb914` and DeploymentID
`48152c27-9cb3-4353-8cfd-77b0f8cbbd64`.
The VM's SSH key was checked through its trusted hypervisor guest agent.
The session checked live cluster leases and used the local BaseHarbor native
test lock. Both fixture commands exited zero.

```text
preflight=allowed denied_dry_run=Forbidden namespace_secret_node_cross_scope=Forbidden
same_name_foreign_owner=blocked
ready_replicas=1 authenticated_cache=PASS observed_image=docker.io/library/python@sha256:2dafa4c95926379dcc636436837cce19e084c7c42cf65f141e011529febca06e
owned_withdrawal=PASS external_namespace_pvc_service=preserved
fixture_namespace=removed
compose_health=healthy authenticated_cache=PASS configured_image=docker.io/library/python@sha256:2dafa4c95926379dcc636436837cce19e084c7c42cf65f141e011529febca06e
compose_inventory=empty
final_get_namespaces_selector=success_empty
```

The removal sequence requires successful API reads for the withdrawn Deployment
and Service, their owned workload descendants, the remaining namespace
inventory and final namespace absence. The namespaced inventory contained only
the fixture controller's cache Deployment, cache Service and pending PVC
after the workload's removal. No PV was provisioned. The final independent
`kubectl get namespaces -l proof.baseharbor.dev/fixture -o name` exited zero
with empty output.

The first K3s attempt failed because the readiness code string escaped line
endings incorrectly. The second reached readiness but hit the foreground
deletion wait limit. Both disposable namespaces were independently confirmed
absent with successful API calls. The final run corrected the readiness code
and used UID-preconditioned background deletion with checked absence of owned
descendants. None of the failed attempts count as a passing lifecycle run.

The final source-side ownership witness also resolved distinct Target names
through the same native-access alias and scope. The shared ApplicationID was
`0d04a2dd-4581-4960-b730-5cfe685b6f8d`. Its two deployment records
`6a30f6bf-5281-443b-86f3-1e7f50486992` and
`515f3698-15e4-4c52-8f0a-6c77b40b197f` produced an identical
Observe/Destroy runtime selector. This is a separate contract witness from the
single-deployment smoke.
