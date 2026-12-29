package telemetry

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestLegacyGatewayInventoryRecognizesOldLayout verifies that an existing
// installation using the old gateway-based layout (from develop before
// native TLS) is still recognized by ExistingRuntimeInventoryAt.
// This prevents a regression where a legitimate old installation cannot be
// retired because the inventory only checks for the new native TLS layout.
func TestLegacyGatewayInventoryRecognizesOldLayout(t *testing.T) {
	for _, ha := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "ha"}[ha], func(t *testing.T) {
			root := t.TempDir()
			
			// Create the old gateway-based layout manually, as it would exist
			// from a previous installation before the native TLS migration.
			files, err := EnsureProviderFilesWithTraceBackendForEnvironmentAt(
				t.Context(),
				serviceissuer.New(t),
				"http://tempo:4318",
				"selected-owned-traces",
				"prod",
				root,
				"isolated",
				availability.Requirement{HA: ha},
			)
			if err != nil {
				t.Fatal(err)
			}
			
			// Read the current (new) compose
			currentCompose, err := os.ReadFile(files.Compose)
			if err != nil {
				t.Fatal(err)
			}
			
			// Generate the old gateway-based compose for comparison
			// This simulates what develop would have rendered before the migration
			members, err := providertopology.ResolveMembers(files.Compose, "otel-collector", 2)
			if err != nil {
				t.Fatal(err)
			}
			
			// Create the old-style access files structure
			dir := filepath.Join(files.Dir, "service-access")
			access := serviceaccess.HTTPGatewayFiles{
				Dir: dir,
				Caddyfile: filepath.Join(dir, "config", "Caddyfile"),
				Material: serviceaccess.TLSMaterial{
					ServerName:        "otel-collector",
					ServerCertificate: filepath.Join(dir, "runtime", "server.pem"),
				},
			}
			
			// Generate the old canonical compose
			oldCanonical := providerComposeYAMLWithTraceNetworkAndAccessForNetwork(
				"selected-owned-traces",
				access,
				files.Network,
				members,
			)
			
			// Write the old compose to disk (simulating an old installation)
			err = os.WriteFile(files.Compose, []byte(oldCanonical), 0o600)
			if err != nil {
				t.Fatal(err)
			}
			
			// Verify that the old compose is different from the new one
			if string(currentCompose) == oldCanonical {
				t.Fatal("old and new compose layouts should be different for this test")
			}
			
			// Now try to inventory with the old layout
			// This should succeed (not fail with "definition differs from canonical")
			_, resources, err := ExistingRuntimeInventoryAt(root, "isolated", "selected-owned-traces")
			if err != nil {
				t.Fatalf("legacy gateway installation not recognized: %v", err)
			}
			
			if len(resources) == 0 {
				t.Fatal("legacy gateway installation produced no resources")
			}
			
			// Verify that the consumer network is not adopted
			for _, resource := range resources {
				if resource.Kind == "network" && resource.Name == "selected-owned-traces" {
					t.Fatal("consumer network adopted by collector retirement")
				}
			}
			
			// Verify that a foreign network binding is rejected
			if _, _, err := ExistingRuntimeInventoryAt(root, "isolated", "foreign-network"); err == nil {
				t.Fatal("different consumer binding admitted as canonical owner")
			}
			
			_ = members // suppress unused variable warning
		})
	}
}
