package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

type applicationDestructionPlan struct {
	Scope                       application.ProviderImpactScope      `json:"scope"`
	Providers                   application.ProviderPlan             `json:"providers"`
	Materials                   []application.ProviderMaterial       `json:"materials"`
	Effects                     []application.OperationalConsequence `json:"effects"`
	IncompleteInventory         bool                                 `json:"incomplete_inventory,omitempty"`
	unmaterializedApplyFallback bool
}

// Full reset and remote teardown use the same consequence authority as local
// retirement. Unknown remote material stays unknown; consent grants no ownership.
func buildApplicationDestructionPlan(ctx context.Context, resolved resolvedApplication, reset bool) (applicationDestructionPlan, error) {
	operation := "destroy"
	if isApplicationStopMode(ctx) {
		operation = "app.stop"
	} else if proof, ok := ctx.Value(installationApplicationScopeKey{}).(installationApplicationScope); ok && proof.Children[resolved.DeploymentIdentity.DeploymentID] != "" {
		if err := application.ValidateProviderImpactScopeConsent(proof.Scope, proof.Consent); err != nil {
			return applicationDestructionPlan{}, classifyProviderChangeConsent(err)
		}
		operation = "installation.destroy"
	}
	return buildApplicationDestructionPlanForOperation(ctx, resolved, reset, operation)
}

func buildApplicationDestructionPlanForOperation(ctx context.Context, resolved resolvedApplication, reset bool, operation string) (applicationDestructionPlan, error) {
	p := applicationDestructionPlan{}
	if err := authorizeApplicationOperation(ctx, operation, resolved); err != nil {
		return p, err
	}
	if err := revalidateApplicationProviderIntent(ctx, resolved); err != nil {
		return p, err
	}
	record, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
	if err != nil || record.Identity != resolved.DeploymentIdentity {
		return p, runtimeMutationOwnerError()
	}
	// A deployment that persisted a record, was observed as an unfinished-apply
	// state (the apply was recorded as running but never converged) and never
	// materialized its runtime has no canonical owner to verify through: the
	// retained application-scoped provider instances were registered but never
	// realized. A converged completion (e.g. a STOPPED deployment whose runtime was
	// removed after the stop, or a PARTIALLY materialized runtime) reaches a
	// converged state and retires through the shared/foreign provider retirement
	// authority. So only a genuine stuck/failed apply falls back to the incomplete
	// inventory recovery, which preserves shared, foreign and ambiguous resources
	// and completes only the verified app-owned cleanup. Converged records are
	// never misrouted through this recovery, even when their runtime is temporarily
	// absent.
	if reset && isStuckUnmaterializedApply(resolved, record) {
		plan, err := buildIncompleteInventoryDestructionPlan(resolved, record, operation)
		plan.unmaterializedApplyFallback = err == nil
		return plan, err
	}
	_, p.Providers, err = buildApplicationRuntimeRetirementPlan(ctx, resolved)
	if err != nil {
		if !reset || !isProviderConsumerInventoryError(err) {
			return p, err
		}
		return buildIncompleteInventoryDestructionPlan(resolved, record, operation)
	}
	root, err := deployment.DeploymentRoot(resolved.DeploymentIdentity)
	if err != nil {
		return p, err
	}
	p.Materials, _, err = observeOwnedProviderFiles(resolved.Manifest.ApplicationID, resolved.Target.Name, "deployment/"+record.Identity.DeploymentID, root)
	if err != nil {
		return p, err
	}
	config, err := deployment.ConfigPath()
	if err != nil {
		return p, err
	}
	configuration, err := runtimeMutationOwnerBytes(config, false)
	if err != nil {
		return p, err
	}
	defer zeroBytes(configuration)
	after := "Remove selected owned remote runtime containers; retain persistent data, protected publication, credentials and the deployment owner for retry/reactivation. Node data/access and recovery usability remain unverified."
	if reset {
		after = "Permanently delete exclusively app-owned runtime data and protected deployment state. Authored source, shared infrastructure, foreign resources and data with ambiguous ownership remain. No data handoff or continued application access is claimed; partial cleanup retains the existing owner for retry."
	}
	aspect := "application-destruction"
	if isApplicationStopMode(ctx) {
		aspect = "application-runtime-stop"
	}
	p.Effects = []application.OperationalConsequence{{Aspect: aspect, Before: "Selected deployment, actual provider bindings and protected recovery references.", After: after, Evidence: "canonical deployment owner and existing consumer union; complete material/access consequences remain unverified"}}
	leaves := []application.ProviderImpactPlan{}
	if p.Providers.Impact != nil {
		leaves = append(leaves, *p.Providers.Impact)
	}
	materialRevision, err := applicationImpactFileRevision(application.ProviderImpactObservation{Providers: map[string]application.ProviderImpactFact{
		record.Identity.DeploymentID: {Materials: p.Materials},
	}})
	if err != nil {
		return p, err
	}
	// Footprint quantities are runtime samples, not changed authority. The
	// shared impact plan ID already binds semantic provider/consumer effects.
	// Protected material content is bound separately without exposing digests.
	impactPlanID := ""
	if p.Providers.Impact != nil {
		impactPlanID = p.Providers.Impact.PlanID
	}
	p.Scope, err = application.ComposeProviderImpactScope(application.ProviderScopeOwner{Owner: "application-deployment", Subject: record.Identity.DeploymentID, Reference: filepath.Join(root, "deployment.json"), Destructive: reset, Revision: runtimeMutationRevision(struct {
		Record           deployment.DeploymentRecord
		ConfigRevision   string
		MaterialRevision string
		ImpactPlanID     string
		Effects          []application.OperationalConsequence
		Reset            bool
	}{record, runtimeMutationRevision(configuration), materialRevision, impactPlanID, p.Effects, reset})}, leaves, false)
	return p, err
}

// buildIncompleteInventoryDestructionPlan authorizes deletion of the exact
// selected application owner even if unrelated Target consumers are damaged.
// Its incomplete scope requires the strongest acknowledgement; shared provider
// retirement is deliberately omitted because the consumer set cannot be proven.
func buildIncompleteInventoryDestructionPlan(resolved resolvedApplication, record deployment.DeploymentRecord, operation string) (applicationDestructionPlan, error) {
	root, err := deployment.DeploymentRoot(resolved.DeploymentIdentity)
	if err != nil {
		return applicationDestructionPlan{}, err
	}
	p := applicationDestructionPlan{IncompleteInventory: true}
	p.Effects = []application.OperationalConsequence{{
		Aspect:   "application-destruction",
		Before:   "Selected deployment and its directly verifiable application-owned resources.",
		After:    "Delete the selected application and directly verifiable resources. Preserve shared, foreign and unclassifiable provider resources; those may need manual cleanup.",
		Evidence: "selected canonical deployment owner; Target-wide provider consumer inventory is incomplete",
	}}
	p.Scope, err = application.ComposeProviderImpactScope(application.ProviderScopeOwner{
		Owner: "application-deployment", Subject: record.Identity.DeploymentID,
		Reference: filepath.Join(root, "deployment.json"), Destructive: true,
		Revision: runtimeMutationRevision(struct {
			Record    deployment.DeploymentRecord
			Manifest  application.Manifest
			Operation string
		}{record, resolved.Manifest, operation}),
	}, nil, false)
	return p, err
}

func isProviderConsumerInventoryError(err error) bool {
	var classified *machine.Error
	return errors.As(err, &classified) && classified.CauseCode == "provider_consumer_inventory_invalid"
}

// isStuckUnmaterializedApply reports a failed/stuck apply: the deployment record
// carries an unfinished-apply observation (the apply was recorded as running but
// never marked ready) with neither compose nor env ever materialized. Only such an
// unfinished-apply observation has no canonical owner to verify, so it falls back
// to the incomplete-inventory recovery. Converged lifecycle states that are merely
// unready — e.g. a STOPPED deployment (apply finished, then stopped) whose runtime
// directory is absent after the stop, or a PARTIALLY materialized runtime — retire
// through the normal union plan and are therefore NOT misrouted here.
func isStuckUnmaterializedApply(resolved resolvedApplication, record deployment.DeploymentRecord) bool {
	if record.Observed.State == "" || record.Observed.Ready {
		return false
	}
	// Require an unfinished-apply observation. Converged lifecycle states that are
	// merely unready (e.g. a STOPPED deployment whose runtime was removed after the
	// stop, or a PARTIALLY materialized runtime) retire through the normal union
	// plan and must NOT be misrouted through the incomplete-inventory recovery.
	if !unfinishedApplyState(record.Observed.State) {
		return false
	}
	// An explicitly present canonical applied dimension is authoritative over
	// the legacy mirror. In particular, an empty applied release means that an
	// intent-only apply (W128) must continue through normal owner reconciliation.
	if applied, present := record.References[deployment.ReferenceApplied]; present {
		if applied == nil || strings.TrimSpace(applied.Release) == "" {
			return false
		}
	} else {
		// Modern records may contain other canonical dimensions (intended and
		// observed) without an applied dimension. In that case the missing
		// canonical applied value also overrides any stale legacy mirror.
		if len(record.References) != 0 || strings.TrimSpace(record.Applied.LastAppliedRef) == "" {
			return false
		}
	}
	rtFiles := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
	_, composeErr := os.Stat(rtFiles.Compose)
	_, envErr := os.Stat(rtFiles.Env)
	return errors.Is(composeErr, os.ErrNotExist) && errors.Is(envErr, os.ErrNotExist)
}

// unfinishedApplyState reports whether an observed lifecycle state describes an
// apply that was recorded as running but never converged to a realized runtime.
// The apply lifecycle only writes these states while an apply is in flight or has
// aborted without realizing the runtime. Converged lifecycle states ("ready",
// "running", "stopped", "retiring", "runtime-retired", "created", ...) and the
// init/restore "configured" state are intentionally excluded: they converge
// through the normal plan even when the runtime directory is temporarily absent.
func unfinishedApplyState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "applying", "pending", "failed", "incomplete", "partial":
		return true
	default:
		return false
	}
}

func authorizeApplicationDestruction(ctx context.Context, resolved resolvedApplication, reset bool, out io.Writer) (applicationDestructionPlan, error) {
	p, err := buildApplicationDestructionPlan(ctx, resolved, reset)
	if err != nil {
		return p, err
	}
	if out == nil {
		out = io.Discard
	}
	if err := printApplicationDestructionSummary(out, resolved, p, reset); err != nil {
		return p, err
	}
	consent, err := invocationProviderChangeConsent(ctx)
	if err != nil {
		return p, err
	}
	if delegated, present, err := delegatedInstallationApplicationConsent(ctx, p, reset); present {
		if err != nil {
			return p, applicationDestructionAuthorizationError(p, err)
		}
		consent = delegated
	}
	in := applicationInput(ctx, nil)
	if consent == nil && !noInput(ctx) && in != nil && readerIsTerminal(in) {
		ack, err := readProviderApplyAcknowledgement(bufio.NewReader(in), out, application.ProviderImpactPlan{PlanID: p.Scope.PlanID, Attention: p.Scope.Attention, ConfirmationsRequired: p.Scope.ConfirmationsRequired, Destructive: p.Scope.Destructive})
		if err != nil {
			return p, err
		}
		consent = &ack
	}
	ack := application.ProviderChangeConsent{PlanID: p.Scope.PlanID}
	if consent != nil {
		ack = *consent
	}
	if err := application.ValidateProviderImpactScopeConsent(p.Scope, ack); err != nil {
		return p, applicationDestructionAuthorizationError(p, err)
	}
	current, err := buildApplicationDestructionPlan(ctx, resolved, reset)
	if err != nil {
		return p, err
	}
	if current.Scope.PlanID != p.Scope.PlanID {
		return current, applicationDestructionAuthorizationError(current, &application.ProviderChangeError{Code: "stale-impact-consent"})
	}
	return p, nil
}

func printApplicationDestructionSummary(out io.Writer, resolved resolvedApplication, plan applicationDestructionPlan, reset bool) error {
	operation := "Stop"
	if reset {
		operation = "Destroy"
	}
	fmt.Fprintf(out, "\n%s application %s on Target %s\n", operation, resolved.Manifest.Name, resolved.Target.Name)
	if plan.IncompleteInventory {
		fmt.Fprintln(out, "  WARNING: Target provider inventory is damaged. Only directly verifiable application resources will be removed; shared or unclear resources will be retained.")
	}
	if plan.Providers.Impact != nil {
		groups := map[string]map[string]bool{}
		for _, impact := range plan.Providers.Impact.Impacts {
			action := providerActionLabel(impact.Operation)
			if groups[action] == nil {
				groups[action] = map[string]bool{}
			}
			if len(impact.Functions) == 0 {
				groups[action][impact.InstanceID] = true
				continue
			}
			for _, function := range impact.Functions {
				groups[action][providerFunctionLabel(function.Function)] = true
			}
		}
		actions := make([]string, 0, len(groups))
		for action := range groups {
			actions = append(actions, action)
		}
		sort.Strings(actions)
		for _, action := range actions {
			services := make([]string, 0, len(groups[action]))
			for service := range groups[action] {
				services = append(services, service)
			}
			sort.Strings(services)
			fmt.Fprintf(out, "  %s providers: %s\n", action, strings.Join(services, ", "))
		}
	}
	if reset {
		fmt.Fprintln(out, "  App-owned data: permanently deleted when ownership is verified")
		fmt.Fprintln(out, "  Shared, foreign or unknown data: kept")
	} else {
		fmt.Fprintln(out, "  App data: preserved for reactivation")
	}
	if !plan.Scope.Complete {
		fmt.Fprintln(out, "  Inventory: incomplete; unverified resources are left untouched")
	}
	return nil
}

func applicationDestructionAuthorizationError(plan applicationDestructionPlan, err error) error {
	classified := applicationDestructionPlanError(plan, err)
	var failure *machine.Error
	if errors.As(classified, &failure) && failure.CauseCode == "impact-confirmation-required" {
		failure.Next = "No changes were made. Run baha app setup destroy NAME --yes in an interactive terminal, review the short plan and confirm once."
	}
	return classified
}

func applicationDestructionPlanError(p applicationDestructionPlan, err error) error {
	classified := classifyProviderChangeConsent(err)
	var failure *machine.Error
	if errors.As(classified, &failure) {
		failure.Details = p
	}
	return classified
}
