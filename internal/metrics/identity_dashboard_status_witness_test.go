package metrics

import (
	"context"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestIdentityDashboardStatusFacesShareOneWitness is the regression for the
// PR #1855 review MAJOR (contradictory public status fields): one status run
// used to resolve the target-bound identity witness TWICE — once inside the
// database_dashboards availability map and once inside the
// identity_dashboard_eligible gate. The witness carries a live Prometheus
// query, so a state change between the two queries could make the two public
// fields contradict each other (an "available" identity dashboard next to an
// ineligible verdict, or the reverse).
//
// The fixture scripts the live-evidence seam to answer DIFFERENTLY on
// consecutive probe calls — answered on the first query, silent on every later
// one — which is exactly the state change between two queries. It asserts:
//  1. the pre-fix double-resolution pattern really diverges on this fixture
//     (the fixture is live, not vacuously consistent), and
//  2. the shipped single-witness pattern — resolve once via
//     IdentityDashboardSelectionWitness, then evaluate BOTH faces from that
//     one instance — issues exactly one live probe per status run and yields
//     ONE consistent verdict in both directions: the availability entry and
//     the eligibility gate always agree and fail closed together.
func TestIdentityDashboardStatusFacesShareOneWitness(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	const targetName = "docker-dev"
	stateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil || stateRoot == "" {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := manifestForIdentityDashboardWitness("single-witness", "single-witness")
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve identity placement: %v", err)
	}
	project := bhruntime.TargetInstallationProject(targetName)
	seedKeycloakMetricsSourceForPlacement(t, m.Name, project, stateRoot, targetName, placement)

	// Alternate the live answer on every probe call: the first call is
	// answered, every later call is silent. This scripts the state change
	// between two consecutive live queries.
	var probeCalls int
	original := keycloakCurrentSeriesProbe
	t.Cleanup(func() { keycloakCurrentSeriesProbe = original })
	keycloakCurrentSeriesProbe = func(_ context.Context, _ application.Manifest, _ observability.SignalSource, _, _ string) (bool, error) {
		probeCalls++
		return probeCalls == 1, nil
	}

	// (1) Pre-fix pattern: two independent witness resolutions — the old double
	// live query — diverge on this fixture. This is proof the alternating probe
	// really models the review scenario and the fixture is not vacuously
	// consistent.
	ctx := operatorauth.WithVerifiedTestOperator(t.Context())
	first := identitySelectionWitness(ctx, m, stateRoot, targetName)
	second := identitySelectionWitness(ctx, m, stateRoot, targetName)
	if first.NonForgeableAvailable() == second.NonForgeableAvailable() {
		t.Fatalf("fixture premise broken: alternating probe answers must make two independent witness computations disagree (%+v vs %+v)", first, second)
	}

	// (2) Shipped pattern, answered direction: resolve the witness EXACTLY ONCE
	// and evaluate BOTH identity faces from that single instance. The run's one
	// probe is answered, so both faces must report available/eligible — from
	// the SAME answer, with no second query.
	probeCalls = 0
	verified := capability.PersesStatusVerified
	witness := IdentityDashboardSelectionWitness(ctx, m, stateRoot, targetName)
	if probeCalls != 1 {
		t.Fatalf("the single-witness resolution must issue exactly one live probe, got %d", probeCalls)
	}
	entry := PersesDashboardAvailabilityWithWitness(m, stateRoot, targetName, &verified, witness)["keycloak-identity"]
	eligible := IdentityDashboardEligible(&verified, m, witness)
	if entry.Available != PersesDashboardAvailable {
		t.Fatalf("the answered single witness with a verified Perses surface must make the identity dashboard available, got %+v", entry)
	}
	if !eligible {
		t.Fatalf("the answered single witness with a verified Perses surface must make identity_dashboard_eligible true, got false")
	}
	if probeCalls != 1 {
		t.Fatalf("evaluating both status faces must not query the live witness again, got %d probe calls", probeCalls)
	}

	// (3) Shipped pattern, silent direction (the state change mid-run): the
	// next status run resolves the witness once more; its single probe is now
	// silent, so BOTH faces must fail closed together — one consistent
	// unavailable/ineligible verdict, never a contradiction.
	witness = IdentityDashboardSelectionWitness(ctx, m, stateRoot, targetName)
	if probeCalls != 2 {
		t.Fatalf("the second status run must issue exactly one further live probe, got %d total", probeCalls)
	}
	entry = PersesDashboardAvailabilityWithWitness(m, stateRoot, targetName, &verified, witness)["keycloak-identity"]
	eligible = IdentityDashboardEligible(&verified, m, witness)
	if entry.Available != PersesDashboardUnavailable || eligible {
		t.Fatalf("the silent single witness must fail BOTH identity faces closed together, got entry %+v and identity_dashboard_eligible %t", entry, eligible)
	}
}
