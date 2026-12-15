# MCP reference

BaseHarbor exposes a bounded MCP surface for coding agents.

Start the local MCP server:

```bash
baha system mcp serve
```

Discover machine-facing operations with:

```bash
baha system agent describe -o json
```

## Semantic tools

For `baseharbor.app.setup.register` and `baseharbor.app.setup.init`, declare `Version`, `Name`,
`Environment` and the application requirements in `intent`. Omit `ApplicationID`:
BaseHarbor assigns and persists it during authorized creation and returns it in
the result. Use `tools/list` for the complete generated input schema. Existing
repository intent is never overwritten by adoption.

The complete current registry is checked against actual MCP discovery by the source tests. The table is generated from the typed operation metadata; handwritten partial tool lists are not authoritative.

<!-- BEGIN GENERATED MCP REGISTRY -->

| Tool | Safety | Policy required | Approval required |
| --- | --- | --- | --- |
| `baseharbor.platform.destroy` | `destructive` | false | true |
| `baseharbor.system.release.check` | `read_only` | false | false |
| `baseharbor.platform.local.status` | `read_only` | false | false |
| `baseharbor.platform.local.doctor` | `read_only` | false | false |
| `baseharbor.platform.local.up` | `mutating` | false | false |
| `baseharbor.platform.local.down` | `mutating` | false | false |
| `baseharbor.platform.local.repair` | `mutating` | false | false |
| `baseharbor.platform.local.destroy` | `destructive` | false | true |
| `baseharbor.platform.secrets.status` | `read_only` | false | false |
| `baseharbor.platform.secrets.bootstrap` | `mutating` | false | false |
| `baseharbor.platform.secrets.unseal` | `mutating` | false | false |
| `baseharbor.platform.secrets.rotate` | `mutating` | false | false |
| `baseharbor.system.domain` | `mutating` | false | false |
| `baseharbor.system.credentials` | `mutating` | false | false |
| `baseharbor.app.data.env` | `read_only` | false | false |
| `baseharbor.env.destroy` | `destructive` | false | true |
| `baseharbor.app.data.services` | `read_only` | false | false |
| `baseharbor.app.connection.list` | `read_only` | false | false |
| `baseharbor.app.connection.add` | `mutating` | false | false |
| `baseharbor.app.connection.remove` | `mutating` | false | false |
| `baseharbor.access.whoami` | `read_only` | false | false |
| `baseharbor.platform.provider.author.init` | `mutating` | false | false |
| `baseharbor.platform.provider.author.test` | `read_only` | false | false |
| `baseharbor.app.source.list` | `read_only` | false | false |
| `baseharbor.app.versions` | `read_only` | false | false |
| `baseharbor.app.show` | `read_only` | false | false |
| `baseharbor.app.setup.register` | `mutating` | false | false |
| `baseharbor.app.setup.init` | `mutating` | false | false |
| `baseharbor.app.setup.configure` | `mutating` | false | false |
| `baseharbor.app.data.secrets.identity.rotate` | `mutating` | false | true |
| `baseharbor.app.data.secrets.identity.revoke` | `destructive` | false | true |
| `baseharbor.app.data.tls.update` | `mutating` | false | false |
| `baseharbor.system.trust.status` | `read_only` | false | false |
| `baseharbor.system.trust.export` | `mutating` | false | false |
| `baseharbor.system.trust.install` | `mutating` | false | true |
| `baseharbor.system.trust.uninstall` | `mutating` | false | true |
| `baseharbor.app.down` | `mutating` | false | true |
| `baseharbor.app.preflight` | `read_only` | false | false |
| `baseharbor.app.perses.status` | `read_only` | false | false |
| `baseharbor.app.perses.enable` | `mutating` | false | true |
| `baseharbor.app.perses.disable` | `mutating` | false | true |
| `baseharbor.app.perses.remove` | `destructive` | false | true |
| `baseharbor.app.data.secrets.list` | `read_only` | false | false |
| `baseharbor.app.data.secrets.set` | `mutating` | false | false |
| `baseharbor.app.data.secrets.delete` | `destructive` | false | true |
| `baseharbor.app.data.secrets.tls-set` | `mutating` | false | false |
| `baseharbor.platform.node.add` | `mutating` | false | false |
| `baseharbor.platform.node.connect` | `mutating` | false | true |
| `baseharbor.platform.node.list` | `read_only` | false | false |
| `baseharbor.platform.node.status` | `read_only` | false | false |
| `baseharbor.platform.node.disconnect` | `destructive` | false | true |
| `baseharbor.target.new` | `mutating` | false | false |
| `baseharbor.target.remove` | `mutating` | false | true |
| `baseharbor.platform.stack.list` | `read_only` | false | false |
| `baseharbor.platform.stack.show` | `read_only` | false | false |
| `baseharbor.platform.stack.new` | `mutating` | false | false |
| `baseharbor.app.source.init` | `mutating` | false | false |
| `baseharbor.app.source.map` | `mutating` | false | false |
| `baseharbor.target.current` | `read_only` | false | false |
| `baseharbor.target.list` | `read_only` | false | false |
| `baseharbor.platform.runtime.capabilities` | `read_only` | true | false |
| `baseharbor.platform.runtime.list` | `read_only` | true | false |
| `baseharbor.platform.runtime.inspect` | `read_only` | true | false |
| `baseharbor.platform.runtime.metrics` | `read_only` | true | false |
| `baseharbor.platform.runtime.start` | `mutating` | true | true |
| `baseharbor.platform.runtime.stop` | `mutating` | true | true |
| `baseharbor.platform.runtime.restart` | `mutating` | true | true |
| `baseharbor.app.list` | `read_only` | false | false |
| `baseharbor.app.setup.prune` | `destructive` | false | true |
| `baseharbor.app.setup.inspect` | `read_only` | false | false |
| `baseharbor.app.source.inventory` | `read_only` | false | false |
| `baseharbor.app.source.resolve` | `read_only` | false | false |
| `baseharbor.app.source.status` | `read_only` | false | false |
| `baseharbor.app.source.update` | `mutating` | false | false |
| `baseharbor.app.pull` | `mutating` | true | true |
| `baseharbor.app.setup.edit` | `mutating` | true | true |
| `baseharbor.app.footprint.show` | `read_only` | false | false |
| `baseharbor.app.setup.new` | `mutating` | false | false |
| `baseharbor.app.plan` | `read_only` | false | false |
| `baseharbor.app.up` | `mutating` | true | false |
| `baseharbor.app.status` | `read_only` | false | false |
| `baseharbor.app.doctor` | `read_only` | false | false |
| `baseharbor.app.observe` | `read_only` | false | false |
| `baseharbor.app.evidence` | `read_only` | false | false |
| `baseharbor.app.update` | `mutating` | true | false |
| `baseharbor.app.repair` | `mutating` | true | false |
| `baseharbor.app.data.backup` | `mutating` | false | false |
| `baseharbor.app.data.restore` | `mutating` | true | false |
| `baseharbor.app.setup.destroy` | `destructive` | true | true |
| `baseharbor.app.policy.check` | `read_only` | true | false |
| `baseharbor.platform.provider.list` | `read_only` | false | false |
| `baseharbor.platform.provider.show` | `read_only` | false | false |
| `baseharbor.platform.provider.verify` | `read_only` | false | false |
| `baseharbor.platform.provider.add` | `mutating` | true | false |
| `baseharbor.platform.provider.remove` | `destructive` | true | true |
| `baseharbor.platform.organization.inspect` | `read_only` | false | false |
| `baseharbor.platform.organization.check` | `read_only` | false | false |
| `baseharbor.platform.organization.set` | `mutating` | true | false |
| `baseharbor.platform.organization.update` | `mutating` | true | true |
| `baseharbor.app.policy.explain` | `read_only` | false | false |

<!-- END GENERATED MCP REGISTRY -->

`baseharbor.target.current` reports the effective Target plus repository-resolved application/environment context. It accepts an optional target selector and returns the same target semantics as `baha target -o json`.

These are BaseHarbor lifecycle operations, not wrappers around CLI commands.

`baseharbor.app.up` converges the desired application. Discover the available MCP operations through `tools/list`.

`baseharbor.app.evidence` is read-only and returns the same deterministic evidence bundle as `baha app evidence -o json`, including recovery contributor evidence and bounded audit history.

`baseharbor.app.setup.destroy` is destructive and requires explicit approval.

Backup and restore accept an owner-only local password-file reference. Plaintext backup passwords are not accepted as MCP arguments.

## Operator authorization

MCP does not define its own RBAC model. Every mutating or destructive tool passes through the shared BaseHarbor Machine Operator Authorization boundary before mutation begins.

- development uses explicit `trusted-local` actor semantics;
- managed environments require the configured authenticated operator identity and fail closed when it is missing or invalid;
- machine safety metadata (`read_only`, `mutating`, `destructive`, policy and confirmation requirements) is preserved by the authorization decision;
- authorization/audit metadata is secret-safe and never returns bearer tokens, refresh tokens, private keys or equivalent credential material.

## Rules

- MCP uses the same semantic lifecycle as CLI/JSON.
- MCP is local stdio in this release.
- MCP does not expose a generic shell.
- MCP does not grant unrestricted Docker, Compose, Podman or provider-native execution.
- Operations carry read-only, mutating or destructive safety semantics.
- Authorization, policy, ownership, preflight, reconciliation, verification and secure bindings cannot be bypassed.
- Operations do not prompt interactively; unresolved choices return typed actionable results.
- Outputs are secret-safe.
- Runtime-specific realization details do not become MCP semantics.

The authoritative operation and safety schema is the versioned machine contract returned by `baha system agent describe -o json` and implemented by the typed machine operation registry.


## Client permissions

A safe default is to allow inspection/planning tools and keep every mutating lifecycle tool behind explicit client approval.

For clients that normalize the server name `baha` plus MCP tool dots into underscore-separated permission keys, an example is:

```json
{
  "permission": {
    "baha_*": "ask",
    "baha_baseharbor_target_current": "allow",
    "baha_baseharbor_app_status": "allow",
    "baha_baseharbor_app_source_resolve": "allow",
    "baha_baseharbor_app_source_status": "allow",
    "baha_baseharbor_app_setup_inspect": "allow",
    "baha_baseharbor_app_plan": "allow",
    "baha_baseharbor_app_doctor": "allow",
    "baha_baseharbor_app_observe": "allow",
    "baha_baseharbor_app_evidence": "allow",
    "baha_baseharbor_app_policy_check": "allow",
    "baha_baseharbor_app_policy_explain": "allow"
  }
}
```

Permission-key syntax is client-specific. The behavioral rule is not: read-only understanding/planning/verification may be allowed automatically, while `baseharbor.app.up`, lifecycle `baseharbor.app.update`, `baseharbor.app.source.update`, `baseharbor.app.repair`, `baseharbor.app.data.backup`, `baseharbor.app.data.restore` and `baseharbor.app.setup.destroy` remain approval-gated.

`baseharbor.app.setup.inspect` is read-only but can inspect repository paths or Git URLs. Environments with stricter information-boundary requirements may therefore keep it on `ask` even though it does not mutate state.

`baseharbor.app.setup.destroy` additionally requires BaseHarbor's explicit destructive approval contract; client permission alone is not sufficient.

## Lifecycle timeouts

Mutating lifecycle operations are semantic converge operations and can legitimately take longer than a typical MCP request, especially when images must be pulled or built, providers need readiness time, or backup/restore is involved.

Do not configure a very short client timeout such as 30 seconds. Use at least 180 seconds for realistic application work; 300 seconds is the recommended general-purpose starting point.

Example client setting:

```json
{
  "mcp": {
    "baha": {
      "timeout": 300000
    }
  }
}
```

BaseHarbor v0.4.15.1 detaches an accepted mutating lifecycle convergence from client-request cancellation so a client timeout does not intentionally truncate the mutation half-way through. Detached convergence remains bounded by a BaseHarbor-owned 30-minute lifecycle deadline. A larger client timeout is still recommended so the caller receives the verified final result rather than having to query status after its own request timeout.

Safety model:

```text
understand / plan / verify
        ↓
mutation requires approval
        ↓
destruction requires explicit BaseHarbor approval too
```


## Development and workspace tools

`baseharbor.app.setup.new` is the semantic greenfield creation operation. It uses the same Application Contract, Stack Profile, Development Plan and adapter model as the human CLI and does not expose a generic shell.

The result identifies `validation_scope: repository_capability_evidence` and `build_verified: false`. A satisfied repository inspection does not claim that the generated project has compiled or its runtime is ready.

`baseharbor.app.source.resolve` is read-only. It resolves canonical component/source identity against the developer-local XDG workspace mapping.

`baseharbor.app.source.status` exposes the same per-repository Git state model as the human CLI. Optional fetch refreshes remote-tracking state but never changes checked-out revisions.

`baseharbor.app.source.update` uses the same guarded native-Git core as `baha app source update`: only clean, non-diverged branches with a configured upstream may fast-forward. MCP cannot bypass dirty/diverged/detached/missing-upstream safety restrictions. `check=true` performs preview-only evaluation.

## CLI coverage

The [CLI / machine matrix](cli-machine-coverage.md) includes every supported visible command. Unclassified new commands fail the generated inventory check; host, interactive and transport exclusions include reasons and safe alternatives. `baseharbor.app.source.init` and `baseharbor.app.source.map` accept typed inputs and use the same shared operations as the noninteractive CLI/JSON paths.


## Typed operation examples

Follow [machine operation recipes](../how-to/machine-operations.md) for application creation, workspace mapping, protected secrets, trust approval and provider conformance. Inputs and required properties come from the actual MCP `tools/list` schema. CLI JSON and MCP use shared operations; raw credentials and arbitrary runtime execution are excluded from MCP.

## Explicit control-plane availability

`baseharbor.platform.local.up` bootstraps the mandatory SQL/Secrets/Identity Core without an Application repository. It accepts `machine_role` (`development` or `deployment`) to select defaults, plus `ha` (boolean, default `false`) alongside target, ports and the protected recovery-file reference. The same lifecycle selects the standard topology for a fresh target and rejects an incompatible HA request for retained single-server state. `baseharbor.platform.local.status` reports actual running members and availability; single-server mode never claims failover.

```json
{"name":"baseharbor.platform.local.up","arguments":{"target":"local","ha":false}}
```
