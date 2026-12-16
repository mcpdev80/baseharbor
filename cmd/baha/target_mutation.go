package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

type machineTargetCreateInput struct {
	RecoveryFile          string                             `json:"recovery_file,omitempty"`
	ProviderChangeConsent *application.ProviderChangeConsent `json:"provider_change_consent,omitempty"`
	DockerEndpoint        string                             `json:"docker_endpoint,omitempty"`
	DockerContext         string                             `json:"docker_context,omitempty"`
	DockerMode            string                             `json:"docker_mode,omitempty"`
	Name                  string                             `json:"name"`
	TenantID              string                             `json:"tenant_id,omitempty"`
	UID                   string                             `json:"uid,omitempty"`
	RuntimeProvider       string                             `json:"runtime_provider"`
	AccessProvider        string                             `json:"access_provider,omitempty"`
	Access                string                             `json:"access"`
	Reference             string                             `json:"reference"`
	Scope                 string                             `json:"scope,omitempty"`
	Default               bool                               `json:"default,omitempty"`
	DeploymentPolicy      *deployment.TargetDeploymentPolicy `json:"deployment_policy,omitempty"`
}
type targetMutationResult struct {
	RecoveryFile         string                                 `json:"recovery_file,omitempty"`
	ProviderChangeResult *application.ProviderImpactScopeResult `json:"provider_change_result,omitempty"`
	RetainedMaterials    []application.MaterialOutcome          `json:"retained_materials,omitempty"`
	ContractVersion      string                                 `json:"contract_version"`
	Name                 string                                 `json:"name"`
	Created              bool                                   `json:"created,omitempty"`
	Deleted              bool                                   `json:"deleted,omitempty"`
}

// A local access definition is one host-wide management Core identity, not an
// isolated Core per Target name. The caller keeps existing access untouched.
func targetAccessConflictError(name string) error {
	if name == "local" {
		return fmt.Errorf("access %q already exists with different provider/reference; local access is one shared Core per host, not an isolated Core per Target. Run 'baha target list' and reuse the existing local access without changing its identity, or use 'baha platform node add' to enroll a separate remote Docker/Podman host", name)
	}
	return fmt.Errorf("access %q already exists with different provider/reference", name)
}

func createTargetDefinition(ctx context.Context, input machineTargetCreateInput) (targetMutationResult, error) {
	if input.RecoveryFile != "" {
		if input.RuntimeProvider != "" || input.AccessProvider != "" || input.Access != "" || input.Reference != "" || input.TenantID != "" || input.Scope != "" || input.Default || input.DockerEndpoint != "" || input.DockerContext != "" || input.DockerMode != "" || input.DeploymentPolicy != nil {
			return targetMutationResult{}, errors.New("Target recovery cannot override original runtime, access, authentication or recovery references")
		}
		if input.ProviderChangeConsent != nil {
			ctx = withProviderChangeConsent(ctx, input.ProviderChangeConsent)
		}
		return changeTargetDefinition(ctx, input.Name, input.RecoveryFile, nil)
	}
	name := strings.TrimSpace(input.Name)
	if err := deployment.ValidateTargetName(name); err != nil {
		return targetMutationResult{}, err
	}
	if first, err := authorizeFirstLocalTarget(ctx, name, input); err != nil || first {
		if err != nil {
			return targetMutationResult{}, err
		}
		return saveNewTargetDefinition(name, input, createFirstLocalTarget)
	}
	if err := authorizeTargetCreation(ctx, name); err != nil {
		return targetMutationResult{}, err
	}
	return saveNewTargetDefinition(name, input, createOperatorTarget)
}

type targetCreationMode int

const (
	createOperatorTarget targetCreationMode = iota
	createFirstWorkstationTarget
	createFirstLocalTarget
)

func authorizeFirstLocalTarget(ctx context.Context, name string, input machineTargetCreateInput) (bool, error) {
	if input.Reference != "local" || (input.AccessProvider != "" && input.AccessProvider != "local") ||
		(input.RuntimeProvider != "docker" && input.RuntimeProvider != "podman") || input.UID != "" ||
		input.TenantID != "" || input.DeploymentPolicy != nil || input.DockerContext != "" ||
		input.DockerEndpoint != "" || input.DockerMode != "" {
		return false, nil
	}
	target := deployment.ResolvedTarget{Name: name, AccessProvider: "local", RuntimeProvider: input.RuntimeProvider}
	eligible, err := localCoreBeforeOperatorSetup(ctx, target)
	if err != nil || !eligible {
		return false, err
	}
	cfg, err := deployment.ReadConfig()
	if err != nil || len(cfg.Targets) != 0 {
		return false, err
	}
	configPath, err := deployment.ConfigPath()
	if err != nil {
		return false, err
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		return false, err
	}
	if err := inspectLocalBootstrapRoot(root); err != nil {
		return false, err
	}
	if _, err := coreinstallation.Load(root); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	operation, _ := machine.OperationByID("target.create")
	request := operatorauth.AuthorizationRequest{Operation: operation, Context: machine.OperationContext{Target: name, Resource: configPath}}
	grant, err := operatorauth.CheckFirstLocalTargetGrant(request, func() error { return verifyLocalBootstrapRuntime(ctx, target, true) })
	if err != nil {
		return false, localRuntimeAuthorityUnavailable(err)
	}
	_, err = operatorauth.AuthorizeMachineOperationWithLocalGrant(ctx, request, grant)
	return err == nil, err
}

func saveNewTargetDefinition(name string, input machineTargetCreateInput, mode targetCreationMode) (targetMutationResult, error) {
	runtimeProvider, accessProvider, accessName, reference, scope, makeDefault := strings.TrimSpace(input.RuntimeProvider), strings.TrimSpace(input.AccessProvider), strings.TrimSpace(input.Access), strings.TrimSpace(input.Reference), strings.TrimSpace(input.Scope), input.Default
	if runtimeProvider == "" || accessName == "" || reference == "" {
		return targetMutationResult{}, machine.Wrap(machine.ErrorValidationFailed, fmt.Errorf("runtime provider, access and reference are required"), "Provide explicit target configuration.", false)
	}
	if accessProvider == "" {
		if reference == "local" {
			accessProvider = "local"
		} else {
			return targetMutationResult{}, machine.Wrap(machine.ErrorValidationFailed, fmt.Errorf("non-local target requires an access provider"), "Select a configured target access provider.", false)
		}
	}
	cfg, expected, err := deployment.LoadConfigForMutation()
	if err != nil {
		return targetMutationResult{}, err
	}
	if (mode != createOperatorTarget && len(cfg.Targets) != 0) || (mode == createFirstWorkstationTarget && !makeDefault) {
		return targetMutationResult{}, deployment.ErrConfigurationChanged
	}
	if _, exists := cfg.Targets[name]; exists {
		return targetMutationResult{}, machine.Wrap(machine.ErrorInternal, fmt.Errorf("target %q already exists", name), "Run baha target list to inspect existing targets, or choose another target name.", false)
	}
	// Stable target identity: resolve a fresh UID for the new Target and reject
	// a collision against any UID already held by another Target. The name stays
	// addressable; the UID is the canonical system key. No data moves on disk —
	// only the written definition carries the UID. The UID is distinct from
	// TenantID (Core installation ownership): this field stays its ownership path.
	uids, err := deployment.ResolveTargetUIDs(cfg)
	if err != nil {
		return targetMutationResult{}, machine.Wrap(machine.ErrorValidationFailed, err, "Resolve stable Target identities.", false)
	}
	if deployment.CheckTargetUIDCollision(uids, name, strings.TrimSpace(input.UID)) {
		return targetMutationResult{}, machine.Wrap(machine.ErrorConflict, deployment.ErrTargetUIDCollision, "Choose a distinct Target UID.", false)
	}
	uid, created, err := deployment.MigrateTargetUID(deployment.TargetDefinition{TargetUID: strings.TrimSpace(input.UID)})
	if err != nil {
		return targetMutationResult{}, machine.Wrap(machine.ErrorValidationFailed, err, "Validate stable Target UID.", false)
	}
	if created {
		input.UID = uid
	}
	if existing, exists := cfg.Access[accessName]; exists {
		if existing.Provider != accessProvider || existing.Reference != reference {
			return targetMutationResult{}, targetAccessConflictError(accessName)
		}
	} else {
		cfg.Access[accessName] = deployment.AccessDefinition{Provider: accessProvider, Reference: reference}
	}
	cfg.Targets[name] = deployment.TargetDefinition{
		TargetUID:        strings.ToLower(strings.TrimSpace(input.UID)),
		TenantID:         strings.TrimSpace(input.TenantID),
		Runtime:          deployment.RuntimeDefinition{Provider: runtimeProvider, DockerEndpoint: strings.TrimSpace(input.DockerEndpoint), DockerContext: strings.TrimSpace(input.DockerContext), DockerMode: strings.TrimSpace(input.DockerMode)},
		Access:           deployment.TargetAccess{Reference: accessName},
		Scope:            scope,
		DeploymentPolicy: input.DeploymentPolicy,
	}
	if makeDefault {
		cfg.DefaultTarget = name
	}
	if err := cfg.SaveExpected(expected); err != nil {
		return targetMutationResult{}, err
	}
	return targetMutationResult{ContractVersion: machine.ContractVersion, Name: name, Created: true}, nil
}
func deleteTargetDefinition(ctx context.Context, name string) (targetMutationResult, error) {
	return changeTargetDefinition(ctx, name, "", nil)
}
