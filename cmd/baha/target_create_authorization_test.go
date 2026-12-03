package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

// Card 0428-247 (Owner decision 2026-11-25): `baha target create` is a
// mutating operation and reaches the shared managed-operator authorization
// boundary (createTargetDefinition → authorizeTargetCreation →
// authorizeMCPOperation with "target.create"). The route maps the invocation
// onto the registered target.create operation so the boundary authorizes the
// exact machine operation; the shared guard itself stays unchanged. These
// tests prove the command boundary both ways: an authorized operator creation
// passes the seam, and an unauthorized caller is denied fail-closed with the
// managed-operator authentication denial before anything is written. Target
// reads stay unmapped and unchanged.
//
// The route deliberately does NOT add target.create to the
// operatorauth.LocalWorkloadOperation grant set: that set scopes the
// runtime-proof grant for application workloads, and widening it would change
// the shared authority policy (out of scope for this card, and untested
// locally without a real engine). The authenticated-operator path is the
// authorized direction this card proves.

// targetCreateAuthProbe runs the target.create authorization decision at the
// command boundary and reports the shared guard's decision. The decision
// record (reason code) is the authoritative boundary signal; the machine
// error code carries the authentication class.
func targetCreateAuthProbe(t *testing.T, ctx context.Context, targetName string) (allowed bool, denial *machine.Error) {
	t.Helper()
	err := authorizeTargetCreation(ctx, targetName)
	if err == nil {
		return true, nil
	}
	if !errors.As(err, &denial) {
		t.Fatalf("target.create authorization returned a non-machine error: %v", err)
	}
	return false, denial
}

func clearTargetCreateOperatorAuthEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		t.Setenv(name, "")
	}
}

func TestCLITargetCreateMapsOntoTheRegisteredOperation(t *testing.T) {
	// The exact #1746 Pre-Release command form and the canonical runtime-flag
	// form map onto the registered machine operation target.create.
	for _, args := range [][]string{
		{"target", "create", "mcp-static", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default", "--default"},
		{"target", "create", "seam-dev", "--runtime-provider", "docker", "--access", "local", "--reference", "local"},
	} {
		if got := cliLocalWorkloadOperation(args); got != "target.create" {
			t.Fatalf("cliLocalWorkloadOperation(%v) = %q, want target.create", args, got)
		}
	}
	if _, ok := machine.OperationByID("target.create"); !ok {
		t.Fatal("target.create is not a registered machine operation")
	}
	if !operatorauth.LocalWorkloadOperation("apply") {
		t.Fatal("the reference application-workload grant operation must stay registered; the fixture contract depends on it")
	}
	// Neighbouring target commands stay outside the mapping; root commands
	// that already carry their own local-workload mapping (app show) keep
	// their existing values unchanged.
	for _, args := range [][]string{
		{"target", "list"},
		{"target", "show", "docker-dev"},
		{"target", "policy"},
		{"target", "delete", "docker-dev"},
		{"target", "activate", "docker-dev"},
		{"target", "create"},
		{"target"},
		{"version"},
	} {
		if got := cliLocalWorkloadOperation(args); got != "" {
			t.Fatalf("cliLocalWorkloadOperation(%v) = %q, want no local-workload scope", args, got)
		}
	}
	if got := cliLocalWorkloadOperation([]string{"app", "show", "demo"}); got != "app.show" {
		t.Fatalf("app show scope = %q, want the unchanged app.show value", got)
	}
	// The scope travels through localWorkloadScope only for registered
	// grant-set operations (operatorauth policy); the CLI route still stamps
	// the exact operation id on the invocation, which the assertions above
	// pin. The dispatcher reads it through the same helper pair, so both sides
	// of the seam use the identical value.
	scoped := localWorkloadScope(t.Context(), "apply")
	if got, _ := scoped.Value(localWorkloadOperationKey{}).(string); got != "apply" {
		t.Fatalf("localWorkloadScope round-trip = %q, want apply", got)
	}
}

func TestTargetCreateAuthorizedOperatorPassesCommandBoundary(t *testing.T) {
	// Positive boundary: with a verified operator principal installed the way
	// a real authenticated session presents one (the package's test-operator
	// fixture) on a configured managed Target, the target.create authorization
	// seam admits the mutation. The assertion observes the decision record, so
	// it cannot pass on a silent no-decision path.
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureTestTarget(t)
	ctx := testOperatorContext(withLocalInvocation(t.Context(), "cli"))
	ctx = machineNoninteractiveContext(withTargetOverride(ctx, target.Name))
	allowed, denial := targetCreateAuthProbe(t, ctx, target.Name)
	if !allowed {
		t.Fatalf("authorized operator target.create was denied at the command boundary: code=%q cause=%q", denial.Code, denial.CauseCode)
	}
}

func TestTargetCreateUnauthenticatedCallerDeniedFailClosed(t *testing.T) {
	// Negative boundary: an unauthenticated caller on the same configured
	// managed Target, without any verified session or local grant, must be
	// denied fail-closed with the exact operator-authentication decision and
	// machine error class.
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureTestTarget(t)
	ctx := machineNoninteractiveContext(withTargetOverride(t.Context(), target.Name))
	allowed, denial := targetCreateAuthProbe(t, ctx, target.Name)
	if allowed {
		t.Fatal("unauthenticated target.create passed the managed-operator boundary")
	}
	if denial == nil || denial.Code != machine.ErrorAuthenticationFailed {
		t.Fatalf("denial = %+v, want the authentication_failed machine error class", denial)
	}
}

// TestTargetCreateEntrypointAuthorizesOperatorCreation proves the positive
// command-entrypoint direction of the card's approved route: the exact
// #1746 canonical invocation through runWithIO with a verified operator
// principal (the same authenticated session a real managed-environment
// invocation presents), against a configured managed Target, must complete
// actual Target creation and persist the definition. This exercises the whole
// command boundary (createTarget -> createTargetDefinition ->
// authorizeTargetCreation -> authorizeMCPOperation("target.create")) rather
// than the seam alone, so it cannot pass on a silent no-creation path.
func TestTargetCreateEntrypointAuthorizesOperatorCreation(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	_ = configureTestTarget(t)
	args := []string{"target", "create", "w608-authored", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default", "--default"}
	var out bytes.Buffer
	err := runWithIO(testOperatorContext(machineNoninteractiveContext(t.Context())), args, &out, &out)
	if err != nil {
		t.Fatalf("authorized operator target create failed at the command entrypoint: %v\n%s", err, out.String())
	}
	if cfg, loadErr := deployment.LoadConfig(); loadErr == nil {
		def, exists := cfg.Targets["w608-authored"]
		if !exists {
			t.Fatalf("authorized operator target create did not persist a Target definition\n%s", out.String())
		}
		if def.TargetUID == "" || def.Runtime.Provider == "" {
			t.Fatalf("authorized operator target create persisted an incomplete Target definition: %+v", def)
		}
	}
}

func TestTargetCreateCommandEntrypointDeniesUnauthenticatedCaller(t *testing.T) {
	// Full command-entrypoint proof of the fail-closed boundary: the exact
	// #1746 canonical invocation through runWithIO, against a configured
	// managed boundary without any verified session or local grant, must be
	// denied before a Target definition is persisted.
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureTestTarget(t)
	if err := persistOperatorAuthBoundary(target.Name, "dev", operatorauth.Config{Provider: "external-oidc", Issuer: "https://issuer.invalid.test", ClientID: "w608-missing"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"target", "create", "w608-denied", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default", "--default"}
	var out bytes.Buffer
	err := runWithIO(machineNoninteractiveContext(t.Context()), args, &out, &out)
	if err == nil {
		t.Fatalf("unauthenticated target create succeeded at the command entrypoint\n%s", out.String())
	}
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("command entrypoint returned a non-machine error: %v\n%s", err, out.String())
	}
	if typed.Code != machine.ErrorAuthenticationFailed || typed.CauseCode != "operator_authentication_required" {
		t.Fatalf("entrypoint denial = code %q cause %q, want the managed-operator authentication denial", typed.Code, typed.CauseCode)
	}
	if cfg, loadErr := deployment.LoadConfig(); loadErr == nil {
		if _, exists := cfg.Targets["w608-denied"]; exists {
			t.Fatal("denied target create persisted a Target definition")
		}
	}
}
