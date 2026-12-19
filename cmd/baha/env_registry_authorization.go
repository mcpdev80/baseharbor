package main

import (
	"context"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/environment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

// A wizard invocation owns its authorization decisions. Keep any verified
// principal from the caller without inheriting a decision from another request.
func withEnvironmentRegistryAuthorization(ctx context.Context) context.Context {
	if principal, ok := operatorauth.PrincipalFromContext(ctx); ok {
		return operatorauth.WithVerifiedPrincipal(ctx, principal)
	}
	return operatorauth.WithEnforcement(ctx)
}

func authorizeEnvironmentRegistryChange(ctx context.Context, operationID, target, envName, appID string) error {
	return authorizeEnvironmentRegistryChangeWithResource(ctx, operationID, target, envName, appID, "")
}

func authorizeEnvironmentRegistryChangeWithResource(ctx context.Context, operationID, target, envName, appID, resource string) error {
	operation, ok := machine.OperationByID(operationID)
	if !ok || (operation.Safety != machine.SafetyMutating && operation.ID != "env.destroy") || environment.ValidateName(envName) != nil {
		return machine.NewError(machine.ErrorValidationFailed, "Invalid environment registry operation or environment name.",
			"Select a valid environment name and retry the requested operation.", false)
	}
	ctx = operatorauth.ClearResolveOperatorBoundary(ctx)
	selectedTarget, err := effectiveTarget(withTargetOverride(ctx, target))
	if err != nil {
		return err
	}
	if err := checkBoundCoreTarget(ctx, selectedTarget); err != nil {
		return err
	}
	if selectedTarget.AccessProvider != "" && !isLocalRuntimeAccessProvider(selectedTarget.AccessProvider) {
		return machine.NewError(machine.ErrorCapabilityMissing, "Environment changes must run on the Target's owning Core.",
			"Use the CLI on the owning Core to change its environment registry.", false)
	}
	if _, authenticated := operatorauth.PrincipalFromContext(ctx); !authenticated {
		selected, local, err := localRuntimeAuthorityTarget(ctx, target, envName)
		if err != nil {
			return err
		}
		if local {
			if operationID == "app.configure" {
				return authorizeMCPOperation(ctx, operationID, selected.Name, envName, appID, "")
			}
			request := operatorauth.AuthorizationRequest{
				Operation:     operation,
				Context:       machine.OperationContext{Target: selected.Name, Environment: envName, Application: appID, Resource: resource},
				ApplicationID: appID,
			}
			grant, err := operatorauth.CheckLocalEnvironmentGrant(request, func() error {
				provider, err := detectRuntimeForTarget(ctx, selected)
				if err != nil {
					return err
				}
				if !localRuntimeEngine(provider) {
					return machine.NewError(machine.ErrorRuntimeUnavailable, "The selected runtime is not verified as host-local.",
						"Verify the selected Target and its local engine binding.", false)
				}
				return verifyLocalRuntimeBinding(ctx, selected, provider)
			})
			if err != nil {
				return localRuntimeAuthorityUnavailable(err)
			}
			_, err = operatorauth.AuthorizeMachineOperationWithLocalGrant(ctx, request, grant)
			return err
		}
	}
	if err := ensureOperatorAuthForBoundary(ctx, target, envName); err != nil {
		return err
	}
	if cfg, found, err := resolveStoredOperatorAuthBoundary(target, envName); err != nil {
		return err
	} else if found {
		principal, authenticated := operatorauth.PrincipalFromContext(ctx)
		if !authenticated || !principal.IssuerVerified || strings.TrimRight(principal.Issuer, "/") != strings.TrimRight(cfg.Issuer, "/") {
			return machine.NewAuthenticationDenied("The operator session does not match the selected environment's configured issuer.")
		}
	}
	_, err = operatorauth.AuthorizeMachineOperation(ctx, operatorauth.AuthorizationRequest{
		Operation:      operation,
		Context:        machine.OperationContext{Target: target, Environment: envName, Application: appID, Resource: resource},
		TargetTenantID: selectedTarget.TenantID,
		ApplicationID:  appID,
	})
	return err
}
