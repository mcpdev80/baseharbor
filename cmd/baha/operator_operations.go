package main

import (
	"context"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

type operatorIdentityResult struct {
	Target      string           `json:"target"`
	Environment string           `json:"environment"`
	Actor       machine.ActorRef `json:"actor"`
}

func inspectOperatorIdentity(ctx context.Context, environment string) (operatorIdentityResult, error) {
	environment = strings.ToLower(strings.TrimSpace(environment))
	if environment == "" {
		return operatorIdentityResult{}, usageError("operator identity requires an environment", "Specify the Target/Environment authentication boundary.")
	}
	target, err := effectiveTarget(ctx)
	if err != nil {
		return operatorIdentityResult{}, err
	}
	result := operatorIdentityResult{Target: target.Name, Environment: environment, Actor: machine.ActorRef{Mode: "trusted-local", Subject: "local-operator"}}
	if principal, verified := operatorauth.PrincipalFromContext(ctx); verified {
		if err := authorizeMCPOperation(ctx, "operator.identity", target.Name, environment, "", ""); err != nil {
			return result, err
		}
		result.Actor = machine.ActorRef{Mode: "authenticated", Issuer: principal.Issuer, Subject: principal.Subject, Assurance: principal.Assurance, Methods: append([]string(nil), principal.Methods...)}
		return result, nil
	}
	if !operatorauth.ManagedEnvironment(environment) {
		return result, nil
	}
	cfg, found, err := resolveStoredOperatorAuthBoundary(target.Name, environment)
	if err != nil {
		return result, err
	}
	if !found {
		return result, machine.NewError(machine.ErrorAuthenticationFailed, "Operator authentication is not configured.",
			"Configure operator OIDC for the selected Target/environment, then "+machine.CanonicalAuthenticationNext(), false)
	}
	principal, err := operatorauth.VerifySession(ctx, target.Name, environment, cfg)
	if err != nil {
		return result, machine.Wrap(machine.ErrorAuthenticationFailed, err, machine.CanonicalAuthenticationNext(), false)
	}
	// An operator on the owning Core can inspect their own verified session
	// before other CLI operations have a tenant membership resolver. This is
	// an identity read only; it creates no tenant context or operation grant.
	transport, _ := ctx.Value(localInvocationKey{}).(string)
	_, scoped := tenancy.FromContext(ctx)
	managed := ctx.Value(coreAuthorityContextKey{}) != nil
	if transport == "cli" && !scoped && !managed && cfg.Provider == "managed-keycloak" {
		if _, err := initialOperatorLocalCoreFiles(ctx, target); err == nil {
			result.Actor = machine.ActorRef{Mode: "authenticated", Issuer: principal.Issuer, Subject: principal.Subject, Assurance: principal.Assurance, Methods: principal.Methods}
			return result, nil
		}
	}
	ctx = operatorauth.WithVerifiedPrincipal(ctx, principal)
	if err := authorizeMCPOperation(ctx, "operator.identity", target.Name, environment, "", ""); err != nil {
		return result, err
	}
	result.Actor = machine.ActorRef{Mode: "authenticated", Issuer: principal.Issuer, Subject: principal.Subject, Assurance: principal.Assurance, Methods: principal.Methods}
	return result, nil
}
