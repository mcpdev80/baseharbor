package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/environment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

// envWizardCommand returns the `baha env` command group with the guided
// wizard subcommands: new, edit, delete (alias for destroy), plus the
// pre-existing show and destroy.
//
// Registration in commands.go stays with the integration owner. This file
// owns only the wizard implementations and their dedicated helpers.
func envWizardCommand() *cli.Command {
	return &cli.Command{
		Name:    "env",
		Summary: "Inspect and manage deployment-target environments",
		Usage:   "baha env [show|new|edit|delete|destroy <NAME>] [-t TARGET] [--no-input] [-o json|--output json|--json]",
		Long: "Manage the durable identity of deployment-target environments. " +
			"An environment is a shared, per-Target scope with a stable system-generated ID; " +
			"the name is a mutable selector. Protected operations (edit, delete) require " +
			"authentication and authorization as configured. Delete previews environment-scoped " +
			"deployments and consequences with a Keep-data default and explicit delete-data consent. " +
			"Environment and application association changes are audited by default. To disable their audit events for a Target, " +
			"set environment-audit: false under that Target in config.yaml. Authentication, authorization, and consent checks still apply.",
		Run: inspectEnvCommand,
		Children: []*cli.Command{
			{
				Name:    "show",
				Summary: "Show the durable identity of the selected environment",
				Usage:   "baha env show [-t TARGET] [-o json|--output json|--json]",
				Long:    "Resolves the effective Target and the selected environment (from BASEHARBOR_ENVIRONMENT) and reports its durable identity record. Read-only; never allocates or mutates.",
				Run:     envWizardShow,
			},
			{
				Name:    "new",
				Summary: "Create a new environment identity (or open the existing one)",
				Usage:   "baha env new [NAME] [-t TARGET] [--no-input] [-o json|--output json|--json]",
				Long: "Creates a durable environment identity if the (Target, environment) pair " +
					"does not exist yet, or reuses the existing identity on brownfield. The ID is a " +
					"system-generated stable UUIDv4; the name is validated as a slug. Interactive use " +
					"prompts for the name; --no-input requires NAME. No account is required when local " +
					"access allows.",
				Run: envWizardNew,
			},
			{
				Name:    "edit",
				Summary: "Rename an environment while preserving its stable identity",
				Usage:   "baha env edit [NAME] [--new-name NEW] [-t TARGET] [--no-input] [-o json|--output json|--json]",
				Long: "Renames the selected environment. The environment ID is preserved byte-identical; " +
					"only the mutable name changes. Protected: requires authentication and authorization " +
					"as configured. Interactive use prompts for the new name and confirms; --no-input " +
					"requires --new-name.",
				Run: envWizardEdit,
			},
			{
				Name:    "delete",
				Summary: "Delete an environment with impact preview and Keep-data default",
				Usage:   "baha env delete [NAME] [--keep-data|--delete-data [--confirm-delete-data]] [-t TARGET] [--no-input] [-o json|--output json|--json]",
				Long: "Deletes the selected environment. This is an alias for `baha env destroy`. " +
					"Previews environment-scoped deployments and consequences; chooses Keep data (default) " +
					"or Delete data with explicit final consent. Protected: requires authentication and " +
					"authorization as configured. Shared app identities, other-environment deployments " +
					"and nodes persist. Unknown ownership or impact fails closed.",
				Run:     envDestroyCommandRun,
				Aliases: []string{"destroy"},
			},
		},
	}
}

// envWizardShow is the `baha env show` handler. It is the read-only identity
// report; it never allocates.
func envWizardShow(ctx context.Context, args []string, out, errOut io.Writer) error {
	filtered, _, err := parseReadOutputArgs(args, "env show")
	if err != nil {
		return err
	}
	target, envName, _, err := parseEnvWizardSelection(ctx, filtered, "env show")
	if err != nil {
		return err
	}
	if envName == "" {
		return machine.NewError(machine.ErrorConflict, "no environment selected: pass NAME or set BASEHARBOR_ENVIRONMENT",
			"Run 'baha env show <NAME>' or set BASEHARBOR_ENVIRONMENT.", false)
	}
	record, err := deployment.ReadEnvironment(target.Name, envName)
	if errors.Is(err, os.ErrNotExist) {
		return machine.NewError(machine.ErrorNotFound, "Environment identity not found.",
			"Select an existing environment or use 'baha env new' to create it.", false)
	}
	if err != nil {
		return err
	}
	return writeJSON(out, envShowResult{
		ContractVersion: machine.ContractVersion, Target: target.Name, EnvironmentID: record.Identity, EnvironmentName: record.Name,
	})
}

// envWizardNew is the `baha env new` handler.
func envWizardNew(ctx context.Context, args []string, out, errOut io.Writer) error {
	filtered, format, err := parseReadOutputArgs(args, "env new")
	if err != nil {
		return err
	}
	target, envName, _, err := parseEnvWizardSelection(ctx, filtered, "env new")
	if err != nil {
		return err
	}
	// Interactive: prompt for the name if not provided.
	if envName == "" && format != outputJSON && !noInput(ctx) && readerIsTerminal(applicationInput(ctx, runtimeInput)) {
		envName, err = promptEnvName(bufio.NewReader(applicationInput(ctx, runtimeInput)), out)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return usageError("environment creation cancelled", "Provide a NAME or run with --no-input NAME.")
			}
			return err
		}
	}
	if envName == "" {
		return usageError("environment NAME is required", "Pass NAME to 'baha env new <NAME>' or set BASEHARBOR_ENVIRONMENT.")
	}
	ctx = withEnvironmentRegistryAuthorization(ctx)
	if err := authorizeEnvironmentRegistryChange(ctx, "env.new", target.Name, envName, ""); err != nil {
		recordEnvironmentRegistryAudit(ctx, errOut, target.Name, "env.new", envName, envName, "denial", "environment creation authorization failed")
		return err
	}
	// Create (idempotent: reuses existing identity on brownfield).
	record, err := deployment.CreateEnvironment(target.Name, envName)
	if err != nil {
		recordEnvironmentRegistryAudit(ctx, errOut, target.Name, "env.new", envName, envName, "failure", "environment creation failed")
		return err
	}
	recordEnvironmentRegistryAudit(ctx, errOut, target.Name, "env.new", record.Name, record.Identity, "success", "environment created or opened")
	if format == outputJSON {
		return writeJSON(out, envWizardResult{
			ContractVersion: machine.ContractVersion, Target: target.Name,
			EnvironmentID: record.Identity, EnvironmentName: record.Name, Created: true,
		})
	}
	fmt.Fprintf(out, "Environment %q (id %s) is ready on target %q.\n", record.Name, record.Identity, target.Name)
	return nil
}

// envWizardEdit is the `baha env edit` handler.
func envWizardEdit(ctx context.Context, args []string, out, errOut io.Writer) error {
	filtered, format, err := parseReadOutputArgs(args, "env edit")
	if err != nil {
		return err
	}
	target, envName, newName, err := parseEnvWizardSelection(ctx, filtered, "env edit")
	if err != nil {
		return err
	}
	if envName == "" {
		return machine.NewError(machine.ErrorConflict, "no environment selected: pass NAME or set BASEHARBOR_ENVIRONMENT",
			"Run 'baha env edit <NAME>' or set BASEHARBOR_ENVIRONMENT.", false)
	}
	// Interactive: prompt for the new name if not provided.
	if newName == "" && format != outputJSON && !noInput(ctx) && readerIsTerminal(applicationInput(ctx, runtimeInput)) {
		newName, err = promptEnvRename(bufio.NewReader(applicationInput(ctx, runtimeInput)), out, envName)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return usageError("environment edit cancelled", "Provide --new-name or run with --no-input --new-name NEW.")
			}
			return err
		}
	}
	if newName == "" {
		return usageError("new environment name is required", "Pass --new-name NEW to 'baha env edit <NAME>'.")
	}
	if err := environment.ValidateName(newName); err != nil {
		return err
	}
	record, sourceErr := deployment.ReadEnvironment(target.Name, envName)
	_, expectedConfig, err := deployment.LoadConfigForMutation()
	if err != nil {
		return err
	}
	ctx = withEnvironmentRegistryAuthorization(ctx)
	const operation = "env.edit"
	if err := authorizeEnvironmentRegistryChangeWithResource(ctx, operation, target.Name, envName, "", newName); err != nil {
		recordEnvironmentRegistryAudit(ctx, errOut, target.Name, operation, envName, envName, "denial", "source environment authorization failed")
		return err
	}
	sourceAudit := ctx
	if decision, ok := operatorauth.AuthorizationDecisionFromContext(ctx); ok {
		sourceAudit = operatorauth.WithAuthorizationDecision(ctx, decision)
	}
	if sourceErr != nil {
		recordEnvironmentRegistryAudit(sourceAudit, errOut, target.Name, operation, envName, envName, "failure", "source environment lookup failed")
		return sourceErr
	}
	if newName != envName {
		if err := authorizeEnvironmentRegistryChangeWithResource(ctx, operation, target.Name, newName, "", envName); err != nil {
			recordEnvironmentRegistryAudit(ctx, errOut, target.Name, operation, newName, record.Identity, "denial", "destination environment authorization failed")
			return err
		}
		record, err = deployment.EditEnvironmentWithOperatorAuth(record, newName, expectedConfig)
		if err != nil {
			recordEnvironmentRegistryAudit(sourceAudit, errOut, target.Name, operation, envName, envName, "failure", "environment rename failed")
			return err
		}
	}
	recordEnvironmentRegistryAudit(sourceAudit, errOut, target.Name, operation, envName, record.Identity, "success", "environment name: "+record.Name)
	if format == outputJSON {
		return writeJSON(out, envWizardResult{
			ContractVersion: machine.ContractVersion, Target: target.Name,
			EnvironmentID: record.Identity, EnvironmentName: record.Name, Renamed: true,
		})
	}
	fmt.Fprintf(out, "Environment renamed to %q (id %s preserved) on target %q.\n", record.Name, record.Identity, target.Name)
	return nil
}

func parseEnvWizardSelection(ctx context.Context, args []string, command string) (deployment.ResolvedTarget, string, string, error) {
	var targetFlag, envName, newName string
	globalTarget := targetOverrideFromContext(ctx)
	options := []string{"--target", "--no-input", "--json", "--output"}
	if command == "env edit" {
		options = append(options, "--new-name")
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		option, value, inline := strings.Cut(arg, "=")
		switch {
		case arg == "-t" || option == "--target" || (command == "env edit" && option == "--new-name"):
			if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				value = args[i]
			}
			value = strings.TrimSpace(value)
			if value == "" {
				return deployment.ResolvedTarget{}, "", "", usageError(option+" requires a value", "Provide a non-empty name.")
			}
			if option == "--new-name" {
				if newName != "" {
					return deployment.ResolvedTarget{}, "", "", usageError("new environment name can only be selected once", "Pass one --new-name NAME.")
				}
				newName = value
				continue
			}
			if targetFlag != "" || (globalTarget != "" && globalTarget != value) {
				return deployment.ResolvedTarget{}, "", "", usageError("target can only be selected once", "Pass one -t TARGET or --target TARGET.")
			}
			targetFlag = value
		case strings.HasPrefix(arg, "-"):
			return deployment.ResolvedTarget{}, "", "", unknownOptionUsage("baha "+command, arg, options...)
		default:
			if envName != "" {
				return deployment.ResolvedTarget{}, "", "", usageError("baha "+command+" accepts at most one NAME", "Pass a single environment name.")
			}
			if strings.TrimSpace(arg) == "" {
				return deployment.ResolvedTarget{}, "", "", usageError("environment NAME cannot be blank", "Pass an environment name or omit NAME.")
			}
			envName = strings.TrimSpace(arg)
		}
	}
	if targetFlag != "" {
		ctx = withTargetOverride(ctx, targetFlag)
	}
	target, err := effectiveTarget(ctx)
	if err != nil {
		return deployment.ResolvedTarget{}, "", "", err
	}
	// Resolve environment.
	if envName == "" {
		envName = strings.TrimSpace(os.Getenv("BASEHARBOR_ENVIRONMENT"))
	}
	return target, envName, newName, nil
}

// promptEnvName prompts for a new environment name interactively.
func promptEnvName(reader *bufio.Reader, out io.Writer) (string, error) {
	fmt.Fprintln(out, "Create a new environment")
	fmt.Fprintln(out)
	name, err := promptLine(reader, out, "Environment name", "")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(name), nil
}

// promptEnvRename collects the new name and explicitly confirms the change.
func promptEnvRename(reader *bufio.Reader, out io.Writer, currentName string) (string, error) {
	fmt.Fprintf(out, "Edit environment %q\n", currentName)
	fmt.Fprintln(out)
	newName, err := promptLine(reader, out, "New name (leave empty to keep current)", "")
	if err != nil {
		return "", err
	}
	newName = strings.TrimSpace(newName)
	if newName == "" || newName == currentName {
		return "", io.EOF
	}
	confirmed, err := promptYesNo(reader, out, fmt.Sprintf("Rename environment %q to %q?", currentName, newName), false)
	if err != nil {
		return "", err
	}
	if !confirmed {
		return "", io.EOF
	}
	return newName, nil
}

func recordEnvironmentRegistryAudit(ctx context.Context, diagnostics io.Writer, target, operation, envName, resource, outcome, detail string) {
	event := evidence.NewAuditEvent(ctx, target, envName, envName, operation, outcome)
	event.Resource = resource
	event.Detail = detail
	appendEnvironmentWizardAudit(ctx, diagnostics, event)
}

func appendEnvironmentWizardAudit(ctx context.Context, diagnostics io.Writer, event evidence.AuditEvent) {
	if principal, ok := operatorauth.PrincipalFromContext(ctx); ok && principal.IssuerVerified {
		event.Actor.Identity = principal.Subject
		event.Actor.Issuer = principal.Issuer
		event.Actor.Subject = principal.Subject
		event.Actor.Assurance = principal.Assurance
		event.Actor.Methods = append([]string(nil), principal.Methods...)
	} else if event.Actor.Interface == "cli" && event.Actor.Identity == "local-operator" {
		// The generic CLI label supplies an interface without verifying a person.
		event.Actor.Identity = ""
	}
	if event.Outcome == "denial" {
		event.AuthorizationResult = "deny"
	}
	if decision, ok := operatorauth.AuthorizationDecisionFromContext(ctx); ok &&
		(!decision.Allowed || event.Outcome != "denial") &&
		decision.Operation == event.Operation && decision.Context.Target == event.Target &&
		decision.Context.Environment == event.Environment && decision.Context.Application == event.ApplicationID {
		if decision.Allowed {
			event.AuthorizationResult = "allow"
		} else {
			event.AuthorizationResult = "deny"
		}
		if decision.Actor.Subject != "" {
			event.Actor.Identity = decision.Actor.Subject
			event.Actor.Subject = decision.Actor.Subject
			event.Actor.Issuer = decision.Actor.Issuer
			event.Actor.Assurance = decision.Actor.Assurance
			event.Actor.Methods = append([]string(nil), decision.Actor.Methods...)
		}
	}
	appendEnvironmentAuditEvent(diagnostics, event)
}

func appendEnvironmentAuditEvent(diagnostics io.Writer, event evidence.AuditEvent) {
	cfg, _, err := deployment.LoadConfigForMutation()
	if err != nil {
		fmt.Fprintln(diagnostics, "Warning: could not read environment audit policy:", err)
	} else if enabled := cfg.Targets[event.Target].EnvironmentAudit; enabled != nil && !*enabled {
		return
	}
	root, err := targetStateRoot(event.Target)
	if err != nil {
		fmt.Fprintln(diagnostics, "Warning: could not resolve target state root for environment audit:", err)
		return
	}
	if err := evidence.Append(root, event); err != nil {
		fmt.Fprintln(diagnostics, "Warning: could not record environment audit:", err)
	}
}

// envWizardResult is the JSON payload for `baha env new` and `baha env edit`.
type envWizardResult struct {
	ContractVersion string `json:"contract_version"`
	Target          string `json:"target"`
	EnvironmentID   string `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	Created         bool   `json:"created,omitempty"`
	Renamed         bool   `json:"renamed,omitempty"`
}
