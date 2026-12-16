package operatorauth

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

func TestLocalCoreBootstrapGrantBindsOneInstallationOperation(t *testing.T) {
	up, _ := machine.OperationByID("control-plane.up")
	stop, _ := machine.OperationByID("control-plane.stop")
	request := AuthorizationRequest{Operation: up, Context: OperationContext{Target: "local", Resource: t.TempDir()}}
	if _, err := CheckLocalCoreBootstrapGrant(request, func() error { return errors.New("not a local engine") }); err == nil {
		t.Fatal("failed runtime proof produced a grant")
	}
	grant, err := CheckLocalCoreBootstrapGrant(request, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*AuthorizationRequest){
		func(r *AuthorizationRequest) { r.Operation = stop },
		func(r *AuthorizationRequest) { r.Context.Target = "other" },
		func(r *AuthorizationRequest) { r.Context.Resource = filepath.Join(r.Context.Resource, "other") },
		func(r *AuthorizationRequest) { r.TargetTenantID = "other" },
	} {
		other := request
		change(&other)
		if _, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), other, grant); err == nil {
			t.Fatal("bootstrap grant escaped its installation or operation")
		}
	}
	if decision, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), request, grant); err != nil || !decision.Allowed {
		t.Fatalf("local installation request was rejected: %v", err)
	}
	if _, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), request, grant); err == nil {
		t.Fatal("bootstrap grant was reused")
	}
}

func TestLocalEnvironmentGrantBindsRegistryMutationAndScope(t *testing.T) {
	create, _ := machine.OperationByID("env.new")
	attach, _ := machine.OperationByID("app.environment.attach")
	request := AuthorizationRequest{Operation: create, Context: OperationContext{Target: "local", Environment: "preview"}}
	grant, err := CheckLocalEnvironmentGrant(request, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*AuthorizationRequest){
		func(r *AuthorizationRequest) { r.Context.Target = "other" },
		func(r *AuthorizationRequest) { r.Context.Environment = "other" },
		func(r *AuthorizationRequest) { r.Operation = attach },
		func(r *AuthorizationRequest) { r.TargetTenantID = "other" },
		func(r *AuthorizationRequest) { r.ApplicationID = "5b09b7a8-9380-43cc-8000-000000000002" },
	} {
		other := request
		change(&other)
		if _, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), other, grant); err == nil {
			t.Fatal("local environment grant was accepted outside its request")
		}
	}
	if decision, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), request, grant); err != nil || !decision.Allowed {
		t.Fatalf("exact environment creation request was rejected: %v", err)
	}
	if _, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), request, grant); err == nil {
		t.Fatal("local environment grant was accepted twice")
	}
	request.Operation = attach
	if _, err := CheckLocalEnvironmentGrant(request, func() error { return nil }); err == nil {
		t.Fatal("local environment association grant accepted a missing application ID")
	}
}

func TestLocalEnvironmentEditGrantBindsBothNames(t *testing.T) {
	operation, _ := machine.OperationByID("env.edit")
	request := AuthorizationRequest{
		Operation: operation,
		Context:   OperationContext{Target: "local", Environment: "preview", Resource: "staging"},
	}
	grant, err := CheckLocalEnvironmentGrant(request, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	other := request
	other.Context.Resource = "prod"
	if _, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), other, grant); err == nil {
		t.Fatal("rename grant authorized a different destination")
	}
	if decision, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), request, grant); err != nil ||
		!decision.Allowed || decision.Context.Resource != request.Context.Resource {
		t.Fatalf("exact rename scope was not authorized: %+v %v", decision, err)
	}
}

func TestLocalEnvironmentDestroyGrantBindsTheEnvironmentIdentity(t *testing.T) {
	operation, _ := machine.OperationByID("env.destroy")
	request := AuthorizationRequest{
		Operation: operation,
		Context:   OperationContext{Target: "local", Environment: "preview"},
	}
	if _, err := CheckLocalEnvironmentGrant(request, func() error { return nil }); err == nil {
		t.Fatal("local environment destroy grant accepted a missing identity")
	}
	request.Context.Resource = "5b09b7a8-9380-43cc-8000-000000000001"
	grant, err := CheckLocalEnvironmentGrant(request, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	other := request
	other.Context.Resource = "5b09b7a8-9380-43cc-8000-000000000002"
	if _, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), other, grant); err == nil {
		t.Fatal("environment destroy grant authorized a different environment ID")
	}
	if decision, err := AuthorizeMachineOperationWithLocalGrant(t.Context(), request, grant); err != nil ||
		!decision.Allowed || !decision.ConfirmationRequired {
		t.Fatalf("exact environment destroy scope did not retain confirmation: %+v %v", decision, err)
	}
}

func TestEnvironmentAuthorizationRequiresMembershipInTheTargetTenant(t *testing.T) {
	operation, _ := machine.OperationByID("env.new")
	request := AuthorizationRequest{Operation: operation, Context: OperationContext{Target: "local", Environment: "preview"}, TargetTenantID: "foreign-tenant"}
	ctx := WithVerifiedTestOperator(t.Context())
	if _, err := AuthorizeMachineOperation(ctx, request); err == nil {
		t.Fatal("claim-derived editor from another tenant could create the environment")
	}
	request.TargetTenantID = "tenant-local"
	if decision, err := AuthorizeMachineOperation(ctx, request); err != nil || !decision.Allowed {
		t.Fatalf("matching target tenant was refused: %v", err)
	}
	ctx = tenancy.WithContext(ctx, &tenancy.Context{TenantID: "foreign-tenant", ExternalIdentityID: "operator", Roles: []string{"editor"}})
	if _, err := AuthorizeMachineOperation(ctx, request); err == nil {
		t.Fatal("explicit editor membership from another tenant could create the environment")
	}
}

func TestLocalRuntimeGrantIsOperationTargetEnvironmentBoundAndSingleUse(t *testing.T) {
	apply, _ := machine.OperationByID("apply")
	const environmentID = "5b09b7a8-9380-43cc-8000-000000000001"
	const applicationID = "5b09b7a8-9380-43cc-8000-000000000002"
	request := AuthorizationRequest{Operation: apply, Context: OperationContext{Target: "owned", Environment: "prod", Application: "app"}, EnvironmentID: environmentID, TargetEnvironmentID: environmentID, ApplicationID: applicationID}
	grant, err := CheckLocalRuntimeGrant(apply, environmentID, applicationID, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithEnforcement(context.Background())
	decision, err := AuthorizeMachineOperationWithLocalGrant(ctx, request, grant)
	if err != nil || !decision.Allowed || decision.Actor.Mode != "local-runtime" || decision.Actor.Issuer != "" || decision.ConfirmationRequired != apply.ConfirmationRequired || decision.PolicyRequired != apply.PolicyRequired {
		t.Fatalf("local runtime evidence changed policy or claimed an OIDC principal: %+v %v", decision, err)
	}
	if decision, err := AuthorizeMachineOperationWithLocalGrant(ctx, request, grant); err == nil || decision.Allowed {
		t.Fatal("a local runtime grant authorized a second policy check")
	}
	if _, principal := PrincipalFromContext(ctx); principal {
		t.Fatal("local runtime authority manufactured an OIDC principal")
	}
	for _, change := range []string{"target", "environment", "application", "application-dev", "operation", "missing", "management", "tenant"} {
		t.Run(change, func(t *testing.T) {
			candidateGrant, issueErr := CheckLocalRuntimeGrant(apply, environmentID, applicationID, func() error { return nil })
			if issueErr != nil {
				t.Fatal(issueErr)
			}
			r := request
			candidate := candidateGrant
			switch change {
			case "target":
				r.TargetEnvironmentID = "foreign-env"
			case "environment":
				r.EnvironmentID = "foreign-env"
			case "application":
				r.ApplicationID = "foreign-app"
			case "application-dev":
				r.Context.Environment = "dev"
				r.ApplicationID = "foreign-app"
			case "operation":
				r.Operation, _ = machine.OperationByID("destroy")
			case "management":
				r.Operation, _ = machine.OperationByID("control-plane.up")
			case "missing":
				candidate = nil
			case "tenant":
				ctx := tenancy.WithContext(ctx, &tenancy.Context{TenantID: "tenant", ExternalIdentityID: "member"})
				if decision, err := AuthorizeMachineOperationWithLocalGrant(ctx, r, candidate); err == nil || decision.Allowed {
					t.Fatal("tenant-scoped operation was authorized by a local grant")
				}
				return
			}
			if decision, err := AuthorizeMachineOperationWithLocalGrant(ctx, r, candidate); err == nil || decision.Allowed {
				t.Fatal("scoped local authority escaped its verified operation/Target/environment or tenant boundary")
			}
		})
	}
}

func TestCheckLocalRuntimeGrantFailsClosedAndUsesMonotonicNonce(t *testing.T) {
	apply, _ := machine.OperationByID("apply")
	first, err := CheckLocalRuntimeGrant(apply, "5b09b7a8-9380-43cc-8000-000000000001", "5b09b7a8-9380-43cc-8000-000000000002", func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	second, err := CheckLocalRuntimeGrant(apply, "5b09b7a8-9380-43cc-8000-000000000001", "5b09b7a8-9380-43cc-8000-000000000002", func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	firstNonce := first.(*localOperationGrant).nonce
	secondNonce := second.(*localOperationGrant).nonce
	if firstNonce == 0 || secondNonce <= firstNonce {
		t.Fatalf("grant nonce did not increase monotonically: first=%d second=%d", firstNonce, secondNonce)
	}
	for _, tc := range []struct {
		name          string
		operation     machine.Operation
		environmentID string
		applicationID string
		check         func() error
	}{
		{name: "unknown-operation", operation: machine.Operation{ID: "not.registered"}, environmentID: "5b09b7a8-9380-43cc-8000-000000000001", applicationID: "5b09b7a8-9380-43cc-8000-000000000002", check: func() error { return nil }},
		{name: "invalid-environment-uid", operation: apply, environmentID: "prod", applicationID: "5b09b7a8-9380-43cc-8000-000000000002", check: func() error { return nil }},
		{name: "invalid-application-uid", operation: apply, environmentID: "5b09b7a8-9380-43cc-8000-000000000001", applicationID: "demo", check: func() error { return nil }},
		{name: "runtime-check-failed", operation: apply, environmentID: "5b09b7a8-9380-43cc-8000-000000000001", applicationID: "5b09b7a8-9380-43cc-8000-000000000002", check: func() error { return errors.New("runtime mismatch") }},
		{name: "missing-check", operation: apply, environmentID: "5b09b7a8-9380-43cc-8000-000000000001", applicationID: "5b09b7a8-9380-43cc-8000-000000000002"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if grant, err := CheckLocalRuntimeGrant(tc.operation, tc.environmentID, tc.applicationID, tc.check); err == nil || grant != nil {
				t.Fatalf("invalid local check issued a grant: grant=%v err=%v", grant, err)
			}
		})
	}
}

// TestCheckLocalRuntimeGrantAdmitsFootprintShowReadOperation is the regression
// for card 0428-227: the selected data-capabilities acceptance gate reads the
// canonical Target footprint with the exact read-only `app footprint show`.
// This operation is a registered read-only operation (machine contract
// SafetyReadOnly) and must be admitted as a managed local workload operation by
// CheckLocalRuntimeGrant instead of failing closed with "local runtime grant
// requires a registered operation", which triggered the consent cascade that
// failed all four data-capabilities runtime rows.
func TestCheckLocalRuntimeGrantAdmitsFootprintShowReadOperation(t *testing.T) {
	footprint, ok := machine.OperationByID("app.footprint.show")
	if !ok {
		t.Fatal("app.footprint.show is not a registered machine operation")
	}
	if !LocalWorkloadOperation(footprint.ID) {
		t.Fatal("app.footprint.show was not admitted as a managed local workload operation")
	}
	if footprint.Safety != machine.SafetyReadOnly {
		t.Fatalf("expected app.footprint.show to be read-only, got %v", footprint.Safety)
	}
	const environmentID = "5b09b7a8-9380-43cc-8000-000000000003"
	const applicationID = "5b09b7a8-9380-43cc-8000-000000000004"
	grant, err := CheckLocalRuntimeGrant(footprint, environmentID, applicationID, func() error { return nil })
	if err != nil {
		t.Fatalf("read-only app.footprint.show was not admitted by CheckLocalRuntimeGrant: %v", err)
	}
	if grant == nil {
		t.Fatal("CheckLocalRuntimeGrant returned a nil grant for read-only app.footprint.show")
	}
}
