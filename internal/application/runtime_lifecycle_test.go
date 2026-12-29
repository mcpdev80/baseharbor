package application

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

func TestExpectedRuntimeResourcesAreProjectScoped(t *testing.T) {
	useApplicationScopedDataProviders(t)
	m := New("mailflow", "prod", true, true, false)
	resources := ExpectedRuntimeResources(m)
	wantNames := []string{
		"baseharbor-mailflow-prod_default",
		"baseharbor-mailflow-prod-postgres-1",
		"baseharbor-mailflow-prod_postgres-data",
		"baseharbor-mailflow-prod-valkey-1",
		"baseharbor-mailflow-prod_valkey-data",
		// Single-instance Valkey (count == 1) uses native TLS and has no
		// HAProxy gateway container; only HA (count > 1) retains valkey-access.
	}
	if len(resources) != len(wantNames) {
		t.Fatalf("expected %d resources, got %d", len(wantNames), len(resources))
	}
	for i, resource := range resources {
		if resource.Name != wantNames[i] {
			t.Fatalf("unexpected %s resource %q", resource.Kind, resource.Name)
		}
	}
}

func TestApplicationBackendNetworkNameIsStableAndIsolated(t *testing.T) {
	mailflowProd := New("mailflow", "prod", true, false, false)
	mailflowDev := New("mailflow", "dev", true, false, false)
	awcProd := New("awc", "prod", true, false, false)

	if got, want := ApplicationBackendNetworkName(mailflowProd), "baseharbor-mailflow-prod_default"; got != want {
		t.Fatalf("unexpected backend network name: got %q want %q", got, want)
	}
	if ApplicationBackendNetworkName(mailflowProd) == ApplicationBackendNetworkName(mailflowDev) {
		t.Fatal("different environments must not share the same backend network")
	}
	if ApplicationBackendNetworkName(mailflowProd) == ApplicationBackendNetworkName(awcProd) {
		t.Fatal("different applications must not share the same backend network")
	}
}

func TestExpectedRuntimeResourcesIncludeNamedInstances(t *testing.T) {
	useApplicationScopedDataProviders(t)
	m := New("mailflow", "prod", false, false, false)
	m = WithSQLInstances(m, "primary", "analytics")
	m = WithCacheInstances(m, "cache", "sessions")
	resources := ExpectedRuntimeResources(m)
	want := map[string]bool{
		"baseharbor-mailflow-prod-postgres-primary-1":      false,
		"baseharbor-mailflow-prod_postgres-primary-data":   false,
		"baseharbor-mailflow-prod-postgres-analytics-1":    false,
		"baseharbor-mailflow-prod_postgres-analytics-data": false,
		"baseharbor-mailflow-prod-valkey-cache-1":          false,
		"baseharbor-mailflow-prod_valkey-cache-data":       false,
		"baseharbor-mailflow-prod-valkey-sessions-1":       false,
		"baseharbor-mailflow-prod_valkey-sessions-data":    false,
	}
	for _, resource := range resources {
		if _, ok := want[resource.Name]; ok {
			want[resource.Name] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Fatalf("expected named runtime resource %s", name)
		}
	}
}

func TestCheckManagedRuntimeDefinitionRejectsModifiedCompose(t *testing.T) {
	dir := t.TempDir()
	files := RuntimeFiles{Dir: dir, Compose: filepath.Join(dir, "compose.yaml"), Env: filepath.Join(dir, "runtime.env")}
	m := New("demo", "dev", true, true, false)
	expected, err := RuntimeComposeYAML(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Compose, []byte(expected), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckManagedRuntimeDefinition(files, m); err != nil {
		t.Fatalf("expected generated definition to pass: %v", err)
	}
	if err := os.WriteFile(files.Compose, []byte(expected+"# modified\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckManagedRuntimeDefinition(files, m); !errors.Is(err, ErrRuntimeDefinitionChanged) {
		t.Fatalf("expected ErrRuntimeDefinitionChanged, got %v", err)
	}
}

func TestStoreDeleteOnlyRemovesRequestedApplication(t *testing.T) {
	store := Store{Root: filepath.Join(t.TempDir(), "apps")}
	for _, name := range []string{"one", "two"} {
		if _, err := store.Create(New(name, "dev", true, false, false)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Delete("one"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Load("one"); err == nil {
		t.Fatal("deleted application still loads")
	}
	if _, _, err := store.Load("two"); err != nil {
		t.Fatalf("unrelated application was affected: %v", err)
	}
}

func TestExpectedRuntimeResourcesExcludeSharedOnlyBackends(t *testing.T) {
	t.Setenv(ProviderScopeEnv(capability.ProviderPostgreSQL), "shared")
	t.Setenv(ProviderScopeEnv(capability.ProviderValkey), "shared")
	m := New("demo", "dev", true, true, false)

	if got := ExpectedRuntimeResourcesForIdentity(m, "bh-demo-dev", "baseharbor-demo-dev"); len(got) != 0 {
		t.Fatalf("shared-only providers leaked into application runtime ownership: %+v", got)
	}
}
