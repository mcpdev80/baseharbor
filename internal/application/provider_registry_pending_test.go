package application

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

func TestPendingProviderOwnersPreserveAppliedConsumersUntilVerifiedRelease(t *testing.T) {
	root := t.TempDir()
	before := New("demo", "dev", false, false, false)
	before.Services.Identity = true
	if err := ReconcileReferenceProviderRegistryAt(root, before); err != nil {
		t.Fatal(err)
	}
	store, _ := referenceProviderRegistryStoreAt(root)
	applied, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	desired := before
	desired.Services.Identity = false
	desired.Services.Cache = true
	for attempt := 0; attempt < 2; attempt++ {
		if err := RetainPendingProviderOwnersAt(root, desired); err != nil {
			t.Fatal(err)
		}
		pending, err := store.Load()
		if err != nil || !reflect.DeepEqual(applied.Bindings, pending.Bindings) {
			t.Fatalf("attempt %d released applied consumers: %#v %v", attempt, pending, err)
		}
		if len(pending.Instances) != len(applied.Instances)+1 {
			t.Fatalf("new owner missing or duplicated: %#v", pending.Instances)
		}
	}
	// Only the verified lifecycle's final reconciliation publishes the new
	// binding. Both retained realization owners remain available for recovery.
	if err := ReconcileReferenceProviderRegistryAt(root, desired); err != nil {
		t.Fatal(err)
	}
	verified, err := store.Load()
	if err != nil || len(verified.Bindings) != 1 || verified.Bindings[0].Resource.Provider != capability.ProviderValkey || len(verified.Instances) != 2 {
		t.Fatalf("verified registry: %#v %v", verified, err)
	}
}

func TestPendingProviderOwnersDoNotReplaceAppliedPlacement(t *testing.T) {
	root := t.TempDir()
	m := New("demo", "dev", true, false, false)
	if err := ReconcileReferenceProviderRegistryAt(root, m); err != nil {
		t.Fatal(err)
	}
	store, _ := referenceProviderRegistryStoreAt(root)
	applied, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeApplication))
	if err := RetainPendingProviderOwnersAt(root, m); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Load()
	if err != nil || !reflect.DeepEqual(applied.Bindings, pending.Bindings) || len(pending.Instances) != 2 {
		t.Fatalf("pending replacement changed applied placement: %#v %v", pending, err)
	}
}

func TestPendingProviderOwnersKeepCanonicalNamedResourceIdentity(t *testing.T) {
	root := t.TempDir()
	m := WithSQLInstances(New("demo", "dev", false, false, false), "primary")
	m = WithCacheInstances(m, "cache-primary")
	t.Setenv(ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeApplication))
	t.Setenv(ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))

	if err := RetainPendingProviderOwnersAt(root, m); err != nil {
		t.Fatalf("retain named pending provider owners: %v", err)
	}
	registry, err := (capability.RegistryStore{Path: filepath.Join(root, providerRegistryFile)}).Load()
	if err != nil {
		t.Fatalf("load pending provider registry: %v", err)
	}
	contract, err := PortableContractFromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := ResolveCapabilityResources(contract)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		string(capability.ProviderPostgreSQL) + "/primary":   true,
		string(capability.ProviderValkey) + "/cache-primary": true,
	}
	for _, resource := range resources {
		key := string(resource.Provider) + "/" + resource.Name
		if !want[key] {
			continue
		}
		instance, err := referenceProviderInstance(m, resource)
		if err != nil {
			t.Fatalf("resolve canonical %s owner: %v", key, err)
		}
		found := false
		for _, retained := range registry.Instances {
			if retained.ID == instance.ID && reflect.DeepEqual(retained, instance) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("pending registry does not contain the canonical named owner %s (%s)", key, instance.ID)
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Fatalf("manifest did not resolve expected named provider resources: %v", want)
	}
	if len(registry.Instances) != 2 {
		t.Fatalf("named pending registration created extra or missing owners: %#v", registry.Instances)
	}
}

func TestPendingProviderOwnersRejectInvalidResourcesWithoutPartialWrite(t *testing.T) {
	root := t.TempDir()
	m := New("demo", "dev", false, false, false)
	if err := ReconcileReferenceProviderRegistryAt(root, m); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, providerRegistryFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m.Services.Identity = true
	foreign := capability.Resource{Application: "other", Kind: capability.KeyValue, Provider: capability.ProviderValkey, Name: "default"}
	if err := RetainPendingProviderOwnersAt(root, m, foreign); err == nil {
		t.Fatal("foreign resource accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("failed projection changed authoritative registry: %v", err)
	}
}
