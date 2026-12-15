package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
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
		Summary: "Manage the application in a shared environment",
		Usage:   "baha app setup env [NAME] [-e ENV|--environment ENV] [--attach|--edit|--detach] [--hostname NAME] [--tls MODE] [--cert-dir DIR] [--no-input] [-o json|--output json|--json]",
		Long: "Associates the application with a shared environment. Without an explicit action, " +
			"the interactive wizard asks whether to attach, edit, or detach. Noninteractive use defaults to --attach. With --attach, " +
			"the environment is created if it does not exist, then the application is registered " +
			"as a member. Use --edit to configure the selected environment deployment hostname or TLS. Use --detach to remove the application's membership without deleting " +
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
	// Parse one association action and at most one environment selector.
	var action, envFlag string
	var appArgs, editArgs []string
	seenSettings := make(map[string]bool)
	for i := 0; i < len(filtered); i++ {
		arg := filtered[i]
		option, _, inline := strings.Cut(arg, "=")
		switch {
		case arg == "--detach" || arg == "--attach" || arg == "--edit":
			if action != "" && action != arg {
				return usageError("environment actions cannot be combined", "Choose --attach, --edit, or --detach.")
			}
			action = arg
		case arg == "-e" || arg == "--environment" || strings.HasPrefix(arg, "--environment="):
			if envFlag != "" {
				return usageError("environment can only be selected once", "Pass a single -e ENV or --environment ENV.")
			}
			value := strings.TrimPrefix(arg, "--environment=")
			if arg == "-e" || arg == "--environment" {
				if i+1 >= len(filtered) || strings.HasPrefix(filtered[i+1], "-") {
					return usageError("--environment requires a value", "Pass -e ENV or --environment ENV.")
				}
				i++
				value = filtered[i]
			}
			envFlag = strings.TrimSpace(value)
			if envFlag == "" {
				return usageError("--environment requires a value", "Pass -e ENV or --environment ENV.")
			}
		case option == "--hostname" || option == "--tls" || option == "--cert-dir":
			if seenSettings[option] {
				return usageError(option+" can only be set once", "Pass a single value for each deployment setting.")
			}
			seenSettings[option] = true
			editArgs = append(editArgs, arg)
			if !inline {
				if i+1 == len(filtered) || strings.HasPrefix(filtered[i+1], "-") {
					return usageError(option+" requires a value", "Pass a value for the application deployment setting.")
				}
				i++
				editArgs = append(editArgs, filtered[i])
			}
		case strings.HasPrefix(arg, "-"):
			return unknownOptionUsage("baha app setup env", arg, "--attach", "--edit", "--detach", "--environment", "--hostname", "--tls", "--cert-dir", "--no-input", "--json", "--output")
		default:
			appArgs = append(appArgs, arg)
		}
	}
	if len(editArgs) > 0 && action != "--edit" {
		return usageError("deployment settings require --edit", "Pass --edit to change the selected application deployment.")
	}
	var wizardInput *bufio.Reader
	if action == "" && format != outputJSON && !noInput(ctx) && !assumeYes(ctx) {
		input := applicationInput(ctx, runtimeInput)
		if readerIsTerminal(input) {
			wizardInput = bufio.NewReader(input)
			action, err = promptAppEnvironmentAction(wizardInput, out)
			if err != nil {
				return err
			}
		}
	}
	// Attach and detach can address a different environment from the
	// application's registered deployment. Edit selects that deployment.
	deploymentEnvironment := applicationEnvironmentOverride
	if action == "--edit" && envFlag != "" {
		if deploymentEnvironment != "" && deploymentEnvironment != envFlag {
			return usageError("conflicting environment selections", "Specify the environment only once.")
		}
		deploymentEnvironment = envFlag
	}
	resolved, err := resolveApplicationEnvironment(operatorauth.WithSkipResolveOperatorBoundary(ctx), store, appArgs, "app setup env", deploymentEnvironment)
	if err != nil {
		return err
	}
	// An explicitly selected environment takes precedence over the application default.
	envName := envFlag
	if envName == "" {
		envName = strings.TrimSpace(resolved.Manifest.Environment)
	}
	if wizardInput != nil {
		envName, err = promptAppEnvironmentSelection(wizardInput, out, resolved, action, envFlag, envName)
		if err != nil {
			return err
		}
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
			"Ensure the application manifest includes an application_id, or run 'baha app setup init' to generate one.", false)
	}
	if action == "--edit" {
		return editAppEnvironment(ctx, store, resolved, envName, editArgs, wizardInput, format, out, errOut)
	}
	operation := "app.environment.attach"
	if action == "--detach" {
		operation = "app.environment.detach"
	}
	ctx = withEnvironmentRegistryAuthorization(ctx)
	if resolved.Manifest.Environment != envName {
		if err := authorizeEnvironmentRegistryChange(ctx, operation, target, resolved.Manifest.Environment, appID); err != nil {
			appendAppEnvironmentAudit(ctx, errOut, resolved, resolved.Manifest.Environment, envName, operation, "denial")
			return err
		}
	}
	if err := authorizeEnvironmentRegistryChange(ctx, operation, target, envName, appID); err != nil {
		appendAppEnvironmentAudit(ctx, errOut, resolved, envName, envName, operation, "denial")
		return err
	}
	if action == "--detach" {
		// Detach: remove the app's membership from the environment.
		err := deployment.DeregistrationEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID)
		recordAppEnvironmentAudit(ctx, errOut, resolved, envName, "app.environment.detach", err)
		if err != nil {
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
	// RegisterEnvironmentAssociation validates the subject before allocating
	// an identity, and creates the environment only when one is needed.
	binding, err := deployment.RegisterEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID)
	recordAppEnvironmentAudit(ctx, errOut, resolved, envName, "app.environment.attach", err)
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

func editAppEnvironment(ctx context.Context, store application.Store, selected resolvedApplication, envName string, settings []string, wizardInput *bufio.Reader, format cliOutputFormat, out, diagnostics io.Writer) error {
	opts, err := parseRepositoryInitOptions(settings)
	if err != nil {
		return err
	}
	ctx = withEnvironmentRegistryAuthorization(ctx)
	target, appID := selected.Target.Name, selected.Manifest.ApplicationID
	record, found, err := deployment.FindDeployment(target, appID, envName)
	if err != nil {
		return err
	}
	if !found {
		return machine.NewError(machine.ErrorNotFound, "The application has no registered deployment in the selected environment.",
			"Register the application deployment in that environment before editing its settings.", false)
	}
	boundCtx := withTargetOverride(ctx, target)
	resolved, err := resolveApplicationEnvironment(operatorauth.WithSkipResolveOperatorBoundary(boundCtx), store, nil, "app setup env", envName, record.Identity.DeploymentID)
	if err != nil {
		return err
	}
	if resolved.DeploymentRecord == nil || resolved.DeploymentIdentity != record.Identity ||
		resolved.Target.Name != target || resolved.Manifest.ApplicationID != appID || resolved.Manifest.Environment != envName {
		return machine.NewError(machine.ErrorOwnershipAmbiguous, "The selected deployment does not match the application and environment.",
			"Inspect the application deployments on the selected Target and retry.", false)
	}
	if !resolved.SourceAvailable {
		return machine.NewError(machine.ErrorSourceMissing, "The selected deployment's source is unavailable.",
			"Restore the registered repository source before editing its deployment settings.", false)
	}
	const operation = "app.configure"
	if err := authorizeEnvironmentRegistryChange(boundCtx, operation, target, envName, appID); err != nil {
		appendAppEnvironmentAudit(ctx, diagnostics, resolved, envName, envName, operation, "denial")
		return err
	}
	if len(settings) == 0 {
		if wizardInput == nil {
			input := applicationInput(ctx, runtimeInput)
			if format == outputJSON || noInput(ctx) || assumeYes(ctx) || !readerIsTerminal(input) {
				return usageError("provide a deployment setting to edit", "Pass --hostname, --tls, or --cert-dir with --edit.")
			}
			wizardInput = bufio.NewReader(input)
		}
		opts, err = promptAppEnvironmentSettings(wizardInput, out, resolved)
		if err != nil {
			return err
		}
	}
	if opts.Hostname == "" && opts.TLSMode == "" && opts.CertDir == "" {
		return usageError("provide a deployment setting to edit", "Pass --hostname, --tls, or --cert-dir with --edit.")
	}
	opts.Yes = true
	unlock, err := lockApplicationTargetLifecycle(resolved, false)
	if err != nil {
		recordAppEnvironmentAudit(ctx, diagnostics, resolved, envName, operation, err)
		return err
	}
	defer unlock()
	err = deployment.WithDeploymentRegistryWriteLock(target, func() error {
		env, err := deployment.ReadEnvironment(target, envName)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !slices.ContainsFunc(env.Associations, func(binding deployment.AssociationBinding) bool {
			return binding.SubjectKind == deployment.AssociationKindApp && binding.SubjectID == appID
		}) {
			return machine.NewError(machine.ErrorConflict, "The application is not associated with the selected environment.",
				"Attach the application to that environment before editing its settings.", false)
		}
		current, found, err := deployment.FindDeployment(target, appID, envName)
		if err != nil {
			return err
		}
		if !found || current.Identity != record.Identity || current.Source != record.Source {
			return machine.NewError(machine.ErrorConflict, "The selected deployment changed during configuration.",
				"Inspect the selected application deployment and retry.", false)
		}
		if opts.CertDir != "" {
			state, err := loadRepositoryInitStateFromStateRoot(resolved.stateRoot())
			if err != nil {
				return err
			}
			if firstNonEmpty(opts.TLSMode, state.TLSMode) != "existing" {
				return usageError("--cert-dir requires existing TLS", "Use --tls existing with a certificate directory.")
			}
		}
		if err := runAuthorizedRepositoryRuntimeInitResolved(boundCtx, resolved, resolved.repositoryRoot(), opts, io.Discard); err != nil {
			return err
		}
		state, err := loadRepositoryInitStateFromStateRoot(resolved.stateRoot())
		if err != nil {
			return err
		}
		if state.Hostname == "" || state.TLSMode == "" ||
			(opts.Hostname != "" && state.Hostname != opts.Hostname) ||
			(opts.TLSMode != "" && state.TLSMode != opts.TLSMode) {
			return machine.NewError(machine.ErrorVerificationFailed, "Could not verify the saved application deployment settings.",
				"Inspect the selected application deployment settings and retry.", false)
		}
		return nil
	})
	recordAppEnvironmentAudit(ctx, diagnostics, resolved, envName, operation, err)
	if err != nil {
		return err
	}
	if format == outputJSON {
		return writeJSON(out, appSetupEnvResult{
			ContractVersion: machine.ContractVersion, Target: target, ApplicationID: appID, Environment: envName, Edited: true,
		})
	}
	fmt.Fprintf(out, "Deployment settings saved for %q in environment %q on target %q.\n", resolved.Manifest.Name, envName, target)
	return nil
}

func promptAppEnvironmentSettings(reader *bufio.Reader, out io.Writer, resolved resolvedApplication) (repositoryInitOptions, error) {
	var opts repositoryInitOptions
	var err error
	opts.Hostname, err = promptLine(reader, out, "Public FQDN (Enter to keep current)", "")
	if err != nil {
		return opts, err
	}
	opts.TLSMode, err = promptLine(reader, out, "TLS mode (acme, existing, local, or Enter to keep current)", "")
	if err != nil {
		return opts, err
	}
	if opts.TLSMode == "existing" {
		opts.CertDir, err = promptDirectoryPath(reader, out, "Certificate directory")
		if err != nil {
			return opts, err
		}
	}
	confirmed, err := promptYesNo(reader, out, fmt.Sprintf("Save settings for application %q in environment %q on target %q?",
		resolved.Manifest.Name, resolved.Manifest.Environment, resolved.Target.Name), false)
	if err != nil {
		return opts, err
	}
	if !confirmed {
		return opts, usageError("application settings edit cancelled", "Run the wizard again or pass explicit settings with --edit.")
	}
	return opts, nil
}

func recordAppEnvironmentAudit(ctx context.Context, diagnostics io.Writer, resolved resolvedApplication, environment, operation string, err error) {
	outcome := "success"
	if err != nil {
		outcome = "failure"
	}
	appendAppEnvironmentAudit(ctx, diagnostics, resolved, environment, environment, operation, outcome)
}

func appendAppEnvironmentAudit(ctx context.Context, diagnostics io.Writer, resolved resolvedApplication, environment, destination, operation, outcome string) {
	event := evidence.NewAuditEvent(ctx, resolved.Target.Name, resolved.Manifest.Name, environment, operation, outcome)
	event.ApplicationID = resolved.Manifest.ApplicationID
	event.Resource = destination
	if operation == "app.configure" {
		event.DeploymentID = resolved.DeploymentIdentity.DeploymentID
	}
	appendEnvironmentWizardAudit(ctx, diagnostics, event)
}

func promptAppEnvironmentAction(reader *bufio.Reader, out io.Writer) (string, error) {
	action, err := promptLine(reader, out, "Environment action (attach, edit, or detach, Enter to cancel)", "")
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	switch strings.ToLower(action) {
	case "":
		return "", usageError("environment association cancelled", "Run the wizard again or pass --attach, --edit, or --detach explicitly.")
	case "attach", "edit", "detach":
		return "--" + strings.ToLower(action), nil
	default:
		return "", usageError("unknown environment association action", "Choose attach, edit, or detach.")
	}
}

func promptAppEnvironmentSelection(reader *bufio.Reader, out io.Writer, resolved resolvedApplication, action, explicitName, name string) (string, error) {
	if explicitName == "" {
		var err error
		name, err = promptLine(reader, out, "Environment name", name)
		if err != nil {
			return "", err
		}
	}
	if name == "" {
		return "", usageError("environment NAME is required", "Select an environment using -e ENV.")
	}
	if action == "--edit" {
		return name, nil
	}
	preposition := "to"
	if action == "--detach" {
		preposition = "from"
	}
	description := fmt.Sprintf("%s application %q %s environment %q on target %q?", strings.TrimPrefix(action, "--"), resolved.Manifest.Name, preposition, name, resolved.Target.Name)
	confirmed, err := promptYesNo(reader, out, description, false)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if !confirmed {
		return "", usageError("environment association cancelled", "Run the wizard again or pass --attach or --detach explicitly.")
	}
	return name, nil
}

// appSetupEnvResult is the JSON payload for `baha app setup env`.
type appSetupEnvResult struct {
	ContractVersion string `json:"contract_version"`
	Target          string `json:"target"`
	ApplicationID   string `json:"application_id"`
	Environment     string `json:"environment"`
	Attached        bool   `json:"attached,omitempty"`
	Edited          bool   `json:"edited,omitempty"`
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
