# Vollständiger CLI-Befehlsindex

Die Einträge werden aus dem ausgelieferten Befehlsbaum erzeugt. Kurzbeschreibung und Syntax geben die englischsprachige CLI-Hilfe unverändert wieder; die verlinkten Aufgabenanleitungen erklären den menschlichen Ablauf auf Deutsch.

Verwende `baha app setup new` für eine neue Anwendung und `baha app setup init` für ein bestehendes Repository. `baha system update` betrifft BaseHarbor/Core; `baha app update` betrifft die Application-Source.

Exakte Optionen stehen in `baha COMMAND --help`. [Globale Optionen](global-options.md) und [JSON/MCP-Zuordnung](../reference/cli-machine-coverage.md) ergänzen jeden Eintrag. Entfernte, fehlende oder geänderte Befehle lassen den Dokumentations-Test scheitern.

| Befehl | CLI-Kurzbeschreibung (verifiziert) | CLI-Syntax (verifiziert) | Aufgabenanleitung |
| --- | --- | --- | --- |
| `baha` | BaseHarbor command-line interface | `baha <command> [options]` | [↗](index.md) |
| `baha access` | Guide profile assignment and deliberate offboarding of a person on a target | `baha access <command> [options]` | [↗](applications.md) |
| `baha access grant` | Manage access profile assignments | `baha access grant <command> [options]` | [↗](applications.md) |
| `baha access grant assign` | Guided assignment of an access profile to a person on selected Targets | `baha access grant assign PERSON [--json]` | [↗](applications.md) |
| `baha access grant remove` | Guided deliberate offboarding of a person from a target | `baha access grant remove PERSON [--json]` | [↗](applications.md) |
| `baha access login` | Authenticate the BaseHarbor operator through OIDC | `baha access login -e ENV\|--environment ENV [--ca FILE] [--auth-code-file FILE] [--no-browser]` | [↗](applications.md) |
| `baha access logout` | Remove a local BaseHarbor operator session | `baha access logout -e ENV\|--environment ENV` | [↗](applications.md) |
| `baha access tenant` | Initialize tenant access on a Core | `baha access tenant <command> [options]` | [↗](applications.md) |
| `baha access tenant init` | Initialize tenant access on the owning Core | `baha access tenant init [-e ENV] [--tenant-slug SLUG --tenant-name NAME] [--configure-managed-keycloak] [--ca FILE] [--auth-code-file FILE] [--no-browser]` | [↗](applications.md) |
| `baha access user` | Manage people and their enrolled workstations | `baha access user list \| baha access user offboard LOGIN [--yes]` | [↗](applications.md) |
| `baha access user invite` | Invite a person and their first workstation on the owning Core | `baha access user invite [--name PERSON] [--login LOGIN] [--email EMAIL] [--station DEVICE] [--certificate-ttl 5y] [--output PRIVATE_FILE]` | [↗](applications.md) |
| `baha access user list` | List people and their enrolled workstation counts | `baha access user list` | [↗](applications.md) |
| `baha access user offboard` | Disable a person and revoke all their workstations | `baha access user offboard LOGIN [--yes]` | [↗](applications.md) |
| `baha access whoami` | Show the authenticated BaseHarbor operator identity | `baha access whoami -e ENV\|--environment ENV` | [↗](applications.md) |
| `baha access workstation` | Invite, list and revoke developer workstations connected to this Core | `baha access workstation new \| baha access workstation list \| baha access workstation revoke NAME [--yes]` | [↗](applications.md) |
| `baha access workstation list` | List enrolled workstations and certificate expiry | `baha access workstation list` | [↗](applications.md) |
| `baha access workstation new` | Issue a one-use invitation for another workstation owned by an existing user | `baha access workstation new [--user LOGIN] [--name DEVICE] [--certificate-ttl 5y] [--output PRIVATE_FILE]` | [↗](applications.md) |
| `baha access workstation revoke` | Revoke a workstation's current certificate | `baha access workstation revoke NAME [--yes]` | [↗](applications.md) |
| `baha app` | Manage declarative application backend runtimes | `baha app <command> [options]` | [↗](applications.md) |
| `baha app connection` | Manage directed application connections | `baha app connection <command> [options]` | [↗](applications.md) |
| `baha app connection add` | Allow one explicit application service to reach another | `baha app connection add SOURCE TARGET` | [↗](applications.md) |
| `baha app connection list` | List explicit cross-application connectivity policy | `baha app connection list` | [↗](applications.md) |
| `baha app connection remove` | Remove one explicit cross-application connectivity exception | `baha app connection remove SOURCE TARGET` | [↗](applications.md) |
| `baha app data` | Inspect and manage application data and service access | `baha app data <command> [options]` | [↗](applications.md) |
| `baha app data backup` | Create one encrypted recovery unit for an application | `baha app data backup [NAME] [--output FILE] [--password-file FILE] [--include-state CLASS] [--exclude-state CLASS]` | [↗](applications.md) |
| `baha app data cache` | Open the managed cache console for the current application | `baha app data cache [INSTANCE] [--app NAME]` | [↗](applications.md) |
| `baha app data env` | Show the standard environment contract for an application | `baha app data env [NAME] [--format dotenv\|shell\|json\|yaml] [--reveal] [--path]` | [↗](applications.md) |
| `baha app data export` | Export selected local application credentials into an encrypted file | `baha app data export [NAME] [--include STATE]... --password-file FILE [--output FILE]` | [↗](applications.md) |
| `baha app data restore` | Restore and verify an encrypted application recovery unit | `baha app data restore [BACKUP] [NAME] [--password-file FILE] [--json]` | [↗](applications.md) |
| `baha app data secrets` | Manage application secret values without printing them | `baha app data secrets <command> [options]` | [↗](applications.md) |
| `baha app data secrets delete` | Permanently delete one secret and all of its KV versions | `baha app data secrets delete [NAME] KEY [--yes]` | [↗](applications.md) |
| `baha app data secrets identity` | Manage the app-scoped credential used for dynamic secret references | `baha app data secrets identity <rotate\|revoke> [NAME] [--yes]` | [↗](applications.md) |
| `baha app data secrets identity revoke` | Immediately revoke the application runtime credential | `baha app data secrets identity revoke [NAME] [--yes]` | [↗](applications.md) |
| `baha app data secrets identity rotate` | Rotate the application runtime credential | `baha app data secrets identity rotate [NAME] [--yes]` | [↗](applications.md) |
| `baha app data secrets list` | List managed secrets with values masked by default | `baha app data secrets list [NAME] [--key KEY] [--reveal]` | [↗](applications.md) |
| `baha app data secrets set` | Create or replace one secret value from stdin or a file | `baha app data secrets set [NAME] KEY [--stdin \| --file PATH] [--category CATEGORY]` | [↗](applications.md) |
| `baha app data secrets tls-set` | Validate and store a TLS certificate chain and private key | `baha app data secrets tls-set [NAME] --cert-file PATH --key-file PATH [--chain-file PATH]` | [↗](applications.md) |
| `baha app data secure-profile` | Encrypt explicitly selected local credentials into a password-locked export | `baha app data secure-profile export [NAME] --password-file FILE --output FILE` | [↗](applications.md) |
| `baha app data secure-profile export` | Encrypt selected local credentials into a password-locked export file | `baha app data secure-profile export [NAME] --password-file FILE [--output FILE]` | [↗](applications.md) |
| `baha app data services` | Show connection metadata without revealing credentials by default | `baha app data services postgres\|valkey [INSTANCE] [--app NAME] [--reveal]` | [↗](applications.md) |
| `baha app data sql` | Open the managed SQL console for the current application | `baha app data sql [INSTANCE] [--app NAME]` | [↗](applications.md) |
| `baha app data tls` | Inspect and maintain application TLS certificates | `baha app data tls <command>` | [↗](applications.md) |
| `baha app data tls update` | Check for or install a newer existing TLS certificate | `baha app data tls update [--check]` | [↗](applications.md) |
| `baha app doctor` | Diagnose and safely repair an application's runtime | `baha app doctor [NAME] [--fix --yes] [--confirm-candidate DIGEST]` | [↗](applications.md) |
| `baha app down` | Stop application runtimes while preserving data for reactivation | `baha app down [NAME] [--yes]` | [↗](applications.md) |
| `baha app evidence` | Export secret-safe application lifecycle and verification evidence | `baha app evidence [NAME] [-e ENV\|--environment ENV] [-o json\|--output json]` | [↗](applications.md) |
| `baha app exec` | Execute a command in an application workload service | `baha app exec [--app NAME] [-e ENV\|--environment ENV] [COMPONENT\|-c NAME] [--cmd CMD\|COMMAND [ARG...]]` | [↗](applications.md) |
| `baha app footprint` | Read the current application footprint | `baha app footprint show [NAME] [-o json\|--output json] [--details]` | [↗](applications.md) |
| `baha app footprint show` | Display the authoritative Target footprint without mutation | `baha app footprint show [NAME] [-o json\|--output json] [--details]` | [↗](applications.md) |
| `baha app list` | List registered deployments for the effective target | `baha app list [--all-targets]` | [↗](applications.md) |
| `baha app logs` | Show logs for the current application workload | `baha app logs [COMPONENT] [--follow] [--tail N] [-c NAME]... [--app NAME] [-e ENV\|--environment ENV] [--json]` | [↗](applications.md) |
| `baha app open` | Open a verified HTTPS application endpoint | `baha app open [--print] [--json]` | [↗](applications.md) |
| `baha app perses` | Guide enable/status/disable and ownership-safe removal of the optional Perses surface | `baha app perses <command> [NAME] [--json]` | [↗](applications.md) |
| `baha app perses disable` | Deselect the optional Perses management-ui surface | `baha app perses disable [NAME] [--json]` | [↗](applications.md) |
| `baha app perses enable` | Select the optional Perses management-ui surface | `baha app perses enable [NAME] [--json]` | [↗](applications.md) |
| `baha app perses remove` | Ownership-safe retirement of the owned Perses surface | `baha app perses remove [NAME] [--json]` | [↗](applications.md) |
| `baha app perses status` | Report Perses state and live alert-rule health | `baha app perses status [NAME] [--json]` | [↗](applications.md) |
| `baha app plan` | Show desired resources without changing anything | `baha app plan [NAME] [-o json\|--output json]` | [↗](applications.md) |
| `baha app policy` | Inspect the effective BaseHarbor policy for an application environment | `baha app policy <check\|explain> [NAME] [-e ENV\|--environment ENV] [-o json\|--output json]` | [↗](applications.md) |
| `baha app policy check` | Evaluate effective policy against the selected application | `baha app policy check [NAME] [-e ENV\|--environment ENV] [-o json\|--output json]` | [↗](applications.md) |
| `baha app policy explain` | Explain effective policy, defaults and bounded overrides | `baha app policy explain [NAME] [-e ENV\|--environment ENV] [-o json\|--output json]` | [↗](applications.md) |
| `baha app preflight` | Validate an application before mutation | `baha app preflight [NAME]` | [↗](applications.md) |
| `baha app pull` | Safely pull Git source for the application, optionally bringing it up | `baha app pull [-c COMPONENT[,COMPONENT...]] [--up] [--check] [--manifest PATH] [-o json\|--output json]` | [↗](applications.md) |
| `baha app setup` | Application setup operations | `baha app setup <command> [options]` | [↗](applications.md) |
| `baha app setup destroy` | Permanently remove an application and its exclusively owned data | `baha app setup destroy [NAME] [--uuid DEPLOYMENT-ID] [--yes]` | [↗](applications.md) |
| `baha app setup edit` | Edit current application needs with preview and impact consent | `baha app setup edit [NAME] [-e ENV\|--environment ENV]` | [↗](applications.md) |
| `baha app setup env` | Manage the application in a shared environment | `baha app setup env [NAME] [-e ENV\|--environment ENV] [--attach\|--edit\|--detach] [--hostname NAME] [--tls MODE] [--cert-dir DIR] [--no-input] [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha app setup init` | Create the application contract or initialize deployment settings | `baha app setup init --agents [--json] \| baha app setup init [--quick] [--json] \| baha app setup init [--input NAME=VALUE]... [--hostname HOST] [--tls acme\|existing\|local] [--cert-dir DIR] [--yes] \| baha app setup init [NAME] [-e ENV\|--environment ENV] [--sql\|--sql-instance NAME] [--cache\|--cache-instance NAME] [--key-value\|--key-value-instance NAME] [--document-db\|--document-db-instance NAME] [--messaging-queue\|--messaging-queue-instance NAME] [--messaging-pubsub\|--messaging-pubsub-instance NAME] [--messaging-stream\|--messaging-stream-instance NAME] [--s3\|--s3-bucket NAME] [--secrets\|--require-secret NAME] [--workload-component NAME]... [--workload-source KIND:PATH]` | [↗](applications.md) |
| `baha app setup inspect` | Inspect a repository without changing it | `baha app setup inspect [PATH] [--verbose] [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha app setup new` | Create a new ecosystem-native application from a BaseHarbor contract | `baha app setup new [NAME] [--directory PARENT] [--stack go\|nextjs\|python\|quarkus \| --stack-profile NAME] [--emit-backstage --backstage-owner OWNER [--backstage-lifecycle LIFECYCLE]] [-e ENV\|--environment ENV] [--http] [--sql] [--cache] [--key-value] [--document-db] [--queue] [--pubsub] [--stream] [--s3] [--secrets] [--require-secret NAME]... [--telemetry] [--all] [-o json\|--output json]` | [↗](applications.md) |
| `baha app setup prune` | Remove a dangling deployment record whose source repository is gone | `baha app setup prune <name>` | [↗](applications.md) |
| `baha app setup register` | Create an application manifest in BaseHarbor state | `baha app setup register NAME [--environment ENV] [--sql\|--sql-instance NAME] [--cache\|--cache-instance NAME] [--key-value\|--key-value-instance NAME] [--document-db\|--document-db-instance NAME] [--messaging-queue\|--messaging-queue-instance NAME] [--messaging-pubsub\|--messaging-pubsub-instance NAME] [--messaging-stream\|--messaging-stream-instance NAME] [--s3\|--s3-bucket NAME] [--secrets\|--require-secret NAME]...` | [↗](applications.md) |
| `baha app shell` | Open a shell in an application workload service | `baha app shell [COMPONENT] [-c NAME] [--app NAME] [-e ENV\|--environment ENV]` | [↗](applications.md) |
| `baha app show` | Show a coherent application overview | `baha app show [NAME]` | [↗](applications.md) |
| `baha app source` | Manage local multi-repository workspace mappings | `baha app source [<init\|map\|list\|resolve\|status\|update\|path\|add\|remove\|component> [options]]` | [↗](applications.md) |
| `baha app source add` | Add or update one source identity without recreating the source model | `baha app source add [--manifest PATH] [--source ID=REPOSITORY] [--local ID=PATH] [--oci ID=IMAGE] [-o json]` | [↗](applications.md) |
| `baha app source component` | Inspect and maintain unique component-to-source mappings | `baha app source component <list\|add\|remove> [options]` | [↗](applications.md) |
| `baha app source component add` | Add or retarget the unique mapping of one component without inventing it implicitly | `baha app source component add COMPONENT SOURCE[@SUBPATH] [--manifest PATH] [-o json]` | [↗](applications.md) |
| `baha app source component list` | List unique components and the source identity each one maps to | `baha app source component list [COMPONENT] [--manifest PATH] [--source ID] [-o json]` | [↗](applications.md) |
| `baha app source component remove` | Detach one component mapping without deleting sources or local files | `baha app source component remove COMPONENT [--manifest PATH] [-o json]` | [↗](applications.md) |
| `baha app source init` | Create versioned source identity metadata for a multi-repository application | `baha app source init [--manifest PATH] --source ID=REPOSITORY [--source ...] [--local ID=PATH] [--local ...] [--oci ID=IMAGE] --component COMPONENT=SOURCE[@SUBPATH]... [-o json]` | [↗](applications.md) |
| `baha app source list` | Show canonical source identities and local workspace mappings | `baha app source list [--manifest PATH] [-o json\|--output json]` | [↗](applications.md) |
| `baha app source map` | Map one repository source identity to an existing local checkout/worktree | `baha app source map SOURCE PATH [--manifest PATH] [-o json]` | [↗](applications.md) |
| `baha app source path` | Set or show the local path of one source (checkout mapping or directory source) | `baha app source path SOURCE [PATH] [--manifest PATH] [--show-current] [-o json]` | [↗](applications.md) |
| `baha app source remove` | Remove one source and detach its component mappings without deleting local files | `baha app source remove SOURCE [--manifest PATH] [--keep-components] [-o json]` | [↗](applications.md) |
| `baha app source resolve` | Resolve component source identity to local worktrees without using the current working directory | `baha app source resolve [--manifest PATH] [-o json\|--output json]` | [↗](applications.md) |
| `baha app source status` | Inspect Git state for all mapped repository sources | `baha app source status [--manifest PATH] [--fetch] [-o json\|--output json]` | [↗](applications.md) |
| `baha app source update` | Safely fast-forward mapped Git repositories | `baha app source update [--manifest PATH] [--check] [-o json\|--output json]` | [↗](applications.md) |
| `baha app status` | Show application runtime, readiness and version status | `baha app status [NAME] [-c COMPONENT[,COMPONENT]] [-o json\|--output json]` | [↗](applications.md) |
| `baha app up` | Converge and verify an application's backend runtime | `baha app up [NAME] [-e ENV] [--yes] [--skip-memory-preflight] [--confirm-candidate <digest>] [--workload-port NAME=PORT] [-o json]` | [↗](applications.md) |
| `baha app update` | Safely inspect or update a Git-backed application | `baha app update [--check] [--backup-password-file FILE \| --no-backup] [--confirm-candidate DIGEST]` | [↗](applications.md) |
| `baha app urls` | List verified application and service GUI URLs with their accessibility | `baha app urls [NAME] [-c NAME]... [--print] [--json] [-e ENV\|--environment ENV]` | [↗](applications.md) |
| `baha app version` | Show separated wanted/applied/observed release and component versions | `baha app version [NAME] [-c COMPONENT[,COMPONENT]] [-o json\|--output json]` | [↗](applications.md) |
| `baha app versions` | Show readable wanted/applied/observed versions for recorded deployments | `baha app versions [--all-targets] [-c COMPONENT[,COMPONENT]] [-o json\|--output json]` | [↗](applications.md) |
| `baha context` | Select the per-terminal BaseHarbor context (Bash, Zsh or Fish) | `baha context use [--shell bash\|zsh\|fish] [TARGET] \| clear \| show` | [↗](applications.md) |
| `baha context clear` | Clear the per-terminal selection in the current process | `baha context clear [--shell bash\|zsh\|fish] [--persisted]` | [↗](applications.md) |
| `baha context show` | Report the effective per-terminal selection and winning precedence level | `baha context show` | [↗](applications.md) |
| `baha context use` | Emit the per-terminal activation snippet for TARGET | `baha context use [--shell bash\|zsh\|fish] [TARGET]` | [↗](applications.md) |
| `baha env` | Inspect and manage deployment-target environments | `baha env [show\|new\|edit\|destroy <NAME>] [-t TARGET] [--no-input] [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha env destroy` | Destroy an environment and its environment-scoped deployments | `baha env destroy [NAME] [--keep-data \| --delete-data [--confirm-delete-data]] [--yes \| --no-input] [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha env edit` | Rename an environment while preserving its stable identity | `baha env edit [NAME] [--new-name NEW] [-t TARGET] [--no-input] [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha env new` | Create a new environment identity (or open the existing one) | `baha env new [NAME] [-t TARGET] [--no-input] [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha env show` | Show the durable identity of the selected environment | `baha env show [NAME] [-t TARGET] [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha platform` | Manage BaseHarbor installations, Targets and providers | `baha platform <command> [options]` | [↗](applications.md) |
| `baha platform destroy` | Remove the complete BaseHarbor installation with explicit consequence consent | `baha platform destroy [--yes]` | [↗](applications.md) |
| `baha platform local` | Manage the local BaseHarbor Core | `baha platform local <command> [options]` | [↗](applications.md) |
| `baha platform local doctor` | Diagnose the local management Core | `baha platform local doctor [--fix --yes] [-o json\|--output json]` | [↗](applications.md) |
| `baha platform local down` | Stop the local Core after reviewing the current impact plan | `baha platform local down [-o json\|--output json]` | [↗](applications.md) |
| `baha platform local serve` | Run the TLS-protected BaseHarbor runtime/control-plane API | `baha platform local serve` | [↗](applications.md) |
| `baha platform local status` | Show the local management Core state | `baha platform local status [-o json\|--output json]` | [↗](applications.md) |
| `baha platform local up` | Start the local management Core | `baha platform local up [--yes] [--ha] [--trust-host-ca] [--postgres-port PORT] [--openbao-port PORT] [--recovery-file PATH]` | [↗](applications.md) |
| `baha platform node` | Enroll and manage remote Docker or Podman nodes | `baha platform node [add\|connect\|list\|status\|disconnect]` | [↗](applications.md) |
| `baha platform node add` | Create a remote Target and one-use enrollment bundle | `baha platform node add [NODE] --runtime docker\|podman [--target NAME] [--core-url https://HOST:PORT] [--core-address HOST:PORT] [--ca-file FILE] [--tenant-id UUID] [--environment ENV] [--output FILE] [--json]` | [↗](applications.md) |
| `baha platform node connect` | Enroll this host and start the rootless connector service | `baha platform node connect [ENROLLMENT-FILE] [--connector-bin FILE] [--json]` | [↗](applications.md) |
| `baha platform node disconnect` | Revoke node access after impact acknowledgement and retain recovery owners | `baha platform node disconnect TARGET --yes [--json]` | [↗](applications.md) |
| `baha platform node list` | List configured remote connector nodes | `baha platform node list [--json]` | [↗](applications.md) |
| `baha platform node status` | Inspect Core enrollment state for a remote node | `baha platform node status TARGET [--json]` | [↗](applications.md) |
| `baha platform organization` | Configure versioned organization/platform defaults and references | `baha platform organization set\|show\|check\|update [options]` | [↗](applications.md) |
| `baha platform organization check` | Resolve the configured source without changing the active organization configuration | `baha platform organization check [-o json]` | [↗](applications.md) |
| `baha platform organization set` | Resolve and activate an organization configuration source | `baha platform organization set --source oci\|git\|local\|system [--location LOCATION] [--requested TAG\|REF] [--environment ENV] [-o json]` | [↗](applications.md) |
| `baha platform organization show` | Show the active organization configuration and effective defaults | `baha platform organization show [--environment ENV] [--preferences FILE] [-o json]` | [↗](applications.md) |
| `baha platform organization update` | Explicitly activate the currently configured source at its newly resolved immutable version | `baha platform organization update --yes [--environment ENV] [-o json]` | [↗](applications.md) |
| `baha platform provider` | Manage provider registrations | `baha platform provider <command> [options]` | [↗](applications.md) |
| `baha platform provider add` | Register an externally owned Capability Provider | `baha platform provider add ID [--descriptor DIR \| --provider-id ID --kind KIND --capability NAME] --endpoint URL [trust options] [-o json]` | [↗](applications.md) |
| `baha platform provider author` | Build and test provider integrations | `baha platform provider author <command> [options]` | [↗](applications.md) |
| `baha platform provider author init` | Create a minimal Capability Provider authoring skeleton | `baha platform provider author init ID [--path DIR] [-o json\|--output json]` | [↗](applications.md) |
| `baha platform provider author test` | Run provider contract conformance checks | `baha platform provider author test [PATH] [-o json\|--output json]` | [↗](applications.md) |
| `baha platform provider list` | List registered external Capability Providers | `baha platform provider list [-o json]` | [↗](applications.md) |
| `baha platform provider remove` | Remove an external provider registration without destroying foreign infrastructure | `baha platform provider remove ID --yes [-o json]` | [↗](applications.md) |
| `baha platform provider show` | Inspect one registered external Capability Provider | `baha platform provider show ID [-o json]` | [↗](applications.md) |
| `baha platform provider verify` | Verify endpoint and trust for an external Capability Provider | `baha platform provider verify ID [-o json]` | [↗](applications.md) |
| `baha platform remote` | Connect to an existing BaseHarbor Core | `baha platform remote <command> [options]` | [↗](applications.md) |
| `baha platform remote connect` | Connect a workstation to a remote Core | `baha platform remote connect [PRIVATE_FILE [--target-name NAME] [--trust-host-ca\|--skip-host-trust] [--configure-hosts\|--skip-hosts]]` | [↗](applications.md) |
| `baha platform remote doctor` | Diagnose the selected remote Core | `baha platform remote doctor [--fix --yes] [-o json]` | [↗](applications.md) |
| `baha platform remote offboard` | Remove this workstation's remote Core profile and revoke its own device access | `baha platform remote offboard [--target NAME] [--yes] [--confirm-device-revoked]` | [↗](applications.md) |
| `baha platform remote status` | Show the selected remote Core state | `baha platform remote status [-o json]` | [↗](applications.md) |
| `baha platform secrets` | Bootstrap and operate the BaseHarbor OpenBao trust plane | `baha platform secrets <command> [options]` | [↗](applications.md) |
| `baha platform secrets bootstrap` | Initialize OpenBao and establish the BaseHarbor manager identity | `baha platform secrets bootstrap --recovery-file PATH` | [↗](applications.md) |
| `baha platform secrets rotate` | Rotate OpenBao/control-plane credentials and managed service PKI | `baha platform secrets rotate --recovery-file PATH` | [↗](applications.md) |
| `baha platform secrets status` | Show OpenBao initialization, seal and manager-auth state | `baha platform secrets status` | [↗](applications.md) |
| `baha platform secrets unseal` | Unseal OpenBao from an operator-held recovery file | `baha platform secrets unseal --recovery-file PATH` | [↗](applications.md) |
| `baha platform stack` | Manage development stacks | `baha platform stack <command> [options]` | [↗](applications.md) |
| `baha platform stack list` | List built-in, user and repository Stack Profiles | `baha platform stack list [-o json\|--output json]` | [↗](applications.md) |
| `baha platform stack new` | Create a reusable Stack Profile | `baha platform stack new [NAME --component ID:ROLE:STACK ...] [--extends NAME] [--scope user\|repository] [-o json\|--output json]` | [↗](applications.md) |
| `baha platform stack show` | Show a resolved Stack Profile | `baha platform stack show NAME [-o json\|--output json]` | [↗](applications.md) |
| `baha system` | Manage the local client and shell integration | `baha system <command> [options]` | [↗](applications.md) |
| `baha system agent` | Discover the stable BaseHarbor machine interface | `baha system agent describe [-o json\|--output json]` | [↗](applications.md) |
| `baha system agent describe` | Describe supported machine operations and contracts | `baha system agent describe [-o json\|--output json]` | [↗](applications.md) |
| `baha system cleanup` | Remove this Target's owned workstation hosts and CA trust | `baha system cleanup --yes` | [↗](applications.md) |
| `baha system credentials` | Show or rotate the target-scoped development management login | `baha system credentials [--reset] [--username USER] [--password-file FILE]` | [↗](applications.md) |
| `baha system domain` | Show or configure the target-scoped development domain | `baha system domain [DOMAIN]` | [↗](applications.md) |
| `baha system hosts` | Opt in to target-scoped workstation name resolution | `baha system hosts <status\|sync\|remove> [--yes]` | [↗](applications.md) |
| `baha system mcp` | Expose BaseHarbor semantic operations over MCP | `baha system mcp serve` | [↗](applications.md) |
| `baha system mcp serve` | Run the local stdio MCP server | `baha system mcp serve` | [↗](applications.md) |
| `baha system shell` | Configure shell integration | `baha system shell <command> [options]` | [↗](applications.md) |
| `baha system shell completion` | Generate shell completion for Bash, Zsh or Fish | `baha system shell completion bash\|zsh\|fish` | [↗](applications.md) |
| `baha system shell init` | Generate BaseHarbor shell integration for Bash, Zsh or Fish | `baha system shell init bash\|zsh\|fish` | [↗](applications.md) |
| `baha system shell prompt` | Configure the optional BaseHarbor shell prompt segment | `baha system shell prompt [--enable\|--disable] [--preset minimal\|compact\|accessible\|detailed\|none] [--position before-path\|after-path\|right] [--environment never\|critical-only\|always] [--show-application\|--hide-application] [--text-only\|--color-output] [--prod-indicator TEXT] [--label TARGET=LABEL] [--color KEY=VALUE]` | [↗](applications.md) |
| `baha system trust` | Inspect, export or explicitly install the managed local BaseHarbor CA | `baha system trust <status\|export\|install\|uninstall> [options]` | [↗](applications.md) |
| `baha system trust export` | Export only the public managed-local CA certificate | `baha system trust export --output PATH` | [↗](applications.md) |
| `baha system trust install` | Explicitly install the public CA into system and supported browser trust stores | `baha system trust install --yes` | [↗](applications.md) |
| `baha system trust status` | Show whether the managed-local CA is trusted by this host | `baha system trust status` | [↗](applications.md) |
| `baha system trust uninstall` | Remove only BaseHarbor-owned host trust anchors | `baha system trust uninstall [--yes] [--json]` | [↗](applications.md) |
| `baha system tui` | Open the interactive BaseHarbor status dashboard | `baha system tui [--json]` | [↗](applications.md) |
| `baha system update` | Safely inspect or update BaseHarbor itself | `baha system update [--check] [--yes] [--channel stable\|rc \| --version VERSION] [--recover]` | [↗](applications.md) |
| `baha system version` | Print build version | `baha system version [-o json\|--output json\|--json]` | [↗](applications.md) |
| `baha target` | Inspect and manage BaseHarbor deployment targets | `baha target [list\|show\|policy\|new\|remove] [-o json\|--output json\|--json]` | [↗](targets.md) |
| `baha target list` | List configured targets | `baha target list [-o json\|--output json\|--json]` | [↗](targets.md) |
| `baha target new` | Create a deployment target | `baha target new NAME --runtime-provider PROVIDER --access ACCESS --access-provider PROVIDER --reference REFERENCE [--scope SCOPE] [--tenant-id UUID] [--deployment-preset development\|test\|staging\|production\|custom] [--default] [--docker-endpoint SOCKET \| --docker-context CONTEXT] [--docker-mode rootless\|rootful]; baha target new NAME --from-recovery PATH` | [↗](targets.md) |
| `baha target policy` | Inspect or change editable Target deployment policy | `baha target policy <show\|edit> NAME` | [↗](targets.md) |
| `baha target policy edit` | Update the protected deployment policy without changing Runtime or Access | `baha target policy edit NAME [--deployment-preset development\|test\|staging\|production\|custom\|none] [--deployment-branches BRANCHES] [--deployment-dirty yes\|no] [--deployment-commit yes\|no] [--deployment-remote-commit yes\|no] [--deployment-approval yes\|no] [--deployment-image-digest yes\|no]` | [↗](targets.md) |
| `baha target policy show` | Show the persisted deployment policy of a Target | `baha target policy show NAME` | [↗](targets.md) |
| `baha target remove` | Detach target configuration with protected recovery; preserve runtime and data | `baha target remove NAME` | [↗](targets.md) |
| `baha target show` | Show one target | `baha target show [NAME] [-o json\|--output json\|--json]` | [↗](targets.md) |
