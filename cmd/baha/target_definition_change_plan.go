package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

type targetDefinitionChangePlan struct {
	Name             string                               `json:"name"`
	Operation        string                               `json:"operation"`
	Scope            application.ProviderImpactScope      `json:"scope"`
	Functions        []application.FunctionConsequence    `json:"functions"`
	Materials        []application.MaterialConsequence    `json:"materials"`
	Effects          []application.OperationalConsequence `json:"effects"`
	RecoveryFile     string                               `json:"recovery_file"`
	SelectionBlocked bool                                 `json:"selection_blocked"`
	cfg              deployment.Config
	expected         []byte
	selection        []byte
	protected        map[string]string
	recovery         deployment.TargetDefinitionRecovery
}

// Configuration detachment changes access to existing owners, not their native
// processes or data. Unknown live consumer behavior is explicit and requires
// both scope acknowledgements; protected recovery is an actual selected action.
func buildTargetDefinitionChangePlan(ctx context.Context, name, recoveryFile string) (targetDefinitionChangePlan, error) {
	p := targetDefinitionChangePlan{Name: name, Operation: "detach", Functions: []application.FunctionConsequence{}, Materials: []application.MaterialConsequence{}, protected: map[string]string{}}
	if err := deployment.ValidateTargetName(name); err != nil {
		return p, err
	}
	if recoveryFile != "" {
		var err error
		recoveryFile, err = filepath.Abs(recoveryFile)
		if err != nil {
			return p, err
		}
	}
	operation := "target.delete"
	if recoveryFile != "" {
		operation = "target.create"
	}
	// Restoration cannot resolve a configuration entry that is deliberately
	// absent. Authorize the exact requested Target directly through the existing
	// machine permission authority, then authorize each retained consumer below.
	if err := authorizeMCPOperation(ctx, operation, name, "dev", "", ""); err != nil {
		return p, err
	}
	cfg, raw, err := deployment.LoadConfigForMutation()
	if err != nil {
		return p, err
	}
	p.cfg, p.expected = cfg, raw
	if recoveryFile == "" {
		p.recovery, err = deployment.TargetRecoveryFromConfig(raw, name)
		if err != nil {
			return p, err
		}
		p.RecoveryFile, err = p.recovery.OwnerPath()
	} else {
		p.Operation, p.RecoveryFile = "restore", recoveryFile
		p.recovery, err = deployment.LoadTargetDefinitionRecovery(recoveryFile, name)
		if err == nil {
			_, err = p.recovery.RestoreInto(cfg)
			// RestoreInto updates maps; capture fresh original config for apply.
			if err == nil {
				p.cfg, p.expected, err = deployment.LoadConfigForMutation()
			}
		}
	}
	if err != nil {
		return p, err
	}
	if tenant, scoped := tenancy.FromContext(ctx); scoped && (p.recovery.Definition.TenantID == "" || p.recovery.Definition.TenantID != tenant.TenantID) {
		return p, &machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "target_definition_tenant_owner_unverifiable", Message: "The original Target definition has no verified ownership for the requesting tenant.", Next: "Re-run as the tenant that owns the original Target definition, or restore its protected ownership record; the change never proceeds on unverifiable ownership."}
	}
	selectionPath, err := targetSelectionPath()
	if err != nil {
		return p, err
	}
	p.selection, err = runtimeMutationOwnerBytes(selectionPath, true)
	if err != nil {
		return p, err
	}
	active := strings.TrimSpace(string(p.selection))
	if detached, ok := targetSelectionDetached(p.selection); ok {
		p.SelectionBlocked = detached == name
	} else {
		if active != "" && deployment.ValidateTargetName(active) != nil {
			return p, runtimeMutationOwnerError()
		}
		p.SelectionBlocked = active == name || active == "" && (cfg.DefaultTarget == "" || cfg.DefaultTarget == name)
	}
	root, err := deployment.TargetStateRoot(name)
	if err != nil {
		return p, err
	}
	if _, statErr := os.Lstat(root); statErr == nil {
		materials, _, walkErr := observeOwnedProviderFiles("target/"+name, name, "target-definition", root)
		if walkErr != nil {
			return p, runtimeMutationOwnerError()
		}
		for _, m := range materials {
			if m.Location != nil && (filepath.Base(m.Location.Reference) == ".installation.lock" || filepath.Base(m.Location.Reference) == ".lifecycle.lock") {
				continue
			}
			disposition := application.MaterialDisposition{MaterialID: m.ID, Disposition: "unknown"}
			if m.Verified {
				data, err := runtimeMutationOwnerBytes(m.Location.Reference, false)
				if err != nil {
					return p, err
				}
				p.protected[m.Location.Reference] = runtimeMutationRevision(data)
				zeroBytes(data)
				disposition.Disposition, disposition.Destination, disposition.Supported = "retained", m.Location, true
			}
			p.Materials = append(p.Materials, application.MaterialConsequence{Before: m, After: disposition, Meaning: "Remains at the original Target owner. No runtime or data removal is selected. Configuration restoration is not verified service access, secret delivery, certificate renewal or authentication continuity."})
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return p, runtimeMutationOwnerError()
	}
	// A detached Target strands its deployment records: the one-installation-owner
	// seam fails closed on the now ownerless Target, so the records cannot be
	// resolved by `app destroy --uuid --yes` or `destroy --all` (which
	// lists them as SKIPPED) and no later operation reaches them. Refuse the detach
	// while collectable orphans are attached, naming them and the collect path. This
	// runs before the deployment-inventory loop (which fails closed on the same
	// ownerless Target) so the refusal names the orphans instead of a generic
	// inventory error. Visible refusal, never a silent removal.
	orphans, orphanErr := deployment.CollectableOrphans(name)
	if orphanErr != nil {
		return p, orphanErr
	}
	if len(orphans) > 0 {
		ids := make([]string, len(orphans))
		for i, record := range orphans {
			ids[i] = record.Identity.DeploymentID
		}
		missing := 0
		for _, record := range orphans {
			if !deployment.SourceAvailable(record.Source) {
				missing++
			}
		}
		message := "Target " + name + " has " + strconv.Itoa(len(orphans)) + " deployment record(s) that would become uncollectable on detach"
		if missing > 0 {
			message += " (" + strconv.Itoa(missing) + " with source repository unavailable)"
		}
		message += ": " + strings.Join(ids, ", ")
		message += ". Until a supported per-record recovery exists (see 0427-173) or the source repository is restored, no supported command collects these individual ownerless records; keep the Target definition attached for operator recovery. The installation-wide 'baha platform destroy' selects owned runtime resources and skips unregistered deployment state, so it does not collect valid ownerless records; restore the Target and let 'baha app setup destroy' run normally."
		return p, &machine.Error{
			Code:        machine.ErrorOwnershipAmbiguous,
			CauseCode:   "target_definition_collectable_orphans",
			Message:     message,
			Resource:    name,
			Next:        "Keep the Target definition attached: no supported command collects these individual ownerless records in this state. The authoritative Core installation owner of the Target must be restored (the one-installation-owner seam fails closed on an ownerless Target, so neither 'app destroy --uuid --yes' nor 'destroy --all' reaches the records) and, for the normal heal, the original source repository/manifest that owns each record must be available; once the Target owner and sources are restored, run 'baha app setup destroy' normally against the attached records. If the Core owner or source repository cannot be restored, there is no supported cleanup command and the records must stay attached for manual operator recovery.",
			Remediation: string(machine.RemediationOperatorReview),
			Cause:       deployment.ErrTargetDetachedWithOrphans,
		}
	}
	records, err := deployment.ListDeployments(name)
	if err != nil {
		return p, invalidProviderConsumerInventory(err)
	}
	for _, record := range records {
		if err := authorizeMCPOperation(ctx, operation, name, record.Identity.Environment, record.Identity.ApplicationID, ""); err != nil {
			return p, err
		}
		p.Functions = append(p.Functions, application.FunctionConsequence{Consumer: "deployment/" + record.Identity.DeploymentID, Function: "target-control-and-access", Required: true, Outcome: "unknown", Behavior: "The original workload, canonical intent and provider bindings remain at their existing owners. Removing/restoring the Target definition changes BaseHarbor's configured access route; native workload availability, reconnection and authentication are not inferred.", Evidence: "existing Target deployment owner"})
	}
	registry, err := (capability.RegistryStore{Path: filepath.Join(root, "provider-registry.json")}).Load()
	if err != nil {
		return p, invalidProviderConsumerInventory(err)
	}
	for _, binding := range registry.Bindings {
		if err := authorizeMCPOperation(ctx, operation, name, binding.Environment, binding.ApplicationID, ""); err != nil {
			return p, err
		}
		p.Functions = append(p.Functions, application.FunctionConsequence{Consumer: "application/" + binding.ApplicationID + "/" + binding.Environment, Function: string(binding.Resource.Kind), Via: []string{binding.ProviderInstanceID}, Required: true, Outcome: "unknown", Behavior: "The authoritative binding remains unchanged at this Target. Provider processes are not stopped, revoked, replaced or handed off. Current delivery, lease/token validity, renewal and consumer reconnection remain unverified.", Evidence: "existing provider binding"})
	}
	p.Functions = append(p.Functions, application.FunctionConsequence{Consumer: "management/" + name, Function: "configured-target-access", Outcome: "unknown", Behavior: "Detachment removes the configuration access route while preserving runtime, enrollment, TLS/OIDC/mTLS and operator recovery owners. Restoration reuses the original references only; live access and authentication require verification. No alternate access or unauthenticated fallback is selected.", Evidence: "existing protected Target definition and referenced access owner"})
	p.Effects = []application.OperationalConsequence{{Aspect: "target-definition-" + p.Operation, Before: "Existing Target configuration, provider/deployment owners and runtime resources.", After: "Only the selected configuration entry is detached or restored. Unrelated Targets and shared access definitions remain. Persist protected original-definition recovery before detachment; preserve all data and runtime resources. Block automatic Target selection when its chosen entry is detached. No data deletion, credential rotation, native teardown or automatic provider handoff.", Evidence: "exact configuration snapshot and existing state owners"}}
	configPath, err := deployment.ConfigPath()
	if err != nil {
		return p, err
	}
	if p.Operation == "restore" {
		data, err := runtimeMutationOwnerBytes(recoveryFile, false)
		if err != nil {
			return p, err
		}
		p.protected[recoveryFile] = runtimeMutationRevision(data)
		zeroBytes(data)
	}
	p.Scope, err = application.ComposeProviderImpactScope(application.ProviderScopeOwner{Owner: "target-definition", Reference: configPath, Subject: name, Revision: runtimeMutationRevision(struct {
		Plan      targetDefinitionChangePlan
		Config    []byte
		Selection []byte
		Protected map[string]string
	}{p, p.expected, p.selection, p.protected})}, nil, false)
	return p, err
}

func targetDefinitionChangeError(plan targetDefinitionChangePlan, err error) error {
	err = classifyProviderChangeConsent(err)
	var failure *machine.Error
	if errors.As(err, &failure) {
		failure.Details = plan
	}
	return err
}
