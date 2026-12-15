# Target commands

Targets select where and how BaseHarbor realizes a deployment.

```text
baha target
baha target list
baha target show
baha target new
baha target remove
baha context use
baha context clear
```

Use `baha context clear --persisted` to also clear the saved selection for this installation, including a selection carried over from an older release. The Target definition, runtime and data stay in place.

## Local Core isolation boundary

A single host currently has **one local Core management authority**. Multiple Target names using the same `local` access share its Core runtime and provider/deployment registry; creating a second local Target does **not** create an isolated Core. A conflicting definition fails without mutation:

```text
access "local" already exists with different provider/reference
```

First inspect the registered Targets with `baha target list`. Reuse the existing local access only when sharing that Core is intended. For an isolated Docker/Podman installation, use a **separate host** and the existing `baha platform node add` / `baha platform node connect` enrollment workflow. Do not remove or overwrite the existing local access registry to force isolation.

## Target resolution

A Target can be selected through:

1. explicit global `--target NAME`;
2. activated shell Target;
3. organization/platform defaults;
4. configured default Target.

Portable Application Intent does not contain Docker/Podman/Kubernetes-specific Target mechanics.

## Important distinction

Target selection is deployment context. It is not a capability provider choice and not a delivery-provider choice.

```text
runtime != capability != delivery
```

Use `baha target show` to inspect the effective Target and provenance before mutation.

## Detach and restore a Target definition

`baha target remove NAME` removes the selected configuration entry after **Warning**
and two explicit acknowledgements of its current impact plan. Existing deployments,
provider bindings, native processes, volumes, data and access definitions remain.
The command preserves a protected copy of the original Target and access references
and returns its `recovery_file`. Retention does not establish working service access,
certificate renewal or authentication continuity; unknown consumer results remain partial.

If the removed entry supplied automatic Target selection, that selection remains
blocked. BaseHarbor does not silently choose another runtime or access policy.
Restore the original definition with its displayed recovery file, then explicitly
select the restored Target when appropriate:

```bash
baha target remove docker-dev -o json
baha target new docker-dev --from-recovery /path/from/recovery_file -o json
baha context use docker-dev
```

JSON invocation returns the current structured plan when acknowledgement is missing.
Use `BASEHARBOR_PROVIDER_CHANGE_CONSENT` in a trusted CLI invocation, or the MCP
`provider_change_consent` object, with that plan's ID and both independent stages.
Restoration also requires its own current plan. `--yes` does not grant these stages.
Restoration cannot override the original runtime/access/authentication references,
overwrite an existing Target or access owner, or silently move the retained data
to another data root. It does not activate the restored route automatically.
Partial preparation retains protected recovery for inspection and a fresh retry.

## Runtime and Target Access are separate axes

A Target selects both:

```text
Target
├── Runtime Provider
└── Target Access Provider
```

They do not have to be the same provider.

Local Docker example:

```bash
baha target new docker-dev \
  --runtime-provider docker \
  --access local-docker \
  --access-provider local \
  --reference local
```

Remote Docker/Podman hosts use the Node Connector enrollment workflow rather than hand-authoring access records:

```bash
baha platform node add node-a --runtime podman
baha platform node list
baha platform node status node-a
```

The default path uses an owner-local Core connection profile containing the verified public API and Connector endpoints and pinned CA. The tenant UUID is obtained from the authenticated Core operator membership and is never guessed or requested from the developer. Advanced flags may override endpoint/CA values, but a supplied tenant UUID cannot override the Core membership. Missing or ambiguous public TLS identity fails closed instead of using loopback.

`baha platform node add` is guided on a terminal. It creates the remote Target and writes one owner-only enrollment bundle containing the short-lived one-use authorization. Copy that file to the remote host and run:

```bash
baha platform node connect /path/to/node-a.json
```

The remote command consumes the bundle through the existing Connector bootstrap API, keeps the private key local, installs the rootless user service, and establishes outbound mTLS. Token and nonce values are never accepted as process arguments or written to logs. For automation, provide the explicit `node add` options shown by `--help`; non-TTY mode never prompts.

To disconnect a node, inspect its state and review both explicit acknowledgements of the concrete current plan:

```bash
baha platform node status node-a
baha platform node disconnect node-a --yes
```

Disconnect revokes Connector admission and submits its current certificate for issuer revocation. It preserves the Target definition, node registration, provider bindings and deployment recovery owners. Native workloads, provider data and foreign infrastructure are not destroyed; retained material does not prove continued service access.

Review the current concrete plan before confirming. `--yes` and MCP `approval=true` provide ordinary operation approval only. Unknown remote consequences and loss of control access require **Warning** and two independently explicit acknowledgements of that plan. JSON clients supply `BASEHARBOR_PROVIDER_CHANGE_CONSENT` for a trusted CLI invocation; MCP uses `provider_change_consent`. Missing consent returns the structured plan without revocation. Core HTTP callers obtain the authoritative plan through `POST /api/v1/connectors/disconnect-plan` and acknowledge its current scope ID through `POST /api/v1/connectors/disconnect`; the plan route never executes supplied consent.

The result separates admission revocation, certificate revocation, retained owners and unverified remote data/access. A partial issuer or recovery failure remains partial and retains the owner needed for a newly reviewed retry. CLI/MCP aggregate known local recovery owners with the authenticated Core plan; direct Core HTTP covers its own authoritative owners. Reconnection needs existing authorized enrollment/renewal and never bypasses mTLS.

Kubernetes/OpenShift can use native API access without a Node Connector:

```text
runtime = kubernetes|openshift
access.provider = native-api
```

The legacy `--provider` flag remains an alias for `--runtime-provider`.
Non-local access must declare `--access-provider` explicitly.

## Example: inspect deployment context before applying

After creating `docker-dev` as above, with a working Docker runtime:

```bash
baha target list
baha target show docker-dev -o json
baha --target docker-dev plan -e dev
baha --target docker-dev up -e dev
```

Run the last two commands inside an application repository. Confirm `runtime_provider`, access settings and the plan's environment before applying. An explicit `--target` applies to that invocation without relying on the shell's active Target. Target registration alone does not install Docker or validate every provider capability.

## Remote Core-owned Docker/Podman

When the Docker/Podman runtime belongs to the same host as the Core installation, the developer workstation does not need a Node Connector. Configure a remote `baseharbor-core` access Target with the same name and runtime as the Core installation. Its `--tenant-id` must match the operator's actual Core membership; the pinned HTTPS/OIDC profile verifies it again against the live Core. No local runtime is used.

```bash
baha target new vm-core --runtime-provider docker --access vm-core-management --access-provider baseharbor-core --reference vm-core --tenant-id 11111111-1111-4111-8111-111111111111
baha context use vm-core
```

The pinned `BASEHARBOR_CONNECTION_PROFILE` and valid operator session are required before `baha context use`. This creates only a client-side route; the Core stays the authority for source admission, consent and the application lifecycle.

## Local Docker engine selection

Rootless Docker is the default. The provider resolves and verifies one Unix socket before any lifecycle operation, then uses `docker --host SOCKET` for Compose, inspection, execution, volume recovery and cleanup. A failed or rootful selection never falls back to System Docker.

For a fresh Target the precedence is explicit Target endpoint or context, `DOCKER_CONTEXT`, `DOCKER_HOST`, then the active Docker context. With the `default` context and no explicit rootful intent, BaseHarbor selects `/run/user/<uid>/docker.sock`. An active rootless context is resolved to its actual socket. Application environment variables cannot override this engine selection.

```bash
baha target new local-dev --runtime-provider docker --access local-docker --reference local --docker-context rootless --default
baha target show local-dev --json
baha --target local-dev status --json
baha --target local-dev doctor --json
```

These read results include `docker_engine.endpoint`, `mode`, `daemon_id`, `selection_origin` and `verified`. Human output exposes the socket and mode too. If Rootless Docker is unavailable, start that daemon or correct the explicitly selected Target; BaseHarbor does not use `/var/run/docker.sock` instead.

The first owned lifecycle operation records a protected `runtime/docker-engine.json` binding under the Target state directory. Subsequent CLI and MCP operations use that binding even when their ambient Docker contexts differ. A changed endpoint, mode or daemon identity refuses mutation, duplicate bootstrap and cleanup. Existing Core state without a binding must have provable owned resources on the selected engine. When System Docker is reachable, an existing same-Target project there also blocks a fresh duplicate bootstrap on Rootless Docker.

Existing rootful installations remain intact. Maintaining one requires explicit Target configuration with `docker-endpoint: unix:///var/run/docker.sock` and `docker-mode: rootful`; these values also have `--docker-endpoint` and `--docker-mode` Target-create options and `docker_endpoint`/`docker_mode` machine/MCP fields. This is explicit maintenance intent, not a migration. Do not remove protected state or switch a recorded Target's socket to move existing data. For an independent Core installation, use a separate host with its own Target and authenticated Connector access; another local Target name shares this host's Core.

## Guided first-run Rootless Docker repair

For a new, unconfigured local Docker Target, `baha platform local up` checks the selected daemon before preparing the Core image. If the rootless socket is unavailable, an interactive session explains the detected problem and the exact repair plan. The plan may install Ubuntu/Debian `uidmap` using `sudo`, configure the user-scoped Rootless Docker daemon with `dockerd-rootless-setuptool.sh install --force`, and start or re-enable its systemd user service. Every host-changing step requires **separate affirmative approval** (default No); `--yes` does not authorize privilege escalation or Docker setup.

System Docker is not stopped, changed or silently substituted. After setup BaseHarbor restores the default Docker CLI context and verifies the original selected rootless endpoint. Existing user services are started rather than reinstalled. Explicit Docker contexts/endpoints, remote Targets and Podman are excluded.

The guided repair currently requires Linux on Ubuntu/Debian with a user systemd session, Docker rootless setup tools and existing non-overlapping subordinate UID/GID mappings of at least 65536 IDs in `/etc/subuid` and `/etc/subgid`. If those mappings or setup tools are missing, BaseHarbor reports actionable prerequisites without changing the host. Noninteractive runs stop without sudo or installation and require manual provisioning. A failed step does not fall back to rootful Docker; rerun after resolving the reported failure.

## Editable deployment policies

New Targets can select editable best-practice defaults with `baha target new NAME ... --deployment-preset development|test|staging|production|custom`. In the guided Target wizard, `development` is suggested; overrides are explicit. No policy is silently imposed on existing Targets.

Inspect a configured Target using `baha target policy show NAME`. To change its protected policy later, use `baha target policy edit NAME --deployment-preset test`; this resets the previous overrides to the selected preset. To change one option without resetting the others, use `baha target policy edit NAME --deployment-dirty yes` (or the respective `--deployment-branches`, `--deployment-commit`, `--deployment-remote-commit`, `--deployment-approval`, and `--deployment-image-digest` flags). An explicit `--deployment-preset none` removes a local Target policy and restores legacy behavior.

Changes use the protected Target configuration owner with compare-and-swap; runtime, tenant, access binding and installed workloads are preserved. Only existing locally owned Targets support this edit command. A remote Target edit fails closed until the owning Core exposes an authenticated operator mutation endpoint; running the command locally never weakens that remote Core's policy. Strict deployments without Core-verified provenance are refused, not treated as approved based on client-provided metadata.
