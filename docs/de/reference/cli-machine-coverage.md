# CLI / Machine-Abdeckung

Diese Referenz wird aus dem tatsächlichen Befehlsbaum und der typisierten Operation Registry erzeugt. Jede Operation ist semantisch, ein Alias, eine Darstellung oder ein ausdrücklich begründeter Host-/Transport-Ausschluss. Die technischen Ausgaben und Begründungen der Registry bleiben unverändert.

Aktuelle Daten liefert `baha system agent describe -o json` (`cli_coverage`). Nach Codeänderungen wird die Referenz mit `BASEHARBOR_UPDATE_MACHINE_DOCS=1 go test ./cmd/baha -run TestMachineDocumentationTracksRegistryAndCommandTree` aktualisiert. Reguläre Tests erkennen Abweichungen.

| Befehl | Einordnung | CLI JSON / strukturiertes Ergebnis | Operation / Tool | Begründung |
| --- | --- | --- | --- | --- |
| `baha` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha access` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha access grant` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha access grant assign` | ausgeschlossen |  |  | Guided, human interactive profile assignment folds every decision into the single production policy authority (policy.Aggregate/policy.ResolveFinding); no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access grant remove` | ausgeschlossen |  |  | Guided, human interactive offboarding re-checks the current configuration at submit time and folds every decision into the single production policy authority; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access login` | ausgeschlossen |  |  | Authorization Code/PKCE browser handoff establishes the operator's local protected session before semantic requests; baseharbor.access.whoami verifies that boundary without returning tokens. |
| `baha access logout` | ausgeschlossen |  |  | Removes a client-local protected login session; performed by the authentication client, outside server product actions. baseharbor.access.whoami reports the resulting boundary. |
| `baha access tenant` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha access tenant init` | ausgeschlossen |  |  | First-owner initialization uses the protected OIDC and PKCE enrollment flow. |
| `baha access user` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha access user invite` | ausgeschlossen |  |  | Guided Core-host user and first-workstation invitation uses the protected operator onboarding boundary. |
| `baha access user list` | Darstellung |  |  | Core-local human directory view; authentication state remains authoritative in the owned Keycloak realm. |
| `baha access user offboard` | ausgeschlossen |  |  | Human-confirmed operator directory action disables the owned Keycloak user and revokes its workstation leaves; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha access whoami` | semantisch | CLI -o json / typed MCP result | baseharbor.access.whoami |  |
| `baha access workstation` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha access workstation list` | Darstellung |  |  | Core-local inventory of workstation certificate ownership, expiry and revocation state. |
| `baha access workstation new` | ausgeschlossen |  |  | Human invitation workflow for a new device; private one-use invitation transfer is an operator action and has no machine equivalent. |
| `baha access workstation revoke` | ausgeschlossen |  |  | Human-confirmed device revocation; no typed MCP operation, so excluded from the machine tool boundary by design. |
| `baha app` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app connection` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app connection add` | semantisch | CLI -o json / typed MCP result | baseharbor.app.connection.add |  |
| `baha app connection list` | semantisch | CLI -o json / typed MCP result | baseharbor.app.connection.list |  |
| `baha app connection remove` | semantisch | CLI -o json / typed MCP result | baseharbor.app.connection.remove |  |
| `baha app data` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app data backup` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.backup |  |
| `baha app data cache` | ausgeschlossen |  |  | Interactive database terminal and arbitrary command passthrough are excluded; baseharbor.app.data.services supplies secret-safe connection metadata for an operator-owned client. |
| `baha app data env` | semantisch | CLI --format json (masked) / typed MCP result | baseharbor.app.data.env | MCP exposes masked values only. --reveal and loading the protected local dotenv file are execution-host credential access and are explicitly excluded modes. |
| `baha app data export` | Darstellung |  |  | Operator-local, password-locked file export of explicitly selected local credentials; no runtime mutation or machine tool, and fails closed on an empty selection. Ciphertext opens only with the export password; managed-secret sources require the human-authorization reveal seam. |
| `baha app data restore` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.restore |  |
| `baha app data secrets` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app data secrets delete` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.secrets.delete |  |
| `baha app data secrets identity` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app data secrets identity revoke` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.secrets.identity.revoke |  |
| `baha app data secrets identity rotate` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.secrets.identity.rotate |  |
| `baha app data secrets list` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.secrets.list |  |
| `baha app data secrets set` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.secrets.set |  |
| `baha app data secrets tls-set` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.secrets.tls-set |  |
| `baha app data secure-profile` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app data secure-profile export` | Darstellung |  |  | Operator-local, password-locked file export of opt-in local credentials; no runtime mutation or machine tool. Ciphertext opens only with the export password. |
| `baha app data services` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.services | MCP exposes connection metadata without passwords or credential-bearing URIs; CLI credential reveal is operator-local and excluded from MCP. |
| `baha app data sql` | ausgeschlossen |  |  | Interactive database terminal and raw SQL passthrough are excluded; baseharbor.app.data.services supplies secret-safe connection metadata for an operator-owned client. |
| `baha app data tls` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app data tls update` | semantisch | CLI -o json / typed MCP result | baseharbor.app.data.tls.update |  |
| `baha app doctor` | semantisch | CLI -o json / typed MCP result | baseharbor.app.doctor |  |
| `baha app down` | semantisch | CLI -o json / typed MCP result | baseharbor.app.down |  |
| `baha app evidence` | semantisch | CLI -o json / typed MCP result | baseharbor.app.evidence |  |
| `baha app exec` | ausgeschlossen |  |  | Arbitrary process execution is intentionally excluded: #787 forbids generic exec passthrough; use typed lifecycle and observation tools. The CLI path is guided (component from the contract, --cmd one command, exit status preserved) but never becomes a machine tool. |
| `baha app footprint` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app footprint show` | semantisch | CLI -o json / typed MCP result | baseharbor.app.footprint.show |  |
| `baha app list` | semantisch | CLI -o json / typed MCP result | baseharbor.app.list |  |
| `baha app logs` | ausgeschlossen |  |  | Raw/follow runtime streams can include application secrets and require a streaming transport; status, doctor and evidence provide bounded secret-safe observation. The CLI read path is guided over the same read view (deployment log policy plus contract components); JSON output carries only bounded results, never a followed stream. |
| `baha app open` | Darstellung |  |  | Host browser presentation over validated application/TLS state; typed clients inspect app status and TLS instead. |
| `baha app perses` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app perses disable` | semantisch | CLI -o json / typed MCP result | baseharbor.app.perses.disable | Clears services.perses in the repository manifest through the shared lifecycle seam; the backend observability owner is preserved. |
| `baha app perses enable` | semantisch | CLI -o json / typed MCP result | baseharbor.app.perses.enable | Sets services.perses in the repository manifest through the shared lifecycle seam; runtime converges through app.up. |
| `baha app perses remove` | semantisch | CLI -o json / typed MCP result | baseharbor.app.perses.remove | Retires only BaseHarbor-owned Perses runtime resources and disables the surface; foreign backends are never removed. |
| `baha app perses status` | semantisch | CLI -o json / typed MCP result | baseharbor.app.perses.status | Reads the public three-state contract for the optional surface from manifest truth; never a health probe. |
| `baha app plan` | semantisch | CLI -o json / typed MCP result | baseharbor.app.plan |  |
| `baha app policy` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app policy check` | semantisch | CLI -o json / typed MCP result | baseharbor.app.policy.check |  |
| `baha app policy explain` | semantisch | CLI -o json / typed MCP result | baseharbor.app.policy.explain |  |
| `baha app preflight` | semantisch | CLI -o json / typed MCP result | baseharbor.app.preflight |  |
| `baha app pull` | semantisch | CLI -o json / typed MCP result | baseharbor.app.pull | Pulls the selected repository sources as a strict fast-forward to their upstream after inspecting working tree, branch, upstream and divergence; a dirty, ahead or diverged source blocks that source without touching others. With --up it converges the application through the shared app.up operation after every selected source is pulled. Fails closed non-interactively. |
| `baha app setup` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha app setup destroy` | semantisch | CLI -o json / typed MCP result | baseharbor.app.setup.destroy |  |
| `baha app setup edit` | semantisch | Interactive CLI / typed two-phase MCP consent | baseharbor.app.setup.edit |  |
| `baha app setup env` | Darstellung |  |  | Select the host CLI environment association or deployment-settings action for an application. |
| `baha app setup init` | semantisch | CLI -o json / typed MCP result | baseharbor.app.setup.init | Adopts a new repository through app.setup.init. Existing application intent is reconciled through app.setup.configure. |
| `baha app setup inspect` | semantisch | CLI -o json / typed MCP result | baseharbor.app.setup.inspect |  |
| `baha app setup new` | semantisch | CLI -o json / typed MCP result | baseharbor.app.setup.new |  |
| `baha app setup prune` | semantisch | CLI -o json / typed MCP result | baseharbor.app.setup.prune | Registry-only removal of a dangling deployment record whose source repository is gone; never loads source or runtime, and refuses when source is present or multiple records match. |
| `baha app setup register` | semantisch | CLI -o json / typed MCP result | baseharbor.app.setup.register |  |
| `baha app shell` | ausgeschlossen |  |  | Interactive container terminal is host/TTY dependent and would grant arbitrary exec; use typed lifecycle operations and baseharbor.app.data.env for structured inspection. |
| `baha app show` | semantisch | CLI -o json / typed MCP result | baseharbor.app.show |  |
| `baha app source` | Darstellung |  |  | Guided source configuration. Machine clients use app.source.init and app.source.map. |
| `baha app source add` | Darstellung |  |  | Adds a source to the portable model. Machine clients configure it with app.source.init. |
| `baha app source component` | Darstellung |  |  | Manage portable component-to-source mappings. |
| `baha app source component add` | Darstellung |  |  | Adds a component to the portable model. Machine clients configure it with app.source.init. |
| `baha app source component list` | Darstellung |  |  | Lists the portable component identities. Machine clients inspect them with app.source.list. |
| `baha app source component remove` | Darstellung |  |  | Removes a component mapping. Machine clients configure the model with app.source.init. |
| `baha app source init` | semantisch | CLI -o json / typed MCP result | baseharbor.app.source.init |  |
| `baha app source list` | semantisch | CLI -o json / typed MCP result | baseharbor.app.source.list |  |
| `baha app source map` | semantisch | CLI -o json / typed MCP result | baseharbor.app.source.map |  |
| `baha app source path` | semantisch | CLI -o json / typed MCP result | baseharbor.app.source.map |  |
| `baha app source remove` | Darstellung |  |  | Detaches source, mapping and component entries while preserving local files. Machine clients configure the model with app.source.init. |
| `baha app source resolve` | semantisch | CLI -o json / typed MCP result | baseharbor.app.source.resolve |  |
| `baha app source status` | semantisch | CLI -o json / typed MCP result | baseharbor.app.source.status |  |
| `baha app source update` | semantisch | CLI -o json / typed MCP result | baseharbor.app.source.update |  |
| `baha app status` | semantisch | CLI -o json / typed MCP result | baseharbor.app.status |  |
| `baha app up` | semantisch | CLI -o json / typed MCP result | baseharbor.app.up |  |
| `baha app update` | semantisch | CLI -o json / typed MCP result | baseharbor.app.update |  |
| `baha app urls` | ausgeschlossen |  |  | Lists only the verified URLs and bound-service GUI surfaces of the status read model; typed clients inspect app.status and TLS state instead. Opening a browser remains the excluded human operation 'baha app open'. |
| `baha app version` | Darstellung |  |  | Repository-bound presentation of the app.versions read model for the current deployment; machine clients invoke app.versions with explicit identity. |
| `baha app versions` | semantisch | CLI -o json / typed MCP result | baseharbor.app.versions |  |
| `baha context` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha context clear` | Darstellung |  |  | Workstation context reset. Clears the terminal override and explicitly clears the local saved Target selection with --persisted. Machine clients set the Target on each request. |
| `baha context show` | Darstellung |  |  | Repository-bound presentation of the effective per-terminal selection and the winning precedence level (explicit flag, shell-env, or configured default); machine clients read the same decision through their own explicit-argument resolution. |
| `baha context use` | Darstellung |  |  | Emits the shell snippet that sets BASEHARBOR_TARGET for the current shell process only; no on-disk state. The per-terminal value lives in the shell-process environment (carried via the completion hook); machine clients resolve the same precedence through explicit --target, the BASEHARBOR_TARGET env, or the configured default target. |
| `baha env` | Darstellung |  |  | Command group for inspecting and maintaining durable Target environment identities. |
| `baha env destroy` | semantisch | CLI -o json / typed MCP result | baseharbor.env.destroy | Environment-scoped retirement uses an impact preview, explicit confirmation and separate permanent data consent. |
| `baha env edit` | Darstellung |  |  | Rename the selected environment through the CLI authorization boundary. |
| `baha env new` | Darstellung |  |  | Create or open the environment identity through the CLI authorization boundary. |
| `baha env show` | Darstellung |  |  | Read the selected Target's durable environment identity. |
| `baha platform` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform destroy` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.destroy | Always targets complete installation destruction regardless of repository; Use baha app setup destroy for one application and baha platform local down to stop Core services. Authorizes every discovered deployment. All destruction retains ownership checks and explicit approval. |
| `baha platform local` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform local doctor` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.local.doctor | Reports Core health. With --fix, reconverges the existing Core through platform.local.repair and rechecks readiness. |
| `baha platform local down` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.local.down | Stops the local Core after the operator reviews the impact plan. |
| `baha platform local serve` | ausgeschlossen |  |  | Starts a long-lived TLS API/broker transport using host-held credentials; transport supervision belongs to the host, typed lifecycle tools operate managed resources. |
| `baha platform local status` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.local.status | Reports readiness and ownership for the Core selected by this command. |
| `baha platform local up` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.local.up | Bootstraps or starts the local Core. Installing its CA in the host trust store requires explicit approval. |
| `baha platform node` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform node add` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.node.add |  |
| `baha platform node connect` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.node.connect |  |
| `baha platform node disconnect` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.node.disconnect |  |
| `baha platform node list` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.node.list |  |
| `baha platform node status` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.node.status |  |
| `baha platform organization` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform organization check` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.organization.check |  |
| `baha platform organization set` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.organization.set |  |
| `baha platform organization show` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.organization.inspect |  |
| `baha platform organization update` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.organization.update |  |
| `baha platform provider` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform provider add` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.provider.add |  |
| `baha platform provider author` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform provider author init` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.provider.author.init |  |
| `baha platform provider author test` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.provider.author.test |  |
| `baha platform provider list` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.provider.list |  |
| `baha platform provider remove` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.provider.remove |  |
| `baha platform provider show` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.provider.show |  |
| `baha platform provider verify` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.provider.verify |  |
| `baha platform remote` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform remote connect` | ausgeschlossen |  |  | Redeems a private one-use workstation invitation through the operator onboarding boundary. |
| `baha platform remote doctor` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.local.doctor | Reports Core health. With --fix, reconverges the existing Core through platform.local.repair and rechecks readiness. |
| `baha platform remote offboard` | ausgeschlossen |  |  | Human-confirmed scoped offboarding revokes exactly one imported Dev Remote profile's own device identity and removes only its owned local state; it is destructive, workstation-local and has no typed MCP operation, so it is excluded from the machine tool boundary by design. |
| `baha platform remote status` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.local.status | Reports readiness and ownership for the Core selected by this command. |
| `baha platform secrets` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform secrets bootstrap` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.secrets.bootstrap |  |
| `baha platform secrets rotate` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.secrets.rotate |  |
| `baha platform secrets status` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.secrets.status |  |
| `baha platform secrets unseal` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.secrets.unseal |  |
| `baha platform stack` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha platform stack list` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.stack.list |  |
| `baha platform stack new` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.stack.new |  |
| `baha platform stack show` | semantisch | CLI -o json / typed MCP result | baseharbor.platform.stack.show |  |
| `baha system` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha system agent` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha system agent describe` | Darstellung |  |  | Machine registry/discovery itself, rather than a product mutation. |
| `baha system cleanup` | ausgeschlossen |  |  | Workstation-local removal of owned hosts and CA trust, preserving other connections; explicit host operator approval required. No Core or application mutation. |
| `baha system credentials` | semantisch | CLI -o json / typed MCP result | baseharbor.system.credentials | Ensure/reset/configuration use the shared authority. MCP returns username and protected file reference; CLI password display is an excluded operator-local mode. |
| `baha system domain` | semantisch | CLI -o json / typed MCP result | baseharbor.system.domain |  |
| `baha system hosts` | ausgeschlossen |  |  | Workstation-local hosts-file opt-in and ownership cleanup; cannot mutate the MCP server host on behalf of a remote client. Names come from authenticated baseharbor.platform.local.status metadata. |
| `baha system mcp` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha system mcp serve` | Darstellung |  |  | Starts the local MCP transport; clients launch it before discovery. |
| `baha system shell` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha system shell completion` | Darstellung |  |  | Shell completion emits client-local shell text; semantic discovery is agent describe. |
| `baha system shell init` | Darstellung |  |  | Shell-local helpers; explicit Target selection remains product functionality. |
| `baha system shell prompt` | Darstellung |  |  | Client-local shell prompt display preferences; explicit target arguments and target inspection provide semantic context. |
| `baha system trust` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha system trust export` | semantisch | CLI --json (--output is CA destination) / typed MCP result | baseharbor.system.trust.export |  |
| `baha system trust install` | semantisch | CLI -o json / typed MCP result | baseharbor.system.trust.install |  |
| `baha system trust status` | semantisch | CLI -o json / typed MCP result | baseharbor.system.trust.status |  |
| `baha system trust uninstall` | semantisch | CLI -o json / typed MCP result | baseharbor.system.trust.uninstall |  |
| `baha system tui` | Darstellung |  |  | Human interactive presentation; its product actions require individual semantic coverage. |
| `baha system update` | semantisch | CLI -o json / typed MCP result | baseharbor.system.release.check | --check uses system.release.check. Installing replaces the execution-host binary and is explicitly excluded from MCP; use the host operator CLI with --yes. |
| `baha system version` | Darstellung |  |  | Executable build identity is provided by agent describe and MCP initialization. |
| `baha target` | semantisch | CLI -o json / typed MCP result | baseharbor.target.current |  |
| `baha target list` | semantisch | CLI -o json / typed MCP result | baseharbor.target.list |  |
| `baha target new` | semantisch | CLI -o json / typed MCP result | baseharbor.target.new |  |
| `baha target policy` | Darstellung |  |  | Command group; invoke its supported subcommands. |
| `baha target policy edit` | Darstellung |  |  | Owner-local protected Target configuration edit with CAS; no remote operator policy mutation is exposed yet. Remote targets refuse this action; machine clients must not bypass the owning Core authority. |
| `baha target policy show` | semantisch | CLI -o json / typed MCP result | baseharbor.target.current |  |
| `baha target remove` | semantisch | CLI -o json / typed MCP result | baseharbor.target.remove |  |
| `baha target show` | semantisch | CLI -o json / typed MCP result | baseharbor.target.current |  |
