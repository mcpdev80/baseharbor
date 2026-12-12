package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

// appSetupEnvCommand returns the `baha app setup env` command that associates
// an application with a shared environment, creates the environment if needed,
// or detaches the app without deleting the environment.
//
// Per the owner working brief: "`app setup env` associates a shared environment,
// creates if needed, edits app-specific settings or detaches without deleting
// the environment."
func appSetupEnvCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "env",
		Summary: "Associate the application with a shared environment",
		Usage:   "baha app setup env [NAME] [-e ENV|--environment ENV] [--attach|--detach] [--no-input] [-o json|--output json|--json]",
		Long: "Associates the application with a shared environment. By default (--attach), " +
			"the environment is created if it does not exist, then the application is registered " +
			"as a member. Use --detach to remove the application's membership without deleting " +
			"the environment. The environment identity is shared across applications and nodes; " +
			"detaching an app does not affect other members. Protected: requires authentication " +
			"and authorization as configured.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			return runAppSetupEnv(ctx, store, args, out, errOut)
		},
	}
}

// runAppSetupEnv is the callable handler for `baha app setup env`.
func runAppSetupEnv(ctx context.Context, store application.Store, args []string, out, errOut io.Writer) error {
	filtered, format, err := parseReadOutputArgs(args, "app setup env")
	if err != nil {
		return err
	}
	// Parse --attach/--detach and environment.
	detach := false
	var envFlag string
	var appArgs []string
	for i := 0; i < len(filtered); i++ {
		arg := filtered[i]
		switch {
		case arg == "--detach":
			detach = true
		case arg == "--attach":
			detach = false
		case arg == "-e" || arg == "--environment":
			if i+1 >= len(filtered) {
				return usageError("--environment requires a value", "Pass -e ENV or --environment ENV.")
			}
			i++
			envFlag = strings.TrimSpace(filtered[i])
		case strings.HasPrefix(arg, "--environment="):
			envFlag = strings.TrimSpace(strings.TrimPrefix(arg, "--environment="))
		case strings.HasPrefix(arg, "-"):
			return unknownOptionUsage("baha app setup env", arg, "--attach", "--detach", "--environment", "--no-input", "--json", "--output")
		default:
			appArgs = append(appArgs, arg)
		}
	}
	// Resolve the application.
	resolved, err := resolveApplication(ctx, store, appArgs, "app setup env")
	if err != nil {
		return err
	}
	// Resolve the environment: flag takes precedence, then manifest, then error.
	envName := envFlag
	if envName == "" {
		envName = strings.TrimSpace(resolved.Manifest.Environment)
	}
	if envName == "" {
		return machine.NewError(machine.ErrorConflict,
			"no environment selected: pass -e ENV or ensure the application manifest declares an environment",
			"Run 'baha app setup env -e <ENV>' or set the environment in baseharbor.yaml.", false)
	}
	target := resolved.Target.Name
	appID := resolved.Manifest.ApplicationID
	if appID == "" {
		return machine.NewError(machine.ErrorConflict,
			"application has no stable ID; cannot associate with environment",
			"Ensure the application manifest includes an application_id, or run 'baha app init' to generate one.", false)
	}
	if detach {
		// Detach: remove the app's membership from the environment.
		if err := deployment.DeregistrationEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID); err != nil {
			return err
		}
		if format == outputJSON {
			return writeJSON(out, appSetupEnvResult{
				ContractVersion: machine.ContractVersion, Target: target,
				ApplicationID: appID, Environment: envName, Detached: true,
			})
		}
		fmt.Fprintf(out, "Application %q detached from environment %q on target %q.\n", appID, envName, target)
		return nil
	}
	// Attach: create environment if needed, then register the association.
	if _, err := deployment.CreateEnvironment(target, envName); err != nil {
		return err
	}
	binding, err := deployment.RegisterEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID)
	if err != nil {
		return err
	}
	if format == outputJSON {
		return writeJSON(out, appSetupEnvResult{
			ContractVersion: machine.ContractVersion, Target: target,
			ApplicationID: appID, Environment: envName, Attached: true,
			SubjectKind: string(binding.SubjectKind), SubjectID: binding.SubjectID,
		})
	}
	fmt.Fprintf(out, "Application %q associated with environment %q on target %q.\n", appID, envName, target)
	return nil
}

// appSetupEnvResult is the JSON payload for `baha app setup env`.
type appSetupEnvResult struct {
	ContractVersion string `json:"contract_version"`
	Target          string `json:"target"`
	ApplicationID   string `json:"application_id"`
	Environment     string `json:"environment"`
	Attached        bool   `json:"attached,omitempty"`
	Detached        bool   `json:"detached,omitempty"`
	SubjectKind     string `json:"subject_kind,omitempty"`
	SubjectID       string `json:"subject_id,omitempty"`
}

// appSetupCommand returns the `baha app setup` command group. This is the
// namespace for application setup operations per the CLI redesign command map.
// Currently it hosts `env` (associate app with shared environment). Future
// cards will add `new`, `init`, `edit`, `inspect`, `destroy` under this group.
func appSetupCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "setup",
		Summary: "Application setup operations",
		Usage:   "baha app setup <command> [options]",
		Long:    "Setup operations for application initialization, configuration and environment association.",
		Children: []*cli.Command{
			appSetupEnvCommand(store),
		},
	}
}
