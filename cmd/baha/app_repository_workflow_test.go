package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestRepositoryManifestResolvesWithoutApplicationName(t *testing.T) {
	configureTestTarget(t)
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	m := application.New("mailflow", "dev", true, false, false)
	if err := writeInitializedAuthoredManifest(t, "baseharbor.yaml", m, 0o644); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "frontend", "src")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(nested); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "show"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	show := out.String()
	for _, wanted := range []string{"Application: mailflow", "Environment: dev", "Status: NOT READY", "PostgreSQL default", "not applied"} {
		if !strings.Contains(show, wanted) {
			t.Fatalf("repo application overview missing %q: %s", wanted, show)
		}
	}
	out.Reset()
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "plan"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Plan for mailflow (dev)") {
		t.Fatalf("repo plan did not resolve application: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(nested, ".baseharbor")); !os.IsNotExist(err) {
		t.Fatalf("state must not be rooted in nested working directory: %v", err)
	}
}

func TestRepositoryEnvWithoutNameMasksNamedServiceURLs(t *testing.T) {
	target := configureTestTarget(t)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeApplication))
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	m := application.New("mailflow", "dev", false, false, false)
	m = application.WithSQLInstances(m, "primary", "analytics")
	if err := writeInitializedAuthoredManifest(t, "baseharbor.yaml", m, 0o644); err != nil {
		t.Fatal(err)
	}
	store := testDeploymentStore(t, target, m)
	if _, err := store.Sync(m); err != nil {
		t.Fatal(err)
	}
	if _, err := application.EnsureRuntime(context.Background(), serviceissuer.New(t), store, m); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "data", "env"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, key := range []string{"DATABASE_PRIMARY_URL=<masked>", "DATABASE_ANALYTICS_URL=<masked>"} {
		if !strings.Contains(text, key) {
			t.Fatalf("named credential URL was not masked: %s", text)
		}
	}
	if strings.Contains(text, "postgresql://") {
		t.Fatalf("repository env leaked PostgreSQL credentials: %s", text)
	}
}

func TestAppInitCreatesCommitFriendlyRepositoryManifest(t *testing.T) {
	configureTestTarget(t)
	assumeVerifiedCoreForSourceTest(t)
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "setup", "init", "demo", "--sql", "--cache"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat("baseharbor.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("repository manifest permissions = %o want 644", info.Mode().Perm())
	}
	m, err := application.LoadManifestFile("baseharbor.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "demo" || len(application.SQLInstanceNames(m)) != 1 || len(application.CacheInstanceNames(m)) != 1 {
		t.Fatalf("unexpected generated manifest: %#v", m)
	}
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "setup", "init", "demo"}, &out, &out); err == nil {
		t.Fatal("expected init to refuse overwriting repository manifest")
	}
}

func TestAppInitSupportsDeterministicWorkloadSelection(t *testing.T) {
	configureTestTarget(t)
	assumeVerifiedCoreForSourceTest(t)
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile("compose.yaml", []byte("services:\n  demo-app:\n    image: example/demo:1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{
		"app", "setup", "init", "demo",
		"--sql",
		"--cache",
		"--workload-source", "compose:compose.yaml",
		"--workload-component", "demo-app",
	}, &out, &out); err != nil {
		t.Fatal(err)
	}
	m, err := application.LoadManifestFile("baseharbor.yaml")
	if err != nil {
		t.Fatal(err)
	}
	components := application.WorkloadComponentNames(m)
	if len(components) != 1 || components[0] != "demo-app" {
		t.Fatalf("unexpected workload components: %#v", components)
	}
	if strings.Contains(m.YAML(), "compose:") || strings.Contains(m.YAML(), "services:\n    - demo-app") {
		t.Fatalf("source-specific workload identity leaked into manifest:\n%s", m.YAML())
	}
	if _, err := os.Stat("baseharbor.repository.yaml"); !os.IsNotExist(err) {
		t.Fatalf("unambiguous source selection should not require repository metadata: %v", err)
	}
}
