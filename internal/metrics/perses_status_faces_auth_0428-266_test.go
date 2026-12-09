package metrics

import (
	"context"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

// Card 0428-266 regression, seam level. PersesStatusFaces is the ONE shared
// per-target probe behind BOTH the perses.status face and the
// infrastructure_dashboards availability face on the `baha app status --json`
// machine-JSON render, and it issues real HTTP against the materialized
// Prometheus backend. The operator-auth contract (internal/capability/perses.go:
// 213-214) allows a "verified" verdict, and the live backend reachability it
// implies, only for an authenticated, authorized operator: this seam MUST gate
// on exactly that seam so an unauthorized context fails closed to the
// documented configured_unverified verdict with no live HTTP and never reports
// verified. The `perses status` face (reportPersesSurfaceStatus) already gates
// this way; this cell pins the seam-level contract directly.
func TestPersesStatusFacesGatesForUnauthorizedContext(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	// Materialize a real Prometheus provider for this Target so the live HTTP
	// path is reachable: without the gate the probe would issue a real per-target
	// series query against the materialized backend.
	source := persesProviderSource("tempo:runtime", capability.ProviderTempo)
	persesMaterializeProvider(t, m, source)

	// Unauthorized: no verified operator principal in the context. The seam must
	// fail closed to the documented configured_unverified verdict, never
	// disclosing live-backend reachability and never reporting verified.
	unauthorizedStatus, unauthorizedInfra := PersesStatusFaces(context.Background(), m)
	if unauthorizedStatus == nil {
		t.Fatal("an unauthorized Perses probe must still resolve a three-state verdict")
	}
	if *unauthorizedStatus != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("an unauthorized Perses probe must fail closed to %q, got %q",
			capability.PersesStatusConfiguredUnverified, *unauthorizedStatus)
	}
	// The availability face fails closed too: an unauthorized caller never gets
	// an "available" panel for the live backend, but still exposes the full
	// four-panel inventory (card 0428-142) with every panel explicitly
	// unavailable.
	if len(unauthorizedInfra) != len(infraPanelKeys()) {
		t.Fatalf("an unauthorized Perses probe must still expose the full per-panel infrastructure_dashboards inventory, got %d entries", len(unauthorizedInfra))
	}
	for key, entry := range unauthorizedInfra {
		if entry.Available == PersesInfraDashboardAvailable {
			t.Fatalf("an unauthorized Perses probe must not expose an available panel (%q), fail closed", key)
		}
		if entry.Reason == "" {
			t.Fatalf("an unauthorized Perses probe must name a fail-closed reason for panel %q", key)
		}
	}

	// Authorized: a verified test operator principal lets the seam proceed to
	// the per-target probe. The verdict resolves to the three-state contract
	// (unverified here, since no live backend answers in this docker-free
	// fixture), proving the seam RUNS for an authorized caller and only closes
	// for the unauthorized one.
	authorizedStatus, _ := PersesStatusFaces(
		operatorauth.WithVerifiedTestOperator(context.Background()), m)
	if authorizedStatus == nil {
		t.Fatal("an authorized Perses probe must resolve a three-state verdict")
	}
	if *authorizedStatus == capability.PersesStatusNotConfigured {
		t.Fatalf("an authorized caller on a selected, pinned Perses surface must not resolve to not_configured, got %q", *authorizedStatus)
	}
}
