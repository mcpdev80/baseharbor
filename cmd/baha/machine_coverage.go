package main

import (
	"sort"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

type commandCoverage struct {
	Command        string `json:"command"`
	Classification string `json:"classification"`
	Operation      string `json:"operation,omitempty"`
	MCPTool        string `json:"mcp_tool,omitempty"`
	Reason         string `json:"reason,omitempty"`
	JSONSurface    string `json:"json_surface,omitempty"`
}

// Keep unresolved product operations explicit instead of calling them exclusions.
func currentCommandCoverage() []commandCoverage {
	var rows []commandCoverage
	seen := map[string]bool{}
	var walk func(*cli.Command, string)
	walk = func(command *cli.Command, parent string) {
		if command.Hidden {
			return
		}
		path := strings.TrimSpace(parent + " " + command.Name)
		// The router uses the first matching name; later duplicate registrations
		// do not create another supported command path.
		if seen[path] {
			return
		}
		seen[path] = true
		row := classifyCommandCoverage(path, command)
		rows = append(rows, row)
		for _, alias := range command.Aliases {
			aliasRow := row
			aliasRow.Command = strings.TrimSpace(parent + " " + alias)
			if seen[aliasRow.Command] {
				continue
			}
			seen[aliasRow.Command] = true
			aliasRow.Classification = "alias"
			aliasRow.Reason = "Canonical command: " + path + "; shares its coverage classification."
			rows = append(rows, aliasRow)
		}
		for _, child := range command.Children {
			walk(child, path)
		}
	}
	walk(rootCommand(), "")
	sort.Slice(rows, func(i, j int) bool { return rows[i].Command < rows[j].Command })
	return rows
}

func classifyCommandCoverage(path string, command *cli.Command) commandCoverage {
	row := commandCoverage{Command: path, Classification: "gap", Reason: "Supported product operation pending semantic machine coverage in #787."}
	if command.Run == nil {
		row.Classification = "presentation"
		row.Reason = "Command group; invoke its supported subcommands."
		return row
	}
	if command.CompatibilityPath != "" && command.CompatibilityPath != path {
		twin := classifyCommandCoverage(command.CompatibilityPath, command)
		twin.Command = path
		return twin
	}
	if operationID, ok := cliMachineOperations[path]; ok {
		if operation, exists := machine.OperationByID(operationID); exists {
			row.Classification = "semantic"
			row.Operation = machine.PublicOperationID(operation.ID)
			row.MCPTool = operation.MCPTool
			row.Reason = cliSemanticModes[path]
			row.JSONSurface = "CLI -o json / typed MCP result"
			switch path {
			case "baha app edit":
				row.JSONSurface = "Interactive CLI / typed two-phase MCP consent"
			case "baha app env":
				row.JSONSurface = "CLI --format json (masked) / typed MCP result"
			case "baha trust export":
				row.JSONSurface = "CLI --json (--output is CA destination) / typed MCP result"
			}
		}
		return row
	}
	if reason, ok := cliExcludedCommands[path]; ok {
		row.Classification = "excluded"
		row.Reason = reason
		return row
	}
	if reason, ok := cliPresentationCommands[path]; ok {
		row.Classification = "presentation"
		row.Reason = reason
		return row
	}
	return row
}

var cliMachineOperations = map[string]string{
	"baha platform local up": "control-plane.up", "baha platform local down": "control-plane.stop",
	"baha platform local status": "control-plane.status", "baha platform local doctor": "control-plane.doctor",
	"baha platform remote status": "control-plane.status", "baha platform remote doctor": "control-plane.doctor",
	"baha env destroy": "env.destroy",
	"baha app edit":    "app.edit", "baha app footprint show": "app.footprint.show",
	"baha update": "release.check",
	"baha up":     "control-plane.up", "baha down": "control-plane.stop", "baha destroy": "installation.destroy", "baha status": "control-plane.status", "baha doctor": "control-plane.doctor",
	"baha openbao status":    "openbao.status",
	"baha openbao bootstrap": "openbao.bootstrap",
	"baha openbao unseal":    "openbao.unseal",
	"baha openbao rotate":    "openbao.rotate",
	"baha dev domain":        "dev.domain",
	"baha dev credentials":   "dev.credentials",
	"baha app env":           "app.environment", "baha app creds": "app.connection",
	"baha connect": "connectivity.connect", "baha disconnect": "connectivity.disconnect", "baha connections": "connectivity.list",
	"baha whoami": "operator.identity", "baha provider init": "provider.init", "baha provider test": "provider.test", "baha app show": "app.show",
	"baha app create": "app.create", "baha app init": "app.adopt", "baha init": "app.adopt",
	"baha app runtime-identity rotate": "runtime-identity.rotate", "baha app runtime-identity revoke": "runtime-identity.revoke", "baha app tls update": "tls.update",
	"baha trust status": "trust.status", "baha trust export": "trust.export", "baha trust install": "trust.install", "baha trust uninstall": "trust.uninstall",
	"baha app down": "app.stop", "baha app stop": "app.stop", "baha app prune": "app.prune", "baha app preflight": "app.preflight",
	"baha app perses enable": "app.perses.enable", "baha app perses disable": "app.perses.disable", "baha app perses status": "app.perses.status", "baha app perses remove": "app.perses.remove",
	"baha app secret list": "secret.list", "baha app secret set": "secret.set", "baha app secret delete": "secret.delete", "baha app secret tls-set": "secret.tls-set",
	"baha node add": "node.add", "baha node connect": "node.connect", "baha node list": "node.list", "baha node status": "node.status", "baha node disconnect": "node.disconnect",
	"baha target create": "target.create", "baha target delete": "target.delete",
	"baha stack list": "stack.list", "baha stack show": "stack.show", "baha stack create": "stack.create",
	"baha target": "target", "baha target show": "target", "baha target list": "target.list",
	"baha target policy show": "target",
	"baha list":               "app.list", "baha app list": "app.list", "baha app inspect": "inspect", "baha app new": "app.new", "baha inspect": "inspect", "baha backup": "backup", "baha restore": "restore",
	"baha plan": "plan", "baha app plan": "plan", "baha app apply": "apply", "baha app up": "apply",
	"baha app status": "status", "baha app doctor": "doctor",
	"baha app versions": "app.versions",
	"baha app update":   "update", "baha app evidence": "evidence", "baha app backup": "backup", "baha app restore": "restore", "baha app destroy": "destroy",
	"baha app source init":    "workspace.init",
	"baha app source list":    "workspace.show",
	"baha app source map":     "workspace.map",
	"baha app source path":    "workspace.map",
	"baha app source resolve": "workspace.resolve",
	"baha app source status":  "workspace.status",
	"baha app source update":  "workspace.update",
	"baha app pull":           "app.pull",

	"baha provider list": "provider.list", "baha provider inspect": "provider.inspect", "baha provider verify": "provider.verify", "baha provider add": "provider.add", "baha provider remove": "provider.remove",
	"baha policy check": "policy.check", "baha policy explain": "policy.explain",
	"baha config organization show": "organization.inspect", "baha config organization check": "organization.check", "baha config organization set": "organization.set", "baha config organization update": "organization.update",
}

var cliPresentationCommands = map[string]string{
	"baha config prompt":               "Client-local shell prompt display preferences; explicit target arguments and target inspection provide semantic context.",
	"baha app source":                  "Guided source configuration. Machine clients use app.source.init and app.source.map.",
	"baha app source component":        "Manage portable component-to-source mappings.",
	"baha app source component add":    "Adds a component to the portable model. Machine clients configure it with app.source.init.",
	"baha app source component list":   "Lists the portable component identities. Machine clients inspect them with app.source.list.",
	"baha app source component remove": "Removes a component mapping. Machine clients configure the model with app.source.init.",
	"baha app source add":              "Adds a source to the portable model. Machine clients configure it with app.source.init.",
	"baha app source remove":           "Detaches source, mapping and component entries while preserving local files. Machine clients configure the model with app.source.init.",
	"baha app secure-profile export":   "Operator-local, password-locked file export of opt-in local credentials; no runtime mutation or machine tool. Ciphertext opens only with the export password.",
	"baha app export":                  "Operator-local, password-locked file export of explicitly selected local credentials; no runtime mutation or machine tool, and fails closed on an empty selection. Ciphertext opens only with the export password; managed-secret sources require the human-authorization reveal seam.",
	"baha target activate":             "Persists local user selection; machine clients supply explicit target arguments on each semantic operation.",
	"baha target policy set":           "Owner-local protected Target configuration edit with CAS; no remote operator policy mutation is exposed yet. Remote targets refuse this action; machine clients must not bypass the owning Core authority.",
	"baha use":                         "Persists local user selection; machine clients supply explicit target arguments on each semantic operation.",
	"baha target deactivate":           "Clears persisted local user selection; machine clients omit explicit target to resolve configured defaults.",
	"baha":                             "Root help and routing; use semantic operations for product actions.",
	"baha agent describe":              "Machine registry/discovery itself, rather than a product mutation.",
	"baha mcp serve":                   "Starts the local MCP transport; clients launch it before discovery.",
	"baha completion":                  "Shell completion emits client-local shell text; semantic discovery is agent describe.",
	"baha shell-init":                  "Shell-local helpers; explicit Target selection remains product functionality.",
	"baha context":                     "Command group for the per-terminal context surface; invoke its use/clear/show subcommands.",
	"baha context use":                 "Emits the shell snippet that sets BASEHARBOR_TARGET for the current shell process only; no on-disk state. The per-terminal value lives in the shell-process environment (carried via the completion hook); machine clients resolve the same precedence through explicit --target, the BASEHARBOR_TARGET env, or the configured default target.",
	"baha context clear":               "Workstation context reset. Clears the terminal override and explicitly clears the local saved Target selection with --persisted. Machine clients set the Target on each request.",
	"baha context show":                "Repository-bound presentation of the effective per-terminal selection and the winning precedence level (explicit flag, shell-env, or configured default); machine clients read the same decision through their own explicit-argument resolution.",
	"baha prompt":                      "Displays shell-local context; target inspection is the semantic equivalent.",
	"baha version":                     "Executable build identity is provided by agent describe and MCP initialization.",
	"baha open":                        "Host browser presentation over validated application/TLS state; typed clients inspect app status and TLS instead.",
	"baha new":                         "Human creation chooser delegating to existing app.new, stack.create, target.create, provider.init and workspace operations.",
	"baha onboard":                     "Guided workstation onboarding presentation; the underlying installation, target and enrollment operations retain their own authenticated semantic contracts.",
	"baha user":                        "Human directory and lifecycle commands for Core-managed people.",
	"baha user list":                   "Core-local human directory view; authentication state remains authoritative in the owned Keycloak realm.",
	"baha workstation":                 "Human inventory and lifecycle commands for Core-managed workstation certificates.",
	"baha workstation list":            "Core-local inventory of workstation certificate ownership, expiry and revocation state.",
	"baha tui":                         "Human interactive presentation; its product actions require individual semantic coverage.",
	"baha app version":                 "Repository-bound presentation of the app.versions read model for the current deployment; machine clients invoke app.versions with explicit identity.",
	"baha env":                         "Command group for inspecting and maintaining durable Target environment identities.",
	"baha env show":                    "Read the selected Target's durable environment identity.",
	"baha env new":                     "Create or open the environment identity through the CLI authorization boundary.",
	"baha env edit":                    "Rename the selected environment through the CLI authorization boundary.",
	"baha app setup env":               "Select the host CLI environment association or deployment-settings action for an application.",
	// The optional Perses lifecycle surface (0428-084/#1604) is guided human
	// presentation: enable and disable fold into the manifest services.observability
	// selection and the apply/preflight flow, status is a repository-bound read of
	// the same three-state contract, and remove is a manifest convergence plus an
	// ownership-safe plan (runtime retirement lands in the release window). None
	// exposes a separate typed MCP operation.
	"baha app perses":         "Command group for the optional Perses management surface; invoke its guided lifecycle subcommands.",
	"baha app perses enable":  "Guided human enablement of the optional Perses surface; it folds into the manifest services.observability selection and the apply/preflight flow, which carry their own typed coverage, so no separate MCP operation is exposed.",
	"baha app perses disable": "Guided human opt-out of the optional Perses surface; it folds into the manifest services.observability selection and the apply/preflight flow, which carry their own typed coverage, so no separate MCP operation is exposed.",
	"baha app perses status":  "Repository-bound presentation of the app.perses.status read model for the current deployment; machine clients inspect app status instead.",
	"baha app perses remove":  "Guided human retirement of the owned Perses surface; manifest convergence plus an ownership-safe removal plan whose runtime retirement lands in the release window; no separate MCP operation is exposed.",
}

// These modes are outside the semantic tool boundary by design. Business
// metadata and lifecycle remain available through the named typed alternatives.
var cliExcludedCommands = map[string]string{
	"baha platform remote connect":  "Redeems a private one-use workstation invitation through the operator onboarding boundary.",
	"baha platform remote offboard": "Human-confirmed scoped offboarding revokes exactly one imported Dev Remote profile's own device identity and removes only its owned local state; it is destructive, workstation-local and has no typed MCP operation, so it is excluded from the machine tool boundary by design.",
	"baha access user invite":       "Guided Core-host user and first-workstation invitation uses the protected operator onboarding boundary.",
	"baha access tenant init":       "First-owner initialization uses the protected OIDC and PKCE enrollment flow.",
	"baha dev hosts":                "Workstation-local hosts-file opt-in and ownership cleanup; cannot mutate the MCP server host on behalf of a remote client. Names come from authenticated baseharbor.platform.local.status metadata.",
	"baha dev cleanup":              "Workstation-local removal of owned hosts and CA trust, preserving other connections; explicit host operator approval required. No Core or application mutation.",
	"baha app exec":                 "Arbitrary process execution is intentionally excluded: #787 forbids generic exec passthrough; use typed lifecycle and observation tools. The CLI path is guided (component from the contract, --cmd one command, exit status preserved) but never becomes a machine tool.",
	"baha app shell":                "Interactive container terminal is host/TTY dependent and would grant arbitrary exec; use typed lifecycle operations and baseharbor.app.data.env for structured inspection.",
	"baha app sql":                  "Interactive database terminal and raw SQL passthrough are excluded; baseharbor.app.data.services supplies secret-safe connection metadata for an operator-owned client.",
	"baha app cache":                "Interactive database terminal and arbitrary command passthrough are excluded; baseharbor.app.data.services supplies secret-safe connection metadata for an operator-owned client.",
	"baha app logs":                 "Raw/follow runtime streams can include application secrets and require a streaming transport; status, doctor and evidence provide bounded secret-safe observation. The CLI read path is guided over the same read view (deployment log policy plus contract components); JSON output carries only bounded results, never a followed stream.",
	"baha logs":                     "Top-level shorthand for the excluded baha app logs: raw/follow runtime streams can include application secrets and require a streaming transport; status, doctor and evidence provide bounded secret-safe observation.",
	"baha app urls":                 "Lists only the verified URLs and bound-service GUI surfaces of the status read model; typed clients inspect app.status and TLS state instead. Opening a browser remains the excluded human operation 'baha app open'.",
	"baha login":                    "Authorization Code/PKCE browser handoff establishes the operator's local protected session before semantic requests; baseharbor.access.whoami verifies that boundary without returning tokens.",
	"baha logout":                   "Removes a client-local protected login session; performed by the authentication client, outside server product actions. baseharbor.access.whoami reports the resulting boundary.",
	"baha serve":                    "Starts a long-lived TLS API/broker transport using host-held credentials; transport supervision belongs to the host, typed lifecycle tools operate managed resources.",
	"baha update":                   "Self-replacement of the executing host binary and recovery copy belongs to the host operator; baseharbor.system.release.check provides bounded release inspection.",
	"baha access assign":            "Guided, human interactive profile assignment folds every decision into the single production policy authority (policy.Aggregate/policy.ResolveFinding); no typed MCP operation, so excluded from the machine tool boundary by design.",
	"baha access offboard":          "Guided, human interactive offboarding re-checks the current configuration at submit time and folds every decision into the single production policy authority; no typed MCP operation, so excluded from the machine tool boundary by design.",
	"baha user offboard":            "Human-confirmed operator directory action disables the owned Keycloak user and revokes its workstation leaves; no typed MCP operation, so excluded from the machine tool boundary by design.",
	"baha workstation new":          "Human invitation workflow for a new device; private one-use invitation transfer is an operator action and has no machine equivalent.",
	"baha workstation revoke":       "Human-confirmed device revocation; no typed MCP operation, so excluded from the machine tool boundary by design.",
}

var cliSemanticModes = map[string]string{
	"baha env destroy":        "Environment-scoped retirement uses an impact preview, explicit confirmation and separate permanent data consent.",
	"baha app perses enable":  "Sets services.perses in the repository manifest through the shared lifecycle seam; runtime converges through app.up.",
	"baha app perses disable": "Clears services.perses in the repository manifest through the shared lifecycle seam; the backend observability owner is preserved.",
	"baha app perses status":  "Reads the public three-state contract for the optional surface from manifest truth; never a health probe.",
	"baha app perses remove":  "Retires only BaseHarbor-owned Perses runtime resources and disables the surface; foreign backends are never removed.",
	"baha update":             "--check uses system.release.check. Installing replaces the execution-host binary and is explicitly excluded from MCP; use the host operator CLI with --yes.",
	"baha up":                 "Bootstraps or starts the local Core. Installing its CA in the host trust store requires explicit approval.",
	"baha down":               "Stops the local Core after the operator reviews the impact plan.",
	"baha destroy":            "Always targets complete installation destruction regardless of repository; Use baha app setup destroy for one application and baha platform local down to stop Core services. Authorizes every discovered deployment. All destruction retains ownership checks and explicit approval.",
	"baha status":             "Reports readiness and ownership for the Core selected by this command.",
	"baha doctor":             "Reports Core health. With --fix, reconverges the existing Core through platform.local.repair and rechecks readiness.",
	"baha app init":           "Adopts a new repository through app.setup.init. Existing application intent is reconciled through app.setup.configure.",
	"baha app env":            "MCP exposes masked values only. --reveal and loading the protected local dotenv file are execution-host credential access and are explicitly excluded modes.",
	"baha app creds":          "MCP exposes connection metadata without passwords or credential-bearing URIs; CLI credential reveal is operator-local and excluded from MCP.",
	"baha app prune":          "Registry-only removal of a dangling deployment record whose source repository is gone; never loads source or runtime, and refuses when source is present or multiple records match.",
	"baha dev credentials":    "Ensure/reset/configuration use the shared authority. MCP returns username and protected file reference; CLI password display is an excluded operator-local mode.",
	"baha app pull":           "Pulls the selected repository sources as a strict fast-forward to their upstream after inspecting working tree, branch, upstream and divergence; a dirty, ahead or diverged source blocks that source without touching others. With --up it converges the application through the shared app.up operation after every selected source is pulled. Fails closed non-interactively.",
}
