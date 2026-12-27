package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/preflight"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func appDownCommand(store application.Store) *cli.Command {
	stopCommand := appStopCommand(store)
	command := stopCommand
	command.Name = "down"
	command.Usage = "baha app down [NAME] [--yes]"
	stopRun := stopCommand.Run
	command.Run = func(ctx context.Context, args []string, out, errOut io.Writer) error {
		// 0428-060 r2: 'down' and 'stop' share ONE route and ONE seam. The
		// down mode is marked BEFORE the stop seam runs, so the seam sees it,
		// and the shared stop closure keeps its own stop-mode marker. stopRun
		// is the exact closure appStopCommand installed (captured before the
		// reassignment above) so this wrapper cannot recurse.
		ctx = context.WithValue(ctx, applicationDownModeKey{}, true)
		return stopRun(ctx, args, out, errOut)
	}
	return command
}

type applicationStopModeKey struct{}
type applicationDownModeKey struct{}

func isApplicationStopMode(ctx context.Context) bool {
	stop, _ := ctx.Value(applicationStopModeKey{}).(bool)
	return stop
}

func isApplicationDownMode(ctx context.Context) bool {
	down, _ := ctx.Value(applicationDownModeKey{}).(bool)
	return down
}

// downRequiresConfirmedConsent (0428-060) is the single consent seam the
// down/stop lifecycle gates on, called from the shared stop/down command
// route. An invocation without the explicit --yes confirmation makes no
// runtime change; the mutation beneath this seam keeps its own consequence
// plan acknowledgement. The route-level regression (0428-060 r2) runs the
// registered command through this seam in both directions.
func downRequiresConfirmedConsent(_ context.Context, args []string) bool {
	if !containsExactArgument(args, "--yes") {
		return false
	}
	// --yes must be the command's OWN confirmation, not the bare VALUE of the
	// --uuid selector pair (parseDestroyArgs consumes the pair; the split
	// list leaves the value behind): the same discrimination destroy applies
	// in its executor (app_lifecycle.go, executeApplicationDestroyLifecycle).
	for i, arg := range args {
		if (arg == "--uuid" && i+1 < len(args) && args[i+1] == "--yes") || strings.HasPrefix(arg, "--uuid=") {
			return false
		}
	}
	return true
}

// stopUsageValid is the pre-seam option-grammar check of the shared
// down/stop route (0428-060). Unknown options are usage errors (exit 2)
// even without --yes, the same contract destroy's parser enforces, so a
// mistyped invocation can never look like a successful refusal. Output
// options (--json, -o/--output, --quiet) are grammar-checked here rather
// than by parseDestroyArgs, which does not know them; the executor
// revalidates the rest beneath the seam unchanged.
//
// The consent gate composes with this check so that removing the
// downRequiresConfirmedConsent call — the route's only gate — is proven
// fatal by the (a)-direction route regression in
// app_lifecycle_down_route_0428_060_test.go.
func firstUnknownStopOption(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--yes" || arg == "--json" || arg == "--quiet":
		case arg == "--uuid" || arg == "-e" || arg == "--environment" || arg == "-o" || arg == "--output":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		case strings.HasPrefix(arg, "--uuid=") || strings.HasPrefix(arg, "--environment=") ||
			strings.HasPrefix(arg, "--output=") || (strings.HasPrefix(arg, "-o") && len(arg) > 2):
		case strings.HasPrefix(arg, "-"):
			return arg
		}
	}
	return ""
}

func appStopCommand(store application.Store) *cli.Command {
	command := appDestroyCommand(store)
	run := command.Run
	command.Name = "stop"
	command.Summary = "Stop application runtimes while preserving data for reactivation"
	command.Usage = "baha app down [NAME] [--yes]"
	command.Long = "Stops the owned workload and provider runtime, releases its active provider references, and retains persistent data, credentials, recovery material and the deployment owner so 'baha app up' can reactivate it. Pass --yes to execute; the current provider consequence plan still requires its own acknowledgement. Use 'baha app setup destroy' to permanently delete app-owned data."
	command.Run = func(ctx context.Context, args []string, out, errOut io.Writer) error {
		ctx = context.WithValue(ctx, applicationStopModeKey{}, true)
		// 0428-060 down-convergence: 'app down' and 'app stop' share exactly
		// this one route. The down/stop retirement mutates runtime state only
		// under the explicit --yes confirmation, gated by the single
		// downRequiresConfirmedConsent seam before ANY resolution, preflight
		// or mutation. Unknown options fail the grammar check first (usage
		// error, exit 2), so a mistyped invocation can never look like a
		// successful refusal. The --yes scan is selector-aware (the --uuid
		// value is not a confirmation), exactly the discrimination destroy
		// applies in its executor. The --json form keeps its executor-routed
		// plan behaviour verbatim. The consequence plan beneath the seam
		// still requires its own acknowledgement.
		if unknown := firstUnknownStopOption(args); unknown != "" {
			return usageError("unknown option "+firstUnknownStopOption(args), "Run 'baha app "+command.Name+" --help' for available options.")
		}
		if !downRequiresConfirmedConsent(ctx, args) && !requestsJSONOutput(args) {
			fmt.Fprintln(out, "No changes were made. Re-run with --yes to stop the owned application runtime while retaining its data.")
			return nil
		}
		return run(ctx, args, out, errOut)
	}
	return command
}

type applicationStopResult struct {
	Application           string                                 `json:"application"`
	Environment           string                                 `json:"environment"`
	Target                string                                 `json:"target"`
	State                 string                                 `json:"state"`
	Verified              bool                                   `json:"verified"`
	DataPreserved         bool                                   `json:"data_preserved"`
	ProviderChangeResult  *application.ProviderImpactScopeResult `json:"provider_change_result,omitempty"`
	ProviderChangeReceipt *application.ProviderChangeResult      `json:"provider_change_receipt,omitempty"`
}

func executeApplicationStop(ctx context.Context, resolved resolvedApplication, out, errOut io.Writer) error {
	m := resolved.Manifest
	runtimeProject := application.RuntimeComposeProjectNameForStore(resolved.Store, m)
	resourceProject := application.RuntimeProjectNameForStore(resolved.Store, m)
	term := cli.NewTerminal(ctx, out, errOut)
	term.Header(m.Name, m.Environment)
	term.Info("target", resolved.Target.Name)
	files, err := application.ExistingRuntimeFiles(resolved.Store, m)
	if err != nil {
		return err
	}
	var compose bhruntime.RuntimeProvider
	var before []bhruntime.ProjectResource
	checks := []preflight.Check{
		{Name: "manifest", Run: func(context.Context) error { return m.Validate() }},
		{Name: "supported desired services", Run: func(context.Context) error { return application.CheckSupportedRuntimeServices(m) }},
		{Name: "manifest permissions", Run: func(context.Context) error {
			return checkManifestPermissions(resolved.ManifestPath, resolved.FromRepository)
		}},
		applicationWorkloadContractCheck(resolved),
		{Name: "runtime permissions", Run: func(context.Context) error { return application.CheckRuntimePermissions(files) }},
		{Name: "managed runtime definition", Run: func(context.Context) error { return application.CheckManagedRuntimeDefinition(files, m) }},
		{Name: "runtime orchestration", Run: func(ctx context.Context) error {
			var err error
			compose, err = detectRuntimeForApplication(ctx, resolved, bhruntime.CapabilityWorkloadLifecycle, bhruntime.CapabilityResourceOwnership)
			return err
		}},
		{Name: "runtime configuration", Run: func(ctx context.Context) error {
			if !application.HasApplicationScopedRuntimeServices(m) {
				return nil
			}
			return compose.ConfigProject(ctx, runtimeProject, files.Compose, files.Env)
		}},
		{Name: "runtime ownership", Run: func(ctx context.Context) error {
			var err error
			before, err = compose.InspectProjectResources(ctx, runtimeProject, application.ExpectedRuntimeResourcesForIdentity(m, runtimeProject, resourceProject))
			return err
		}},
	}
	results, ok := preflight.RunWithTimeout(ctx, checks, 30*time.Second)
	renderPreflightUX(term, results)
	if !ok {
		return errors.New("application down preflight failed")
	}
	if err := suspendConnectivityForManifest(ctx, compose, resolved); err != nil {
		return fmt.Errorf("suspend cross-application connectivity: %w", err)
	}
	runBestEffortDevelopmentRouteSuspension(term, func() error {
		return removeApplicationDevelopmentRoutesBeforeDown(ctx, compose, resolved, m)
	})
	if len(m.Exposures) > 0 {
		if err := stopManagedExposure(ctx, compose, m, files); err != nil {
			return err
		}
		term.Result("STOPPED", "managed-exposure", "application exposure provider stopped")
	}
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		return err
	}
	for _, instance := range registry.Instances {
		if standaloneProviderKind(instance.Provider.Kind) && instance.Scope == capability.ScopeApplication && instance.Ownership == capability.OwnershipBaseHarbor && instance.OwnerApplicationID == m.ApplicationID && instance.OwnerEnvironment == m.Environment {
			if err := retireStandaloneApplicationProvider(ctx, resolved, compose, instance, registry, out); err != nil {
				return fmt.Errorf("stop application-scoped provider: %w", err)
			}
			continue
		}
		if instance.Provider.Kind != capability.ProviderKeycloak || instance.Scope != capability.ScopeApplication || instance.Ownership != capability.OwnershipBaseHarbor || instance.OwnerApplicationID != m.ApplicationID || instance.OwnerEnvironment != m.Environment {
			continue
		}
		result, err := identityprovider.RetireKeycloakRuntime(ctx, compose, m, providerInstancePlacement(instance), resolved.TargetStateRoot, resolved.Target.Name)
		for _, item := range result.Retained {
			fmt.Fprintf(out, "Retained %s %s: %s\n", item.Resource.Kind, item.Resource.Name, item.Reason)
		}
		if err != nil {
			return fmt.Errorf("stop application-scoped Identity runtime: %w", err)
		}
	}
	if removed, err := destroyRepositoryWorkloadRuntime(ctx, compose, resolved, files); err != nil {
		return err
	} else if removed {
		term.Result("STOPPED", "workload", "repository workload containers and networks removed; application-owned volumes preserved")
	}
	if application.RequiresRuntimeBroker(m) {
		if err := stopRuntimeBroker(ctx, compose, m, files); err != nil {
			return err
		}
		term.Result("STOPPED", "runtime-broker", "application runtime broker stopped")
	}

	project := runtimeProject
	if application.HasApplicationScopedRuntimeServices(m) {
		if err := compose.DownProject(ctx, project, files.Compose, files.Env); err != nil {
			return err
		}
	}
	after, err := compose.InspectProjectResources(ctx, runtimeProject, application.ExpectedRuntimeResourcesForIdentity(m, runtimeProject, resourceProject))
	if err != nil {
		return fmt.Errorf("verify application down: %w", err)
	}
	if application.ResourceExists(after, "container") || application.ResourceExists(after, "network") {
		return errors.New("verify application down: container or network still exists")
	}
	for _, volume := range application.ExpectedPersistentRuntimeResourcesForProject(m, resourceProject) {
		if application.ResourceNamedExists(before, volume) && !application.ResourceNamedExists(after, volume) {
			return fmt.Errorf("verify application down: persistent volume %s was not preserved", volume.Name)
		}
	}
	if err := recordObservedDeployment(resolved, "stopped", false); err != nil {
		return fmt.Errorf("record stopped application state: %w", err)
	}
	term.Section("Application")
	term.Result("STOPPED", "application", "persistent data preserved")
	return nil
}

func runBestEffortDevelopmentRouteSuspension(term *cli.Terminal, suspend func() error) {
	if suspend == nil {
		return
	}
	if err := suspend(); err != nil {
		term.Warn(
			"development-routes",
			"canonical development-route reconciliation deferred; application shutdown will continue: "+err.Error(),
		)
	}
}

func removeApplicationDevelopmentRoutesBeforeDown(ctx context.Context, compose bhruntime.RuntimeProvider, resolved resolvedApplication, m application.Manifest) error {
	owner := "app/" + m.Name + "/" + m.Environment
	if err := removeApplicationGatewayOwners(ctx, compose, resolved, owner); err != nil {
		return fmt.Errorf("suspend canonical development routes before application down: %w", err)
	}
	return nil
}

func appDestroyCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "destroy",
		Summary: "Permanently remove an application and its exclusively owned data",
		// --uuid DEPLOYMENT-ID is accepted (0427-175): it is the only
		// unambiguous identity on a registry poisoned by two records claiming
		// one application_id, and the conflict message advertises exactly this
		// shape as the repair.
		Usage: "baha app setup destroy [NAME] [--uuid DEPLOYMENT-ID] [--yes]",
		Long:  "Permanently removes the application, its BaseHarbor-owned runtime resources, application data, credentials, recovery state and deployment registration. Exclusively app-owned Compose data volumes are removed too. Shared, foreign or ambiguously owned resources are preserved and reported. Use 'baha app down' to stop runtime services while preserving data. Provider changes and permanent data deletion require explicit approval of the current plan.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			ctx = withApplicationInput(ctx, runtimeInput)
			target, err := effectiveTarget(ctx)
			if err != nil {
				return err
			}
			if target.AccessProvider != "" && target.AccessProvider != "local" {
				return remoteApplicationDestroyCLI(ctx, target, args, out, errOut)
			}
			filtered, format, err := parseReadOutputArgs(args, "app destroy")
			if err != nil {
				return err
			}
			if format == outputJSON {
				ctx = machineNoninteractiveContext(ctx)
			}
			if handled, err := finishUninitializedRepositoryDestroy(ctx, target, filtered, format, out); handled || err != nil {
				return err
			}
			if format != outputJSON {
				if err := executeApplicationDestroyLifecycle(ctx, store, filtered, out, errOut); err != nil {
					return err
				}
				if containsExactArgument(filtered, "--yes") {
					refreshWorkstationHosts(ctx, target, out)
				}
				return nil
			}
			execution, err := newApplicationDestroyExecution(ctx, store, filtered, io.Discard, io.Discard)
			if err != nil {
				return err
			}
			if !execution.confirmed && !isRemoteApplication(execution.resolved) {
				if !execution.fullReset {
					_, plan, err := buildApplicationRuntimeRetirementPlan(ctx, execution.resolved)
					if err != nil {
						return err
					}
					return writeJSON(out, plan)
				}
				plan, err := buildApplicationDestructionPlan(ctx, execution.resolved, true)
				if err != nil {
					return err
				}
				return writeJSON(out, plan)
			}
			if err := executeApplicationDestroyLifecycle(ctx, store, filtered, io.Discard, io.Discard); err != nil {
				return err
			}
			if !execution.confirmed {
				return nil
			}
			refreshWorkstationHosts(ctx, target, errOut)
			result, err := applicationDestroyResult(execution.resolved, execution.fullReset)
			if err != nil {
				return err
			}
			if isApplicationStopMode(ctx) {
				result.Operation = "stop"
				result.State = "stopped"
				result.Detail = "Owned runtime retired; persistent data and recovery owner retained for reactivation."
			}
			return writeJSON(out, result)
		},
	}
}

func executeApplicationDestroyLifecycle(ctx context.Context, store application.Store, args []string, out, errOut io.Writer) error {
	execution, err := newApplicationDestroyExecution(ctx, store, args, out, errOut)
	if err != nil {
		return err
	}
	if isRemoteApplication(execution.resolved) {
		unlock, err := lockApplicationTargetLifecycle(execution.resolved, true)
		if err != nil {
			return err
		}
		defer unlock()
		runtime, intent, err := restoreRemoteApplication(ctx, execution.resolved)
		if err != nil {
			return err
		}
		if !execution.confirmed {
			if isApplicationStopMode(ctx) {
				fmt.Fprintln(out, "No changes were made. Re-run with --yes to stop the owned remote Application runtime while retaining its data.")
			} else {
				fmt.Fprintln(out, "No changes were made. Re-run with --yes to delete the owned remote Application runtime and data.")
			}
			return nil
		}
		plan, err := authorizeApplicationDestruction(ctx, execution.resolved, execution.fullReset, out)
		if err != nil {
			return err
		}
		if !execution.fullReset {
			if plan.Providers.Impact == nil {
				return runtimeMutationOwnerError()
			}
			if _, err := recordPendingApplicationRuntimeRetirementWithIntent(execution.resolved, *plan.Providers.Impact, intent); err != nil {
				return err
			}
		}
		if err := runtime.DestroyApplication(ctx, intent, execution.fullReset); err != nil {
			return err
		}
		// Keep the snapshot available through state cleanup; removing the
		// deployment record removes it together with the verified binding.
		execution.manifest = intent
		if !execution.fullReset {
			if err := application.ReleaseApplicationProviderReferencesAt(execution.resolved.TargetStateRoot, intent); err != nil {
				return err
			}
			return recordVerifiedApplicationRuntimeRetirement(execution.resolved, *plan.Providers.Impact, nil, plan.Materials)
		}
		if err := execution.removeApplicationState(); err != nil {
			return err
		}
		return recordApplicationAudit(ctx, execution.resolved, "destroy", "success", "ownership verified", "retained remote Application publication destroyed with owned cleanup verified")
	}
	// destroy takes priority over concurrent up/apply so it cannot be starved
	// by a continuous stream of writers on the same target.
	unlock, err := lockApplicationDestroyLifecycle(execution.resolved, execution.fullReset)
	if err != nil {
		return err
	}
	defer unlock()
	if execution.fullReset {
		completed, err := applicationDestroyAuditCompletesNoRecord(ctx, execution)
		if err != nil {
			return err
		}
		if completed {
			fmt.Fprintln(out, "Application already destroyed. No changes were made.")
			return nil
		}
	}
	if !execution.fullReset {
		return execution.retireRuntimePreservingData(ctx, out)
	}
	if neverDelivered, err := execution.verifyOwnershipWhenNoDeploymentRecord(ctx); err != nil {
		return err
	} else if neverDelivered {
		if !execution.confirmed {
			fmt.Fprintln(out, "No changes were made. Re-run with --yes to remove this never-deployed application and its local BaseHarbor state.")
			return nil
		}
		if err := authorizeApplicationOperation(ctx, "destroy", execution.resolved); err != nil {
			return err
		}
		if err := execution.assertSelectionResolvedIdentity(); err != nil {
			return err
		}
		if err := execution.removeApplicationState(); err != nil {
			return err
		}
		if err := recordApplicationAudit(ctx, execution.resolved, "destroy", "success", "never delivered; local state removed", "never-deployed application and its BaseHarbor registration were permanently removed"); err != nil {
			return err
		}
		// The never-delivered proof is an ownership witness until both the
		// full-reset cleanup and its durable success audit have completed. This
		// branch holds the Target-wide lifecycle lock because no deployment
		// record exists, so another registration cannot race this exact proof.
		if err := deployment.ConsumeNeverDeliveredProof(execution.resolved.DeploymentIdentity); err != nil {
			return fmt.Errorf("application was fully reset but never-delivered proof cleanup failed: %w", err)
		}
		removeEmptyNeverDeliveredDir(execution.resolved.TargetStateRoot, execution.resolved.DeploymentIdentity.ApplicationID)
		return nil
	}
	initialPlan, err := buildApplicationDestructionPlan(ctx, execution.resolved, true)
	if err != nil {
		return err
	}
	execution.incompleteInventory = initialPlan.IncompleteInventory
	if err := execution.runPreflight(ctx); err != nil {
		return err
	}
	if err := execution.renderDeletePlan(); err != nil {
		return err
	}
	if !execution.confirmed {
		fmt.Fprintln(out, "No changes were made. Re-run with --yes to permanently delete BaseHarbor-managed resources.")
		return nil
	}
	destructionPlan, err := authorizeApplicationDestruction(ctx, execution.resolved, true, out)
	if err != nil {
		return err
	}
	withdrawn := execution.resolved
	withdrawn.Manifest = applicationRuntimeRetirementIntent(execution.manifest)
	// Provider retirement is a separate shared-resource mutation. An incomplete
	// material/impact inventory must never retire providers merely because the
	// consumer union itself resolved; app-owned cleanup below still proceeds.
	retireProviders := applicationDestroyMayRetireProviders(destructionPlan)
	if retireProviders {
		// Validate supported ownership adapters before deleting application data.
		// The acknowledged plan remains the authority used below.
		if _, err := prepareApplicationProviderRetirement(ctx, withdrawn); err != nil {
			return err
		}
	}
	// Selector-vs-resolved identity guard. The repair deletes a directory, so
	// the path it took must be the path the operator selected. Fail closed on
	// drift HERE, in the resolve-and-authorize phase, BEFORE the runtime/route/
	// provider cleanup that follows (cleanupDevelopmentCanonicalRoutes,
	// destroyRuntimeResources, cleanupProviderState) and before the
	// DeploymentRecord removal in removeApplicationState — so a selection that
	// drifted onto another twin never removes a record the operator did not
	// address (0427-175). A check after the remove cannot prevent the loss.
	if err := execution.assertSelectionResolvedIdentity(); err != nil {
		return err
	}
	if !execution.incompleteInventory {
		// Plan and preflight are read-only. Repeat the ownership proof only
		// after exact destruction consent, while the target lifecycle lock is
		// held, then reclaim verified never-realized owners under the registry
		// store lock before any runtime or provider cleanup begins.
		if err := reconcileRetainedApplicationProviderOwnership(ctx, execution.resolved, true); err != nil {
			return err
		}
	}
	if err := execution.cleanupDevelopmentCanonicalRoutes(ctx); err != nil {
		return err
	}
	if err := execution.destroyRuntimeResources(ctx); err != nil {
		return err
	}
	if err := execution.cleanupProviderState(ctx); err != nil {
		return err
	}
	if retireProviders {
		if err := retireReleasedApplicationProviders(ctx, withdrawn, execution.compose, nil, destructionPlan.Providers, out); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(out, "Retained provider resources: impact inventory is incomplete; unverified resources were left running")
	}
	if err := execution.removeBrokerObservabilityNetwork(ctx); err != nil {
		return err
	}
	if err := execution.removeApplicationStateAfterRuntime(ctx); err != nil {
		return err
	}
	if !execution.incompleteInventory && retireProviders {
		registryPath := filepath.Join(execution.resolved.TargetStateRoot, "provider-registry.json")
		if _, registryErr := loadRequiredProviderRegistry(registryPath); registryErr == nil {
			return recordApplicationAudit(ctx, execution.resolved, "destroy", "success", "full cleanup verified", "all selected application runtime and provider resources removed; application state and deployment registration removed")
		} else if !errors.Is(registryErr, os.ErrNotExist) {
			return fmt.Errorf("verify application cleanup receipt: %w", registryErr)
		}
		// A missing registry does not retroactively fail the completed destroy,
		// but it cannot authorize a later no-op receipt either.
		return recordApplicationAudit(ctx, execution.resolved, "destroy", "success", "ownership verified", "BaseHarbor-owned application runtime resources and state removed")
	}
	if !execution.incompleteInventory || destructionPlan.unmaterializedApplyFallback {
		absent, verifyErr := applicationDestroyCurrentOwnersAbsent(ctx, execution.resolved)
		if verifyErr != nil && !errors.Is(verifyErr, os.ErrNotExist) {
			if !execution.incompleteInventory {
				return fmt.Errorf("verify application cleanup receipt: %w", verifyErr)
			}
		}
		if verifyErr == nil && absent {
			return recordApplicationAudit(ctx, execution.resolved, "destroy", "success", applicationDestroyReceiptVerification, applicationDestroyReceiptDetail)
		}
	}
	return recordApplicationAudit(ctx, execution.resolved, "destroy", "success", "ownership verified", "BaseHarbor-owned application runtime resources and state removed")
}

func parseDestroyArgs(args []string) (string, bool, bool, error) {
	var name string
	confirmed := false
	fullReset := true
	// The --uuid FLAG is consumed by extractApplicationEnvironment, but its bare
	// VALUE stays in the list it returns. Neither token may enter the positional
	// scan: the value would be taken for the application NAME (the wrong target
	// on a poisoned registry, 0427-175) and the flag would trip the unknown-
	// option branch. Drop the flag here and the value with it (the index skips
	// one). The selector itself is captured by extractApplicationUUID.
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--yes":
			confirmed = true
		case arg == "--uuid":
			i++
		case strings.HasPrefix(arg, "--uuid="):
		case strings.HasPrefix(arg, "-"):
			return "", false, false, usageError("unknown option "+arg, "Run 'baha app setup destroy --help' for available options.")
		default:
			if name != "" {
				return "", false, false, usageError("baha app setup destroy accepts at most one NAME", "Inside an application repository omit NAME.")
			}
			name = arg
		}
	}
	return name, confirmed, fullReset, nil
}

// removeEmptyNeverDeliveredDir uses the already resolved, proof-validated
// owner path. It removes only the directory after ConsumeNeverDeliveredProof
// has removed that owner's proof file.
func removeEmptyNeverDeliveredDir(targetStateRoot, applicationID string) {
	if targetStateRoot == "" || applicationID == "" {
		return
	}
	dir := filepath.Join(targetStateRoot, "never-delivered", applicationID)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return
	}
	_ = os.Remove(dir)
}

func openBaoDestroyScopeRequired(state openbao.State) (bool, error) {
	if !state.Initialized {
		return false, nil
	}
	if state.Sealed {
		return false, openbao.ErrSealed
	}
	return true, nil
}
