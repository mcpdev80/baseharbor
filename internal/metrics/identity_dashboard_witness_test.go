package metrics

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
)

// seedKeycloakMetricsSourceForTarget registers the shared installation record
// used by the existing witness fixtures. The generalized helper below derives
// the network and source class from the same production placement inputs as the
// Keycloak registration path.
func seedKeycloakMetricsSourceForTarget(t *testing.T, owner string, project string, stateRoot string, targetName string) observability.SignalSource {
	t.Helper()
	return seedKeycloakMetricsSourceForPlacement(t, owner, project, stateRoot, targetName, capability.ProviderPlacement{
		Scope:           capability.ScopeShared,
		Ownership:       capability.OwnershipBaseHarbor,
		SharingBoundary: "core",
	})
}

func seedKeycloakMetricsSourceForPlacement(t *testing.T, owner string, project string, stateRoot string, targetName string, placement capability.ProviderPlacement) observability.SignalSource {
	t.Helper()
	if got := filepath.Base(filepath.Clean(stateRoot)); got != targetName {
		t.Fatalf("seed state root %q does not belong to target %q", stateRoot, targetName)
	}
	class := observability.SourcePlatformProvider
	if placement.Scope == capability.ScopeApplication {
		class = observability.SourceApplicationProvider
	}
	network := witnessTargetNetwork(t, owner, targetName, placement)
	registration := observability.ProviderSignalRegistration{
		ID:               "keycloak:" + project + "@" + targetName,
		Descriptor:       capability.KeycloakIntegration,
		Class:            class,
		Scope:            placement.Scope,
		SharingBoundary:  placement.SharingBoundary,
		OwnerApplication: owner,
		Enabled:          map[observability.SignalKind]bool{observability.SignalMetrics: true},
		Signals: map[string]observability.ProviderSignalRuntime{
			"keycloak-metrics": {
				Network: network,
				Target:  observability.RuntimeTarget(project, witnessAttributedService(stateRoot)),
			},
		},
	}
	if err := observability.RegisterProviderSignals(registration); err != nil {
		t.Fatalf("seed keycloak metrics source through the production registration seam: %v", err)
	}
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatalf("read back the registered keycloak metrics source: %v", err)
	}
	for _, source := range sources {
		if source.ID == "keycloak:"+project+"@"+targetName && source.Provider == capability.ProviderKeycloak && source.Kind == observability.SignalMetrics {
			return source
		}
	}
	t.Fatalf("registered keycloak metrics source is not in the registry")
	return observability.SignalSource{}
}

// witnessAttributedService is the test-side twin of the production
// attribution token (internal/identityprovider
// keycloakSignalAttributedService): keycloak@<state-root name>:9000, the
// state root's directory name = the exact validated Target name.
func witnessAttributedService(stateRoot string) string {
	return "keycloak@" + filepath.Base(filepath.Clean(stateRoot)) + ":9000"
}

// stubKeycloakCurrentEvidence scripts the live-evidence seam (review 20cb0051
// P1): MetricCurrent now requires a real CURRENT answer for the concrete
// Target's concrete source, so the witness tests pin that answer
// deterministically instead of depending on an unreachable backend.
// current=false (or a non-nil err) models a stale, missing or unreachable
// series and must fail closed; the default (real) probe stays untouched
// outside these tests.
func stubKeycloakCurrentEvidence(t *testing.T, current bool, err error) {
	t.Helper()
	original := keycloakCurrentSeriesProbe
	t.Cleanup(func() { keycloakCurrentSeriesProbe = original })
	keycloakCurrentSeriesProbe = func(_ application.Manifest, _ observability.SignalSource) (bool, error) {
		return current, err
	}
}

// witnessTargetNetwork uses the producer's network function with the resolved
// Target name as namespace. It never hardcodes a second network grammar.
func witnessTargetNetwork(t *testing.T, owner, targetName string, placement capability.ProviderPlacement) string {
	t.Helper()
	m := application.New(owner, "dev", false, false, false)
	m = application.WithIdentity(m)
	if placement.Scope == capability.ScopeShared {
		m.Name = "core"
		m.Environment = "prod"
	}
	network, err := application.IdentityProviderNetworkNameForPlacement(m, targetName, placement)
	if err != nil {
		t.Fatalf("identity consumer network: %v", err)
	}
	return network
}

// manifestForIdentityDashboardWitness is the minimal manifest the witness needs:
// the Keycloak identity provider selected, a Keycloak metrics source, and the
// observability-management-UI + Perses surface the status face gates on.
func manifestForIdentityDashboardWitness(name, project string) application.Manifest {
	m := application.New(name, "dev", false, false, false)
	m = application.WithIdentity(m)
	m = application.WithMetricsSource(m, "api", "api", 8080, "/metrics")
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	return m
}

// TestIdentityDashboardWitnessPositiveMatchesConcreteTarget is the real
// queried fixture for 0428-078: a Keycloak native metrics signal registered for
// the exact Target the witness is asked about must make the witness
// non-forgeably available. Per-Target binding is asserted on the production
// state root (TargetStateRoot(targetName)) and the production Keycloak endpoint
// ("keycloak:9000"), so this is not a bare true assertion — remove either and
// the witness must fail closed.
func TestIdentityDashboardWitnessPositiveMatchesConcreteTarget(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	stubKeycloakCurrentEvidence(t, true, nil)
	target := deployment.ResolvedTarget{Name: "docker-dev", RuntimeProvider: "docker"}
	stateRoot, err := deployment.TargetStateRoot(target.Name)
	if err != nil || stateRoot == "" {
		t.Fatalf("resolve target state root: %v", err)
	}

	// The producer registers under the Target's installation project
	// (identityprovider keycloakStateIdentity → runtime
	// TargetInstallationProject(namespace)).
	owner := "identity-provider"
	ownerProject := bhruntime.TargetInstallationProject(target.Name)
	seedKeycloakMetricsSourceForTarget(t, owner, ownerProject, stateRoot, target.Name)
	m := manifestForIdentityDashboardWitness(owner, owner)

	placement := capability.ProviderPlacement{
		Scope:     capability.ScopeShared,
		Ownership: capability.OwnershipBaseHarbor,
		// The shared identity installation boundary the producer registers the
		// record under (the seed writes SharingBoundary "core"); the witness
		// asserts the placement axes, so both must carry the same value.
		SharingBoundary: "core",
	}
	witness := IdentityDashboardWitnessAt(m, placement, stateRoot, target.Name)
	if !witness.NonForgeableAvailable() {
		t.Fatalf("the witness must be non-forgeably available for the concrete matching Target, got %+v", witness)
	}
}

// TestIdentityDashboardWitnessSharedDefaultIsNotOwnerBound covers two
// applications on one Target using Keycloak's real default shared placement.
// The shared registry record belongs to the Target, so the application that
// last registered it must not hide that record from the other application.
func TestIdentityDashboardWitnessSharedDefaultIsNotOwnerBound(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	stubKeycloakCurrentEvidence(t, true, nil)
	const targetName = "docker-dev"
	stateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	alpha := manifestForIdentityDashboardWitness("alpha", "alpha")
	beta := manifestForIdentityDashboardWitness("beta", "beta")
	placement, err := application.ResolveProviderPlacement(beta, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve default shared placement: %v", err)
	}
	if placement.Scope != capability.ScopeShared || placement.SharingBoundary != "" {
		t.Fatalf("test premise: expected real default shared placement, got %+v", placement)
	}
	project := bhruntime.TargetInstallationProject(targetName)
	seedKeycloakMetricsSourceForPlacement(t, alpha.Name, project, stateRoot, targetName, placement)

	if witness := IdentityDashboardWitnessAt(beta, placement, stateRoot, targetName); !witness.NonForgeableAvailable() {
		t.Fatalf("shared Target signal owned by alpha must remain available to beta, got %+v", witness)
	}
	if got := keycloakMetricsSourceID(beta, stateRoot, targetName); got != "keycloak:"+project+"@"+targetName {
		t.Fatalf("beta source ID = %q, want shared Target source %q", got, "keycloak:"+project+"@"+targetName)
	}
}

// TestIdentityDashboardWitnessApplicationScopeUsesOwnerAndNetwork covers the
// application placement network and keeps owner isolation intact.
func TestIdentityDashboardWitnessApplicationScopeUsesOwnerAndNetwork(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	stubKeycloakCurrentEvidence(t, true, nil)
	const targetName = "docker-dev"
	stateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := manifestForIdentityDashboardWitness("alpha", "alpha")
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve application placement: %v", err)
	}
	project := bhruntime.ApplicationProjectName(targetName, m.Name+"-identity", m.Environment)
	seedKeycloakMetricsSourceForPlacement(t, m.Name, project, stateRoot, targetName, placement)

	if witness := IdentityDashboardWitnessAt(m, placement, stateRoot, targetName); !witness.NonForgeableAvailable() {
		t.Fatalf("application Target signal must be available, got %+v", witness)
	}
	foreign := manifestForIdentityDashboardWitness("beta", "beta")
	if witness := IdentityDashboardWitnessAt(foreign, placement, stateRoot, targetName); witness.NonForgeableAvailable() {
		t.Fatalf("foreign application owner must not inherit application signal, got %+v", witness)
	}
}

// TestIdentityDashboardWitnessTwoValidTargetsIsolation is the two-valid-Target
// regression the w267 HOLD (comment 7192567805, requirement 2) demands: TWO
// real, resolvable Target roots in one shared registry, each carrying the
// production registration shape (same installation-project ID grammar, same
// endpoint service, same descriptor fields) but attributed to its own Target
// through the injective state-root component of the canonical runtime
// Target (internal/identityprovider keycloakSignalAttributedService), on
// top of the consumer network the producer registers. The FOREIGN Target's
// registered signal must NOT
// make this Target eligible, while the MATCHING Target's signal must keep it
// eligible even with the foreign record present. Unlike the state-root
// mismatch probe, this exercises two VALID roots: only a genuine per-Target
// attribution binding passes.
func TestIdentityDashboardWitnessTwoValidTargetsIsolation(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	stubKeycloakCurrentEvidence(t, true, nil)

	owner := "identity-provider"
	realRoot, err := deployment.TargetStateRoot("docker-dev")
	if err != nil || realRoot == "" {
		t.Fatalf("resolve this target state root: %v", err)
	}
	foreignRoot, err := deployment.TargetStateRoot("other-dev")
	if err != nil || foreignRoot == "" {
		t.Fatalf("resolve foreign target state root: %v", err)
	}
	if filepath.Clean(foreignRoot) == filepath.Clean(realRoot) {
		t.Fatal("the two valid Target roots must be distinct")
	}
	m := manifestForIdentityDashboardWitness(owner, owner)
	placement := capability.ProviderPlacement{
		Scope:           capability.ScopeShared,
		Ownership:       capability.OwnershipBaseHarbor,
		SharingBoundary: "core", // matches the seed's registration axis (see positive test)
	}

	// Phase 1 — ONLY the foreign Target's signal exists in the registry.
	// Same installation-project ID grammar, same endpoint, a valid foreign
	// root: the foreign Target's registered signal must NOT make THIS
	// Target eligible.
	seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject("other-dev"), foreignRoot, "other-dev")
	if w := IdentityDashboardWitnessAt(m, placement, realRoot, "docker-dev"); w.NonForgeableAvailable() {
		t.Fatalf("the foreign Target's registered signal must not make this Target eligible, got %+v", w)
	}

	// Phase 2 — THIS Target's own signal is registered as well. The matching
	// Target must be eligible; the witness must not flip back to ineligible
	// because a foreign record also exists.
	seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject("docker-dev"), realRoot, "docker-dev")
	if w := IdentityDashboardWitnessAt(m, placement, realRoot, "docker-dev"); !w.NonForgeableAvailable() {
		t.Fatalf("the matching Target's own signal must keep it eligible alongside the foreign record, got %+v", w)
	}

	// A witness whose state root resolves to a DIFFERENT target name than the
	// one it is asked about stays fail-closed (pin + attribution both bound).
	if w := IdentityDashboardWitnessAt(m, placement, foreignRoot, "docker-dev"); w.NonForgeableAvailable() {
		t.Fatalf("a state root that resolves to a different target name must fail closed, got %+v", w)
	}
}

// TestIdentityDashboardWitnessTwoValidDottedTargetsIsolation is the w267
// CHANGES (comment 7194027071, requirement 3) collision case: TWO valid
// Targets whose names normalize to the SAME network token — "a.b" and "a-b"
// (deployment.ValidateTargetName admits dots;
// application.IdentityProviderNetworkNameForPlacement maps dots to hyphens,
// identity_network.go:40) — share one plain consumer-network grammar output
// AND one normalized installation project (runtime
// TargetInstallationProject maps dots to hyphens the same way, the premise
// w267 CHANGES 7196719214 item 2 names). The witness's attribution check
// carries the RAW Target name in the injective state-root component of the
// record's canonical runtime Target, so the foreign Target's registered
// signal must fail closed here while the matching Target's own signal stays
// eligible. This is the residual forgery class the ordinary-name regression
// cannot express.
func TestIdentityDashboardWitnessTwoValidDottedTargetsIsolation(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	// The shared placement axes the seeds register under, so the production
	// placement resolver (used by keycloakMetricsSourceID) agrees with the
	// explicit placement the witness is asked with.
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.ProviderSharingBoundaryEnv(capability.ProviderKeycloak), "core")
	stubKeycloakCurrentEvidence(t, true, nil)

	owner := "identity-provider"
	dottedRoot, err := deployment.TargetStateRoot("a.b")
	if err != nil || dottedRoot == "" {
		t.Fatalf("resolve a.b state root: %v", err)
	}
	hyphenRoot, err := deployment.TargetStateRoot("a-b")
	if err != nil || hyphenRoot == "" {
		t.Fatalf("resolve a-b state root: %v", err)
	}
	if filepath.Clean(dottedRoot) == filepath.Clean(hyphenRoot) {
		t.Fatal("the two valid Target roots must be distinct")
	}
	// The normalization collision premise: after the network grammar's dot
	// map the plain Target names share one network token — the property the
	// raw-name suffix must break.
	placement := capability.ProviderPlacement{Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor, SharingBoundary: "core"}
	plainDotted, err := application.IdentityProviderNetworkNameForPlacement(
		application.New(owner, "dev", false, false, false), "a.b", placement)
	if err != nil {
		t.Fatalf("plain a.b network: %v", err)
	}
	plainHyphen, err := application.IdentityProviderNetworkNameForPlacement(
		application.New(owner, "dev", false, false, false), "a-b", placement)
	if err != nil {
		t.Fatalf("plain a-b network: %v", err)
	}
	if plainDotted != plainHyphen {
		t.Fatalf("test premise wrong: the plain grammar already separates a.b from a-b (%q vs %q)", plainDotted, plainHyphen)
	}

	m := manifestForIdentityDashboardWitness(owner, owner)

	// The FOREIGN Target ("a-b") registers its signal: same installation-
	// project grammar, same endpoint, colliding plain network. It must
	// NOT make the dotted Target eligible.
	seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject("a-b"), hyphenRoot, "a-b")
	if w := IdentityDashboardWitnessAt(m, placement, dottedRoot, "a.b"); w.NonForgeableAvailable() {
		t.Fatalf("the normalization-colliding foreign Target's signal must not make a.b eligible, got %+v", w)
	}
	// The MATCHING Target's own signal keeps it eligible, foreign record
	// present.
	seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject("a.b"), dottedRoot, "a.b")
	if w := IdentityDashboardWitnessAt(m, placement, dottedRoot, "a.b"); !w.NonForgeableAvailable() {
		t.Fatalf("a.b's own signal must keep it eligible alongside the colliding foreign record, got %+v", w)
	}
	// Review 20cb0051 P1: the Target-injective registration identities let
	// BOTH colliding Targets keep their record SIMULTANEOUSLY — under the
	// former project-only ID the second registration replaced the first, so
	// the foreign Target's record did not survive next to the matching one.
	// Both witnesses must now be eligible side by side, and the two Targets
	// must resolve DISTINCT non-empty source IDs (no shared
	// baseharbor_source scrape identity).
	if w := IdentityDashboardWitnessAt(m, placement, hyphenRoot, "a-b"); !w.NonForgeableAvailable() {
		t.Fatalf("the colliding foreign Target must keep its own signal eligible alongside a.b's, got %+v", w)
	}
	dottedSourceID := keycloakMetricsSourceID(m, dottedRoot, "a.b")
	hyphenSourceID := keycloakMetricsSourceID(m, hyphenRoot, "a-b")
	if dottedSourceID == "" || hyphenSourceID == "" || dottedSourceID == hyphenSourceID {
		t.Fatalf("the colliding Targets must resolve distinct non-empty source IDs: a.b=%q a-b=%q", dottedSourceID, hyphenSourceID)
	}
}

// TestIdentityDashboardWitnessForeignTargetFailsClosed asserts the per-Target
// binding the review requires: the same signal registered for a DIFFERENT
// Target's state root must NOT satisfy a witness asked about this Target. The
// production ID is project-scoped, so a shared-boundary neighbour cannot present
// a foreign Target's signal as this Target's — the witness fails closed on the
// state-root mismatch.
func TestIdentityDashboardWitnessForeignTargetFailsClosed(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	stubKeycloakCurrentEvidence(t, true, nil)

	owner := "identity-provider"
	// Register for the real target's state root.
	realRoot, err := deployment.TargetStateRoot("docker-dev")
	if err != nil || realRoot == "" {
		t.Fatalf("resolve real target state root: %v", err)
	}
	seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject("docker-dev"), realRoot, "docker-dev")
	m := manifestForIdentityDashboardWitness(owner, owner)
	placement := capability.ProviderPlacement{
		Scope:           capability.ScopeShared,
		Ownership:       capability.OwnershipBaseHarbor,
		SharingBoundary: "core", // matches the seed's registration axis (see positive test)
	}

	// A foreign Target's state root (unresolvable here, and it never belongs
	// to "docker-dev") must not satisfy the witness asked about the real
	// target — neither the root pin nor the per-Target attribution can hold
	// for it.
	witness := IdentityDashboardWitnessAt(m, placement, filepath.Join(realRoot, "-foreign"), "docker-dev")
	if witness.NonForgeableAvailable() {
		t.Fatalf("a foreign target state root must not make the witness available, got %+v", witness)
	}

	// And the real witness must still be available (the foreign case did not
	// disturb the seeded real binding).
	witnessReal := IdentityDashboardWitnessAt(m, placement, realRoot, "docker-dev")
	if !witnessReal.NonForgeableAvailable() {
		t.Fatalf("the real target binding must remain available after the foreign probe, got %+v", witnessReal)
	}
}

// TestIdentityDashboardWitnessRequiresTargetStateRoot is the fail-closed guard
// when the state root cannot be resolved to a concrete Target: the witness
// must never claim the real signal is bound to an unknown Target.
func TestIdentityDashboardWitnessRequiresTargetStateRoot(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")

	owner := "identity-provider"
	realRoot, err := deployment.TargetStateRoot("docker-dev")
	if err != nil || realRoot == "" {
		t.Fatalf("resolve real target state root: %v", err)
	}
	seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject("docker-dev"), realRoot, "docker-dev")
	m := manifestForIdentityDashboardWitness(owner, owner)
	placement := capability.ProviderPlacement{
		Scope:     capability.ScopeShared,
		Ownership: capability.OwnershipBaseHarbor,
	}

	// Empty state root (unresolvable) must fail closed.
	if w := IdentityDashboardWitnessAt(m, placement, "", "docker-dev"); w.NonForgeableAvailable() {
		t.Fatalf("an empty target state root must fail closed, got %+v", w)
	}
	// Unresolvable target name must fail closed.
	if w := IdentityDashboardWitnessAt(m, placement, realRoot, ""); w.NonForgeableAvailable() {
		t.Fatalf("an empty target name must fail closed, got %+v", w)
	}
}

// TestIdentityDashboardWitnessExternalPlacementFailsClosed asserts the
// Target-authorization axis: an external OIDC placement (never the
// BaseHarbor-owned Keycloak provider) must fail closed, so a caller cannot make
// availability true by supplying a foreign placement.
func TestIdentityDashboardWitnessExternalPlacementFailsClosed(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")

	owner := "identity-provider"
	realRoot, err := deployment.TargetStateRoot("docker-dev")
	if err != nil || realRoot == "" {
		t.Fatalf("resolve real target state root: %v", err)
	}
	seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject("docker-dev"), realRoot, "docker-dev")
	m := manifestForIdentityDashboardWitness(owner, owner)
	placement := capability.ProviderPlacement{
		Scope:             capability.ScopeExternal,
		Ownership:         capability.OwnershipExternal,
		ExternalReference: "company-oidc",
	}
	witness := IdentityDashboardWitnessAt(m, placement, realRoot, "docker-dev")
	if witness.NonForgeableAvailable() {
		t.Fatalf("an external placement must fail closed, got %+v", witness)
	}
}

// TestIdentityDashboardWitnessNonEmptyRegistrationIDIsTargetScoped pins the
// production-correct registration identity (Finding 2): the witness's
// expectedID is "<provider>:<project>" and, combined with the per-Target state
// root and endpoint guards, is genuinely target-scoped. A foreign Target cannot
// present a signal it does not own.
func TestIdentityDashboardWitnessNonEmptyRegistrationIDIsTargetScoped(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")

	m := manifestForIdentityDashboardWitness("identity-provider", "identity-provider")
	placement := capability.ProviderPlacement{Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor}
	root, err := deployment.TargetStateRoot("docker-dev")
	if err != nil || root == "" {
		t.Fatalf("resolve target state root: %v", err)
	}
	// The production registration id is "keycloak:" + the producer's OWN
	// installation project + "@" + the raw Target name (identityprovider
	// keycloakRegistrationID, review 20cb0051 P1: the Target suffix is the
	// collision separator the normalized project grammar lacks).
	// (identityprovider keycloakStateIdentity →
	// runtime TargetInstallationProject(namespace), w267 CHANGES
	// 7196719214 item 1: the witness must expect the exact grammar the
	// producer-to-registry path writes, not the consumer manifest's name).
	wantID := "keycloak:" + bhruntime.TargetInstallationProject("docker-dev") + "@docker-dev"
	if id := keycloakMetricsRegistrationIDAt(m, placement, root, "docker-dev"); id != wantID {
		t.Fatalf("registration id = %q, want the production installation-project id %q", id, wantID)
	}
	if empty := keycloakMetricsRegistrationIDAt(m, placement, root, ""); empty != "" {
		t.Fatalf("an empty target name must yield an empty registration id, got %q", empty)
	}
}

// TestKeycloakProjectNamesTargetApplicationScopeHyphenated pins the
// application-scope project grammar for a hyphenated Target: the complete
// normalized Target token must match, not only the segment before its first
// hyphen. A shorter Target prefix must still fail closed.
func TestKeycloakProjectNamesTargetApplicationScopeHyphenated(t *testing.T) {
	const targetName = "docker-dev"
	project := bhruntime.ApplicationProjectName(targetName, "identity-provider-identity", "dev")
	if !keycloakProjectNamesTarget(project, targetName) {
		t.Fatalf("application-scope project %q must name hyphenated Target %q", project, targetName)
	}
	shorter := bhruntime.ApplicationProjectName("docker", "identity-provider-identity", "dev")
	if keycloakProjectNamesTarget(shorter, targetName) {
		t.Fatalf("application-scope project %q must not name Target %q", shorter, targetName)
	}
}

// TestIdentityDashboardWitnessRootAttributionResolvers pins the collision
// class w267 CHANGES (comment 7194027071) requires the attribution to
// separate: "a.b" and "a-b" share one consumer-network token (the grammar
// maps dots to hyphens, identity_network.go:40) but their installation
// projects and roots are directory-unique, so each record attributes to its
// OWN root only.
func TestIdentityDashboardWitnessRootAttributionResolvers(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")

	dottedRoot, err := deployment.TargetStateRoot("a.b")
	if err != nil || dottedRoot == "" {
		t.Fatalf("resolve a.b root: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dottedRoot, "providers", "keycloak"), 0o700); err != nil {
		t.Fatalf("materialize a.b identity state: %v", err)
	}
	hyphenRoot, err := deployment.TargetStateRoot("a-b")
	if err != nil || hyphenRoot == "" {
		t.Fatalf("resolve a-b root: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(hyphenRoot, "providers", "keycloak"), 0o700); err != nil {
		t.Fatalf("materialize a-b identity state: %v", err)
	}
	for _, tc := range []struct {
		name      string
		project   string
		root      string
		witnessed string
		want      string
	}{
		{"dotted attributes to dotted", bhruntime.TargetInstallationProject("a.b"), dottedRoot, dottedRoot, dottedRoot},
		{"hyphen attributes to hyphen", bhruntime.TargetInstallationProject("a-b"), hyphenRoot, hyphenRoot, hyphenRoot},
		{"dotted record never attributes to hyphen", bhruntime.TargetInstallationProject("a.b"), dottedRoot, hyphenRoot, ""},
		{"hyphen record never attributes to dotted", bhruntime.TargetInstallationProject("a-b"), hyphenRoot, dottedRoot, ""},
		// Review 7196719214 item 2 project guard: the record's project must be
		// the installation project of the Target it attributes to. NOTE the
		// normalized project grammar is collision-LOSSY —
		// SharedProjectName("a.b-core") == SharedProjectName("a-b-core") — so
		// an "a-b installation project" is value-identical to a.b's and cannot
		// separate the colliding names (that injective binding is the
		// state-root token asserted above); the project guard rejects only a
		// genuinely FOREIGN installation project.
		{"a foreign target's installation project never names a.b", bhruntime.TargetInstallationProject("other-dev"), dottedRoot, dottedRoot, ""},
	} {
		// The record shape the CURRENT producer writes: installation project
		// in the grammar position, injective state-root token in the service
		// position (internal/identityprovider keycloak_realization.go
		// keycloakSignalTargetAttribution).
		source := observability.SignalSource{Target: observability.RuntimeTarget(tc.project, witnessAttributedService(tc.root))}
		if got := keycloakRecordTargetRoot(source, tc.witnessed, filepath.Base(tc.witnessed)); got != tc.want {
			t.Fatalf("%s: attribution = %q, want %q", tc.name, got, tc.want)
		}
	}
	// The unattributed plain-endpoint form resolves no root at all.
	if got := keycloakRecordTargetRoot(observability.SignalSource{Target: "keycloak:9000"}, dottedRoot, "a.b"); got != "" {
		t.Fatalf("unattributed record must resolve no root, got %q", got)
	}
}

// TestIdentityDashboardWitnessStaleSeriesFailsClosed is the review-20cb0051
// P1 regression for MetricCurrent: the registry record of the exact Target
// stands (MetricPresent stays true), but the concrete source's Keycloak
// series is NOT currently answered — a stale series (the probe answers no
// current rows) or an unreachable/errored probe must fail the witness closed.
// The former shape derived MetricCurrent from `source.ID != ""` alone, so an
// old or no-longer-successful scrape stayed eligible and status/export could
// report the identity dashboard available although its signal is not
// currently answered.
func TestIdentityDashboardWitnessStaleSeriesFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current bool
		err     error
	}{
		{"stale series answers no current rows", false, nil},
		{"unreachable probe errors", false, errors.New("prometheus query failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
			t.Setenv("BASEHARBOR_TARGET", "")
			stubKeycloakCurrentEvidence(t, tc.current, tc.err)
			const targetName = "docker-dev"
			stateRoot, err := deployment.TargetStateRoot(targetName)
			if err != nil {
				t.Fatalf("resolve target state root: %v", err)
			}
			owner := "identity-provider"
			seedKeycloakMetricsSourceForTarget(t, owner, bhruntime.TargetInstallationProject(targetName), stateRoot, targetName)
			m := manifestForIdentityDashboardWitness(owner, owner)
			placement := capability.ProviderPlacement{
				Scope:           capability.ScopeShared,
				Ownership:       capability.OwnershipBaseHarbor,
				SharingBoundary: "core",
			}
			witness := IdentityDashboardWitnessAt(m, placement, stateRoot, targetName)
			if !witness.MetricPresent {
				t.Fatalf("the standing registry record must keep MetricPresent true: %+v", witness)
			}
			if witness.MetricCurrent {
				t.Fatalf("a %s must fail MetricCurrent closed, got %+v", tc.name, witness)
			}
			if witness.NonForgeableAvailable() {
				t.Fatalf("a %s must make the identity dashboard unavailable, got %+v", tc.name, witness)
			}
		})
	}
}

// TestKeycloakIdentityRequestRateQueryIsSourceScoped pins the live-evidence
// query of review 20cb0051 P1: it asks for the CONCRETE source's identity
// dashboard request-counter series in the real provider job, scoped by the
// exact baseharbor_source label file_sd projects from the source ID — a
// foreign Target's or foreign application's series can never answer it.
func TestKeycloakIdentityRequestRateQueryIsSourceScoped(t *testing.T) {
	ownID := "keycloak:bh-docker-dev-core-shared@docker-dev"
	foreignID := "keycloak:bh-other-dev-core-shared@other-dev"
	query := keycloakIdentityRequestRateQueryForSourceID(ownID)
	want := `sum(rate(http_server_requests_seconds_count{job="baseharbor-providers",baseharbor_provider="keycloak",baseharbor_source="` + ownID + `"}[5m]))`
	if query != want {
		t.Fatalf("identity series query = %q, want %q", query, want)
	}
	if strings.Contains(query, foreignID) {
		t.Fatalf("identity series query must not carry a foreign source ID: %q", query)
	}
}

// TestIdentityDashboardWitnessTargetUpWithoutRequestCounterFailsClosed is the
// concrete MAJOR-1 regression: the scrape target can be up (up=1) while the
// identity panel's request-counter series is missing or empty. The witness must
// ask the dashboard's actual request series, not the up series, and must then
// fail closed so no identity dashboard is exported and no eligibility is
// reported for the empty panel.
func TestIdentityDashboardWitnessTargetUpWithoutRequestCounterFailsClosed(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")

	const targetName = "docker-dev"
	stateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	owner := "identity-provider"
	source := seedKeycloakMetricsSourceForTarget(
		t,
		owner,
		bhruntime.TargetInstallationProject(targetName),
		stateRoot,
		targetName,
	)

	var mu sync.Mutex
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		mu.Lock()
		asked = append(asked, query)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(query, "http_server_requests_seconds_count") {
			// The target scrape is healthy, but the panel's counter series is
			// absent: Prometheus answers success with an empty vector.
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
			return
		}
		if strings.Contains(query, "up{") {
			// Keep the old up-probe behaviour available to prove the witness no
			// longer accepts it as dashboard currency.
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1700000000,"1"]}]}}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	original := keycloakCurrentSeriesProbe
	t.Cleanup(func() { keycloakCurrentSeriesProbe = original })
	keycloakCurrentSeriesProbe = func(_ application.Manifest, currentSource observability.SignalSource) (bool, error) {
		return queryKeycloakCurrentSeries(
			t.Context(),
			server.Client(),
			server.URL,
			keycloakIdentityRequestRateQueryForSourceID(currentSource.ID),
		)
	}

	m := manifestForIdentityDashboardWitness(owner, owner)
	placement := capability.ProviderPlacement{
		Scope:           capability.ScopeShared,
		Ownership:       capability.OwnershipBaseHarbor,
		SharingBoundary: "core",
	}
	witness := IdentityDashboardWitnessAt(m, placement, stateRoot, targetName)
	if !witness.MetricPresent {
		t.Fatalf("the standing registry record must keep MetricPresent true: %+v", witness)
	}
	if witness.MetricCurrent {
		t.Fatalf("up=1 without the dashboard request-counter series must fail MetricCurrent closed: %+v", witness)
	}
	if witness.NonForgeableAvailable() {
		t.Fatalf("up=1 without the dashboard request-counter series must make the identity dashboard unavailable: %+v", witness)
	}

	mu.Lock()
	queries := append([]string(nil), asked...)
	mu.Unlock()
	if len(queries) == 0 {
		t.Fatal("the witness must query the materialized Prometheus backend")
	}
	for _, query := range queries {
		if !strings.Contains(query, "http_server_requests_seconds_count") {
			t.Fatalf("currency evidence must use the dashboard request-counter series, got %q", query)
		}
		if strings.Contains(query, "up{") {
			t.Fatalf("currency evidence must not fall back to the up series, got %q", query)
		}
		if !strings.Contains(query, source.ID) {
			t.Fatalf("currency evidence must stay scoped to the concrete source %q, got %q", source.ID, query)
		}
	}
}
