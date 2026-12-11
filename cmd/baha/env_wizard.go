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
			"deployments and consequences with a Keep-data default and explicit delete-data consent.",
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
	target, envName, err := resolveEnvSelectionFiltered(filtered)
	if err != nil {
		return err
	}
	record, gErr := deployment.GetEnvironment(target.Name, envName)
	if gErr != nil {
		return gErr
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
	target, envName, err := resolveEnvSelectionFiltered(filtered)
	if err != nil {
		return err
	}
	// Interactive: prompt for the name if not provided.
	if envName == "" && !noInput(ctx) && readerIsTerminal(applicationInput(ctx, runtimeInput)) {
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
	// Create (idempotent: reuses existing identity on brownfield).
	record, err := deployment.CreateEnvironment(target.Name, envName)
	if err != nil {
		recordEnvWizardAudit(ctx, target.Name, envName, "create failed: "+err.Error(), "failure")
		return err
	}
	recordEnvWizardAudit(ctx, target.Name, record.Name, "environment created or opened", "success")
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
	target, envName, newName, err := parseEnvEditArgs(filtered)
	if err != nil {
		return err
	}
	// Interactive: prompt for the new name if not provided.
	if newName == "" && !noInput(ctx) && readerIsTerminal(applicationInput(ctx, runtimeInput)) {
		newName, err = promptEnvNewName(bufio.NewReader(applicationInput(ctx, runtimeInput)), out, envName)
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
	// Rename (preserves identity).
	record, err := deployment.EditEnvironment(target.Name, envName, newName)
	if err != nil {
		recordEnvWizardAudit(ctx, target.Name, envName, "edit failed: "+err.Error(), "failure")
		return err
	}
	recordEnvWizardAudit(ctx, target.Name, newName, "environment renamed from "+envName, "success")
	if format == outputJSON {
		return writeJSON(out, envWizardResult{
			ContractVersion: machine.ContractVersion, Target: target.Name,
			EnvironmentID: record.Identity, EnvironmentName: record.Name, Renamed: true,
		})
	}
	fmt.Fprintf(out, "Environment renamed to %q (id %s preserved) on target %q.\n", record.Name, record.Identity, target.Name)
	return nil
}

// parseEnvEditArgs parses the NAME, --new-name and --target flags for env edit.
func parseEnvEditArgs(args []string) (target deployment.ResolvedTarget, envName, newName string, err error) {
	var targetFlag string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--new-name":
			if i+1 >= len(args) {
				return deployment.ResolvedTarget{}, "", "", usageError("--new-name requires a value", "Pass --new-name NEWNAME.")
			}
			i++
			newName = strings.TrimSpace(args[i])
		case strings.HasPrefix(arg, "--new-name="):
			newName = strings.TrimSpace(strings.TrimPrefix(arg, "--new-name="))
		case arg == "-t" || arg == "--target":
			if i+1 >= len(args) {
				return deployment.ResolvedTarget{}, "", "", usageError("--target requires NAME", "Pass --target TARGET.")
			}
			i++
			targetFlag = strings.TrimSpace(args[i])
		case strings.HasPrefix(arg, "--target="):
			targetFlag = strings.TrimSpace(strings.TrimPrefix(arg, "--target="))
		case strings.HasPrefix(arg, "-"):
			return deployment.ResolvedTarget{}, "", "", unknownOptionUsage("baha env edit", arg, "--new-name", "--target", "--no-input", "--json", "--output")
		default:
			if envName != "" {
				return deployment.ResolvedTarget{}, "", "", usageError("baha env edit accepts at most one NAME", "Inside an environment scope omit NAME.")
			}
			envName = arg
		}
	}
	// Resolve target.
	if targetFlag == "" {
		targetFlag = strings.TrimSpace(os.Getenv("BASEHARBOR_TARGET"))
	}
	if targetFlag == "" {
		cfg, cfgErr := deployment.LoadConfig()
		if cfgErr != nil {
			return deployment.ResolvedTarget{}, "", "", cfgErr
		}
		targetFlag, err = selectedTargetName(targetOverrideFromContext(context.Background()), targetFlag, cfg)
		if err != nil {
			return deployment.ResolvedTarget{}, "", "", err
		}
	}
	target, err = loadConfigAndResolveTarget(targetFlag)
	if err != nil {
		return deployment.ResolvedTarget{}, "", "", err
	}
	// Resolve environment name.
	if envName == "" {
		envName = strings.TrimSpace(os.Getenv("BASEHARBOR_ENVIRONMENT"))
	}
	if envName == "" {
		return deployment.ResolvedTarget{}, "", "", machine.NewError(machine.ErrorConflict,
			"no environment selected: pass NAME or set BASEHARBOR_ENVIRONMENT",
			"Run 'baha env edit <NAME>' or set BASEHARBOR_ENVIRONMENT.", false)
	}
	return target, envName, newName, nil
}

// loadConfigAndResolveTarget loads the config and resolves the named target.
func loadConfigAndResolveTarget(name string) (deployment.ResolvedTarget, error) {
	cfg, err := deployment.LoadConfig()
	if err != nil {
		return deployment.ResolvedTarget{}, err
	}
	return cfg.ResolveTarget(name, "")
}

// resolveEnvSelectionFiltered resolves the target and environment from the
// filtered args (after parseReadOutputArgs) and the environment variables.
func resolveEnvSelectionFiltered(args []string) (deployment.ResolvedTarget, string, error) {
	var targetFlag string
	var envName string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-t" || arg == "--target":
			if i+1 >= len(args) {
				return deployment.ResolvedTarget{}, "", usageError("--target requires NAME", "Pass --target TARGET.")
			}
			i++
			targetFlag = strings.TrimSpace(args[i])
		case strings.HasPrefix(arg, "--target="):
			targetFlag = strings.TrimSpace(strings.TrimPrefix(arg, "--target="))
		default:
			if envName == "" && !strings.HasPrefix(arg, "-") {
				envName = arg
			}
		}
	}
	// Resolve target.
	if targetFlag == "" {
		targetFlag = strings.TrimSpace(os.Getenv("BASEHARBOR_TARGET"))
	}
	if targetFlag == "" {
		cfg, err := deployment.LoadConfig()
		if err != nil {
			return deployment.ResolvedTarget{}, "", err
		}
		targetFlag, err = selectedTargetName(targetOverrideFromContext(context.Background()), targetFlag, cfg)
		if err != nil {
			return deployment.ResolvedTarget{}, "", err
		}
	}
	target, err := loadConfigAndResolveTarget(targetFlag)
	if err != nil {
		return deployment.ResolvedTarget{}, "", err
	}
	// Resolve environment.
	if envName == "" {
		envName = strings.TrimSpace(os.Getenv("BASEHARBOR_ENVIRONMENT"))
	}
	if envName == "" {
		return deployment.ResolvedTarget{}, "", machine.NewError(machine.ErrorConflict,
			"no environment selected: pass NAME or set BASEHARBOR_ENVIRONMENT",
			"Run 'baha env <subcommand> <NAME>' or set BASEHARBOR_ENVIRONMENT.", false)
	}
	return target, envName, nil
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

// promptEnvNewName prompts for a new environment name during edit.
func promptEnvNewName(reader *bufio.Reader, out io.Writer, currentName string) (string, error) {
	fmt.Fprintf(out, "Edit environment %q\n", currentName)
	fmt.Fprintln(out)
	newName, err := promptLine(reader, out, "New name (leave empty to keep current)", "")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(newName), nil
}

// recordEnvWizardAudit records an environment-level audit event for the
// env.new and env.edit seams. It is best-effort: a failure to write the audit
// must not fail the operation itself, but is surfaced to stderr.
func recordEnvWizardAudit(ctx context.Context, target, envName, detail, outcome string) {
	root, rootErr := targetStateRoot(target)
	if rootErr != nil {
		fmt.Fprintln(os.Stderr, "Warning: could not resolve target state root for env wizard audit:", rootErr)
		return
	}
	event := evidence.NewAuditEvent(ctx, target, "", envName, "env.wizard", outcome)
	event.Environment = envName
	event.Resource = envName
	event.Application = envName
	event.Detail = detail
	if decision, ok := operatorauth.AuthorizationDecisionFromContext(ctx); ok {
		if decision.Allowed {
			event.AuthorizationResult = "allow"
		} else {
			event.AuthorizationResult = "deny"
		}
	} else if _, ok := operatorauth.PrincipalFromContext(ctx); ok {
		event.AuthorizationResult = "allow"
	} else {
		event.Actor.Identity = "trusted-local"
		if strings.EqualFold(outcome, "success") {
			event.AuthorizationResult = "allow"
		} else {
			event.AuthorizationResult = "deny"
		}
	}
	if err := evidence.Append(root, event); err != nil {
		fmt.Fprintln(os.Stderr, "Warning: could not record env wizard audit:", err)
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
