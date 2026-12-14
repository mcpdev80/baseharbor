package main

import (
	"context"
	"io"
	"slices"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/cli"
)

type unifiedCLIRoute struct {
	path   string
	legacy string
}

// Reuse existing command handlers and their operation scopes during the CLI
// transition. Extensions that change behavior need their own command handler.
var unifiedCLIRoutes = []unifiedCLIRoute{
	{path: "app setup new", legacy: "app new"},
	{path: "app setup init", legacy: "app init"},
	{path: "app setup edit", legacy: "app edit"},
	{path: "app setup inspect", legacy: "app inspect"},
	{path: "app setup destroy", legacy: "app destroy"},
	{path: "app setup prune", legacy: "app prune"},
	{path: "app data env", legacy: "app env"},
	{path: "app data services", legacy: "app creds"},
	{path: "app data secrets", legacy: "app secret"},
	{path: "app data secrets identity", legacy: "app runtime-identity"},
	{path: "app data tls", legacy: "app tls"},
	{path: "app data sql", legacy: "app sql"},
	{path: "app data cache", legacy: "app cache"},
	{path: "app data backup", legacy: "app backup"},
	{path: "app data restore", legacy: "app restore"},
	{path: "app data export", legacy: "app export"},
	{path: "app source list", legacy: "app workspace show"},
	{path: "app source add", legacy: "app workspace source add"},
	{path: "app source remove", legacy: "app workspace source remove"},
	{path: "app source path", legacy: "app workspace path"},
	{path: "app source component", legacy: "app workspace component"},
	{path: "app policy", legacy: "policy"},
	{path: "target new", legacy: "target create"},
	{path: "target remove", legacy: "target delete"},
	{path: "target policy edit", legacy: "target policy set"},
	{path: "platform local serve", legacy: "serve"},
	{path: "platform node", legacy: "node"},
	{path: "platform organization", legacy: "config organization"},
	{path: "platform secrets", legacy: "openbao"},
	{path: "platform destroy", legacy: "destroy"},
	{path: "platform provider add", legacy: "provider add"},
	{path: "platform provider list", legacy: "provider list"},
	{path: "platform provider show", legacy: "provider inspect"},
	{path: "platform provider verify", legacy: "provider verify"},
	{path: "platform provider remove", legacy: "provider remove"},
	{path: "platform provider author init", legacy: "provider init"},
	{path: "platform provider author test", legacy: "provider test"},
	{path: "platform stack list", legacy: "stack list"},
	{path: "platform stack show", legacy: "stack show"},
	{path: "platform stack new", legacy: "stack create"},
	{path: "access workstation", legacy: "workstation"},
	{path: "access user", legacy: "user"},
	{path: "access grant assign", legacy: "access assign"},
	{path: "access grant remove", legacy: "access offboard"},
	{path: "access login", legacy: "login"},
	{path: "access logout", legacy: "logout"},
	{path: "access whoami", legacy: "whoami"},
	{path: "system domain", legacy: "dev domain"},
	{path: "system credentials", legacy: "dev credentials"},
	{path: "system hosts", legacy: "dev hosts"},
	{path: "system cleanup", legacy: "dev cleanup"},
	{path: "system trust", legacy: "trust"},
	{path: "system agent", legacy: "agent"},
	{path: "system mcp", legacy: "mcp"},
	{path: "system version", legacy: "version"},
	{path: "system tui", legacy: "tui"},
	{path: "system update", legacy: "update"},
	{path: "system shell init", legacy: "shell-init"},
	{path: "system shell completion", legacy: "completion"},
	{path: "system shell prompt", legacy: "config prompt"},
}

func registerUnifiedCLI(root *cli.Command) {
	for _, group := range []struct{ path, summary string }{
		{"app data", "Inspect and manage application data and service access"},
		{"app source", "Manage application sources and repository mappings"},
		{"platform", "Manage BaseHarbor installations, Targets and providers"},
		{"platform local", "Manage the local BaseHarbor Core"},
		{"platform remote", "Connect to an existing BaseHarbor Core"},
		{"platform provider", "Manage provider registrations"},
		{"platform provider author", "Build and test provider integrations"},
		{"platform stack", "Manage development stacks"},
		{"access grant", "Manage access profile assignments"},
		{"access tenant", "Initialize tenant access on a Core"},
		{"system", "Manage the local client and shell integration"},
		{"system shell", "Configure shell integration"},
	} {
		parts := strings.Fields(group.path)
		parent := registeredCLICommand(root, parts[:len(parts)-1])
		if parent != nil {
			parent.Children = append(parent.Children, &cli.Command{
				Name: parts[len(parts)-1], Summary: group.summary, Usage: "baha " + group.path + " <command> [options]",
			})
		}
	}
	for _, route := range unifiedCLIRoutes {
		parts := strings.Fields(route.path)
		parent := registeredCLICommand(root, parts[:len(parts)-1])
		legacy := registeredCLICommand(root, strings.Fields(route.legacy))
		if parent == nil || legacy == nil {
			continue
		}
		command := cloneCLIHelpPath(legacy, "baha "+route.legacy, "baha "+route.path, "baha "+route.legacy)
		command.Name = parts[len(parts)-1]
		parent.Children = append(parent.Children, command)
	}
	assign := registeredCLICommand(root, []string{"access", "assign"})
	assign.Aliases = append(assign.Aliases, "--assign")
	offboard := registeredCLICommand(root, []string{"access", "offboard"})
	offboard.Aliases = append(offboard.Aliases, "--offboard")
	registerCanonicalPlatformAndEnrollment(root)
}

func registerCanonicalPlatformAndEnrollment(root *cli.Command) {
	local := registeredCLICommand(root, []string{"platform", "local"})
	local.Children = append(local.Children,
		&cli.Command{
			Name: "up", Summary: "Start the local management Core",
			Usage: "baha platform local up [--yes] [--ha] [--trust-host-ca] [--postgres-port PORT] [--openbao-port PORT] [--recovery-file PATH]",
			Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
				return runtimeUpCommandWithInputResolver(ctx, append([]string{"--control-plane-only"}, args...), out, errOut)
			},
		},
		&cli.Command{
			Name: "down", Summary: "Stop the local Core after reviewing the current impact plan",
			Usage: "baha platform local down [-o json|--output json]",
			Run:   localPlatformOperation(controlPlaneDownCLI),
		},
		&cli.Command{
			Name: "status", Summary: "Show the local management Core state",
			Usage: "baha platform local status [-o json|--output json]",
			Run: localPlatformOperation(func(ctx context.Context, args []string, out, errOut io.Writer) error {
				return controlPlaneStatusCLI(ctx, args, out)
			}),
		},
		&cli.Command{
			Name: "doctor", Summary: "Diagnose the local management Core",
			Usage: "baha platform local doctor [--fix --yes] [-o json|--output json]",
			Run:   localPlatformOperation(doctorCommand),
		},
	)
	remote := registeredCLICommand(root, []string{"platform", "remote"})
	remote.Children = append(remote.Children, &cli.Command{
		Name: "connect", Summary: "Redeem a private workstation invitation for a remote Core",
		Usage: "baha platform remote connect PRIVATE_FILE [--target-name NAME] [--trust-host-ca|--skip-host-trust] [--configure-hosts|--skip-hosts]",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			return runOnboardImport(ctx, args, out)
		},
	})
	user := registeredCLICommand(root, []string{"access", "user"})
	user.Children = append(user.Children, &cli.Command{
		Name: "invite", Summary: "Invite a person and their first workstation on the owning Core",
		Usage: "baha access user invite [--name PERSON] [--login LOGIN] [--email EMAIL] [--station DEVICE] [--certificate-ttl 5y] [--output PRIVATE_FILE]",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			return runOnboardInvite(ctx, args, out)
		},
	})
	tenant := registeredCLICommand(root, []string{"access", "tenant"})
	tenant.Children = append(tenant.Children, &cli.Command{
		Name: "init", Summary: "Initialize tenant access on the owning Core",
		Usage: "baha access tenant init [-e ENV] [--tenant-slug SLUG --tenant-name NAME]",
		Run:   runOnboardInitialTenant,
	})
}

func localPlatformOperation(run cli.RunFunc) cli.RunFunc {
	return func(ctx context.Context, args []string, out, errOut io.Writer) error {
		target, err := effectiveTarget(ctx)
		if err != nil {
			return err
		}
		if target.AccessProvider != "" && target.AccessProvider != "local" {
			return usageError("platform local requires a local Target", "Select the Target on the owning Core host.")
		}
		return run(withTargetOverride(ctx, target.Name), args, out, errOut)
	}
}

func registeredCLICommand(root *cli.Command, path []string) *cli.Command {
	command := root
	for _, name := range path {
		index := slices.IndexFunc(command.Children, func(child *cli.Command) bool { return child.Name == name })
		if index < 0 {
			return nil
		}
		command = command.Children[index]
	}
	return command
}

func cloneCLIHelpPath(command *cli.Command, oldPath, newPath, compatibilityPath string) *cli.Command {
	clone := *command
	clone.CompatibilityPath = compatibilityPath
	clone.Usage = strings.ReplaceAll(command.Usage, oldPath, newPath)
	clone.Long = strings.ReplaceAll(command.Long, oldPath, newPath)
	clone.Examples = slices.Clone(command.Examples)
	for i, example := range command.Examples {
		clone.Examples[i] = strings.ReplaceAll(example, oldPath, newPath)
	}
	clone.Children = nil
	for _, child := range command.Children {
		clone.Children = append(clone.Children, cloneCLIHelpPath(child, oldPath, newPath, compatibilityPath+" "+child.Name))
	}
	return &clone
}

// legacyCLIArguments supplies the equivalent invocation to operation and
// consent classifiers. Command dispatch still uses the user's actual path.
func legacyCLIArguments(root *cli.Command, args []string) []string {
	command := root
	consumed := 0
	for _, arg := range args {
		index := slices.IndexFunc(command.Children, func(child *cli.Command) bool {
			return child.Name == arg || slices.Contains(child.Aliases, arg)
		})
		if index < 0 {
			break
		}
		command = command.Children[index]
		consumed++
	}
	if command.CompatibilityPath == "" {
		return args
	}
	legacy := strings.TrimPrefix(command.CompatibilityPath, "baha ")
	return append(strings.Fields(legacy), args[consumed:]...)
}
