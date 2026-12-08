package application

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/externalprovider"
)

// A Target-registered external OTLP offer must stay resolvable when the apply
// lifecycle projects into a fresh canonical registry (RetainPendingProviderOwnersAt).
// The pending projection may not fail the apply with a bare placement
// "not found" merely because the offer was registered on the Target instead
// of the installation root.
func TestRetainPendingProviderOwnersProjectsTargetRegisteredExternalOTLPOffer(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateRoot)
	target, err := deployment.TargetStateRoot("docker-dev")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	registration := externalprovider.Registration{
		ID:         "native-receiver",
		ProviderID: "fixture/independent-otlp",
		Provider:   capability.ExternalOTLP,
		Endpoint:   "https://receiver.fixture.test:4317",
	}
	if err := RegisterExternalProviderAt(target, registration); err != nil {
		t.Fatal(err)
	}
	t.Setenv(ProviderExternalReferenceEnv(capability.ProviderExternalOTLP), registration.ID)
	m, err := ParseYAML("version: 1\napp:\n  name: otlp-handoff\n  environment: dev\nworkload:\n  components:\n    - api\ntelemetry:\n  otlp:\n    signals:\n      - traces\n")
	if err != nil {
		t.Fatal(err)
	}
	m.ApplicationID = "11111111-2222-4333-8444-555555555555"

	if err := RetainPendingProviderOwnersAt(target, m); err != nil {
		t.Fatalf("target-registered external offer must remain retainable for apply: %v", err)
	}
	pending, err := (capability.RegistryStore{Path: filepath.Join(target, providerRegistryFile)}).Load()
	if err != nil {
		t.Fatal(err)
	}
	instanceID := externalProviderInstanceID(capability.ProviderExternalOTLP, registration.ID)
	found := false
	for _, instance := range pending.Instances {
		if instance.ID == instanceID {
			found = true
		}
	}
	if !found {
		t.Fatalf("pending projection lost the target-registered external offer: %+v", pending.Instances)
	}

	// The registered offer must still be refused when its registration store
	// no longer agrees with the registered instance.
	if err := unregisterExternalProviderForTest(target, registration.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveExternalProviderRegistrationAt(target, m, capability.ProviderExternalOTLP); err == nil {
		t.Fatal("external offer without a matching registration was admitted")
	}
}

// unregisterExternalProviderForTest removes the registration and its
// registry instance so the negative check above exercises a genuinely gone
// offer instead of a stale projection row.
func unregisterExternalProviderForTest(dataDir, id string) error {
	store, err := externalProviderStoreAt(dataDir)
	if err != nil {
		return err
	}
	if err := store.Remove(id); err != nil {
		return err
	}
	registryStore, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return err
	}
	return registryStore.Update(func(registry *capability.Registry) error {
		return registry.UnregisterExternal(externalProviderInstanceID(capability.ProviderExternalOTLP, id))
	})
}
