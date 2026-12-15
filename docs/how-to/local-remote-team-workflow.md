# Local, remote and team development

Use the same repository workflow whether the selected BaseHarbor Core is on your workstation or on a remote host. A management connection identifies how the CLI reaches a Core; a Target identifies where that Core deploys an application; the application environment selects that deployment's configuration and state.

## Local development

From an existing application repository, initialize or adopt its contract once, inspect the plan, then converge the selected environment:

```bash
baha app setup init
baha app plan -e dev
baha app up -e dev
baha app status -e dev
```

Ordinary trusted-local development does not require `baha access login`. `baha app setup init` records the repository-owned application contract; `baha app up` performs the lifecycle. Neither an environment name nor a Target name is a substitute for the other. See [application commands](../cli/applications.md) and [environment selection](environments.md). The read-only `baha app connection list` command lists explicit cross-application connectivity rules; it is separate from the workstation's Management connection to Core.

## One remote Core

On the machine that owns the Core, prepare it and issue one private workstation invitation:

```bash
baha platform local up
baha access user invite
```

Transfer the invitation securely. On the developer workstation, load the shell integration before selecting the Target with `baha context use`. For Bash, run `source <(baha system shell completion bash)`. In automation, pass `--target NAME` or set `BASEHARBOR_TARGET` explicitly. Redeem the invitation and select the resulting Workstation Target:

```bash
baha platform remote connect /path/to/invitation.json
baha target list
baha context use <workstation-target>
baha target show <workstation-target>
baha platform remote status
baha platform remote doctor
```

Then work from the application repository using the selected remote Target:

```bash
baha app setup init
baha app plan -e dev
baha app up -e dev
baha app status -e dev
```

The import command prints the exact name of the new Workstation Target; use that name for `baha context use` and `baha target show`. `baha target list` shows configured Targets. `baha platform remote status` and `baha platform remote doctor` verify the selected Core and its version relationship. Enrollment attaches this workstation to the Core and creates a device identity; it does not grant a human operator role. A policy that requires an operator session still uses `baha access login -e dev`. The workstation Target is separate from the Core Target, and a failed remote operation never falls back to a local runtime. See the [workstation enrollment contract](../spec/zero-friction-workstation-onboarding-v0427.md) and [Target commands](../cli/targets.md).

## Shared team access

Create a person and their first workstation on the owning Core:

```bash
baha access user invite
```

For another workstation belonging to an existing person, issue a separate invitation with `baha access workstation new`. Each device has its own revocable identity. Manage devices with `baha access workstation list` and `baha access workstation revoke NAME`; manage people with `baha access user list` and the explicit `baha access user offboard LOGIN` flow.

After the person signs in where policy requires it, assign the intended access profile and Targets through the guided command:

```bash
baha access grant assign PERSON
baha access whoami
```

Access assignment is scoped to the selected installation and Targets. A shared organization configuration can provide versioned defaults, but it is not a grant, a synchronized global authority or a copy of live deployment state. See [security and trust commands](../cli/security-trust.md) and [organization configuration](../explanation/organization-configuration.md).

## Profiles, credentials and recovery

The one-use workstation invitation is credential-bearing device enrollment. It is not a general profile-sync bundle. For a selected application's eligible local developer credentials, the CLI currently provides an explicit encrypted export:

```bash
baha app data secure-profile export --password-file /path/to/owner-only-password
```

There is no `baha app data secure-profile import` command. Do not copy remote provider secrets or treat a connection profile as permission to use a Target. Use native Git, SSH, kubeconfig and cloud credential chains when they already work; use verified system or explicitly configured CA trust for TLS. Never work around a trust failure by disabling certificate verification. If the exact image is already in the destination's native image store, that store can be used without a registry. When artifacts must move between hosts, use an existing OCI-compatible registry and its configured authentication/trust; BaseHarbor does not silently install a registry or make GitOps/CI mandatory for local development. See [security and trust](../cli/security-trust.md), the [delivery contract](../spec/delivery-provider-v1.md) and [platform support](../reference/platform-support.md).

Application recovery is separate from workstation/profile portability:

```bash
baha app data backup
baha app data restore
```

Backup does not prove that a new application schema is compatible with an older image. The application and its existing migration tool own schema changes and compatibility evidence; BaseHarbor does not execute a generic migration engine. See [backup and restore](backup-restore.md) and [candidate contract](../spec/candidate-contract-v1.md).

## Exact versions and promotion boundary

Readable release or component versions help people identify a choice. Inspect the recorded view with `baha app version`; use `baha app versions --all-targets` to compare deployments across Targets. `baha app status` renders the same version section inside the readiness view, so status and versions are one unified view of the recorded truth, never two parallel realities. Wanted, applied and observed references are separate recorded dimensions. A missing dimension is shown as unclear; an observation that differs from the last applied value is stale. Component rows show image repository/tag and observed image digest when available; each row names its portable source identity or says unmapped, and `-c` filters the rows by component or source on status, version and versions. Use `baha app source resolve -o json` to inspect component-to-repository provenance.

The immutable applied identity must resolve to a Git commit or OCI digest; a mutable Git branch/tag or image tag alone is not an exact candidate. A missing Git revision stays unknown, and OCI annotations alone do not prove Git provenance. Each record is scoped to an application, Target and environment, with intended/applied/observed values kept independent. `stage` is a readable label, not another deployment identity or policy boundary. Exact-candidate consumption does not build or migrate. The generalized cross-environment `baha promote` operation is deferred to v0.4.28 and is not a supported v0.4.27 command. `baha app update` updates supported application source; it is not promotion or database rollback. See the [candidate contract](../spec/candidate-contract-v1.md), [application commands](../cli/applications.md) and [PostgreSQL migration boundary](../reference/postgresql-and-migrations.md).

### Further reading

- [First application](../tutorials/getting-started.md)
- [Remote workstation details](remote-workstation.md)
- [Target concepts](../explanation/targets.md)
- [Machine-readable command and operation mapping](../reference/cli-machine-coverage.md)
