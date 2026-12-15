package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/hostresource"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/preflight"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func appCreateCommand() *cli.Command {
	return &cli.Command{
		Name:    "create",
		Summary: "Create an application manifest in BaseHarbor state",
		Usage:   "baha app setup register NAME [--environment ENV] [--sql|--sql-instance NAME] [--cache|--cache-instance NAME] [--key-value|--key-value-instance NAME] [--document-db|--document-db-instance NAME] [--messaging-queue|--messaging-queue-instance NAME] [--messaging-pubsub|--messaging-pubsub-instance NAME] [--messaging-stream|--messaging-stream-instance NAME] [--s3|--s3-bucket NAME] [--secrets|--require-secret NAME]...",
		Long:    "Creates BaseHarbor-managed declarative application source on the effective Target; it does not start containers. For a repository-owned source-of-truth manifest prefer 'baha app setup init'. Services are requested explicitly; application identity is assigned by BaseHarbor.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "app create")
			if err != nil {
				return err
			}
			args = filtered
			m, err := manifestFromCreateArgs(args)
			if err != nil {
				return err
			}
			target, err := effectiveTarget(ctx)
			if err != nil {
				return err
			}
			if target.AccessProvider != "" && target.AccessProvider != "local" {
				// manifestFromCreateArgs allocates an ID for local creation.
				// Remote creation must instead let the authoritative Core
				// allocate that identity; never send a workstation-owned ID.
				m.ApplicationID = ""
				m, repositoryIntent, err := remoteCreateIntentFromRepository(args, m)
				if err != nil {
					return err
				}
				source, err := selectedRemoteSourceModel(m.Name, m.Environment)
				if err != nil {
					return err
				}
				createCtx := ctx
				if format == outputJSON {
					createCtx = machineNoninteractiveContext(ctx)
				}
				var result applicationAdoptionResult
				err = remoteCLIPhase(createCtx, out, "Register application on Core Target "+target.Name, func(ctx context.Context) error {
					var err error
					result, err = remoteCreateTargetManagedApplication(ctx, target, m, source)
					return err
				})
				if err != nil {
					return err
				}
				if repositoryIntent {
					manifestPath, pathErr := application.FindRepositoryManifest(".")
					if pathErr != nil {
						return fmt.Errorf("Core created the application, but the local repository manifest could not be re-read; inspect Target %s before retrying: %w", target.Name, pathErr)
					}
					path, syncErr := persistRemoteRepositoryIdentity(filepath.Dir(manifestPath), m, result.ApplicationID)
					if syncErr != nil {
						return fmt.Errorf("Core created the application, but its assigned identity could not be stored in the protected local repository state; inspect Target %s before retrying: %w", target.Name, syncErr)
					}
					result.Manifest = path
				}
				if format == outputJSON {
					return writeJSON(out, result)
				}
				fmt.Fprintf(out, "created %s (%s) on verified remote Core Target %s (app.id %s)\n", result.Application, result.Environment, target.Name, result.ApplicationID)
				return nil
			}
			path, err := createTargetManagedApplication(ctx, m)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, applicationAdoptionResult{Application: m.Name, ApplicationID: m.ApplicationID, Environment: m.Environment, Manifest: path})
			}
			term := cli.NewTerminal(ctx, out, errOut)
			term.Header(m.Name, m.Environment)
			term.Section("Application")
			term.Result("CREATED", "application", m.Name)
			term.Info("manifest", path)
			fmt.Fprintln(out, "\nNext:")
			fmt.Fprintln(out, "  baha app plan "+m.Name)
			fmt.Fprintln(out, "  baha app preflight "+m.Name)
			return nil
		},
	}
}

func appListCommand() *cli.Command {
	return &cli.Command{
		Name:    "list",
		Summary: "List registered deployments for the effective target",
		Usage:   "baha app list [--all-targets]",
		Long:    "Lists applications on the selected Target. With multiple configured Targets and no effective selection, listing fails closed. Use 'baha app list --all-targets' for a read-only inventory with a TARGET column. Use 'baha target list' and 'baha context use NAME' to select a Target for the current shell.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "app list")
			if err != nil {
				return err
			}
			args = filtered
			allTargets := false
			for _, arg := range args {
				switch arg {
				case "--all-targets":
					allTargets = true
				default:
					return unknownOptionUsage("baha app list", arg, "--all-targets")
				}
			}
			var authorizationErr error
			if allTargets {
				// The installation-wide inventory intentionally survives removal of
				// Target configuration. Authenticate the operator without requiring
				// an effective Target that no longer exists.
				authorizationErr = authorizeMCPOperation(ctx, "app.list", "", "dev", "", "")
			} else {
				authorizationErr = authorizeCurrentMCPContext(ctx, "app.list", "", "", "")
			}
			if authorizationErr != nil {
				return authorizationErr
			}
			// An all-targets inventory is a read-only installation-wide view. It
			// must remain available after `destroy --all` removes the Target
			// configuration, and must not require an effective selected Target.
			// Remote routing still needs a configured Target, so resolve it only
			// for the selected-target form.
			if !allTargets {
				target, targetErr := effectiveTarget(ctx)
				if targetErr != nil {
					return targetErr
				}
				if target.AccessProvider != "" && target.AccessProvider != "local" {
					result, readErr := remoteMachineRead(ctx, target, "app.list", "", "dev", machineApplicationListInput{AllTargets: allTargets, Target: target.Name})
					if readErr != nil {
						return readErr
					}
					var listed machineApplicationListResult
					if err := json.Unmarshal(result, &listed); err != nil || listed.ContractVersion != machine.ContractVersion {
						return errors.New("remote Core application list has an invalid contract")
					}
					for _, item := range listed.Deployments {
						if !allTargets && item.Target != target.Name {
							return errors.New("remote Core application list contains a deployment outside the selected Target")
						}
					}
					if format == outputJSON {
						return writeJSON(out, listed)
					}
					for _, warning := range listed.Warnings {
						fmt.Fprintf(errOut, "[WARN] incomplete deployment state: %s\n", warning)
					}
					if len(listed.Deployments) == 0 {
						fmt.Fprintln(out, "No deployments registered.")
						return nil
					}
					fmt.Fprintf(out, "%-20s %-12s %-10s %s\n", "APPLICATION", "ENVIRONMENT", "STATE", "SOURCE")
					for _, item := range listed.Deployments {
						source := "MISSING"
						if item.SourceAvailable {
							source = "OK"
						}
						fmt.Fprintf(out, "%-20s %-12s %-10s %s\n", item.Application, item.Environment, item.State, source)
					}
					return nil
				}
			}
			if format == outputJSON {
				result, err := collectMachineApplicationList(ctx, machineApplicationListInput{AllTargets: allTargets})
				if err != nil {
					return err
				}
				return writeJSON(out, result)
			}

			var (
				items    []deployment.DeploymentRecord
				warnings []error
			)
			if allTargets {
				items, warnings, err = deployment.ListAllDeploymentsForDisplay()
			} else {
				target, resolveErr := effectiveTarget(ctx)
				if resolveErr != nil {
					return resolveErr
				}
				items, warnings, err = deployment.ListDeploymentsForDisplay(target.Name)
			}
			// The operator has already been authenticated above; a missing
			// Target config is now a clean no-config for this read-only,
			// installation-wide inventory rather than an operator-auth failure.
			// Tolerate it AFTER the authorization decision, never before it:
			// a deleted config must not turn the operator-auth gate into a
			// bypass. This is the only place ErrConfigMissing is tolerated here.
			if errors.Is(err, deployment.ErrConfigMissing) {
				items, warnings = nil, nil
				err = nil
			}
			if err != nil {
				return err
			}
			for _, warning := range warnings {
				fmt.Fprintf(errOut, "[WARN] incomplete deployment state: %v\n", warning)
			}
			if len(items) == 0 {
				fmt.Fprintln(out, "No deployments registered.")
				return nil
			}
			if allTargets {
				fmt.Fprintf(out, "%-20s %-20s %-12s %-12s %-10s %s\n", "TARGET", "APPLICATION", "ENVIRONMENT", "RUNTIME", "STATE", "SOURCE")
				for _, item := range items {
					source := "MISSING"
					if deployment.SourceAvailable(item.Source) {
						source = "OK"
					}
					fmt.Fprintf(out, "%-20s %-20s %-12s %-12s %-10s %s\n", item.Identity.Target, item.Identity.Application, item.Identity.Environment, item.Applied.RuntimeProvider, reconciledListState(item), source)
				}
				return nil
			}
			fmt.Fprintf(out, "%-20s %-12s %-10s %s\n", "APPLICATION", "ENVIRONMENT", "STATE", "SOURCE")
			for _, item := range items {
				source := "MISSING"
				if deployment.SourceAvailable(item.Source) {
					source = "OK"
				}
				fmt.Fprintf(out, "%-20s %-12s %-10s %s\n", item.Identity.Application, item.Identity.Environment, reconciledListState(item), source)

			}
			printListNextActions(out, items)
			return nil
		},
	}
}

func appManifestShowCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "show",
		Summary: "Show the resolved application manifest",
		Usage:   "baha app show [NAME]",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			resolved, err := resolveApplication(ctx, store, args, "show")
			if err != nil {
				return err
			}
			fmt.Fprint(out, resolved.Manifest.AuthoredYAML())
			return nil
		},
	}
}

func appPlanCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "plan",
		Summary: "Show desired resources without changing anything",
		Usage:   "baha app plan [NAME] [-o json|--output json]",
		Long:    "Builds a deterministic desired-state plan, including required secret readiness gates. Without NAME it resolves the nearest baseharbor.yaml from the current repository.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "app plan")
			if err != nil {
				return err
			}
			if target, targetErr := effectiveTarget(ctx); targetErr != nil {
				return targetErr
			} else if target.AccessProvider != "" && target.AccessProvider != "local" {
				nameArgs, environment, splitErr := extractApplicationEnvironment(filtered, "plan")
				if splitErr != nil {
					return splitErr
				}
				if uuid, uuidErr := extractApplicationUUID(filtered); uuidErr != nil {
					return uuidErr
				} else if uuid != "" {
					return usageError("remote app plan does not accept --uuid", "Run the plan from the selected application's repository or pass its registered NAME.")
				}
				if len(nameArgs) == 1 {
					if environment == "" {
						environment = "dev"
					}
					result, readErr := remoteMachineRead(ctx, target, "plan", nameArgs[0], environment, nil)
					if readErr != nil {
						return readErr
					}
					var plan applicationLifecyclePlan
					if err := json.Unmarshal(result, &plan); err != nil || plan.ContractVersion != machine.ContractVersion ||
						plan.Application != nameArgs[0] || plan.Environment != environment {
						return errors.New("remote Core application plan does not match the selected application")
					}
					if format == outputJSON {
						return writeJSON(out, plan)
					}
					fmt.Fprintf(out, "Plan for %s (%s) on Target %s\n", plan.Application, plan.Environment, target.Name)
					for i, action := range plan.Actions {
						fmt.Fprintf(out, "%d. %s %s - %s\n", i+1, action.Kind, action.Resource, action.Description)
					}
					fmt.Fprintf(out, "Core: %s; additional providers: %d; unused providers retained: %d\n", plan.Footprint.Core, len(plan.Footprint.Additional), len(plan.Footprint.Unused))
					fmt.Fprintln(out, "No changes were made.")
					return nil
				}
			}
			resolved, err := resolveApplication(ctx, store, filtered, "plan")
			if err != nil {
				return err
			}
			if isRemoteApplication(resolved) {
				result, readErr := remoteMachineRead(ctx, resolved.Target, "plan", resolved.Manifest.Name, resolved.Manifest.Environment, nil)
				if readErr != nil {
					return readErr
				}
				var plan applicationLifecyclePlan
				if err := json.Unmarshal(result, &plan); err != nil || plan.ContractVersion != machine.ContractVersion ||
					plan.Application != resolved.Manifest.Name || plan.Environment != resolved.Manifest.Environment {
					return errors.New("remote Core application plan does not match the selected application")
				}
				if format == outputJSON {
					return writeJSON(out, plan)
				}
				fmt.Fprintf(out, "Plan for %s (%s) on Target %s\n", plan.Application, plan.Environment, resolved.Target.Name)
				for i, action := range plan.Actions {
					fmt.Fprintf(out, "%d. %s %s - %s\n", i+1, action.Kind, action.Resource, action.Description)
				}
				fmt.Fprintf(out, "Core: %s; additional providers: %d; unused providers retained: %d\n", plan.Footprint.Core, len(plan.Footprint.Additional), len(plan.Footprint.Unused))
				fmt.Fprintln(out, "No changes were made.")
				return nil
			}
			plan, err := buildResolvedApplicationPlan(ctx, resolved)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, plan)
			}
			fmt.Fprintf(out, "Plan for %s (%s)\n", plan.Application, plan.Environment)
			auth := collectOperatorAuthObservation(ctx, resolved.Target.Name, resolved.Manifest.Environment)
			fmt.Fprintf(out, "Operator access: %s · %s · %s", auth.Mode, auth.Status, auth.Session)
			if auth.Provider != "" {
				fmt.Fprintf(out, " · %s", auth.Provider)
			}
			fmt.Fprintln(out)
			for i, action := range plan.Actions {
				fmt.Fprintf(out, "%d. %s %s - %s\n", i+1, action.Kind, action.Resource, action.Description)
			}
			fmt.Fprintf(out, "Core: %s; additional providers: %d; unused providers retained: %d\n", plan.Footprint.Core, len(plan.Footprint.Additional), len(plan.Footprint.Unused))
			if plan.ProviderPlan.Impact != nil {
				if err := printProviderImpact(out, *plan.ProviderPlan.Impact); err != nil {
					return err
				}
			}
			fmt.Fprintln(out, "No changes were made.")
			return nil
		},
	}
}

func appPreflightCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "preflight",
		Summary: "Validate an application before mutation",
		Usage:   "baha app preflight [NAME]",
		Long:    "Checks manifest integrity, supported desired services, local state, the container runtime, OpenBao application-provisioning prerequisites and required-secret readiness. Without NAME it resolves the nearest repository baseharbor.yaml.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "app preflight")
			if err != nil {
				return err
			}
			args = filtered
			if target, targetErr := effectiveTarget(ctx); targetErr != nil {
				return targetErr
			} else if target.AccessProvider != "" && target.AccessProvider != "local" {
				nameArgs, environment, splitErr := extractApplicationEnvironment(args, "preflight")
				if splitErr != nil {
					return splitErr
				}
				if len(nameArgs) != 1 || strings.TrimSpace(nameArgs[0]) == "" {
					return usageError("remote app preflight needs an explicit application NAME", "Pass baha app preflight NAME --environment dev while connected to the remote Core.")
				}
				if environment == "" {
					environment = "dev"
				}
				result, readErr := remoteMachineRead(ctx, target, "app.preflight", nameArgs[0], environment, nil)
				if readErr != nil {
					return readErr
				}
				var remote applicationPreflightResult
				if err := json.Unmarshal(result, &remote); err != nil || remote.Application != nameArgs[0] || remote.Environment != environment {
					return errors.New("remote Core preflight response does not match the selected application")
				}
				if format == outputJSON {
					if err := writeJSON(out, remote); err != nil {
						return err
					}
				} else {
					preflight.Format(out, remote.Checks)
				}
				if !remote.Passed {
					return cli.Presented(errors.New("application preflight failed"))
				}
				return nil
			}
			resolved, err := resolveApplication(ctx, store, args, "preflight")
			if err != nil {
				return err
			}
			if isRemoteApplication(resolved) {
				result, readErr := remoteMachineRead(ctx, resolved.Target, "app.preflight", resolved.Manifest.Name, resolved.Manifest.Environment, nil)
				if readErr != nil {
					return readErr
				}
				var remote applicationPreflightResult
				if err := json.Unmarshal(result, &remote); err != nil || remote.Application != resolved.Manifest.Name || remote.Environment != resolved.Manifest.Environment {
					return errors.New("remote Core preflight response does not match the selected application")
				}
				if format == outputJSON {
					if err := writeJSON(out, remote); err != nil {
						return err
					}
				} else {
					preflight.Format(out, remote.Checks)
				}
				if !remote.Passed {
					return cli.Presented(errors.New("application preflight failed"))
				}
				return nil
			}
			humanOut, humanErr := out, errOut
			if format == outputJSON {
				humanOut, humanErr = io.Discard, io.Discard
			}
			result, err := collectApplicationPreflight(ctx, resolved, humanOut, humanErr)
			if format == outputJSON {
				if jsonErr := writeJSON(out, result); jsonErr != nil {
					return jsonErr
				}
			}
			return err
		},
	}
}

type applicationPreflightResult struct {
	Application string             `json:"application"`
	Environment string             `json:"environment"`
	Passed      bool               `json:"passed"`
	Checks      []preflight.Result `json:"checks"`
	Error       *machine.Error     `json:"error,omitempty"`
}

func collectApplicationPreflight(ctx context.Context, resolved resolvedApplication, out, errOut io.Writer) (applicationPreflightResult, error) {
	if err := authorizeApplicationOperation(ctx, "app.preflight", resolved); err != nil {
		return applicationPreflightResult{}, err
	}
	m := resolved.Manifest
	var compose bhruntime.RuntimeProvider
	var platformFiles bhruntime.Files
	var requiredStatuses []openbao.RequiredSecretStatus
	var workloadSecurity application.WorkloadSecurityReport
	requiredKnown := false
	checks := []preflight.Check{
		{Name: "manifest", Run: func(context.Context) error { return m.Validate() }},
		{Name: "host memory", Run: func(ctx context.Context) error {
			return runHostMemoryPreflight(ctx, runtimeInput, out, bhruntime.ProviderKind(resolved.Target.RuntimeProvider), hostresource.EstimateApplication(m), false)
		}},
		{Name: "supported desired services", Run: func(context.Context) error { return application.CheckSupportedRuntimeServices(m) }},
		{Name: "manifest permissions", Run: func(context.Context) error {
			return checkManifestPermissions(resolved.ManifestPath, resolved.FromRepository)
		}},
		applicationWorkloadContractCheck(resolved),
		applicationSharedBackendTopologyCheck(resolved),
		{Name: "runtime orchestration", Run: func(ctx context.Context) error {
			var err error
			compose, err = detectRuntimeForApplication(ctx, resolved, bhruntime.CapabilityWorkloadLifecycle)
			return err
		}},
		{Name: "desired-state plan", Run: func(context.Context) error {
			_, err := application.BuildPlan(m)
			return err
		}},
		{Name: "workload security", Run: func(ctx context.Context) error {
			var err error
			workloadSecurity, err = preflightRepositoryWorkloadSecurity(ctx, compose, resolved)
			return err
		}},
	}
	if m.Services.Secrets {
		identity := openbao.ApplicationIdentity{Name: m.Name, Environment: m.Environment}
		checks = append(checks,
			preflight.Check{Name: "OpenBao control-plane runtime", Run: func(context.Context) error {
				var err error
				platformFiles, err = existingTargetRuntimeFiles(ctx)
				return err
			}},
			preflight.Check{Name: "OpenBao application provisioning", Run: func(ctx context.Context) error {
				if platformFiles.Compose == "" {
					return errors.New("BaseHarbor control-plane runtime is not materialized; run 'baha platform local up' first")
				}
				return openbao.CheckApplicationProvisioning(ctx, compose, platformFiles, identity)
			}},
		)
		if len(application.RequiredSecretNames(m)) > 0 {
			checks = append(checks, preflight.Check{Name: "required application secrets", Run: func(ctx context.Context) error {
				files, err := application.ExistingRuntimeFiles(resolved.Store, m)
				if errors.Is(err, application.ErrRuntimeNotApplied) {
					return nil
				}
				if err != nil {
					return err
				}
				requiredStatuses, err = inspectRequiredApplicationSecrets(ctx, compose, platformFiles, m, files)
				if err != nil {
					return err
				}
				requiredKnown = true
				return openbao.RequireApplicationSecrets(requiredStatuses)
			}})
		}
	}
	results, ok := preflight.RunWithTimeout(ctx, checks, 30*time.Second)
	result := applicationPreflightResult{Application: m.Name, Environment: m.Environment, Passed: ok, Checks: results}
	preflight.Format(out, results)
	if cli.NewTerminal(ctx, out, errOut).Verbose() {
		printWorkloadSecurityFindings(out, workloadSecurity)
	}
	if len(application.RequiredSecretNames(m)) > 0 {
		if requiredKnown {
			printRequiredSecretStatus(out, requiredStatuses)
		} else {
			fmt.Fprintf(out, "  %-24s %-38s %s\n", "REQUIRED SECRET", "STATUS", "ACTION")
			for _, name := range application.RequiredSecretNames(m) {
				fmt.Fprintf(out, "  %-24s %-38s %s\n", name, "unknown - secret scope not materialized yet", "baha app data secrets set "+name)
			}
			fmt.Fprintln(out, "Secret presence becomes verifiable after the application secret scope is materialized by 'baha app up'.")
		}
	}
	// Human diagnostics have already been rendered. Structured consumers receive
	// bounded findings rather than raw runtime/provider error strings.
	for i := range result.Checks {
		if !result.Checks[i].OK && result.Checks[i].Name != "application workload" {
			result.Checks[i].Detail = "Check failed; review local preflight diagnostics."
		}
	}
	if !ok {
		result.Error = machine.NewError(machine.ErrorVerificationFailed, "application preflight failed", "Resolve failed preflight checks before applying this application.", false)
		return result, result.Error
	}
	fmt.Fprintln(out, "Preflight passed. No changes were made.")
	return result, nil
}
