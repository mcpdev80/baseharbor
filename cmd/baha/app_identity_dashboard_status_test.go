package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	metricsprovider "github.com/mcpdev80/baseharbor/internal/metrics"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// identityDashboardStatusReport mirrors the public `baha app status --json`
// identity-keycloak dashboard face: identity_dashboard_eligible is derived from
// the SAME verified Perses three-state surface the status probe resolved and the
// SAME single identity witness the database_dashboards availability face
// evaluated (collectApplicationStatusResult → IdentityDashboardSelectionWitness
// once → IdentityDashboardEligible). The verdict is derived ONLY from real,
// target-bound evidence, never from a caller-supplied boolean (0428-078,
// CODEX-REVIEW content correction: per-Target binding must actually be
// asserted).
type identityDashboardStatusReport struct {
	State                     string  `json:"state"`
	Perses                    *string `json:"perses"`
	IdentityDashboardEligible bool    `json:"identity_dashboard_eligible"`
	DatabaseDashboards        map[string]struct {
		Available string `json:"available"`
	} `json:"database_dashboards"`
}

// runIdentityDashboardStatusCommand executes `baha app status --json` through
// the production CLI entry and decodes the public report.
func runIdentityDashboardStatusCommand(t *testing.T, ctx context.Context) identityDashboardStatusReport {
	t.Helper()
	var out, errOut bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "status", "--json"}, &out, &errOut); err != nil &&
		!strings.Contains(err.Error(), "container runtime orchestration not found") {
		t.Fatalf("baha app status --json failed: %v\nstdout: %s\nstderr: %s", err, out.String(), errOut.String())
	}
	var report identityDashboardStatusReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("baha app status --json output is not the public report: %v\n%s", err, out.String())
	}
	return report
}

// identityDashboardStatusProbe authors an isolated repository whose
// observability surface optionally selects Perses (pinned, verified release
// string) and resolves through the production status command so the identity
// dashboard face is computed end to end.
func identityDashboardStatusProbe(t *testing.T, ctx context.Context, perses bool) identityDashboardStatusReport {
	t.Helper()
	target := configureTestTarget(t)
	root := t.TempDir()
	m := application.New("perses-identity", "dev", false, false, false)
	m = application.WithWorkloadComponents(m, "api")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = perses
	m.Services.Identity = true
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve identity placement: %v", err)
	}
	targetStateRoot, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	project := bhruntime.TargetInstallationProject(target.Name)
	network, err := application.IdentityProviderNetworkNameForPlacement(m, target.Name, placement)
	if err != nil {
		t.Fatalf("resolve identity network: %v", err)
	}
	class := observability.SourcePlatformProvider
	if placement.Scope == capability.ScopeApplication {
		class = observability.SourceApplicationProvider
	}
	if err := observability.RegisterProviderSignals(observability.ProviderSignalRegistration{
		ID:               "keycloak:" + project + "@" + target.Name,
		Descriptor:       capability.KeycloakIntegration,
		Class:            class,
		Scope:            placement.Scope,
		SharingBoundary:  placement.SharingBoundary,
		OwnerApplication: m.Name,
		Enabled:          map[observability.SignalKind]bool{observability.SignalMetrics: true},
		Signals: map[string]observability.ProviderSignalRuntime{
			"keycloak-metrics": {
				Network: network,
				Target:  observability.RuntimeTarget(project, "keycloak@"+filepath.Base(targetStateRoot)+":9000"),
			},
		},
		// 0428-190: the transient, non-persisted ownership context of the
		// registering application (canonical runtime resource project built
		// with the SAME shared builder the validator reconstructs with, plus
		// the environment metadata of the same runtime configuration); the
		// stored target grammar above stays unchanged.
		OwnershipAnchor:      observability.CanonicalRuntimeProjectName("", m.Name, m.Environment),
		OwnershipEnvironment: m.Environment,
	}); err != nil {
		t.Fatalf("seed target-bound Keycloak signal: %v", err)
	}
	const probeCompose = "services:\n  api:\n    image: alpine:3.22\n    command: [sleep, infinity]\n"
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(probeCompose), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeInitializedAuthoredManifest(t, filepath.Join(root, application.RepositoryManifestName), m, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	if _, err := resolveApplication(ctx, application.DefaultStore(), nil, "status"); err != nil {
		t.Fatalf("resolve probe application: %v", err)
	}
	return runIdentityDashboardStatusCommand(t, ctx)
}

// TestIdentityDashboardEligibleNoDataFailsClosed is the no-data fixture for
// 0428-078: an observability surface that does NOT select Perses has no verified
// Keycloak surface at all, so the identity dashboard MUST be reported ineligible
// (identity_dashboard_eligible == false) — fail closed on the missing data, not
// absent from the report.
func TestIdentityDashboardEligibleNoDataFailsClosed(t *testing.T) {
	ctx := t.Context()
	report := identityDashboardStatusProbe(t, ctx, false)
	if report.IdentityDashboardEligible {
		t.Fatalf("observability unselected (no-data) but the identity dashboard reports eligible: %+v", report)
	}
	if report.Perses != nil && *report.Perses == "verified" {
		t.Fatalf("no-data must never report a verified Perses surface: %+v", report)
	}
}

// TestIdentityDashboardEligiblePinnedUnverifiedFailsClosed is the real-queried
// fixture for 0428-078: observability IS selected and Perses IS pinned, but the
// surface is NOT verified (no real Keycloak health proof), so the identity
// dashboard MUST stay ineligible — verified-only, fail closed on the
// configured_unverified surface. This is a real query through the production CLI,
// not a bare false assertion.
func TestIdentityDashboardEligiblePinnedUnverifiedFailsClosed(t *testing.T) {
	ctx := t.Context()
	report := identityDashboardStatusProbe(t, ctx, true)
	if report.IdentityDashboardEligible {
		t.Fatalf("Perses pinned but unverified, yet the identity dashboard reports eligible: %+v", report)
	}
	// The real query must have resolved a machine-readable Perses state; it is
	// configured_unverified, never verified, without a real health proof.
	if report.Perses == nil {
		t.Fatalf("the identity dashboard real-queried face must still expose the machine-readable perses state: %+v", report)
	}
	if *report.Perses != "configured_unverified" {
		t.Fatalf("a pinned-but-unverified surface must report configured_unverified: %+v", report)
	}
	entry, ok := report.DatabaseDashboards["keycloak-identity"]
	if !ok {
		t.Fatalf("unverified report must still expose the identity dashboard entry: %+v", report)
	}
	if entry.Available != "unavailable" {
		t.Fatalf("configured_unverified must make the identity dashboard unavailable: %+v", entry)
	}
}

// TestIdentityDashboardCatalogShipsKeycloakIdentity is the dashboard-definition
// fixture for 0428-078: the shipped Perses panel catalog MUST carry the
// identity-keycloak dashboard (the content correction's finding 1), surfaced via
// the production availability path. Absent catalog entry means the dashboard
// definition is missing.
func TestIdentityDashboardCatalogShipsKeycloakIdentity(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	const targetName = "docker-dev"
	targetStateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := application.New("perses-identity", "dev", false, false, false)
	m = application.WithWorkloadComponents(m, "api")
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	persesStatus := capability.PersesStatusConfiguredUnverified
	avail := metricsprovider.PersesDashboardAvailabilityAt(t.Context(), m, targetStateRoot, targetName, &persesStatus)
	entry, ok := avail["keycloak-identity"]
	if !ok {
		t.Fatalf("the shipped Perses catalog must ship the identity-keycloak dashboard via the production availability path, missing keycloak-identity")
	}
	if entry.Available != metricsprovider.PersesDashboardUnavailable {
		t.Fatalf("a manifest without an identity provider must report the identity dashboard unavailable, got %+v", entry)
	}
}
