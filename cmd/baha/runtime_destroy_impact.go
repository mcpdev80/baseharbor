package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

// destroyPermanentDataLossWarning is the single permanent data-loss warning
// shared by every destructive destroy preview. Both the installation-wide
// destroy --all preview and the selected-Core control-plane destroy
// --delete-data preview surface this exact wording to operators and to JSON/MCP
// consumers through their effect text. The selected-Core preview without
// --delete-data selects no volume deletion and therefore omits this warning.
const destroyPermanentDataLossWarning = "Permanently deleted owned volume contents are permanently lost; retained credentials, keys and recovery owners cannot restore or recreate them."

// Destruction uses the existing impact-scope authority. This projection is
// deliberately incomplete until actual provider/consumer transitions are wired;
// it cannot report delivery, authentication or renewal continuity.
type runtimeDestroyImpact struct {
	Scope         application.ProviderImpactScope      `json:"scope"`
	All           bool                                 `json:"all"`
	Resources     []ownedDestroyResource               `json:"resources"`
	Preserved     []fullDestroyResult                  `json:"preserved"`
	RecoveryFiles []fullDestroyResult                  `json:"recovery_files_preserved,omitempty"`
	Core          []runtimeDestroyCoreImpact           `json:"core"`
	Effects       []application.OperationalConsequence `json:"effects"`
	LocalState    []application.ResourceLocation       `json:"local_state_selected_for_deletion"`
	Applications  []applicationDestructionPlan         `json:"application_resets"`
	Continuation  *installationDestroyContinuation     `json:"continuation,omitempty"`
	Discovery     []fullDestroyResult                  `json:"discovery,omitempty"`
}

type runtimeDestroyCoreImpact struct {
	Target          string                            `json:"target"`
	Project         string                            `json:"project"`
	Functions       []application.FunctionConsequence `json:"functions"`
	Materials       []application.MaterialConsequence `json:"materials"`
	RuntimeObserved bool                              `json:"runtime_observed"`
	Processes       []coreStopProcessObservation      `json:"observed_processes"`
}

func buildRuntimeDestroyImpact(ctx context.Context, plans []targetDestroyInventory, preserved []fullDestroyResult, all bool) (runtimeDestroyImpact, error) {
	p := runtimeDestroyImpact{All: all, Core: []runtimeDestroyCoreImpact{}, Preserved: preserved}
	_, report := withDestroyReport(ctx, all)
	recordDestroyPlan(context.WithValue(ctx, destroyReportContextKey{}, report), plans, preserved)
	p.Resources = report.Resources
	p.Preserved = report.Preserved
	for _, item := range preserved {
		if item.Resource == "external recovery file" && item.Status == "PRESERVED" {
			p.RecoveryFiles = append(p.RecoveryFiles, item)
		}
	}
	config, err := deployment.ConfigPath()
	if err != nil {
		return p, err
	}
	data, err := runtimeMutationOwnerBytes(config, true)
	if err != nil {
		return p, err
	}
	owners := map[string]string{config: runtimeMutationRevision(data)}
	zeroBytes(data)
	if all {
		_, targetDiscovery := discoverFullDestroyTargets(ctx)
		_, deploymentDiscovery := discoverFullDestroyDeployments(ctx)
		p.Discovery = append(targetDiscovery, deploymentDiscovery...)
		root, err := deployment.DataRoot()
		if err != nil {
			return p, err
		}
		p.LocalState = []application.ResourceLocation{{Owner: "installation", Kind: "path", Reference: root}, {Owner: "installation", Kind: "path", Reference: filepath.Dir(config)}}
	} else {
		for _, plan := range plans {
			root, err := targetRuntimeStateRoot(plan.Target)
			if err != nil {
				return p, err
			}
			p.LocalState = append(p.LocalState, application.ResourceLocation{Owner: "target/" + plan.Target.Name, Target: plan.Target.Name, Kind: "path", Reference: root})
		}
	}
	operation := "control-plane.destroy"
	if all {
		operation = "installation.destroy"
	}
	for _, plan := range plans {
		// Skip targets whose runtime state root no longer exists (e.g. after
		// 'app setup destroy --yes' already removed the target state). This prevents
		// ownership verification failures in deferred cleanup when the target state
		// has already been destroyed.
		if stateRoot, err := deployment.TargetStateRoot(plan.Target.Name); err == nil {
			if _, statErr := os.Stat(stateRoot); os.IsNotExist(statErr) {
				owners["unavailable-target/"+plan.Target.Name] = runtimeMutationRevision([]byte("target state root does not exist"))
				p.Preserved = append(p.Preserved, fullDestroyResult{Status: "PRESERVED", Target: plan.Target.Name, Resource: "target-runtime", Detail: "target state root does not exist; target already destroyed or never created"})
				continue
			}
		}
		if err := authorizeMCPOperation(ctx, operation, plan.Target.Name, "dev", "", ""); err != nil {
			return p, err
		}
		records, err := deployment.ListDeployments(plan.Target.Name)
		if err != nil {
			return p, invalidProviderConsumerInventory(err)
		}
		for _, record := range records {
			if err := authorizeMCPOperation(ctx, operation, plan.Target.Name, record.Identity.Environment, record.Identity.ApplicationID, ""); err != nil {
				return p, err
			}
			owners["deployment/"+record.Identity.DeploymentID] = runtimeMutationRevision(record)
			if all {
				if plan.InventoryError != "" {
					continue
				}
				root, err := targetDataRoot(plan.Target)
				if err != nil {
					return p, err
				}
				resolved, err := resolveRegisteredApplication(withTargetOverride(ctx, plan.Target.Name), plan.Target, root, record.Identity.Application, record.Identity.Environment, "destroy", "")
				if err != nil {
					return p, err
				}
				resolved.Manifest, err = resolveAppliedBackendSelection(resolved)
				if err != nil {
					return p, err
				}
				child, err := buildApplicationDestructionPlanForOperation(withTargetOverride(ctx, plan.Target.Name), resolved, true, "installation.destroy")
				if err != nil {
					return p, err
				}
				p.Applications = append(p.Applications, child)
			}
		}
		if plan.InventoryError != "" {
			// The exact unobservable condition is part of the consent revision;
			// an unavailable Target is retained, never guessed at or cleaned up.
			owners["unavailable-target/"+plan.Target.Name] = runtimeMutationRevision([]byte(plan.InventoryError))
			p.Preserved = append(p.Preserved, fullDestroyResult{Status: "PRESERVED", Target: plan.Target.Name, Resource: "target-runtime", Detail: "runtime could not be inventoried; runtime resources and Target retry state will be left untouched: " + plan.InventoryError})
			continue
		}
		root, err := targetRuntimeStateRoot(plan.Target)
		if err != nil {
			return p, err
		}
		if err := observeDestroyConsumerAuthority(ctx, operation, plan.Target, owners); err != nil {
			return p, err
		}
		if _, err := os.Lstat(filepath.Join(root, "compose.yaml")); err == nil {
			core, err := buildControlPlaneStopPlanForOperation(withTargetOverride(ctx, plan.Target.Name), operation)
			if err != nil {
				return p, err
			}
			// The stop projection's files are selected for deletion here. Never
			// reuse its retained-material or temporary-outage statements.
			for i := range core.Materials {
				core.Materials[i].After = application.MaterialDisposition{MaterialID: core.Materials[i].Before.ID, Disposition: "unknown"}
				core.Materials[i].Meaning = "Destruction selects owned runtime state for permanent deletion. External recovery locations shown separately are preserved. Exact deletion and all consumer consequences require post-execution verification."
			}
			core.Effects = nil
			for i := range core.Functions {
				core.Functions[i].Behavior = "Permanent destruction may remove required SQL, secret, certificate, identity and management access. No replacement, authentication bypass or renewal continuity is claimed; cached token/certificate validity and downstream effects remain unknown."
			}
			p.Core = append(p.Core, runtimeDestroyCoreImpact{Target: core.Target, Project: core.Project, Functions: core.Functions, Materials: core.Materials, RuntimeObserved: core.RuntimeObserved, Processes: core.ObservedProcesses})
			owners["core-observation/"+plan.Target.Name] = core.Scope.Owner.Revision
			for path, revision := range core.protected {
				owners[path] = revision
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return p, runtimeMutationOwnerError()
		}
	}
	effectAfter := "Permanently delete the displayed owned resources and selected local runtime state. Displayed OpenBao recovery files, source repositories and external application-owned data are preserved. No working secret delivery, login, leases, certificates, renewal or consumer reconfiguration is guaranteed."
	if all {
		effectAfter += " The installation scope also selects application deployments and installation configuration. " + destroyPermanentDataLossWarning
	}
	p.Effects = []application.OperationalConsequence{{Aspect: "permanent-destruction", Before: "Existing owned resources, registered consumers and retained protected state.", After: effectAfter, Evidence: "existing native ownership inventory; complete consumer transitions remain unverified"}}
	p.Scope, err = application.ComposeProviderImpactScope(application.ProviderScopeOwner{Owner: operation, Reference: config, Subject: operation, Destructive: true, Revision: runtimeDestroyImpactRevision(p, owners, destroyImpactTargets(plans))}, nil, false)
	return p, err
}

func destroyImpactTargets(plans []targetDestroyInventory) []deployment.ResolvedTarget {
	values := make([]deployment.ResolvedTarget, len(plans))
	for i := range plans {
		values[i] = plans[i].Target
	}
	return values
}

func authorizeRuntimeDestroyImpact(ctx context.Context, p runtimeDestroyImpact, requested bool, out io.Writer) (bool, error) {
	if report, ok := ctx.Value(destroyReportContextKey{}).(*destroyReport); ok {
		report.Impact = &p
	}
	if p.Scope.Destructive {
		labels := application.ProviderImpactConsentCatalog()
		fmt.Fprintln(out, labels.RuntimeDestroyImpactDestructive)
	} else {
		labels := application.ProviderImpactConsentCatalog()
		fmt.Fprintln(out, labels.RuntimeDestroyImpactNonDestructive)
	}
	if err := writeJSON(out, p); err != nil {
		return false, err
	}
	consent, err := invocationProviderChangeConsent(ctx)
	if err != nil {
		return false, err
	}
	in := applicationInput(ctx, runtimeInput)
	if consent == nil && !noInput(ctx) && in != nil && readerIsTerminal(in) {
		value, err := readProviderImpactAcknowledgements(bufio.NewReader(in), out, application.ProviderImpactPlan{PlanID: p.Scope.PlanID, Attention: p.Scope.Attention, ConfirmationsRequired: p.Scope.ConfirmationsRequired, Destructive: p.Scope.Destructive})
		if err != nil {
			return false, err
		}
		consent = &value
	}
	if consent == nil && !requested {
		fmt.Fprintln(out, "No changes were made. Supply the two current-plan acknowledgements and separate data-deletion consent to execute.")
		return false, nil
	}
	ack := application.ProviderChangeConsent{PlanID: p.Scope.PlanID}
	if consent != nil {
		ack = *consent
	}
	if err := application.ValidateProviderImpactScopeConsent(p.Scope, ack); err != nil {
		return false, runtimeDestroyImpactError(p, err)
	}
	if recorded, ok := ctx.Value(runtimeDestroyAcknowledgementKey{}).(*application.ProviderChangeConsent); ok {
		*recorded = ack
	}
	return true, nil
}

func runtimeDestroyImpactError(p runtimeDestroyImpact, err error) error {
	err = classifyProviderChangeConsent(err)
	var failure *machine.Error
	if errors.As(err, &failure) {
		failure.Details = p
	}
	return err
}
