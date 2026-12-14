# CLI / machine coverage

Generated from the actual command tree and typed operation registry. Every command is semantic, an alias, presentation, or an explicitly justified host/transport exclusion. Optional and compound modes are documented in each row. Unknown product commands fail the inventory test.

Inspect current data with `baha agent describe -o json` (`cli_coverage`). Update this reference after a code change with `BASEHARBOR_UPDATE_MACHINE_DOCS=1 go test ./cmd/baha -run TestMachineDocumentationTracksRegistryAndCommandTree`. Ordinary test runs reject drift.

| Command | Classification | CLI JSON / structured result | Operation / tool | Reason |
| --- | --- | --- | --- | --- |
| `baha` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access --assign` | alias |  |  | Canonical command: baha access assign; shares its coverage classification. |
| `baha access --offboard` | alias |  |  | Canonical command: baha access offboard; shares its coverage classification. |
| `baha access assign` | excluded |  |  | Guided, human interactive profile assignment folds every decision into the single production policy authority (policy.Aggregate/policy.ResolveFinding); no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access grant` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access grant assign` | excluded |  |  | Guided, human interactive profile assignment folds every decision into the single production policy authority (policy.Aggregate/policy.ResolveFinding); no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access grant remove` | excluded |  |  | Guided, human interactive offboarding re-checks the current configuration at submit time and folds every decision into the single production policy authority; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access login` | excluded |  |  | Authorization Code/PKCE browser handoff establishes the operator's local protected session before semantic requests; operator.identity verifies that boundary without returning tokens. |
| `baha access logout` | excluded |  |  | Removes a client-local protected login session; performed by the authentication client, outside server product actions. operator.identity reports the resulting boundary. |
| `baha access offboard` | excluded |  |  | Guided, human interactive offboarding re-checks the current configuration at submit time and folds every decision into the single production policy authority; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access tenant` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access tenant init` | excluded |  |  | First-owner initialization uses the protected OIDC and PKCE enrollment flow. |
| `baha access user` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access user invite` | excluded |  |  | Guided Core-host user and first-workstation invitation uses the protected operator onboarding boundary. |
| `baha access user list` | presentation |  |  | Core-local human directory view; authentication state remains authoritative in the owned Keycloak realm. |
| `baha access user offboard` | excluded |  |  | Human-confirmed operator directory action disables the owned Keycloak user and revokes its workstation leaves; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access whoami` | semantic | CLI -o json / typed MCP result | baseharbor.operator.identity |  |
| `baha access workstation` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access workstation list` | presentation |  |  | Core-local inventory of workstation certificate ownership, expiry and revocation state. |
| `baha access workstation new` | excluded |  |  | Human invitation workflow for a new device; private one-use invitation transfer is an operator action and has no machine equivalent. |
| `baha access workstation revoke` | excluded |  |  | Human-confirmed device revocation; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha agent` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha agent describe` | presentation |  |  | Machine registry/discovery itself, rather than a product mutation. |
| `baha app` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app apply` | semantic | CLI -o json / typed MCP result | baseharbor.apply |  |
| `baha app backup` | semantic | CLI -o json / typed MCP result | baseharbor.backup |  |
| `baha app cache` | excluded |  |  | Interactive database terminal and arbitrary command passthrough are excluded; app.connection supplies secret-safe connection metadata for an operator-owned client. |
| `baha app create` | semantic | CLI -o json / typed MCP result | baseharbor.app.create |  |
| `baha app creds` | semantic | CLI -o json / typed MCP result | baseharbor.app.connection | MCP exposes connection metadata without passwords or credential-bearing URIs; CLI credential reveal is operator-local and excluded from MCP. |
| `baha app data` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data backup` | semantic | CLI -o json / typed MCP result | baseharbor.backup |  |
| `baha app data cache` | excluded |  |  | Interactive database terminal and arbitrary command passthrough are excluded; app.connection supplies secret-safe connection metadata for an operator-owned client. |
| `baha app data env` | semantic | CLI --format json (masked) / typed MCP result | baseharbor.app.environment | MCP exposes masked values only. --reveal and loading the protected local dotenv file are execution-host credential access and are explicitly excluded modes. |
| `baha app data export` | presentation |  |  | Operator-local, password-locked file export of explicitly selected local credentials; no runtime mutation or machine tool, and fails closed on an empty selection. Ciphertext opens only with the export password; managed-secret sources require the human-authorization reveal seam. |
| `baha app data restore` | semantic | CLI -o json / typed MCP result | baseharbor.restore |  |
| `baha app data secrets` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data secrets delete` | semantic | CLI -o json / typed MCP result | baseharbor.secret.delete |  |
| `baha app data secrets identity` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data secrets identity revoke` | semantic | CLI -o json / typed MCP result | baseharbor.runtime-identity.revoke |  |
| `baha app data secrets identity rotate` | semantic | CLI -o json / typed MCP result | baseharbor.runtime-identity.rotate |  |
| `baha app data secrets list` | semantic | CLI -o json / typed MCP result | baseharbor.secret.list |  |
| `baha app data secrets set` | semantic | CLI -o json / typed MCP result | baseharbor.secret.set |  |
| `baha app data secrets tls-set` | semantic | CLI -o json / typed MCP result | baseharbor.secret.tls-set |  |
| `baha app data services` | semantic | CLI -o json / typed MCP result | baseharbor.app.connection | MCP exposes connection metadata without passwords or credential-bearing URIs; CLI credential reveal is operator-local and excluded from MCP. |
| `baha app data sql` | excluded |  |  | Interactive database terminal and raw SQL passthrough are excluded; app.connection supplies secret-safe connection metadata for an operator-owned client. |
| `baha app data tls` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data tls update` | semantic | CLI -o json / typed MCP result | baseharbor.tls.update |  |
| `baha app destroy` | semantic | CLI -o json / typed MCP result | baseharbor.destroy |  |
| `baha app doctor` | semantic | CLI -o json / typed MCP result | baseharbor.doctor |  |
| `baha app down` | semantic | CLI -o json / typed MCP result | baseharbor.app.stop |  |
| `baha app edit` | semantic | Interactive CLI / typed two-phase MCP consent | baseharbor.app.edit |  |
| `baha app env` | semantic | CLI --format json (masked) / typed MCP result | baseharbor.app.environment | MCP exposes masked values only. --reveal and loading the protected local dotenv file are execution-host credential access and are explicitly excluded modes. |
| `baha app evidence` | semantic | CLI -o json / typed MCP result | baseharbor.evidence |  |
| `baha app exec` | excluded |  |  | Arbitrary process execution is intentionally excluded: #787 forbids generic exec passthrough; use typed lifecycle and observation tools. The CLI path is guided (component from the contract, --cmd one command, exit status preserved) but never becomes a machine tool. |
| `baha app export` | presentation |  |  | Operator-local, password-locked file export of explicitly selected local credentials; no runtime mutation or machine tool, and fails closed on an empty selection. Ciphertext opens only with the export password; managed-secret sources require the human-authorization reveal seam. |
| `baha app footprint` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app footprint show` | semantic | CLI -o json / typed MCP result | baseharbor.app.footprint.show |  |
| `baha app init` | semantic | CLI -o json / typed MCP result | baseharbor.app.adopt | New repository intent uses app.adopt; an existing repository uses app.configure. Interactive suggestions are presentation only. |
| `baha app inspect` | semantic | CLI -o json / typed MCP result | baseharbor.inspect |  |
| `baha app list` | semantic | CLI -o json / typed MCP result | baseharbor.app.list |  |
| `baha app logs` | excluded |  |  | Raw/follow runtime streams can include application secrets and require a streaming transport; status, doctor and evidence provide bounded secret-safe observation. The CLI read path is guided over the same read view (deployment log policy plus contract components); JSON output carries only bounded results, never a followed stream. |
| `baha app new` | semantic | CLI -o json / typed MCP result | baseharbor.app.new |  |
| `baha app perses` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app perses disable` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.disable | Clears services.perses in the repository manifest through the shared lifecycle seam; the backend observability owner is preserved. |
| `baha app perses enable` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.enable | Sets services.perses in the repository manifest through the shared lifecycle seam; runtime converges with the apply operation. |
| `baha app perses remove` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.remove | Retires only BaseHarbor-owned Perses runtime resources and disables the surface; foreign backends are never removed. |
| `baha app perses status` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.status | Reads the public three-state contract for the optional surface from manifest truth; never a health probe. |
| `baha app plan` | semantic | CLI -o json / typed MCP result | baseharbor.plan |  |
| `baha app policy` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app policy check` | semantic | CLI -o json / typed MCP result | baseharbor.policy.check |  |
| `baha app policy explain` | semantic | CLI -o json / typed MCP result | baseharbor.policy.explain |  |
| `baha app preflight` | semantic | CLI -o json / typed MCP result | baseharbor.app.preflight |  |
| `baha app prune` | semantic | CLI -o json / typed MCP result | baseharbor.app.prune | Registry-only removal of a dangling deployment record whose source repository is gone; never loads source or runtime, and refuses when source is present or multiple records match. |
| `baha app pull` | semantic | CLI -o json / typed MCP result | baseharbor.app.pull | Pulls the selected repository sources as a strict fast-forward to their upstream after inspecting working tree, branch, upstream and divergence; a dirty, ahead or diverged source blocks that source without touching others. With --up it converges the application through the shared apply operation after every selected source is pulled. Fails closed non-interactively. |
| `baha app restore` | semantic | CLI -o json / typed MCP result | baseharbor.restore |  |
| `baha app runtime-identity` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app runtime-identity revoke` | semantic | CLI -o json / typed MCP result | baseharbor.runtime-identity.revoke |  |
| `baha app runtime-identity rotate` | semantic | CLI -o json / typed MCP result | baseharbor.runtime-identity.rotate |  |
| `baha app secret` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app secret delete` | semantic | CLI -o json / typed MCP result | baseharbor.secret.delete |  |
| `baha app secret list` | semantic | CLI -o json / typed MCP result | baseharbor.secret.list |  |
| `baha app secret set` | semantic | CLI -o json / typed MCP result | baseharbor.secret.set |  |
| `baha app secret tls-set` | semantic | CLI -o json / typed MCP result | baseharbor.secret.tls-set |  |
| `baha app secure-profile` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app secure-profile export` | presentation |  |  | Operator-local, password-locked file export of opt-in local credentials; no runtime mutation or machine tool. Ciphertext opens only with the export password. |
| `baha app setup` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app setup destroy` | semantic | CLI -o json / typed MCP result | baseharbor.destroy |  |
| `baha app setup edit` | semantic | Interactive CLI / typed two-phase MCP consent | baseharbor.app.edit |  |
| `baha app setup env` | presentation |  |  | Select the host CLI environment association or deployment-settings action for an application. |
| `baha app setup init` | semantic | CLI -o json / typed MCP result | baseharbor.app.adopt | New repository intent uses app.adopt; an existing repository uses app.configure. Interactive suggestions are presentation only. |
| `baha app setup inspect` | semantic | CLI -o json / typed MCP result | baseharbor.inspect |  |
| `baha app setup new` | semantic | CLI -o json / typed MCP result | baseharbor.app.new |  |
| `baha app setup prune` | semantic | CLI -o json / typed MCP result | baseharbor.app.prune | Registry-only removal of a dangling deployment record whose source repository is gone; never loads source or runtime, and refuses when source is present or multiple records match. |
| `baha app shell` | excluded |  |  | Interactive container terminal is host/TTY dependent and would grant arbitrary exec; use typed lifecycle and app.environment instead. It is the shell default of the guided app.exec path. |
| `baha app show` | semantic | CLI -o json / typed MCP result | baseharbor.app.show |  |
| `baha app source` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app source add` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha app source component` | presentation |  |  | Source-model component maintenance group; presentation over the portable source model that workspace.init/map/show/resolve read and write. |
| `baha app source component add` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha app source component list` | presentation |  |  | Reads the versioned source model through the workspace.show contract. |
| `baha app source component remove` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha app source list` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.show |  |
| `baha app source path` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.map |  |
| `baha app source paths` | alias | CLI -o json / typed MCP result | baseharbor.workspace.map | Canonical command: baha app source path; shares its coverage classification. |
| `baha app source remove` | presentation |  |  | Detaches source, mapping and component entries through the mutating workspace.init contract; no local file deletion. |
| `baha app sql` | excluded |  |  | Interactive database terminal and raw SQL passthrough are excluded; app.connection supplies secret-safe connection metadata for an operator-owned client. |
| `baha app status` | semantic | CLI -o json / typed MCP result | baseharbor.status |  |
| `baha app stop` | semantic | CLI -o json / typed MCP result | baseharbor.app.stop |  |
| `baha app tls` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app tls update` | semantic | CLI -o json / typed MCP result | baseharbor.tls.update |  |
| `baha app up` | semantic | CLI -o json / typed MCP result | baseharbor.apply |  |
| `baha app update` | semantic | CLI -o json / typed MCP result | baseharbor.update |  |
| `baha app urls` | excluded |  |  | Lists only the verified URLs and bound-service GUI surfaces of the status read model; typed clients inspect app.status and TLS state instead. Opening a browser remains the excluded human seam 'baha open'. |
| `baha app version` | presentation |  |  | Repository-bound presentation of the app.versions read model for the current deployment; machine clients invoke app.versions with explicit identity. |
| `baha app versions` | semantic | CLI -o json / typed MCP result | baseharbor.app.versions |  |
| `baha app workspace` | presentation |  |  | Interactive presentation combining workspace.init and workspace.map; clients invoke those typed operations explicitly. |
| `baha app workspace component` | presentation |  |  | Source-model component maintenance group; presentation over the portable source model that workspace.init/map/show/resolve read and write. |
| `baha app workspace component add` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha app workspace component list` | presentation |  |  | Reads the versioned source model through the workspace.show contract. |
| `baha app workspace component remove` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha app workspace init` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.init |  |
| `baha app workspace map` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.map |  |
| `baha app workspace path` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.map |  |
| `baha app workspace paths` | alias | CLI -o json / typed MCP result | baseharbor.workspace.map | Canonical command: baha app workspace path; shares its coverage classification. |
| `baha app workspace resolve` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.resolve |  |
| `baha app workspace show` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.show |  |
| `baha app workspace source` | presentation |  |  | Source-model maintenance group; presentation over the portable source model that workspace.init reads and writes. |
| `baha app workspace source add` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha app workspace source remove` | presentation |  |  | Detaches source, mapping and component entries through the mutating workspace.init contract; no local file deletion. |
| `baha app workspace status` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.status |  |
| `baha app workspace update` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.update |  |
| `baha backup` | semantic | CLI -o json / typed MCP result | baseharbor.backup |  |
| `baha completion` | presentation |  |  | Shell completion emits client-local shell text; semantic discovery is agent describe. |
| `baha config` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha config organization` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha config organization check` | semantic | CLI -o json / typed MCP result | baseharbor.organization.check |  |
| `baha config organization set` | semantic | CLI -o json / typed MCP result | baseharbor.organization.set |  |
| `baha config organization show` | semantic | CLI -o json / typed MCP result | baseharbor.organization.inspect |  |
| `baha config organization update` | semantic | CLI -o json / typed MCP result | baseharbor.organization.update |  |
| `baha config prompt` | presentation |  |  | Client-local shell prompt display preferences; explicit target arguments and target inspection provide semantic context. |
| `baha connect` | semantic | CLI -o json / typed MCP result | baseharbor.connectivity.connect |  |
| `baha connections` | semantic | CLI -o json / typed MCP result | baseharbor.connectivity.list |  |
| `baha context` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha context clear` | presentation |  |  | Process-level unset of the per-terminal BASEHARBOR_TARGET plus a hint; nothing is persisted, so machine clients simply omit --target to resolve configured defaults. |
| `baha context show` | presentation |  |  | Repository-bound presentation of the effective per-terminal selection and the winning precedence level (explicit flag, shell-env, or configured default); machine clients read the same decision through their own explicit-argument resolution. |
| `baha context use` | presentation |  |  | Emits the shell snippet that sets BASEHARBOR_TARGET for the current shell process only; no on-disk state. The per-terminal value lives in the shell-process environment (carried via the completion hook); machine clients resolve the same precedence through explicit --target, the BASEHARBOR_TARGET env, or the configured default target. |
| `baha destroy` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.destroy | Always targets complete installation destruction regardless of repository; use baha app destroy for one application and baha down to stop Core services. Authorizes every discovered deployment. All destruction retains ownership checks and explicit approval. |
| `baha dev` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha dev cleanup` | excluded |  |  | Workstation-local removal of owned hosts and CA trust, preserving other connections; explicit host operator approval required. No Core or application mutation. |
| `baha dev credentials` | semantic | CLI -o json / typed MCP result | baseharbor.dev.credentials | Ensure/reset/configuration use the shared authority. MCP returns username and protected file reference; CLI password display is an excluded operator-local mode. |
| `baha dev domain` | semantic | CLI -o json / typed MCP result | baseharbor.dev.domain |  |
| `baha dev hosts` | excluded |  |  | Workstation-local hosts-file opt-in and ownership cleanup; cannot mutate the MCP server host on behalf of a remote client. Names come from authenticated control-plane.status metadata. |
| `baha disconnect` | semantic | CLI -o json / typed MCP result | baseharbor.connectivity.disconnect |  |
| `baha doctor` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.doctor | Control-plane mode maps here; --fix uses control-plane.repair and rechecks readiness. Repository mode uses doctor or repair. |
| `baha down` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.stop | Control-plane mode maps here; repository application mode uses app.stop. |
| `baha env` | presentation |  |  | Command group for inspecting and maintaining durable Target environment identities. |
| `baha env delete` | semantic | CLI -o json / typed MCP result | baseharbor.env.destroy | Compatibility command for env destroy with the same scope and separate data-deletion consent. |
| `baha env destroy` | semantic | CLI -o json / typed MCP result | baseharbor.env.destroy | Environment-scoped retirement uses an impact preview, explicit confirmation and separate permanent data consent. |
| `baha env edit` | presentation |  |  | Rename the selected environment through the CLI authorization boundary. |
| `baha env new` | presentation |  |  | Create or open the environment identity through the CLI authorization boundary. |
| `baha env show` | presentation |  |  | Read the selected Target's durable environment identity. |
| `baha init` | semantic | CLI -o json / typed MCP result | baseharbor.app.adopt |  |
| `baha inspect` | semantic | CLI -o json / typed MCP result | baseharbor.inspect |  |
| `baha list` | semantic | CLI -o json / typed MCP result | baseharbor.app.list |  |
| `baha login` | excluded |  |  | Authorization Code/PKCE browser handoff establishes the operator's local protected session before semantic requests; operator.identity verifies that boundary without returning tokens. |
| `baha logout` | excluded |  |  | Removes a client-local protected login session; performed by the authentication client, outside server product actions. operator.identity reports the resulting boundary. |
| `baha logs` | excluded |  |  | Top-level shorthand for the excluded baha app logs: raw/follow runtime streams can include application secrets and require a streaming transport; status, doctor and evidence provide bounded secret-safe observation. |
| `baha mcp` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha mcp serve` | presentation |  |  | Starts the local MCP transport; clients launch it before discovery. |
| `baha new` | presentation |  |  | Human creation chooser delegating to existing app.new, stack.create, target.create, provider.init and workspace operations. |
| `baha node` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha node add` | semantic | CLI -o json / typed MCP result | baseharbor.node.add |  |
| `baha node connect` | semantic | CLI -o json / typed MCP result | baseharbor.node.connect |  |
| `baha node disconnect` | semantic | CLI -o json / typed MCP result | baseharbor.node.disconnect |  |
| `baha node list` | semantic | CLI -o json / typed MCP result | baseharbor.node.list |  |
| `baha node status` | semantic | CLI -o json / typed MCP result | baseharbor.node.status |  |
| `baha onboard` | presentation |  |  | Guided workstation onboarding presentation; the underlying installation, target and enrollment operations retain their own authenticated semantic contracts. |
| `baha open` | presentation |  |  | Host browser presentation over validated application/TLS state; typed clients inspect app status and TLS instead. |
| `baha openbao` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha openbao bootstrap` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.bootstrap |  |
| `baha openbao rotate` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.rotate |  |
| `baha openbao status` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.status |  |
| `baha openbao unseal` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.unseal |  |
| `baha plan` | semantic | CLI -o json / typed MCP result | baseharbor.plan |  |
| `baha platform` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform destroy` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.destroy | Always targets complete installation destruction regardless of repository; use baha app destroy for one application and baha down to stop Core services. Authorizes every discovered deployment. All destruction retains ownership checks and explicit approval. |
| `baha platform local` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform local doctor` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.doctor |  |
| `baha platform local down` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.stop |  |
| `baha platform local serve` | excluded |  |  | Starts a long-lived TLS API/broker transport using host-held credentials; transport supervision belongs to the host, typed lifecycle tools operate managed resources. |
| `baha platform local status` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.status |  |
| `baha platform local up` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.up |  |
| `baha platform node` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform node add` | semantic | CLI -o json / typed MCP result | baseharbor.node.add |  |
| `baha platform node connect` | semantic | CLI -o json / typed MCP result | baseharbor.node.connect |  |
| `baha platform node disconnect` | semantic | CLI -o json / typed MCP result | baseharbor.node.disconnect |  |
| `baha platform node list` | semantic | CLI -o json / typed MCP result | baseharbor.node.list |  |
| `baha platform node status` | semantic | CLI -o json / typed MCP result | baseharbor.node.status |  |
| `baha platform organization` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform organization check` | semantic | CLI -o json / typed MCP result | baseharbor.organization.check |  |
| `baha platform organization set` | semantic | CLI -o json / typed MCP result | baseharbor.organization.set |  |
| `baha platform organization show` | semantic | CLI -o json / typed MCP result | baseharbor.organization.inspect |  |
| `baha platform organization update` | semantic | CLI -o json / typed MCP result | baseharbor.organization.update |  |
| `baha platform provider` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform provider add` | semantic | CLI -o json / typed MCP result | baseharbor.provider.add |  |
| `baha platform provider author` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform provider author init` | semantic | CLI -o json / typed MCP result | baseharbor.provider.init |  |
| `baha platform provider author test` | semantic | CLI -o json / typed MCP result | baseharbor.provider.test |  |
| `baha platform provider list` | semantic | CLI -o json / typed MCP result | baseharbor.provider.list |  |
| `baha platform provider remove` | semantic | CLI -o json / typed MCP result | baseharbor.provider.remove |  |
| `baha platform provider show` | semantic | CLI -o json / typed MCP result | baseharbor.provider.inspect |  |
| `baha platform provider verify` | semantic | CLI -o json / typed MCP result | baseharbor.provider.verify |  |
| `baha platform remote` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform remote connect` | excluded |  |  | Redeems a private one-use workstation invitation through the operator onboarding boundary. |
| `baha platform secrets` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform secrets bootstrap` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.bootstrap |  |
| `baha platform secrets rotate` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.rotate |  |
| `baha platform secrets status` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.status |  |
| `baha platform secrets unseal` | semantic | CLI -o json / typed MCP result | baseharbor.openbao.unseal |  |
| `baha platform stack` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform stack list` | semantic | CLI -o json / typed MCP result | baseharbor.stack.list |  |
| `baha platform stack new` | semantic | CLI -o json / typed MCP result | baseharbor.stack.create |  |
| `baha platform stack show` | semantic | CLI -o json / typed MCP result | baseharbor.stack.show |  |
| `baha policy` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha policy check` | semantic | CLI -o json / typed MCP result | baseharbor.policy.check |  |
| `baha policy explain` | semantic | CLI -o json / typed MCP result | baseharbor.policy.explain |  |
| `baha provider` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha provider add` | semantic | CLI -o json / typed MCP result | baseharbor.provider.add |  |
| `baha provider init` | semantic | CLI -o json / typed MCP result | baseharbor.provider.init |  |
| `baha provider inspect` | semantic | CLI -o json / typed MCP result | baseharbor.provider.inspect |  |
| `baha provider list` | semantic | CLI -o json / typed MCP result | baseharbor.provider.list |  |
| `baha provider remove` | semantic | CLI -o json / typed MCP result | baseharbor.provider.remove |  |
| `baha provider test` | semantic | CLI -o json / typed MCP result | baseharbor.provider.test |  |
| `baha provider verify` | semantic | CLI -o json / typed MCP result | baseharbor.provider.verify |  |
| `baha restore` | semantic | CLI -o json / typed MCP result | baseharbor.restore |  |
| `baha serve` | excluded |  |  | Starts a long-lived TLS API/broker transport using host-held credentials; transport supervision belongs to the host, typed lifecycle tools operate managed resources. |
| `baha shell-init` | presentation |  |  | Shell-local helpers; explicit Target selection remains product functionality. |
| `baha stack` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha stack create` | semantic | CLI -o json / typed MCP result | baseharbor.stack.create |  |
| `baha stack list` | semantic | CLI -o json / typed MCP result | baseharbor.stack.list |  |
| `baha stack show` | semantic | CLI -o json / typed MCP result | baseharbor.stack.show |  |
| `baha status` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.status | Control-plane mode maps here; repository application mode uses status. |
| `baha system` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system agent` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system agent describe` | presentation |  |  | Machine registry/discovery itself, rather than a product mutation. |
| `baha system cleanup` | excluded |  |  | Workstation-local removal of owned hosts and CA trust, preserving other connections; explicit host operator approval required. No Core or application mutation. |
| `baha system credentials` | semantic | CLI -o json / typed MCP result | baseharbor.dev.credentials | Ensure/reset/configuration use the shared authority. MCP returns username and protected file reference; CLI password display is an excluded operator-local mode. |
| `baha system domain` | semantic | CLI -o json / typed MCP result | baseharbor.dev.domain |  |
| `baha system hosts` | excluded |  |  | Workstation-local hosts-file opt-in and ownership cleanup; cannot mutate the MCP server host on behalf of a remote client. Names come from authenticated control-plane.status metadata. |
| `baha system mcp` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system mcp serve` | presentation |  |  | Starts the local MCP transport; clients launch it before discovery. |
| `baha system shell` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system shell completion` | presentation |  |  | Shell completion emits client-local shell text; semantic discovery is agent describe. |
| `baha system shell init` | presentation |  |  | Shell-local helpers; explicit Target selection remains product functionality. |
| `baha system shell prompt` | presentation |  |  | Client-local shell prompt display preferences; explicit target arguments and target inspection provide semantic context. |
| `baha system trust` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system trust export` | semantic | CLI --json (--output is CA destination) / typed MCP result | baseharbor.trust.export |  |
| `baha system trust install` | semantic | CLI -o json / typed MCP result | baseharbor.trust.install |  |
| `baha system trust status` | semantic | CLI -o json / typed MCP result | baseharbor.trust.status |  |
| `baha system trust uninstall` | semantic | CLI -o json / typed MCP result | baseharbor.trust.uninstall |  |
| `baha system tui` | presentation |  |  | Human interactive presentation; its product actions require individual semantic coverage. |
| `baha system update` | semantic | CLI -o json / typed MCP result | baseharbor.release.check | --check maps to release.check. Installing replaces the execution-host binary and is explicitly excluded from MCP; use the host operator CLI with --yes. |
| `baha system version` | presentation |  |  | Executable build identity is provided by agent describe and MCP initialization. |
| `baha target` | semantic | CLI -o json / typed MCP result | baseharbor.target |  |
| `baha target activate` | presentation |  |  | Persists local user selection; machine clients supply explicit target arguments on each semantic operation. |
| `baha target create` | semantic | CLI -o json / typed MCP result | baseharbor.target.create |  |
| `baha target deactivate` | presentation |  |  | Clears persisted local user selection; machine clients omit explicit target to resolve configured defaults. |
| `baha target delete` | semantic | CLI -o json / typed MCP result | baseharbor.target.delete |  |
| `baha target list` | semantic | CLI -o json / typed MCP result | baseharbor.target.list |  |
| `baha target new` | semantic | CLI -o json / typed MCP result | baseharbor.target.create |  |
| `baha target policy` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha target policy edit` | presentation |  |  | Owner-local protected Target configuration edit with CAS; no remote operator policy mutation is exposed yet. Remote targets refuse this action; machine clients must not bypass the owning Core authority. |
| `baha target policy set` | presentation |  |  | Owner-local protected Target configuration edit with CAS; no remote operator policy mutation is exposed yet. Remote targets refuse this action; machine clients must not bypass the owning Core authority. |
| `baha target policy show` | semantic | CLI -o json / typed MCP result | baseharbor.target |  |
| `baha target remove` | semantic | CLI -o json / typed MCP result | baseharbor.target.delete |  |
| `baha target show` | semantic | CLI -o json / typed MCP result | baseharbor.target |  |
| `baha trust` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha trust export` | semantic | CLI --json (--output is CA destination) / typed MCP result | baseharbor.trust.export |  |
| `baha trust install` | semantic | CLI -o json / typed MCP result | baseharbor.trust.install |  |
| `baha trust status` | semantic | CLI -o json / typed MCP result | baseharbor.trust.status |  |
| `baha trust uninstall` | semantic | CLI -o json / typed MCP result | baseharbor.trust.uninstall |  |
| `baha tui` | presentation |  |  | Human interactive presentation; its product actions require individual semantic coverage. |
| `baha up` | semantic | CLI -o json / typed MCP result | baseharbor.control-plane.up | Control-plane-only mode maps here. Repository application mode additionally uses app.configure and apply; host trust installation uses trust.install with approval. |
| `baha update` | semantic | CLI -o json / typed MCP result | baseharbor.release.check | --check maps to release.check. Installing replaces the execution-host binary and is explicitly excluded from MCP; use the host operator CLI with --yes. |
| `baha use` | presentation |  |  | Persists local user selection; machine clients supply explicit target arguments on each semantic operation. |
| `baha user` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha user list` | presentation |  |  | Core-local human directory view; authentication state remains authoritative in the owned Keycloak realm. |
| `baha user offboard` | excluded |  |  | Human-confirmed operator directory action disables the owned Keycloak user and revokes its workstation leaves; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha version` | presentation |  |  | Executable build identity is provided by agent describe and MCP initialization. |
| `baha whoami` | semantic | CLI -o json / typed MCP result | baseharbor.operator.identity |  |
| `baha workspace` | presentation |  |  | Interactive presentation combining workspace.init and workspace.map; clients invoke those typed operations explicitly. |
| `baha workspace component` | presentation |  |  | Source-model component maintenance group; presentation over the portable source model that workspace.init/map/show/resolve read and write. |
| `baha workspace component add` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha workspace component list` | presentation |  |  | Reads the versioned source model through the workspace.show contract. |
| `baha workspace component remove` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha workspace init` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.init |  |
| `baha workspace map` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.map |  |
| `baha workspace path` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.map |  |
| `baha workspace paths` | alias | CLI -o json / typed MCP result | baseharbor.workspace.map | Canonical command: baha workspace path; shares its coverage classification. |
| `baha workspace resolve` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.resolve |  |
| `baha workspace show` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.show |  |
| `baha workspace source` | presentation |  |  | Source-model maintenance group; presentation over the portable source model that workspace.init reads and writes. |
| `baha workspace source add` | presentation |  |  | Edits the versioned source model through the mutating workspace.init contract. |
| `baha workspace source remove` | presentation |  |  | Detaches source, mapping and component entries through the mutating workspace.init contract; no local file deletion. |
| `baha workspace status` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.status |  |
| `baha workspace update` | semantic | CLI -o json / typed MCP result | baseharbor.workspace.update |  |
| `baha workstation` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha workstation list` | presentation |  |  | Core-local inventory of workstation certificate ownership, expiry and revocation state. |
| `baha workstation new` | excluded |  |  | Human invitation workflow for a new device; private one-use invitation transfer is an operator action and has no machine equivalent. |
| `baha workstation revoke` | excluded |  |  | Human-confirmed device revocation; no typed MCP operation, so excluded from the machine tool boundary by design. |
