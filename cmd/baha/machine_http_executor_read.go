package main

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/orgconfig"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

func (e *bahaMachineExecutor) executeHTTPRead(
	ctx context.Context,
	operationID string,
	operationContext machine.OperationContext,
	raw json.RawMessage,
) (any, error) {
	switch operationID {
	case "control-plane.status":
		if err := decodeHTTPInput(raw, &struct{}{}); err != nil {
			return nil, err
		}
		return inspectControlPlane(withTargetOverride(ctx, operationContext.Target))
	case "control-plane.doctor":
		if err := decodeHTTPInput(raw, &struct{}{}); err != nil {
			return nil, err
		}
		return inspectControlPlaneDoctor(withTargetOverride(ctx, operationContext.Target))
	case "operator.identity":
		if err := decodeHTTPInput(raw, &struct{}{}); err != nil {
			return nil, err
		}
		return inspectOperatorIdentity(withTargetOverride(ctx, operationContext.Target), operationContext.Environment)
	case "workspace.list":
		if err := decodeHTTPInput(raw, &struct{}{}); err != nil {
			return nil, err
		}
		return collectMachineWorkspaceList()
	case "target":
		return executeHTTPTarget(ctx, operationContext, raw)
	case "target.list":
		if err := decodeHTTPInput(raw, &struct{}{}); err != nil {
			return nil, err
		}
		return collectMachineTargetList(ctx)
	case "app.list":
		return executeHTTPApplicationList(ctx, operationContext, raw)
	case "app.attach.inspect":
		return e.executeHTTPRepositoryAttachment(ctx, operationContext, raw)
	case "inspect":
		return executeHTTPInspect(ctx, operationContext, raw)
	case "workspace.resolve", "workspace.status":
		return executeHTTPWorkspaceRead(ctx, operationID, operationContext, raw)
	case "runtime.capabilities", "runtime.list", "runtime.inspect", "runtime.metrics":
		return executeHTTPRuntimeExplorerRead(ctx, operationID, operationContext, raw)
	case "plan", "status", "doctor", "observe", "evidence", "app.preflight":
		return e.executeHTTPApplicationRead(ctx, operationID, operationContext, raw)
	case "provider.list", "provider.inspect", "provider.verify":
		return executeHTTPProviderRead(ctx, operationID, raw)
	case "organization.inspect", "organization.check":
		return executeHTTPOrganizationRead(ctx, operationID, operationContext, raw)
	case "policy.check", "policy.explain":
		return e.executeHTTPPolicyRead(ctx, operationID, operationContext, raw)
	default:
		return nil, machine.NewError(machine.ErrorUnsupported, "Unsupported read operation.", "Use machine discovery.", false)
	}
}

func (e *bahaMachineExecutor) executeHTTPRepositoryAttachment(ctx context.Context, selected machine.OperationContext, raw json.RawMessage) (repositoryAttachmentResult, error) {
	var selector repositoryAttachment
	if err := decodeHTTPInput(raw, &selector); err != nil {
		return repositoryAttachmentResult{}, err
	}
	if err := validateRepositoryAttachmentSelector(selected.Target, selector); err != nil {
		return repositoryAttachmentResult{}, machine.Wrap(machine.ErrorValidationFailed, err,
			"Send the explicit owning Target, application identity and environment.", false)
	}
	if selected.Application != selector.ApplicationID || selected.Environment != selector.Environment {
		return repositoryAttachmentResult{}, machine.NewError(machine.ErrorPolicyDenied,
			"Attachment input differs from the authorized application identity or environment.",
			"Use the exact application ID and environment in the request scope.", false)
	}
	if _, _, err := e.ManagementInstallation(ctx); err != nil {
		return repositoryAttachmentResult{}, machine.Wrap(machine.ErrorPolicyDenied, err,
			"Connect to the authenticated owning Core.", false)
	}
	ctx = withTargetOverride(ctx, selected.Target)
	target, err := effectiveTarget(ctx)
	if err != nil {
		return repositoryAttachmentResult{}, err
	}
	if target.Name != selected.Target {
		return repositoryAttachmentResult{}, machine.NewError(machine.ErrorPolicyDenied,
			"Attachment Target differs from the authorized Target.", "Use the exact owning Target.", false)
	}
	if _, _, err := applicationCoreTarget(ctx); err != nil {
		return repositoryAttachmentResult{}, err
	}
	if err := authorizeHTTPRepositoryAttachment(ctx, target, selector); err != nil {
		return repositoryAttachmentResult{}, err
	}
	return readRepositoryAttachment(target, selector)
}

func authorizeHTTPRepositoryAttachment(ctx context.Context, target deployment.ResolvedTarget, selector repositoryAttachment) error {
	principal, authenticated := operatorauth.PrincipalFromContext(ctx)
	if !authenticated || principal.IssuerVerified || !slices.Contains(principal.Methods, "workstation-mtls") {
		return authorizeRepositoryAttachment(ctx, target, selector, "")
	}
	// The HTTPS workstation middleware verifies certificate ownership and
	// revocation and installs the bound device membership. The common policy
	// still checks the exact Target tenant and limits the device to dev.
	tenant, scoped := tenancy.FromContext(ctx)
	if principal.Assurance != "verified-mutual-tls" || !scoped || target.TenantID == "" ||
		tenant.TenantID != target.TenantID || tenant.ExternalIdentityID != "workstation/"+principal.Subject {
		return machine.NewError(machine.ErrorPolicyDenied, "The workstation does not belong to the owning Core Target tenant.",
			"Use a workstation enrolled on the owning Core.", false)
	}
	return authorizeRepositoryAttachmentScope(ctx, target, selector, "")
}

func executeHTTPApplicationList(ctx context.Context, operationContext machine.OperationContext, raw json.RawMessage) (any, error) {
	var input machineApplicationListInput
	if err := decodeHTTPInput(raw, &input); err != nil {
		return nil, err
	}
	var err error
	input.Target, err = bindHTTPSelector("target", operationContext.Target, input.Target)
	if err != nil {
		return nil, err
	}
	input.Environment, err = bindHTTPSelector("environment", operationContext.Environment, input.Environment)
	if err != nil {
		return nil, err
	}
	return collectMachineApplicationList(withTargetOverride(ctx, input.Target), input)
}

func executeHTTPTarget(ctx context.Context, operationContext machine.OperationContext, raw json.RawMessage) (any, error) {
	var input machineTargetInput
	if err := decodeHTTPInput(raw, &input); err != nil {
		return nil, err
	}
	target, err := bindHTTPSelector("target", operationContext.Target, input.Target)
	if err != nil {
		return nil, err
	}
	return collectTargetInspection(withTargetOverride(ctx, target))
}

func executeHTTPInspect(ctx context.Context, operationContext machine.OperationContext, raw json.RawMessage) (any, error) {
	var input machineInspectInput
	if err := decodeHTTPInput(raw, &input); err != nil {
		return nil, err
	}
	path := strings.TrimSpace(input.Path)
	if operationContext.Workspace != "" {
		var err error
		path, err = bindHTTPSelector("workspace", operationContext.Workspace, path)
		if err != nil {
			return nil, err
		}
	}
	if path == "" {
		path = "."
	}
	return inspectRepositorySource(ctx, path, nil)
}

func executeHTTPWorkspaceRead(ctx context.Context, operationID string, operationContext machine.OperationContext, raw json.RawMessage) (any, error) {
	var manifestInput struct {
		Manifest string `json:"manifest,omitempty"`
		Fetch    bool   `json:"fetch,omitempty"`
	}
	if err := decodeHTTPInput(raw, &manifestInput); err != nil {
		return nil, err
	}
	manifestPath, err := bindHTTPSelector("workspace", operationContext.Workspace, manifestInput.Manifest)
	if err != nil {
		return nil, err
	}
	manifestPath, manifest, err := resolveWorkspaceManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	model, _, err := development.LoadSourceModel(manifestPath)
	if err != nil {
		return nil, err
	}
	mapping, _, err := development.LoadWorkspaceMapping(manifestPath, manifest.Name)
	if err != nil {
		return nil, err
	}
	if operationID == "workspace.resolve" {
		return development.ResolveWorkspace(manifestPath, model, mapping)
	}
	return development.InspectWorkspaceGit(ctx, model, mapping, manifestInput.Fetch)
}

func (e *bahaMachineExecutor) executeHTTPApplicationRead(ctx context.Context, operationID string, operationContext machine.OperationContext, raw json.RawMessage) (any, error) {
	var input machineApplicationInput
	if err := decodeHTTPInput(raw, &input); err != nil {
		return nil, err
	}
	if err := bindHTTPApplicationInput(operationContext, &input); err != nil {
		return nil, err
	}
	ctx = withTargetOverride(ctx, input.Target)
	args := machineApplicationArgs(input.Name, input.Environment)

	switch operationID {
	case "plan":
		resolved, err := resolveApplication(ctx, e.store, args, "plan")
		if err != nil {
			return nil, err
		}
		return buildResolvedApplicationPlan(ctx, resolved)
	case "status":
		return collectApplicationStatusResult(ctx, e.store, args)
	case "doctor":
		return collectApplicationDoctor(ctx, e.store, args)
	case "app.preflight":
		resolved, err := resolveApplication(ctx, e.store, args, "preflight")
		if err != nil {
			return nil, err
		}
		result, err := collectApplicationPreflight(ctx, resolved, io.Discard, io.Discard)
		if err != nil {
			if len(result.Checks) == 0 {
				return nil, err
			}
			return result, nil
		}
		return result, err
	case "observe":
		status, err := collectApplicationStatusResult(ctx, e.store, args)
		if err != nil {
			return nil, err
		}
		doctor, err := collectApplicationDoctor(ctx, e.store, args)
		if err != nil {
			return nil, err
		}
		return machineObserveResult{
			ContractVersion: machine.ContractVersion,
			Target:          status.Target,
			Application:     status.Application,
			Environment:     status.Environment,
			Status:          status,
			Doctor:          doctor,
		}, nil
	case "evidence":
		return collectApplicationEvidence(ctx, e.store, machineApplicationArgs(input.Name, ""), strings.TrimSpace(input.Environment))
	default:
		return nil, machine.NewError(machine.ErrorUnsupported, "Unsupported application read operation.", "Use machine discovery.", false)
	}
}

func executeHTTPProviderRead(ctx context.Context, operationID string, raw json.RawMessage) (any, error) {
	switch operationID {
	case "provider.list":
		if err := decodeHTTPInput(raw, &struct{}{}); err != nil {
			return nil, err
		}
		items, err := application.ListExternalProviders()
		if err != nil {
			return nil, err
		}
		return normalizedProviderList(items), nil
	case "provider.inspect", "provider.verify":
		var input machineProviderIDInput
		if err := decodeHTTPInput(raw, &input); err != nil {
			return nil, err
		}
		if operationID == "provider.inspect" {
			return application.InspectExternalProvider(strings.TrimSpace(input.ID))
		}
		return application.VerifyExternalProvider(ctx, strings.TrimSpace(input.ID))
	default:
		return nil, machine.NewError(machine.ErrorUnsupported, "Unsupported provider read operation.", "Use machine discovery.", false)
	}
}

func executeHTTPOrganizationRead(ctx context.Context, operationID string, operationContext machine.OperationContext, raw json.RawMessage) (any, error) {
	if operationID == "organization.check" {
		if err := decodeHTTPInput(raw, &struct{}{}); err != nil {
			return nil, err
		}
		status, available, err := orgconfig.Check(ctx)
		if err != nil {
			return nil, err
		}
		return organizationCheckView{ContractVersion: orgconfig.ContractVersion, Status: status, Available: available}, nil
	}
	var input machineOrganizationInput
	if err := decodeHTTPInput(raw, &input); err != nil {
		return nil, err
	}
	environment, err := bindHTTPSelector("environment", operationContext.Environment, input.Environment)
	if err != nil {
		return nil, err
	}
	state, err := orgconfig.LoadActive()
	if err != nil {
		return nil, err
	}
	effective, err := orgconfig.ResolveEffective(state, environment, input.Preferences...)
	if err != nil {
		return nil, err
	}
	return organizationView{ContractVersion: orgconfig.ContractVersion, State: state, Effective: effective}, nil
}

func (e *bahaMachineExecutor) executeHTTPPolicyRead(ctx context.Context, operationID string, operationContext machine.OperationContext, raw json.RawMessage) (any, error) {
	var input machineApplicationInput
	if err := decodeHTTPInput(raw, &input); err != nil {
		return nil, err
	}
	if err := bindHTTPApplicationInput(operationContext, &input); err != nil {
		return nil, err
	}
	ctx = withTargetOverride(ctx, input.Target)
	args := machineApplicationArgs(input.Name, "")
	if operationID == "policy.check" {
		return collectApplicationPolicy(ctx, e.store, args, strings.TrimSpace(input.Environment))
	}
	return explainApplicationPolicy(ctx, e.store, args, strings.TrimSpace(input.Environment))
}
