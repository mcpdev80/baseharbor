package observability

import (
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

// keycloakPreTargetID is the interim Keycloak registration identity the
// ID-scoping runtime (0428-168) wrote before the Target-injective "@<target>"
// suffix landed (0428-078): "keycloak:<project>", exactly.
func keycloakPreTargetID(project string) string {
	return "keycloak:" + project
}

// TestRebookPreTargetSignalsConvergesOwnInterimRecord proves the 0428-078
// upgrade convergence at the pure-pass level: the caller's OWN interim
// "keycloak:<project>" record converges onto the target-scoped registration
// identity with EVERY other field verbatim, and a same-ID record of a foreign
// provider is never touched (the (ID, provider) replacement keys on both).
func TestRebookPreTargetSignalsConvergesOwnInterimRecord(t *testing.T) {
	recon := PreTargetReconciliation{
		ID:       keycloakPreTargetID("bh-target-alpha-identity-dev"),
		Provider: capability.ProviderKeycloak,
	}
	interim := SignalSource{
		ID: keycloakPreTargetID("bh-target-alpha-identity-dev"), Kind: SignalMetrics,
		Provider: capability.ProviderKeycloak, Class: SourceApplicationProvider,
		Scope: capability.ScopeApplication, OwnerApplication: "alpha",
		Network: "baseharbor-alpha-dev", Target: "keycloak:9000",
		Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}
	foreign := SignalSource{
		ID: keycloakPreTargetID("bh-target-alpha-identity-dev"), Kind: SignalMetrics,
		Provider: "foreign-provider", Class: SourceApplicationProvider,
		Scope: capability.ScopeApplication, OwnerApplication: "alpha",
		Network: "baseharbor-alpha-dev", Target: "foreign:9000", Protocol: "openmetrics",
	}
	registrationID := "keycloak:bh-target-alpha-identity-dev@alpha-target"
	out := RebookPreTargetSignals(recon, []SignalSource{interim, foreign}, registrationID)
	if len(out) != 2 {
		t.Fatalf("convergence produced %d records, want exactly 2 (converge the own record, keep the foreign-provider record)", len(out))
	}
	var converged, untouched *SignalSource
	for i := range out {
		switch out[i].Provider {
		case capability.ProviderKeycloak:
			converged = &out[i]
		case "foreign-provider":
			untouched = &out[i]
		}
	}
	if converged == nil || converged.ID != registrationID {
		t.Fatalf("the caller's own interim record did not converge onto %q: %#v", registrationID, out)
	}
	if untouched == nil || untouched.ID != keycloakPreTargetID("bh-target-alpha-identity-dev") {
		t.Fatalf("a same-ID record of a foreign provider was touched: %#v", out)
	}
	want, got := interim, *converged
	got.ID = ""
	want.ID = ""
	if got != want {
		t.Fatalf("the convergence changed more than the identity:\nbefore=%+v\nafter =%+v", want, got)
	}
}

// TestRebookPreTargetSignalsIsNoOpWithoutInterimRecord proves the no-mutation
// half of the pass: a registry without the caller's interim record comes out
// element-identical, and a degenerate reconciliation (no ID or no provider)
// returns the input untouched — the change-aware mutation then writes no byte.
func TestRebookPreTargetSignalsIsNoOpWithoutInterimRecord(t *testing.T) {
	scoped := SignalSource{
		ID: "keycloak:bh-target-alpha-identity-dev@alpha-target", Kind: SignalMetrics,
		Provider: capability.ProviderKeycloak, Class: SourceApplicationProvider,
		Scope: capability.ScopeApplication, OwnerApplication: "alpha",
		Network: "baseharbor-alpha-dev", Target: "runtime://bh-target-alpha-identity-dev/keycloak@alpha-target:9000",
		Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}
	sources := []SignalSource{scoped}
	out := RebookPreTargetSignals(PreTargetReconciliation{
		ID:       keycloakPreTargetID("bh-target-alpha-identity-dev"),
		Provider: capability.ProviderKeycloak,
	}, sources, "keycloak:bh-target-alpha-identity-dev@alpha-target")
	if len(out) != 1 || out[0] != scoped {
		t.Fatalf("a registry without the interim record must pass through unchanged: %#v", out)
	}
	for _, degenerate := range []PreTargetReconciliation{
		{Provider: capability.ProviderKeycloak},
		{ID: keycloakPreTargetID("bh-target-alpha-identity-dev")},
	} {
		out := RebookPreTargetSignals(degenerate, sources, "keycloak:bh-target-alpha-identity-dev@alpha-target")
		if len(out) != 1 || out[0] != scoped {
			t.Fatalf("a degenerate reconciliation must not touch the registry: %#v", out)
		}
	}
}

// TestRegisterProviderSignalsConvergesPreTargetInterimRecord drives the whole
// upgrade seam inside ONE mutation: an interim "keycloak:<project>" record of
// record, the target-scoped registration with the PreTarget reconciliation —
// the interim record must be GONE, exactly one target-scoped record of the
// same owner must stand, and the converged record must be removable by the
// new identity (the removal half of the 0428-078 finding).
func TestRegisterProviderSignalsConvergesPreTargetInterimRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	const project = "bh-target-alpha-identity-dev"
	const interimID = "keycloak:" + project
	const registrationID = "keycloak:" + project + "@alpha-target"
	if err := UpdateSignal(SignalSource{
		ID: interimID, Kind: SignalMetrics, Provider: capability.ProviderKeycloak,
		Class: SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: "alpha", Network: "baseharbor-alpha-dev",
		Target:   "runtime://bh-target-alpha-identity-dev/keycloak@alpha-target:9000",
		Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}); err != nil {
		t.Fatalf("write interim source: %v", err)
	}
	if err := RegisterProviderSignals(ProviderSignalRegistration{
		ID:               registrationID,
		Descriptor:       capability.KeycloakIntegration,
		Class:            SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: "alpha",
		Enabled:          map[SignalKind]bool{SignalMetrics: true},
		Signals: map[string]ProviderSignalRuntime{"keycloak-metrics": {
			Network: "baseharbor-alpha-dev",
			Target:  "runtime://bh-target-alpha-identity-dev/keycloak@alpha-target:9000",
		}},
		Legacy: &LegacyReconciliation{
			Source:            LegacySource{ID: LegacyKeycloakMetricsID, Providers: []capability.ProviderKind{capability.ProviderKeycloak}},
			Project:           project,
			CallerApplication: "alpha",
			PreTarget:         &PreTargetReconciliation{ID: interimID, Provider: capability.ProviderKeycloak},
		},
	}); err != nil {
		t.Fatalf("register with pre-target convergence: %v", err)
	}
	if ok, err := RegistryHasSignal(interimID, capability.ProviderKeycloak, SignalMetrics); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("the interim record survived the upgrade registration: it would duplicate the target-scoped source and no removal ever reaches it")
	}
	sources, err := ListAll()
	if err != nil {
		t.Fatal(err)
	}
	records := 0
	for _, source := range sources {
		if source.ID == registrationID && source.Provider == capability.ProviderKeycloak {
			records++
			if source.OwnerApplication != "alpha" {
				t.Fatalf("the converged record lost its owner: %#v", source)
			}
		}
	}
	if records != 1 {
		t.Fatalf("want exactly one target-scoped record after the convergence, got %d: %#v", records, sources)
	}
	if err := Remove(registrationID); err != nil {
		t.Fatalf("Remove(converged identity): %v", err)
	}
	if ok, err := RegistryHasSignal(registrationID, capability.ProviderKeycloak, SignalMetrics); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("the converged record is still present after removal by the new identity")
	}
}

// TestRegisterProviderSignalsRejectsForeignInterimConvergence proves the
// fail-closed half of the collision guard for the new pass: converging the
// caller's interim record onto a registration ID a DIFFERENT owner already
// holds must be rejected — the existing owner's record stays byte-verbatim and
// the caller's interim record stands verbatim, never re-booked onto a foreign
// identity.
func TestRegisterProviderSignalsRejectsForeignInterimConvergence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	const project = "bh-target-alpha-identity-dev"
	const interimID = "keycloak:" + project
	const registrationID = "keycloak:" + project + "@alpha-target"
	if err := RegisterProviderSignals(ProviderSignalRegistration{
		ID:               registrationID,
		Descriptor:       capability.KeycloakIntegration,
		Class:            SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: "alpha",
		Enabled:          map[SignalKind]bool{SignalMetrics: true},
		Signals: map[string]ProviderSignalRuntime{"keycloak-metrics": {
			Network: "baseharbor-alpha-dev",
			Target:  "runtime://bh-target-alpha-identity-dev/keycloak@alpha-target:9000",
		}},
	}); err != nil {
		t.Fatalf("register the existing owner: %v", err)
	}
	existing, err := RegistryHasSource(registrationID, capability.ProviderKeycloak, SignalMetrics, "alpha")
	if err != nil || !existing {
		t.Fatalf("the existing owner's record is missing: ok=%v err=%v", existing, err)
	}
	if err := UpdateSignal(SignalSource{
		ID: interimID, Kind: SignalMetrics, Provider: capability.ProviderKeycloak,
		Class: SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: "bravo", Network: "baseharbor-bravo-dev",
		Target: "keycloak:9000", Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}); err != nil {
		t.Fatalf("write the interim source: %v", err)
	}
	err = RegisterProviderSignals(ProviderSignalRegistration{
		ID:               registrationID,
		Descriptor:       capability.KeycloakIntegration,
		Class:            SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: "bravo",
		Enabled:          map[SignalKind]bool{SignalMetrics: true},
		Signals: map[string]ProviderSignalRuntime{"keycloak-metrics": {
			Network: "baseharbor-bravo-dev", Target: "keycloak:9000",
		}},
		Legacy: &LegacyReconciliation{
			Source:            LegacySource{ID: LegacyKeycloakMetricsID, Providers: []capability.ProviderKind{capability.ProviderKeycloak}},
			Project:           project,
			CallerApplication: "bravo",
			PreTarget:         &PreTargetReconciliation{ID: interimID, Provider: capability.ProviderKeycloak},
		},
	})
	if err == nil {
		t.Fatal("converging onto an ID a different owner holds must be rejected")
	}
	if !strings.Contains(err.Error(), "already owned") {
		t.Fatalf("rejection must name the ownership conflict, got: %v", err)
	}
	interimAfter, err := RegistryHasSource(interimID, capability.ProviderKeycloak, SignalMetrics, "bravo")
	if err != nil || !interimAfter {
		t.Fatalf("the rejected registration must leave the caller's interim record verbatim: ok=%v err=%v", interimAfter, err)
	}
	ownerAfter, err := RegistryHasSource(registrationID, capability.ProviderKeycloak, SignalMetrics, "alpha")
	if err != nil || !ownerAfter {
		t.Fatalf("the existing owner's record must survive the rejected convergence: ok=%v err=%v", ownerAfter, err)
	}
}
