# Core workflow commands

Initialize the first tenant explicitly with `baha access tenant init -e dev` on
the locally owned Core. `baha platform local up` never assigns the first tenant owner. See
[Security and trust commands](security-trust.md).

## Connect a developer workstation

On the Core VM, start the Core and initialize the first operator as described under [local Core startup](#baha-platform-local-up). Then run
`baha access user invite`. `baha platform local up` starts the Core providers and checks for ORAS before
changing provider state. If ORAS is missing, Baha explains its OCI digest and
artifact-verification role and asks before installing a checksum-verified
user-local copy. Before starting Core, it resolves and pulls the configured
BaseHarbor Runtime image by immutable digest, so the first application deploy
does not discover a missing image. `baha access user invite` waits for Core readiness, configures the
managed LAN HTTPS endpoint and writes a private, one-use JSON invitation. Do
not start a separate `baha platform local serve` process.

Transfer the invitation securely. On the developer workstation, run
`baha platform remote connect FILE`, accept the suggested workstation alias such as
`dev-docker-1` or pass `--target-name NAME`, then explicitly select it with
`baha context use NAME`. The alias does not rename the Core Target. The workstation's
own local Core Target remains available. Subsequent application lifecycle
commands run on the workstation through the selected Core Target. See the normative
[Core-to-workstation onboarding flow](../spec/zero-friction-workstation-onboarding-v0427.md).

This device enrollment is separate from interactive human-operator OIDC login.
See [Security and trust commands](security-trust.md) for operator authentication.

These commands form the shortest normal BaseHarbor workflow.

| Command | Purpose | Safety |
| --- | --- | --- |
| `baha app setup init` | Initialize or adopt the current repository, | Mutating |
| `baha platform local up` | Start or reconcile the local Core | Mutating |
| `baha platform local down` | Stop the local Core while preserving data | Mutating |
| `baha platform local status` | Show local Core readiness | Read-only |
| `baha app plan` | Show the application plan | Read-only |
| `baha platform local doctor` | Diagnose the local Core | Read-only by default |
| `baha platform destroy` | Remove the complete installation across configured Targets | Destructive |
| `baha system update` | Update BaseHarbor and Core providers through the supported update path | Mutating |
| `baha system version` | Show build version | Read-only |

## `baha platform local up`

The implicit `local` Target uses Docker. On a Podman-only host, register rootless Podman first with `baha target new podman-local --runtime-provider podman --access local-podman --reference local --default`, then run `baha platform local up`.

Use `baha platform local up` to start a fresh Core from the CLI on the owning
host. Use a verified rootless Docker or Podman engine on Linux, or follow the
[Apple Silicon Dev Local guide](../how-to/macos-dev-local.md) to prepare Docker
Desktop or a rootless Podman Machine on macOS. The first start uses local OS and
runtime ownership and can resume its own incomplete installation.
Once the Core reports `READY`, run `baha access tenant init -e dev`, choose
**Managed/shared Keycloak**, and complete the browser sign-in. Existing Core
operations use an authenticated operator. If you have already configured external
OIDC, the Core follows that operator policy.
See [Operator authentication](../explanation/authentication.md#operator-authentication).

Fresh targets use one native PostgreSQL server and one OpenBao server. Stable endpoints, administration and bootstrap services remain separate; the standard startup plan contains seven services, not a hidden HA cluster. OpenBao keeps authoritative PostgreSQL storage with native TLS. Memory planning counts the selected topology and reports estimates, not measured usage.

```bash
# Default single-server control plane outside an application repository
baha platform local up --yes
# Explicit HA on a separate fresh target
baha platform local up --ha --yes
```

Repository `ha: true` requests HA when creating its initial control plane. A retained target keeps its recorded topology; requesting HA on an existing single-server target fails before mutation. Use a separate target or deliberately destroy and recreate it. There is no pre-freeze state migration or legacy topology support. `status` and `doctor` report actual members and the effective availability guarantee.

The command selects the local Core on the effective Target, independent of the working directory. To converge a repository application, run `baha app up`.

Use `--target NAME` for explicit Target selection and `--no-input` for automation. `--yes` confirms supported decisions only.

`baha platform local up` is fail-closed: validation and preflight are expected before runtime mutation.

## `baha platform local status`

Use `baha platform local status` on the owning Core and `baha platform remote status` for a connected Core. Each returns structured status with `-o json`. Use `baha app status` for the application.

## `baha platform local doctor`

Use `baha platform local doctor` when a command fails or readiness is unclear.

Use `baha app doctor` for repository applications and `baha platform remote doctor` for a connected Core.

`--fix` is an explicit mutating mode and cannot be treated as read-only automation.
For a remote Target, Doctor compares the developer CLI and Core build versions.
A mismatch fails the version check and prints the exact `baha system update --version
<CLI_VERSION> --yes` command for the Core host. Development builds have no
published release command, so Doctor says to install the matching build there.

## `baha platform destroy`

`baha platform destroy` always removes the BaseHarbor installation across all configured
Targets, regardless of the current directory. It removes registered applications,
owned providers and runtime resources, Core services, BaseHarbor configuration,
and local state. Application source repositories and external infrastructure are
preserved. Use `baha app setup destroy NAME` to remove just one application while
keeping the installation.

The command displays the concrete impact plan and requires its consequence
acknowledgements; `--yes` does not skip them. Owned data is selected for permanent
deletion and requires a separate data-deletion consent. External recovery files
and resources whose ownership cannot be verified are preserved. If a Target
cannot be inventoried, destruction stops before mutation and retains ownership
state so the issue can be fixed and retried.

When one remote Core Target is configured, `baha platform destroy` sends the full
installation operation through its authenticated Core connection from this
workstation, then runs native cleanup for local Docker/Podman Targets. The
remote Core returns its terminal receipt on the same HTTPS request because the
operation removes its own journal and identity services. More than one remote
Core is refused before mutation so each installation can receive a separately
reviewed plan. With only local Targets, the existing native path is used.

## Example: start, inspect and stop an order API

Inside a scaffold created with `baha app setup new orders-api --stack go --http --sql`, with a configured runtime Target:

```bash
baha app plan -e dev
baha app up -e dev
baha app status -o json
baha app doctor
baha app down
```

The plan previews deployment; `up` converges it; status reports its result. `baha app down` stops the application's runtime while preserving persistent data. Use `baha app up` to resume it. To stop the local Core, use `baha platform local down`.

## Destroy inventory and recovery material

```bash
baha platform destroy -o json
baha platform destroy --yes -o json
```

The plan names owned containers, networks and volumes, including older resources from the same target. Creation time alone never grants ownership. Runtime cleanup verifies remaining resources before deleting installation state. Existing OpenBao recovery files are listed as preserved operator-held material; installation destruction never deletes or reads their contents.

If one Target runtime cannot be reached, BaseHarbor leaves that runtime untouched and reports it as `PRESERVED`, while continuing cleanup on reachable Targets. Local configuration and ownership state are removed after the acknowledged workstation destroy; remote Target services are never implied to have been removed when they could not be inspected.

JSON and the MCP destroy operations return `resources`, `preserved` and `results` from the same lifecycle. A successful container cleanup removes its unshared anonymous volumes; declared external repository volumes remain preserved.

When installation cleanup removes one deployment, the remaining consumer plan
can change. Before the next deployment, BaseHarbor displays that current remainder
and requires two new confirmations plus separate data-deletion consent. In JSON,
`approval_required` / `impact-confirmation-required` includes the remaining plan
and `continuation` with the previous plan ID and completed deployment IDs.
`destroyed: false` and `results` preserve actual progress. Confirm the new plan to
continue; do not replay a failed mutation or reuse the earlier acknowledgement.

## Provider update and point recovery

`baha system update --check` inspects a published release without changing providers. A supported update requires `--yes`, immutable image identities and verified recovery points.

`baha system update --recover --version VERSION --yes` explicitly restores the owned HA PostgreSQL and DCS to that update’s verified backup point and retains displaced volumes. It does not replace the CLI. Transactions after the backup point are lost; an update failure never triggers this rewind automatically. Unknown commit/fencing states require reconciliation. See the [provider update contract](../spec/core-provider-update-v1.md) for topology and version boundaries.
