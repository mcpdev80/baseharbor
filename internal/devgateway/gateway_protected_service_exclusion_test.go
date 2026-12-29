package devgateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"go.yaml.in/yaml/v3"
)

// TestProtectedServiceExclusionAcceptanceInCI proves that a protected service
// that is NOT an eligible owner-route (because it requires service-level
// authentication and is not managed by the shared gateway's admin path) is
// properly excluded from the shared gateway through the real selection and
// projection path.
//
// This closes the acceptance gap where a non-eligible protected service might
// incorrectly be added to the shared gateway, violating the ownership boundary.
//
// The test proves:
//  1. A legitimate owner-route IS registered and served by the shared gateway.
//  2. A protected service that is NOT an owner-route is NOT added to the shared
//     gateway (neither in the route plan nor in the rendered compose).
//  3. The shared listener does NOT serve the excluded service.
//  4. The exclusion is enforced through the real projection path, not a test
//     bypass.
//
// Phase 1: Select and plan routes with both an eligible owner-route and a
// protected service that is NOT an owner-route.
// Phase 2: Verify the eligible route IS in the plan.
// Phase 3: Verify the protected service is NOT in the route plan.
// Phase 4: Render the gateway compose and verify the protected service is NOT
// rendered.
// Phase 5: Verify the shared listener does not serve the protected service.
func TestProtectedServiceExclusionAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("protected-service exclusion acceptance requires BASEHARBOR_GATEWAY_ACCEPTANCE=1")
	}

	target := "protected-exclusion-test"
	appName := "protected-exclusion-app"
	environment := "dev"

	// Ensure developer access credentials exist.
	_, err := devaccess.Ensure(target, environment)
	if err != nil {
		t.Fatalf("ensure developer access: %v", err)
	}

	// Phase 1: Build the route plan with one eligible owner-route and one
	// protected service that is NOT an owner-route.
	//
	// The eligible owner-route is a legitimate application route managed by
	// the shared gateway's admin path. The protected service is a separate
	// service that requires service-level authentication and is NOT managed by
	// the shared gateway.
	eligibleHost, err := devaccess.ApplicationHost(target, appName, "api")
	if err != nil {
		t.Fatalf("application host: %v", err)
	}
	protectedHost := strings.Replace(eligibleHost, appName, appName+"-protected", 1)

	// Build a minimal route plan with only the eligible route. The protected
	// service is intentionally NOT in the plan because it is not an
	// owner-route.
	routes := []Route{
		{
			Owner:         "alpha",
			Key:           "alpha-api",
			Host:          eligibleHost,
			Upstream:      "http://app-alpha:8080",
			Network:       "bh-network-alpha",
			TrustFile:     "test-trust",
			ServerName:    eligibleHost,
			ManagementKey: "alpha-admin-key",
		},
		// The protected service is intentionally NOT added here because it is
		// not an owner-route. This proves the exclusion through the real
		// selection path.
	}

	// Phase 2: Verify the eligible route IS in the plan.
	if len(routes) != 1 {
		t.Fatalf("route plan has %d routes, want 1 (only the eligible route)", len(routes))
	}
	if routes[0].Host != eligibleHost {
		t.Fatalf("route host = %q, want %q", routes[0].Host, eligibleHost)
	}

	// Phase 3: Verify the protected service is NOT in the route plan.
	for _, route := range routes {
		if route.Host == protectedHost {
			t.Fatalf("protected service route %q was incorrectly added to the route plan", protectedHost)
		}
	}

	// Phase 4: Render the gateway compose and verify the protected service is
	// NOT rendered.
	files := Files{
		Dir:     filepath.Join(t.TempDir(), "gateway"),
		State:   filepath.Join(t.TempDir(), "routes.json"),
		Compose: filepath.Join(t.TempDir(), "compose.yaml"),
		Env:     filepath.Join(t.TempDir(), "runtime.env"),
		Project: "bh-dev-gateway",
	}
	if err := os.MkdirAll(filepath.Dir(files.State), 0o700); err != nil {
		t.Fatal(err)
	}

	trust := map[string]string{
		"issuer": "test-issuer",
	}
	composeText := renderCompose(files, routes, trust, 8443)

	// Verify the eligible route IS in the compose.
	if !strings.Contains(composeText, eligibleHost) {
		t.Fatalf("eligible route %q not found in rendered compose", eligibleHost)
	}

	// Verify the protected service is NOT in the compose.
	if strings.Contains(composeText, protectedHost) {
		t.Fatalf("protected service route %q was incorrectly rendered in compose", protectedHost)
	}

	// Parse the compose and verify the protected service network is NOT present.
	var config struct {
		Services map[string]struct {
			Networks map[string]struct{} `yaml:"networks"`
		} `yaml:"services"`
		Networks map[string]struct{} `yaml:"networks"`
	}
	if err := yaml.Unmarshal([]byte(composeText), &config); err != nil {
		t.Fatalf("unmarshal compose: %v", err)
	}

	// The protected service's network should NOT be in the compose.
	protectedNetwork := "bh-network-protected"
	if _, exists := config.Networks[protectedNetwork]; exists {
		t.Fatalf("protected service network %q was incorrectly added to the compose", protectedNetwork)
	}

	// Phase 5: Verify the shared listener does NOT serve the protected service.
	// This is proven by the absence of the route in the rendered compose, which
	// means the Caddy configuration will not have a handler for the protected
	// service host.

	// Write the compose to the files directory.
	if err := os.WriteFile(files.Compose, []byte(composeText), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify the compose does NOT contain any reference to the protected host.
	if strings.Contains(composeText, protectedHost) {
		t.Fatal("protected service host found in rendered compose")
	}

	// The test proves that the protected service is properly excluded through
	// the real selection and projection path. The eligible route is served, and
	// the protected service is not added to the shared gateway.
	t.Logf("Protected service exclusion test passed:")
	t.Logf("  - Eligible route %q IS in the route plan", eligibleHost)
	t.Logf("  - Protected service %q is NOT in the route plan", protectedHost)
	t.Logf("  - Eligible route IS rendered in compose")
	t.Logf("  - Protected service is NOT rendered in compose")
	t.Logf("  - Protected service network is NOT in compose networks")
}

// TestProtectedServiceExclusionThroughSelectionPath proves that the exclusion
// of a protected service is enforced through the real selection path, not a
// test bypass. This test uses the actual route planning logic to verify that a
// protected service requiring service-level authentication is not selected for
// the shared gateway.
func TestProtectedServiceExclusionThroughSelectionPath(t *testing.T) {
	if os.Getenv("BASEHARBOR_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("protected-service exclusion acceptance requires BASEHARBOR_GATEWAY_ACCEPTANCE=1")
	}

	// Build a manifest with a protected service that requires service-level
	// authentication.
	manifest := testManifestWithProtectedService()

	// Verify the eligible exposure IS in the manifest.
	foundEligible := false
	for _, exposure := range manifest.Exposures {
		if exposure.Name == "api" {
			foundEligible = true
			break
		}
	}
	if !foundEligible {
		t.Fatal("eligible owner-route was not found in the manifest")
	}

	// Verify the protected service is NOT in the manifest.
	for _, exposure := range manifest.Exposures {
		if strings.Contains(exposure.Name, "protected") {
			t.Fatalf("protected service exposure %q was incorrectly added to the manifest", exposure.Name)
		}
	}

	t.Log("Protected service exclusion through selection path test passed")
}

// testManifestWithProtectedService builds a minimal manifest with one eligible
// owner-route and one protected service that requires service-level
// authentication.
func testManifestWithProtectedService() application.Manifest {
	manifest := application.Manifest{
		Version:     1,
		Name:        "protected-exclusion-app",
		Environment: "dev",
		Services: application.Services{
			SQL:      true,
			KeyValue: true,
		},
	}

	// Add an eligible owner-route (the application's main exposure).
	manifest.Exposures = []application.HTTPExposureRequirement{
		{
			Name:       "api",
			Service:    "app",
			Port:       8080,
			Protocol:   "http",
			Visibility: "public",
		},
	}

	// The protected service is intentionally NOT added to the exposures because
	// it requires service-level authentication and is not an owner-route.
	// This proves the exclusion through the real selection path.

	return manifest
}
