package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
)

const (
	applicationDestroyReceiptVerification = "application cleanup verified"
	applicationDestroyReceiptDetail       = "application state, exact runtime project, and app-scoped provider ownership were verified absent; shared or ambiguous Target providers were preserved"
)

// applicationDestroyAuditCompletesNoRecord accepts only a confirmed destroy
// receipt, a missing selected record, and a fresh exact owner/runtime scan.
// The receipt authorizes a no-op only; it never replaces current evidence.
func applicationDestroyAuditCompletesNoRecord(ctx context.Context, execution *applicationDestroyExecution) (bool, error) {
	if execution == nil || !execution.fullReset || !execution.confirmed {
		return false, nil
	}
	resolved := execution.resolved
	if resolved.DeploymentRecord != nil || resolved.IncompleteDeployment {
		// The repository resolver supplies a fresh UUID when no registration
		// exists. LoadDeploymentRecord on that UUID sees a missing deployment.json
		// as an incomplete file, so resolver state plus the complete Target
		// inventory below is the authoritative distinction between unregistered
		// and damaged deployment state.
		return false, nil
	}
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); err == nil || !errors.Is(err, os.ErrNotExist) {
		// A current, mismatched, or damaged one-shot proof is contradictory.
		return false, nil
	}
	events, err := evidence.Load(resolved.TargetStateRoot)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("verify prior application destroy audit: %w", err)
	}
	if !latestSuccessfulApplicationDestroyAudit(events, resolved) {
		return false, nil
	}
	return applicationDestroyCurrentOwnersAbsent(ctx, resolved)
}

// loadRequiredProviderRegistry reads and validates exactly one current
// registry file. RegistryStore.Load intentionally treats a missing file as a
// new empty registry, which is not sufficient authority for a destroy no-op.
func loadRequiredProviderRegistry(path string) (capability.Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return capability.Registry{}, fmt.Errorf("read provider registry: %w", err)
	}
	var registry capability.Registry
	if err := json.Unmarshal(data, &registry); err != nil {
		return capability.Registry{}, fmt.Errorf("decode provider registry: %w", err)
	}
	if err := registry.Validate(); err != nil {
		return capability.Registry{}, fmt.Errorf("validate provider registry: %w", err)
	}
	return registry, nil
}

// applicationDestroyCurrentOwnersAbsent is the read-only, current-state half
// of the retry proof. It checks the full selected Target namespace, the exact
// app identity and provider registry, and only the app's canonical runtime
// project. Detection and inventory errors remain failures, never empty scans.
func applicationDestroyCurrentOwnersAbsent(ctx context.Context, resolved resolvedApplication) (bool, error) {
	records, warnings, err := deployment.ListDeploymentsForDisplay(resolved.Target.Name)
	if err != nil {
		return false, fmt.Errorf("verify selected Target deployment inventory before destroy no-op: %w", err)
	}
	if len(warnings) != 0 {
		return false, fmt.Errorf("verify selected Target deployment inventory before destroy no-op: %w", warnings[0])
	}
	for _, record := range records {
		if record.Identity.ApplicationID == resolved.Manifest.ApplicationID ||
			(record.Identity.Application == resolved.Manifest.Name && record.Identity.Environment == resolved.Manifest.Environment) ||
			(record.Source.Repository != "" && filepath.Clean(record.Source.Repository) == filepath.Clean(resolved.RepositoryRoot)) {
			return false, nil
		}
	}
	registry, err := loadRequiredProviderRegistry(filepath.Join(resolved.TargetStateRoot, "provider-registry.json"))
	if err != nil {
		return false, fmt.Errorf("verify provider registry before destroy no-op: %w", err)
	}
	for _, binding := range registry.Bindings {
		if binding.ApplicationID == resolved.Manifest.ApplicationID &&
			(binding.Environment == "" || binding.Environment == resolved.Manifest.Environment) {
			return false, nil
		}
	}
	for _, instance := range registry.Instances {
		if instance.OwnerApplicationID == resolved.Manifest.ApplicationID ||
			(instance.OwnerApplication == resolved.Manifest.Name &&
				(instance.OwnerEnvironment == "" || instance.OwnerEnvironment == resolved.Manifest.Environment)) {
			return false, nil
		}
	}
	appState := filepath.Join(resolved.Store.Root, resolved.Manifest.Name)
	if _, err := os.Lstat(appState); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("verify application state before destroy no-op: %w", err)
	}
	provider, err := retainedProviderRuntimeForApplication(ctx, resolved)
	if err != nil {
		return false, fmt.Errorf("verify application runtime provider before destroy no-op: %w", err)
	}
	if provider == nil {
		return false, errors.New("verify application runtime provider before destroy no-op: provider is unavailable")
	}
	project := application.RuntimeFilesFor(resolved.Store, resolved.Manifest).Project
	resources, err := provider.ListOwnedProjectResources(ctx, project)
	if err != nil {
		return false, fmt.Errorf("verify exact application runtime project %s before destroy no-op: %w", project, err)
	}
	return len(resources) == 0, nil
}

func latestSuccessfulApplicationDestroyAudit(events []evidence.AuditEvent, resolved resolvedApplication) bool {
	var latest *evidence.AuditEvent
	for i := range events {
		event := &events[i]
		if event.Target == resolved.Target.Name &&
			event.Application == resolved.Manifest.Name &&
			event.Environment == resolved.Manifest.Environment {
			latest = event
		}
	}
	if latest == nil || latest.ApplicationID != resolved.Manifest.ApplicationID ||
		deployment.ValidateDeploymentID(latest.DeploymentID) != nil ||
		!validAuditOperationID(latest.ID) || !validAuditCorrelationID(latest.CorrelationID) {
		return false
	}
	if latest.Operation != "destroy" || latest.Outcome != "success" ||
		latest.LifecycleResult != "success" || latest.Ownership != "baseharbor" {
		return false
	}
	fullCleanup := latest.VerificationResult == "full cleanup verified" &&
		latest.Detail == "all selected application runtime and provider resources removed; application state and deployment registration removed"
	applicationCleanup := latest.VerificationResult == applicationDestroyReceiptVerification &&
		latest.Detail == applicationDestroyReceiptDetail
	return fullCleanup || applicationCleanup
}

func validAuditOperationID(value string) bool {
	if len(value) != 32 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validAuditCorrelationID(value string) bool {
	if len(value) != 24 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
