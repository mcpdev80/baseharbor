package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
)

func rootCommand() *cli.Command {
	store := application.DefaultStore()
	appCmd := configuredApplicationCommand(store)

	root := &cli.Command{
		Name:    "baha",
		Summary: "BaseHarbor command-line interface",
		Usage:   "baha <command> [options]",
		Long:    "Manage BaseHarbor and isolated application backend runtimes from one binary. Commands are fail-closed: validation and preflight happen before mutation.",
	}

	root.Children = []*cli.Command{
		humanOpenCommand(store),
		{
			Name:    "destroy",
			Summary: "Remove the complete BaseHarbor installation with explicit consequence consent",
			Usage:   "baha platform destroy [--yes]",
			Long:    "Removes registered applications, owned providers and runtime resources, Core services, and BaseHarbor configuration/state across all configured Targets. Application source repositories and external infrastructure are preserved. Use 'baha app setup destroy NAME' to remove one application while keeping the installation. The command shows the concrete impact plan and requires its acknowledgements plus separate data-deletion consent; --yes skips none of them. Targets that cannot be inventoried are left untouched and retain ownership state for retry.",
			Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
				return runtimeDestroyCommand(ctx, args, out, errOut)
			},
		},
		providerCommand(),
		stackCommand(),
		targetCommand(),
		envWizardCommand(),
		nodeCommand(),
		workstationCommand(),
		userCommand(),
		devCommand(),
		configCommand(),
		contextCommand(),
		shellInitCommand(),
		promptCommand(),
		policyCommand(store),
		accessWizardCommand(),
		agentCommand(),
		mcpCommand(store),
		serveCommand(store),
		appCmd,
		connectCommand(),
		disconnectCommand(),
		connectionsCommand(),
		openBaoCommand(),
		trustCommand(),
		operatorLoginCommand(),
		operatorLogoutCommand(),
		operatorWhoAmICommand(),
		updateCommand(),
		versionCommand(),
	}
	root.Children = append(root.Children, tuiCommand(store), completionCommand(root, store), internalCompletionCommand(root, store))
	registerUnifiedCLI(root)
	root.HelpGroups = []cli.HelpGroup{{
		Title:    "Command groups",
		Commands: []string{"app", "env", "target", "context", "platform", "access", "system"},
	}}
	return root
}

func versionCommand() *cli.Command {
	return &cli.Command{
		Name:    "version",
		Aliases: nil,
		Summary: "Print build version",
		Usage:   "baha system version [-o json|--output json|--json]",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "version")
			if err != nil {
				return err
			}
			if len(filtered) != 0 {
				return usageError("baha system version does not accept positional arguments", "Use --json or -o json for structured output.")
			}
			if format == outputJSON {
				return writeJSON(out, map[string]string{
					"version": version,
					"commit":  commit,
					"built":   date,
				})
			}
			fmt.Fprintf(out, "baha %s (commit %s, built %s)\n", version, commit, date)
			return nil
		},
	}
}

func configuredApplicationCommand(store application.Store) *cli.Command {
	appCmd := appCommand(store)
	for i, child := range appCmd.Children {
		switch child.Name {
		case "init":
			initCmd := appInitWithInputResolverCommand(store)
			initCmd.Usage = "baha app setup init --agents [--json] | baha app setup init [--quick] [--json] | baha app setup init [--input NAME=VALUE]... [--hostname HOST] [--tls acme|existing|local] [--cert-dir DIR] [--yes] | baha app setup init [NAME] [-e ENV|--environment ENV] [--sql|--sql-instance NAME] [--cache|--cache-instance NAME] [--key-value|--key-value-instance NAME] [--document-db|--document-db-instance NAME] [--messaging-queue|--messaging-queue-instance NAME] [--messaging-pubsub|--messaging-pubsub-instance NAME] [--messaging-stream|--messaging-stream-instance NAME] [--s3|--s3-bucket NAME] [--secrets|--require-secret NAME] [--workload-component NAME]... [--workload-source KIND:PATH]"
			initCmd.Long += " Without baseharbor.yaml, the existing manifest flags remain available for deterministic repository-contract creation."
			appCmd.Children[i] = initCmd
		case "show":
			appCmd.Children[i] = appShowCommandWithRecoveryMetadata(store)
		}
	}
	appCmd.Children = append(appCmd.Children,
		appSetupCommand(store),
		appEditRegisteredCommand(store),
		appFootprintRegisteredCommand(store),
		appInspectCommand(),
		appGuidedBackupCommand(store),
		appGuidedRestoreCommandWithRecoveryMetadata(store),
		appEnvCommand(store),
		appPSQLCommand(store),
		appRedisCommand(store),
		appCredsCommand(store),
		secureProfileExportCommand(store),
		appExportCommand(store),
		appLogsCommand(store),
		appShellCommand(store),
		appExecCommand(store),
		appUpdateCommand(store),
		appPullCommand(store),
		appTLSCommand(store),
		persesLifecycleCommand(store),
		appStatusCommandWithTLS(store),
		appDoctorRepairCommandWithTLS(store),
		appDownCommand(store),
		appApplyCommand(store),
		appDestroyCommand(store),
		appSecretCommand(store),
		appRuntimeIdentityCommand(store),
		appEvidenceCommand(store),
		appVersionCommand(store),
		appVersionsCommand(),
		appPruneCommand(store),
	)
	// Card 0428-063 appends the guided urls surface here instead of editing
	// the reserved child list above: the integration owner owns that block,
	// an append after it is conflict-free for stacked candidates.
	appCmd.Children = append(appCmd.Children, appURLsCommand(store))
	applyRemainingApplicationRuntimeProviderGuards(store, appCmd)

	return appCmd
}

func usageError(message, hint string) error {
	return &cli.UsageError{Message: message, Hint: hint}
}

type noArgsHandler func(io.Writer) error

func noArgs(name string, fn noArgsHandler) cli.RunFunc {
	return func(ctx context.Context, args []string, out, errOut io.Writer) error {
		if len(args) != 0 {
			return usageError(name+" does not accept arguments", "Run '"+name+" --help' for usage.")
		}
		return fn(out)
	}
}

type noArgsCtxHandler func(context.Context, io.Writer) error

func noArgsCtx(name string, fn noArgsCtxHandler) cli.RunFunc {
	return func(ctx context.Context, args []string, out, errOut io.Writer) error {
		if len(args) != 0 {
			return usageError(name+" does not accept arguments", "Run '"+name+" --help' for usage.")
		}
		return fn(ctx, out)
	}
}

func inApplicationRepository() bool {
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	found, err := application.HasRepositoryApplication(cwd)
	return err == nil && found
}

// containsExactArgument avoids guessing intent from substrings of option values.
func containsExactArgument(args []string, expected string) bool {
	for _, arg := range args {
		if arg == expected {
			return true
		}
	}
	return false
}
