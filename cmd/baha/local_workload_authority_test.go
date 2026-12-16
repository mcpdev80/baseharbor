package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

type localAuthorityRuntime struct {
	bhruntime.RuntimeProvider
	kind         bhruntime.ProviderKind
	engine       *bhruntime.DockerEngineObservation
	localErr     error
	observations int
}

func TestCLILocalWorkloadOperationIncludesGrantBackedRoots(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "root plan", args: []string{"plan"}, want: "plan"},
		{name: "root plan with options", args: []string{"plan", "demo", "--output", "json"}, want: "plan"},
		{name: "root up", args: []string{"up"}, want: "apply"},
		{name: "root up with options", args: []string{"up", "--yes"}, want: "apply"},
		{name: "root doctor uses control-plane authorization", args: []string{"doctor"}},
		{name: "app doctor", args: []string{"app", "doctor"}, want: "doctor"},
		{name: "app plan", args: []string{"app", "plan"}, want: "plan"},
		{name: "app apply", args: []string{"app", "apply"}, want: "apply"},
		{name: "root init quick", args: []string{"init", "--quick"}, want: "app.adopt"},
		{name: "root init plain", args: []string{"init"}, want: "app.adopt"},
		{name: "other root command", args: []string{"version"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cliLocalWorkloadOperation(tt.args); got != tt.want {
				t.Fatalf("cliLocalWorkloadOperation(%v) = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
}

func TestCLILocalRuntimeAccessProviderForms(t *testing.T) {
	// Host-local Target access arrives as the bare alias "local" and as the
	// runtime-specific "local-<runtime>" provider form written by the static-
	// cell fixtures ("--access local-docker" and its Podman sibling). The
	// grant check must accept both; everything remote or unset keeps failing
	// closed. The runtime probe still decides actual engine ownership.
	for _, provider := range []string{"local", "local-docker", "local-podman"} {
		if !isLocalRuntimeAccessProvider(provider) {
			t.Fatalf("host-local access form %q must qualify for the grant", provider)
		}
	}
	for _, provider := range []string{"", "baseharbor-core", "baseharbor-node-connector", "docker-remote"} {
		if isLocalRuntimeAccessProvider(provider) {
			t.Fatalf("access provider %q must not qualify as a host-local form", provider)
		}
	}
}

func TestVerifiedLocalRuntimeGrantSatisfiesManagedEnvironmentBoundary(t *testing.T) {
	target := configureTestTarget(t)
	for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		t.Setenv(name, "")
	}
	environmentID, err := deployment.EnvironmentID(target.Name, "dev")
	if err != nil {
		t.Fatal(err)
	}
	operation, ok := machine.OperationByID("apply")
	if !ok {
		t.Fatal("apply operation is not registered")
	}
	grant, err := operatorauth.CheckLocalRuntimeGrant(operation, environmentID, "5b09b7a8-9380-43cc-8000-000000000002", func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureManagedEnvironmentOperatorBoundary(t.Context(), target.Name, "dev", grant); err != nil {
		t.Fatalf("verified local runtime grant was rejected without OIDC: %v", err)
	}
	if err := ensureManagedEnvironmentOperatorBoundary(t.Context(), target.Name, "dev", nil); err != nil {
		t.Fatalf("local boundary without OIDC unexpectedly required an operator: %v", err)
	}
	request := operatorauth.AuthorizationRequest{
		Operation:     operation,
		Context:       operatorauth.OperationContext{Target: target.Name, Environment: "dev", Application: "onboard-native"},
		EnvironmentID: environmentID, TargetEnvironmentID: environmentID,
		ApplicationID: "5b09b7a8-9380-43cc-8000-000000000002",
	}
	if _, err := operatorauth.AuthorizeMachineOperation(t.Context(), request); err == nil {
		t.Fatal("local workload authorization succeeded without a grant or operator")
	}
	if _, err := operatorauth.AuthorizeMachineOperationWithLocalGrant(t.Context(), request, grant); err != nil {
		t.Fatalf("local workload authorization rejected its verified one-call grant: %v", err)
	}
}

func (r *localAuthorityRuntime) Kind() bhruntime.ProviderKind                     { return r.kind }
func (r *localAuthorityRuntime) DockerEngine() *bhruntime.DockerEngineObservation { return r.engine }
func (r *localAuthorityRuntime) VerifyLocalRuntimeAuthority(context.Context) error {
	r.observations++
	return r.localErr
}

func TestLocalRuntimeAuthorityTargetChecksPolicyWithoutCreatingAnEnvironment(t *testing.T) {
	target := configureTestTargetEmpty(t)
	for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		t.Setenv(name, "")
	}
	const environment = "preview"
	ctx := withLocalInvocation(t.Context(), "cli")
	selected, eligible, err := localRuntimeAuthorityTarget(ctx, target.Name, environment)
	if err != nil || !eligible || selected.Name != target.Name {
		t.Fatalf("unexpected local runtime candidate: target=%q eligible=%t error=%v", selected.Name, eligible, err)
	}
	if exists, err := deployment.EnvironmentStateExists(target.Name, environment); err != nil || exists {
		t.Fatalf("looking up local Target authority created an environment: exists=%t error=%v", exists, err)
	}
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, environment, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.example", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	if _, eligible, err := localRuntimeAuthorityTarget(ctx, target.Name, environment); err != nil || eligible {
		t.Fatalf("stored operator policy must exclude the host-local path: eligible=%t error=%v", eligible, err)
	}
	if exists, err := deployment.EnvironmentStateExists(target.Name, environment); err != nil || exists {
		t.Fatalf("checking configured policy created an environment: exists=%t error=%v", exists, err)
	}
}

func TestLocalWorkloadAuthorityPreservesAllNonlocalAndPolicyBoundaries(t *testing.T) {
	for _, scenario := range []string{"local-cli", "local-stdio", "local-podman", "http", "unmarked", "tenant", "management", "management-operation", "stored-policy", "partial-env-policy", "unknown-podman", "remote-docker", "unverified-engine", "partial-management", "damaged-management", "redirected-owner", "binding-mismatch", "missing-engine"} {
		t.Run(scenario, func(t *testing.T) {
			target := configureTestTargetEmpty(t)
			for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
				t.Setenv(name, "")
			}
			ctx := context.WithValue(localWorkloadScope(withLocalInvocation(operatorauth.WithEnforcement(t.Context()), "cli"), "apply"), localApplicationIDKey{}, "5b09b7a8-9380-43cc-8000-000000000002")
			native := &localAuthorityRuntime{kind: bhruntime.ProviderDocker, engine: &bhruntime.DockerEngineObservation{Endpoint: "unix:///run/user/1000/docker.sock", Mode: "rootless", DaemonID: "owned-engine", Verified: true}}
			root, err := targetRuntimeStateRoot(target)
			if err != nil {
				t.Fatal(err)
			}
			allowed := scenario == "local-cli" || scenario == "local-stdio" || scenario == "local-podman"
			switch scenario {
			case "local-stdio":
				ctx = withLocalInvocation(ctx, "stdio")
			case "local-podman", "unknown-podman":
				native.kind, native.engine = bhruntime.ProviderPodman, nil
				if scenario == "unknown-podman" {
					native.localErr = errors.New("remote native selection")
				}
			case "http":
				ctx = withoutLocalInvocation(ctx)
			case "unmarked":
				ctx = localWorkloadScope(operatorauth.WithEnforcement(t.Context()), "apply")
			case "tenant":
				ctx = tenancy.WithContext(ctx, &tenancy.Context{TenantID: "tenant"})
			case "management":
				ctx = withCoreAuthority(ctx, target)
			case "management-operation":
				ctx = localWorkloadScope(ctx, "control-plane.up")
			case "stored-policy":
				if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, "prod", deployment.OperatorAuthEnvironmentConfig{Provider: "external-oidc", Issuer: "https://issuer.example", ClientID: "operator"}); err != nil {
					t.Fatal(err)
				}
			case "partial-env-policy":
				t.Setenv(operatorauth.EnvIssuer, "https://issuer.example")
			case "remote-docker":
				native.engine.Endpoint = "tcp://remote:2376"
			case "unverified-engine":
				native.engine.Verified = false
			case "damaged-management":
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "installation.json"), []byte("damaged"), 0600); err != nil {
					t.Fatal(err)
				}
			case "partial-management":
				steps := coreinstallation.Steps{
					Preflight: func(context.Context, coreinstallation.State) error { return nil },
					SQL: func(context.Context, coreinstallation.State) error {
						return errors.New("interrupted management materialization")
					},
					Secrets: func(context.Context, coreinstallation.State) error {
						t.Fatal("partial fixture proceeded beyond interruption")
						return nil
					},
					Identity: func(context.Context, coreinstallation.State) (string, error) {
						t.Fatal("partial fixture proceeded beyond interruption")
						return "", nil
					},
					Verify: func(context.Context, coreinstallation.State) error {
						t.Fatal("partial fixture proceeded beyond interruption")
						return nil
					},
				}
				_, err := coreinstallation.Run(t.Context(), root, coreinstallation.Spec{Target: target.Name, Runtime: target.RuntimeProvider, MachineRole: coreinstallation.Deployment}, steps)
				if err == nil {
					t.Fatal("partial fixture unexpectedly completed")
				}
				if _, err := coreinstallation.Load(root); err != nil {
					t.Fatal("partial fixture has no valid management owner", err)
				}
			case "redirected-owner":
				if err := os.MkdirAll(filepath.Dir(root), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), root); err != nil {
					t.Fatal(err)
				}
			case "binding-mismatch":
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				other := *native.engine
				other.DaemonID = "foreign-engine"
				data, _ := json.Marshal(dockerEngineBinding{Schema: "baseharbor.docker-engine/v1", Target: target.Name, Observation: other})
				if err := os.WriteFile(filepath.Join(root, "docker-engine.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			resolve := func(context.Context, deployment.ResolvedTarget) (bhruntime.RuntimeProvider, error) {
				calls++
				if scenario == "missing-engine" {
					return nil, errors.New("engine unavailable")
				}
				return native, nil
			}
			authority, local, err := verifiedLocalWorkloadAuthorityWithRuntime(ctx, target.Name, "prod", resolve)
			if local != allowed || (allowed && err != nil) {
				t.Fatalf("local authority=%t allowed=%t error=%v", local, allowed, err)
			}
			if allowed {
				if authority == nil || calls != 1 {
					t.Fatal("proof is not bound to the observed operation/Target/environment")
				}
				if _, err := os.Lstat(filepath.Join(root, "docker-engine.json")); !os.IsNotExist(err) {
					t.Fatal("authorization observation created an engine binding")
				}
			}
			if scenario == "local-podman" && native.observations != 1 {
				t.Fatal("Podman authority inferred from provider kind without actual local observation")
			}
			if scenario == "unknown-podman" || scenario == "binding-mismatch" {
				if exists, err := deployment.EnvironmentStateExists(target.Name, "prod"); err != nil || exists {
					t.Fatalf("unverified runtime registered an environment: exists=%t err=%v", exists, err)
				}
			}
			observation := collectOperatorAuthObservationWithLocalAuthority(ctx, target.Name, "prod", func(observeCtx context.Context, target, environment string) (operatorauth.LocalOperationGrant, bool, error) {
				return verifiedLocalWorkloadAuthorityWithRuntime(observeCtx, target, environment, resolve)
			})
			// Status observes its own read operation; this cannot authorize the
			// original management mutation, whose proof above remains denied.
			if allowed || scenario == "management-operation" {
				if observation.Mode != "local-runtime" || observation.Status != "READY" || observation.Principal != "" {
					t.Fatalf("verified local authority was misreported: %+v", observation)
				}
			} else if observation.Status == "READY" && observation.Mode == "local-runtime" {
				t.Fatalf("unverified boundary reported local authority: %+v", observation)
			}
			if _, principal := operatorauth.PrincipalFromContext(ctx); principal {
				t.Fatal("adapter manufactured a principal")
			}
		})
	}
}

func TestCLIInitQuickMapsToLocalWorkloadAdoption(t *testing.T) {
	if got := cliLocalWorkloadOperation([]string{"init", "--quick"}); got != "app.adopt" {
		t.Fatalf("root quick init maps to %q, want app.adopt", got)
	}
	if got := cliLocalWorkloadOperation([]string{"init"}); got != "app.adopt" {
		t.Fatalf("root init maps to %q, want app.adopt", got)
	}
	if got := cliLocalWorkloadOperation([]string{"init", "--environment", "dev"}); got != "" {
		t.Fatalf("interactive wizard must not carry the quick-adoption scope, got %q", got)
	}
}

func TestCLIAppInitQuickMapsToLocalWorkloadAdoption(t *testing.T) {
	if got := cliLocalWorkloadOperation([]string{"app", "init", "--quick"}); got != "app.adopt" {
		t.Fatalf("app init --quick maps to %q, want app.adopt", got)
	}
}
