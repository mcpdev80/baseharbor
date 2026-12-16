package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

func TestLocalCoreBootstrapRejectsRemoteAndRedirectedState(t *testing.T) {
	target := configureTestTargetEmpty(t)
	for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		t.Setenv(name, "")
	}
	ctx := withLocalInvocation(t.Context(), "cli")
	if report, limited, err := inspectCoreBeforeOperatorSetup(ctx, target); err != nil || !limited || report.State != "not_deployed" || report.Ready || report.Installation != nil || report.DockerEngine != nil || len(report.Running) != 0 {
		t.Fatalf("fresh Core status exposed more than readiness: %+v %t %v", report, limited, err)
	}
	remote := target
	remote.AccessProvider = "baseharbor-core"
	if allowed, err := authorizeLocalCoreBootstrap(ctx, remote); allowed || err != nil {
		t.Fatalf("remote Target qualified for host bootstrap: %t %v", allowed, err)
	}
	if _, limited, err := inspectCoreBeforeOperatorSetup(ctx, remote); limited || err != nil {
		t.Fatalf("remote Target qualified for local diagnostics: %t %v", limited, err)
	}
	scoped := tenancy.WithContext(ctx, &tenancy.Context{TenantID: "test-tenant"})
	if allowed, err := authorizeLocalCoreBootstrap(scoped, target); allowed || err != nil {
		t.Fatalf("tenant caller qualified for host bootstrap: %t %v", allowed, err)
	}
	if allowed, err := authorizeLocalCoreBootstrap(withLocalInvocation(ctx, "stdio"), target); allowed || err != nil {
		t.Fatalf("stdio qualified for host bootstrap: %t %v", allowed, err)
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Fatal(err)
	}
	if allowed, err := authorizeLocalCoreBootstrap(ctx, target); allowed || err == nil {
		t.Fatalf("redirected Core state was accepted: %t %v", allowed, err)
	}
}

func TestFirstRunStackDiscoveryReadsOnlyBuiltins(t *testing.T) {
	configureTestTargetEmpty(t)
	clearTargetCreateOperatorAuthEnvironment(t)
	root := t.TempDir()
	t.Chdir(root)
	profileRoot := development.RepositoryProfileRoot(root)
	if err := os.MkdirAll(profileRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileRoot, "private-profile.yaml"), []byte("not a valid profile"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := withLocalInvocation(t.Context(), "cli")
	entries, err := listStackProfiles(ctx)
	if err != nil || len(entries) == 0 {
		t.Fatalf("first-run catalog could not be read: %v", err)
	}
	for _, entry := range entries {
		if entry.Scope != development.ProfileScopeBuiltin || entry.Path != "" {
			t.Fatalf("first-run catalog exposed a private entry: %+v", entry)
		}
	}
	if _, err := inspectStackProfile(ctx, "private-profile"); err == nil {
		t.Fatal("first-run catalog exposed a repository profile")
	}
}

func TestFirstCoreStartupGuidesPodmanOnlyHost(t *testing.T) {
	configureTestTargetEmpty(t)
	clearTargetCreateOperatorAuthEnvironment(t)
	t.Setenv("PATH", t.TempDir())
	target, err := (deployment.Config{}).ResolveTarget("", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := withLocalInvocation(t.Context(), "cli")
	allowed, err := authorizeLocalCoreBootstrap(ctx, target)
	var problem *machine.Error
	if allowed || !errors.As(err, &problem) || problem.CauseCode != "implicit_docker_unavailable" ||
		!strings.Contains(problem.Next, "target new podman-local --runtime-provider podman --access local-podman --reference local --default") {
		t.Fatalf("implicit Docker Target did not explain the explicit Podman path: %t %+v", allowed, problem)
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "installation.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime guidance wrote installation state: %v", err)
	}
}
