# CLI / machine coverage

Generated from the actual command tree and typed operation registry. Every command is semantic, presentation, or an explicitly justified host/transport exclusion. Optional and compound modes are documented in each row. Unknown product commands fail the inventory test.

Inspect current data with `baha system agent describe -o json` (`cli_coverage`). Update this reference after a code change with `BASEHARBOR_UPDATE_MACHINE_DOCS=1 go test ./cmd/baha -run TestMachineDocumentationTracksRegistryAndCommandTree`. Ordinary test runs reject drift.

| Command | Classification | CLI JSON / structured result | Operation / tool | Reason |
| --- | --- | --- | --- | --- |
| `baha` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access grant` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access grant assign` | excluded |  |  | Guided, human interactive profile assignment folds every decision into the single production policy authority (policy.Aggregate/policy.ResolveFinding); no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access grant remove` | excluded |  |  | Guided, human interactive offboarding re-checks the current configuration at submit time and folds every decision into the single production policy authority; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access login` | excluded |  |  | Authorization Code/PKCE browser handoff establishes the operator's local protected session before semantic requests; baseharbor.access.whoami verifies that boundary without returning tokens. |
| `baha access logout` | excluded |  |  | Removes a client-local protected login session; performed by the authentication client, outside server product actions. baseharbor.access.whoami reports the resulting boundary. |
| `baha access tenant` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access tenant init` | excluded |  |  | First-owner initialization uses the protected OIDC and PKCE enrollment flow. |
| `baha access user` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access user invite` | excluded |  |  | Guided Core-host user and first-workstation invitation uses the protected operator onboarding boundary. |
| `baha access user list` | presentation |  |  | Core-local human directory view; authentication state remains authoritative in the owned Keycloak realm. |
| `baha access user offboard` | excluded |  |  | Human-confirmed operator directory action disables the owned Keycloak user and revokes its workstation leaves; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access whoami` | semantic | CLI -o json / typed MCP result | baseharbor.access.whoami |  |
| `baha access workstation` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha access workstation list` | presentation |  |  | Core-local inventory of workstation certificate ownership, expiry and revocation state. |
| `baha access workstation new` | excluded |  |  | Human invitation workflow for a new device; private one-use invitation transfer is an operator action and has no machine equivalent. |
| `baha access workstation revoke` | excluded |  |  | Human-confirmed device revocation; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha app` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app connection` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app connection add` | semantic | CLI -o json / typed MCP result | baseharbor.app.connection.add |  |
| `baha app connection list` | semantic | CLI -o json / typed MCP result | baseharbor.app.connection.list |  |
| `baha app connection remove` | semantic | CLI -o json / typed MCP result | baseharbor.app.connection.remove |  |
| `baha app data` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data backup` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.backup |  |
| `baha app data cache` | excluded |  |  | Interactive database terminal and arbitrary command passthrough are excluded; baseharbor.app.data.services supplies secret-safe connection metadata for an operator-owned client. |
| `baha app data env` | semantic | CLI --format json (masked) / typed MCP result | baseharbor.app.data.env | MCP exposes masked values only. --reveal and loading the protected local dotenv file are execution-host credential access and are explicitly excluded modes. |
| `baha app data export` | presentation |  |  | Operator-local, password-locked file export of explicitly selected local credentials; no runtime mutation or machine tool, and fails closed on an empty selection. Ciphertext opens only with the export password; managed-secret sources require the human-authorization reveal seam. |
| `baha app data restore` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.restore |  |
| `baha app data secrets` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data secrets delete` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.secrets.delete |  |
| `baha app data secrets identity` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data secrets identity revoke` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.secrets.identity.revoke |  |
| `baha app data secrets identity rotate` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.secrets.identity.rotate |  |
| `baha app data secrets list` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.secrets.list |  |
| `baha app data secrets set` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.secrets.set |  |
| `baha app data secrets tls-set` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.secrets.tls-set |  |
| `baha app data secure-profile` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data secure-profile export` | presentation |  |  | Operator-local, password-locked file export of opt-in local credentials; no runtime mutation or machine tool. Ciphertext opens only with the export password. |
| `baha app data services` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.services | MCP exposes connection metadata without passwords or credential-bearing URIs; CLI credential reveal is operator-local and excluded from MCP. |
| `baha app data sql` | excluded |  |  | Interactive database terminal and raw SQL passthrough are excluded; baseharbor.app.data.services supplies secret-safe connection metadata for an operator-owned client. |
| `baha app data tls` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app data tls update` | semantic | CLI -o json / typed MCP result | baseharbor.app.data.tls.update |  |
| `baha app doctor` | semantic | CLI -o json / typed MCP result | baseharbor.app.doctor |  |
| `baha app down` | semantic | CLI -o json / typed MCP result | baseharbor.app.down |  |
| `baha app evidence` | semantic | CLI -o json / typed MCP result | baseharbor.app.evidence |  |
| `baha app exec` | excluded |  |  | Arbitrary process execution is intentionally excluded: #787 forbids generic exec passthrough; use typed lifecycle and observation tools. The CLI path is guided (component from the contract, --cmd one command, exit status preserved) but never becomes a machine tool. |
| `baha app footprint` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app footprint show` | semantic | CLI -o json / typed MCP result | baseharbor.app.footprint.show |  |
| `baha app list` | semantic | CLI -o json / typed MCP result | baseharbor.app.list |  |
| `baha app logs` | excluded |  |  | Raw/follow runtime streams can include application secrets and require a streaming transport; status, doctor and evidence provide bounded secret-safe observation. The CLI read path is guided over the same read view (deployment log policy plus contract components); JSON output carries only bounded results, never a followed stream. |
| `baha app open` | presentation |  |  | Host browser presentation over validated application/TLS state; typed clients inspect app status and TLS instead. |
| `baha app perses` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app perses disable` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.disable | Clears services.perses in the repository manifest through the shared lifecycle seam; the backend observability owner is preserved. |
| `baha app perses enable` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.enable | Sets services.perses in the repository manifest through the shared lifecycle seam; runtime converges through app.up. |
| `baha app perses remove` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.remove | Retires only BaseHarbor-owned Perses runtime resources and disables the surface; foreign backends are never removed. |
| `baha app perses status` | semantic | CLI -o json / typed MCP result | baseharbor.app.perses.status | Reads the public three-state contract for the optional surface from manifest truth; never a health probe. |
| `baha app plan` | semantic | CLI -o json / typed MCP result | baseharbor.app.plan |  |
| `baha app policy` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app policy check` | semantic | CLI -o json / typed MCP result | baseharbor.app.policy.check |  |
| `baha app policy explain` | semantic | CLI -o json / typed MCP result | baseharbor.app.policy.explain |  |
| `baha app preflight` | semantic | CLI -o json / typed MCP result | baseharbor.app.preflight |  |
| `baha app pull` | semantic | CLI -o json / typed MCP result | baseharbor.app.pull | Pulls the selected repository sources as a strict fast-forward to their upstream after inspecting working tree, branch, upstream and divergence; a dirty, ahead or diverged source blocks that source without touching others. With --up it converges the application through the shared app.up operation after every selected source is pulled. Fails closed non-interactively. |
| `baha app setup` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha app setup destroy` | semantic | CLI -o json / typed MCP result | baseharbor.app.setup.destroy |  |
| `baha app setup edit` | semantic | Interactive CLI / typed two-phase MCP consent | baseharbor.app.setup.edit |  |
| `baha app setup env` | presentation |  |  | Select the host CLI environment association or deployment-settings action for an application. |
| `baha app setup init` | semantic | CLI -o json / typed MCP result | baseharbor.app.setup.init | Adopts a new repository through app.setup.init. Existing application intent is reconciled through app.setup.configure. |
| `baha app setup inspect` | semantic | CLI -o json / typed MCP result | baseharbor.app.setup.inspect |  |
| `baha app setup new` | semantic | CLI -o json / typed MCP result | baseharbor.app.setup.new |  |
| `baha app setup prune` | semantic | CLI -o json / typed MCP result | baseharbor.app.setup.prune | Registry-only removal of a dangling deployment record whose source repository is gone; never loads source or runtime, and refuses when source is present or multiple records match. |
| `baha app setup register` | semantic | CLI -o json / typed MCP result | baseharbor.app.setup.register |  |
| `baha app shell` | excluded |  |  | Interactive container terminal is host/TTY dependent and would grant arbitrary exec; use typed lifecycle operations and baseharbor.app.data.env for structured inspection. |
| `baha app show` | semantic | CLI -o json / typed MCP result | baseharbor.app.show |  |
| `baha app source` | presentation |  |  | Guided source configuration. Machine clients use app.source.init and app.source.map. |
| `baha app source add` | presentation |  |  | Adds a source to the portable model. Machine clients configure it with app.source.init. |
| `baha app source component` | presentation |  |  | Manage portable component-to-source mappings. |
| `baha app source component add` | presentation |  |  | Adds a component to the portable model. Machine clients configure it with app.source.init. |
| `baha app source component list` | presentation |  |  | Lists the portable component identities. Machine clients inspect them with app.source.list. |
| `baha app source component remove` | presentation |  |  | Removes a component mapping. Machine clients configure the model with app.source.init. |
| `baha app source init` | semantic | CLI -o json / typed MCP result | baseharbor.app.source.init |  |
| `baha app source list` | semantic | CLI -o json / typed MCP result | baseharbor.app.source.list |  |
| `baha app source map` | semantic | CLI -o json / typed MCP result | baseharbor.app.source.map |  |
| `baha app source path` | semantic | CLI -o json / typed MCP result | baseharbor.app.source.map |  |
| `baha app source remove` | presentation |  |  | Detaches source, mapping and component entries while preserving local files. Machine clients configure the model with app.source.init. |
| `baha app source resolve` | semantic | CLI -o json / typed MCP result | baseharbor.app.source.resolve |  |
| `baha app source status` | semantic | CLI -o json / typed MCP result | baseharbor.app.source.status |  |
| `baha app source update` | semantic | CLI -o json / typed MCP result | baseharbor.app.source.update |  |
| `baha app status` | semantic | CLI -o json / typed MCP result | baseharbor.app.status |  |
| `baha app up` | semantic | CLI -o json / typed MCP result | baseharbor.app.up |  |
| `baha app update` | semantic | CLI -o json / typed MCP result | baseharbor.app.update |  |
| `baha app urls` | excluded |  |  | Lists only the verified URLs and bound-service GUI surfaces of the status read model; typed clients inspect app.status and TLS state instead. Opening a browser remains the excluded human operation 'baha app open'. |
| `baha app version` | presentation |  |  | Repository-bound presentation of the app.versions read model for the current deployment; machine clients invoke app.versions with explicit identity. |
| `baha app versions` | semantic | CLI -o json / typed MCP result | baseharbor.app.versions |  |
| `baha context` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha context clear` | presentation |  |  | Workstation context reset. Clears the terminal override and explicitly clears the local saved Target selection with --persisted. Machine clients set the Target on each request. |
| `baha context show` | presentation |  |  | Repository-bound presentation of the effective per-terminal selection and the winning precedence level (explicit flag, shell-env, or configured default); machine clients read the same decision through their own explicit-argument resolution. |
| `baha context use` | presentation |  |  | Emits the shell snippet that sets BASEHARBOR_TARGET for the current shell process only; no on-disk state. The per-terminal value lives in the shell-process environment (carried via the completion hook); machine clients resolve the same precedence through explicit --target, the BASEHARBOR_TARGET env, or the configured default target. |
| `baha env` | presentation |  |  | Command group for inspecting and maintaining durable Target environment identities. |
| `baha env destroy` | semantic | CLI -o json / typed MCP result | baseharbor.env.destroy | Environment-scoped retirement uses an impact preview, explicit confirmation and separate permanent data consent. |
| `baha env edit` | presentation |  |  | Rename the selected environment through the CLI authorization boundary. |
| `baha env new` | presentation |  |  | Create or open the environment identity through the CLI authorization boundary. |
| `baha env show` | presentation |  |  | Read the selected Target's durable environment identity. |
| `baha platform` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform destroy` | semantic | CLI -o json / typed MCP result | baseharbor.platform.destroy | Always targets complete installation destruction regardless of repository; Use baha app setup destroy for one application and baha platform local down to stop Core services. Authorizes every discovered deployment. All destruction retains ownership checks and explicit approval. |
| `baha platform local` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform local doctor` | semantic | CLI -o json / typed MCP result | baseharbor.platform.local.doctor | Reports Core health. With --fix, reconverges the existing Core through platform.local.repair and rechecks readiness. |
| `baha platform local down` | semantic | CLI -o json / typed MCP result | baseharbor.platform.local.down | Stops the local Core after the operator reviews the impact plan. |
| `baha platform local serve` | excluded |  |  | Starts a long-lived TLS API/broker transport using host-held credentials; transport supervision belongs to the host, typed lifecycle tools operate managed resources. |
| `baha platform local status` | semantic | CLI -o json / typed MCP result | baseharbor.platform.local.status | Reports readiness and ownership for the Core selected by this command. |
| `baha platform local up` | semantic | CLI -o json / typed MCP result | baseharbor.platform.local.up | Bootstraps or starts the local Core. Installing its CA in the host trust store requires explicit approval. |
| `baha platform node` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform node add` | semantic | CLI -o json / typed MCP result | baseharbor.platform.node.add |  |
| `baha platform node connect` | semantic | CLI -o json / typed MCP result | baseharbor.platform.node.connect |  |
| `baha platform node disconnect` | semantic | CLI -o json / typed MCP result | baseharbor.platform.node.disconnect |  |
| `baha platform node list` | semantic | CLI -o json / typed MCP result | baseharbor.platform.node.list |  |
| `baha platform node status` | semantic | CLI -o json / typed MCP result | baseharbor.platform.node.status |  |
| `baha platform organization` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform organization check` | semantic | CLI -o json / typed MCP result | baseharbor.platform.organization.check |  |
| `baha platform organization set` | semantic | CLI -o json / typed MCP result | baseharbor.platform.organization.set |  |
| `baha platform organization show` | semantic | CLI -o json / typed MCP result | baseharbor.platform.organization.inspect |  |
| `baha platform organization update` | semantic | CLI -o json / typed MCP result | baseharbor.platform.organization.update |  |
| `baha platform provider` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform provider add` | semantic | CLI -o json / typed MCP result | baseharbor.platform.provider.add |  |
| `baha platform provider author` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform provider author init` | semantic | CLI -o json / typed MCP result | baseharbor.platform.provider.author.init |  |
| `baha platform provider author test` | semantic | CLI -o json / typed MCP result | baseharbor.platform.provider.author.test |  |
| `baha platform provider list` | semantic | CLI -o json / typed MCP result | baseharbor.platform.provider.list |  |
| `baha platform provider remove` | semantic | CLI -o json / typed MCP result | baseharbor.platform.provider.remove |  |
| `baha platform provider show` | semantic | CLI -o json / typed MCP result | baseharbor.platform.provider.show |  |
| `baha platform provider verify` | semantic | CLI -o json / typed MCP result | baseharbor.platform.provider.verify |  |
| `baha platform remote` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform remote connect` | excluded |  |  | Redeems a private one-use workstation invitation through the operator onboarding boundary. |
| `baha platform remote doctor` | semantic | CLI -o json / typed MCP result | baseharbor.platform.local.doctor | Reports Core health. With --fix, reconverges the existing Core through platform.local.repair and rechecks readiness. |
| `baha platform remote offboard` | excluded |  |  | Human-confirmed scoped offboarding revokes exactly one imported Dev Remote profile's own device identity and removes only its owned local state; it is destructive, workstation-local and has no typed MCP operation, so it is excluded from the machine tool boundary by design. |
| `baha platform remote status` | semantic | CLI -o json / typed MCP result | baseharbor.platform.local.status | Reports readiness and ownership for the Core selected by this command. |
| `baha platform secrets` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform secrets bootstrap` | semantic | CLI -o json / typed MCP result | baseharbor.platform.secrets.bootstrap |  |
| `baha platform secrets rotate` | semantic | CLI -o json / typed MCP result | baseharbor.platform.secrets.rotate |  |
| `baha platform secrets status` | semantic | CLI -o json / typed MCP result | baseharbor.platform.secrets.status |  |
| `baha platform secrets unseal` | semantic | CLI -o json / typed MCP result | baseharbor.platform.secrets.unseal |  |
| `baha platform stack` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha platform stack list` | semantic | CLI -o json / typed MCP result | baseharbor.platform.stack.list |  |
| `baha platform stack new` | semantic | CLI -o json / typed MCP result | baseharbor.platform.stack.new |  |
| `baha platform stack show` | semantic | CLI -o json / typed MCP result | baseharbor.platform.stack.show |  |
| `baha system` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system agent` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system agent describe` | presentation |  |  | Machine registry/discovery itself, rather than a product mutation. |
| `baha system cleanup` | excluded |  |  | Workstation-local removal of owned hosts and CA trust, preserving other connections; explicit host operator approval required. No Core or application mutation. |
| `baha system credentials` | semantic | CLI -o json / typed MCP result | baseharbor.system.credentials | Ensure/reset/configuration use the shared authority. MCP returns username and protected file reference; CLI password display is an excluded operator-local mode. |
| `baha system domain` | semantic | CLI -o json / typed MCP result | baseharbor.system.domain |  |
| `baha system hosts` | excluded |  |  | Workstation-local hosts-file opt-in and ownership cleanup; cannot mutate the MCP server host on behalf of a remote client. Names come from authenticated baseharbor.platform.local.status metadata. |
| `baha system mcp` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system mcp serve` | presentation |  |  | Starts the local MCP transport; clients launch it before discovery. |
| `baha system shell` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system shell completion` | presentation |  |  | Shell completion emits client-local shell text; semantic discovery is agent describe. |
| `baha system shell init` | presentation |  |  | Shell-local helpers; explicit Target selection remains product functionality. |
| `baha system shell prompt` | presentation |  |  | Client-local shell prompt display preferences; explicit target arguments and target inspection provide semantic context. |
| `baha system trust` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha system trust export` | semantic | CLI --json (--output is CA destination) / typed MCP result | baseharbor.system.trust.export |  |
| `baha system trust install` | semantic | CLI -o json / typed MCP result | baseharbor.system.trust.install |  |
| `baha system trust status` | semantic | CLI -o json / typed MCP result | baseharbor.system.trust.status |  |
| `baha system trust uninstall` | semantic | CLI -o json / typed MCP result | baseharbor.system.trust.uninstall |  |
| `baha system tui` | presentation |  |  | Human interactive presentation; its product actions require individual semantic coverage. |
| `baha system update` | semantic | CLI -o json / typed MCP result | baseharbor.system.release.check | --check uses system.release.check. Installing replaces the execution-host binary and is explicitly excluded from MCP; use the host operator CLI with --yes. |
| `baha system version` | presentation |  |  | Executable build identity is provided by agent describe and MCP initialization. |
| `baha target` | semantic | CLI -o json / typed MCP result | baseharbor.target.current |  |
| `baha target list` | semantic | CLI -o json / typed MCP result | baseharbor.target.list |  |
| `baha target new` | semantic | CLI -o json / typed MCP result | baseharbor.target.new |  |
| `baha target policy` | presentation |  |  | Command group; invoke its supported subcommands. |
| `baha target policy edit` | presentation |  |  | Owner-local protected Target configuration edit with CAS; no remote operator policy mutation is exposed yet. Remote targets refuse this action; machine clients must not bypass the owning Core authority. |
| `baha target policy show` | semantic | CLI -o json / typed MCP result | baseharbor.target.current |  |
| `baha target remove` | semantic | CLI -o json / typed MCP result | baseharbor.target.remove |  |
| `baha target show` | semantic | CLI -o json / typed MCP result | baseharbor.target.current |  |
