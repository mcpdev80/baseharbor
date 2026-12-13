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
// identity with EVERY other field verbatim; a same-ID record of a foreign
// provider is never touched (the (ID, provider) replacement keys on both);
// and a foreign interim record with a DIFFERENT non-empty OwnerApplication
// stays byte-verbatim at its interim ID even though it matches the exact
// (ID, provider) grammar (0428-078 review finding: the lossy project grammar
// can make the interim ID collide across owners).
func TestRebookPreTargetSignalsConvergesOwnInterimRecord(t *testing.T) {
	recon := PreTargetReconciliation{
		ID:               keycloakPreTargetID("bh-target-alpha-identity-dev"),
		Provider:         capability.ProviderKeycloak,
		OwnerApplication: "alpha",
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
	foreignOwner := SignalSource{
		ID: keycloakPreTargetID("bh-target-alpha-identity-dev"), Kind: SignalMetrics,
		Provider: capability.ProviderKeycloak, Class: SourceApplicationProvider,
		Scope: capability.ScopeApplication, OwnerApplication: "bravo",
		Network: "baseharbor-bravo-dev", Target: "keycloak:9000",
		Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}
	registrationID := "keycloak:bh-target-alpha-identity-dev@alpha-target"
	out := RebookPreTargetSignals(recon, []SignalSource{interim, foreign, foreignOwner}, registrationID)
	if len(out) != 3 {
		t.Fatalf("convergence produced %d records, want exactly 3 (converge the own record, keep the foreign records)", len(out))
	}
	var converged, untouchedProvider, untouchedOwner *SignalSource
	for i := range out {
		switch {
		case out[i].Provider == capability.ProviderKeycloak && out[i].ID == registrationID:
			converged = &out[i]
		case out[i].Provider == "foreign-provider":
			untouchedProvider = &out[i]
		case out[i].Provider == capability.ProviderKeycloak && out[i].OwnerApplication == "bravo":
			untouchedOwner = &out[i]
		}
	}
	if converged == nil || converged.ID != registrationID || converged.OwnerApplication != "alpha" {
		t.Fatalf("the caller's own interim record did not converge onto %q: %#v", registrationID, out)
	}
	if untouchedProvider == nil || untouchedProvider.ID != keycloakPreTargetID("bh-target-alpha-identity-dev") {
		t.Fatalf("a same-ID record of a foreign provider was touched: %#v", out)
	}
	if untouchedOwner == nil || untouchedOwner.ID != keycloakPreTargetID("bh-target-alpha-identity-dev") {
		t.Fatalf("a foreign interim record with a different owner was re-booked onto the caller's target-scoped ID: %#v", out)
	}
	if *untouchedOwner != foreignOwner {
		t.Fatalf("the foreign interim record was not kept byte-verbatim:\nwant=%+v\ngot =%+v", foreignOwner, *untouchedOwner)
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
		ID:               keycloakPreTargetID("bh-target-alpha-identity-dev"),
		Provider:         capability.ProviderKeycloak,
		OwnerApplication: "alpha",
	}, sources, "keycloak:bh-target-alpha-identity-dev@alpha-target")
	if len(out) != 1 || out[0] != scoped {
		t.Fatalf("a registry without the interim record must pass through unchanged: %#v", out)
	}
	for _, degenerate := range []PreTargetReconciliation{
		{Provider: capability.ProviderKeycloak, OwnerApplication: "alpha"},
		{ID: keycloakPreTargetID("bh-target-alpha-identity-dev"), OwnerApplication: "alpha"},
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
		// 0428-190: the transient, non-persisted ownership context of the
		// registering application (canonical runtime resource project plus
		// the environment metadata of the same runtime configuration).
		OwnershipAnchor:      "baseharbor-alpha-dev",
		OwnershipEnvironment: "dev",
		Legacy: &LegacyReconciliation{
			Source:            LegacySource{ID: LegacyKeycloakMetricsID, Providers: []capability.ProviderKind{capability.ProviderKeycloak}},
			Project:           project,
			CallerApplication: "alpha",
			PreTarget:         &PreTargetReconciliation{ID: interimID, Provider: capability.ProviderKeycloak, OwnerApplication: "alpha"},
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
		// 0428-190: the transient, non-persisted ownership context of the
		// registering application (canonical runtime resource project plus
		// the environment metadata of the same runtime configuration).
		OwnershipAnchor:      "baseharbor-alpha-dev",
		OwnershipEnvironment: "dev",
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
			PreTarget:         &PreTargetReconciliation{ID: interimID, Provider: capability.ProviderKeycloak, OwnerApplication: "bravo"},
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

// TestRegisterProviderSignalsKeepsForeignOwnerInterimRecordVerbatim is the
// 0428-078 review finding's alpha-interim / bravo-registration regression: an
// interim "keycloak:<project>" record owned by ALPHA stands while BRAVO
// registers a target-scoped identity built from the SAME project grammar (the
// lossy projectToken can make the interim ID collide across owners). Bravo's
// registration must NOT re-book alpha's interim record onto bravo's
// target-scoped ID: the record stays byte-verbatim at its interim ID with its
// owner, and bravo's own registration stands beside it.
func TestRegisterProviderSignalsKeepsForeignOwnerInterimRecordVerbatim(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	const project = "bh-target-alpha-identity-dev"
	const interimID = "keycloak:" + project
	const registrationID = "keycloak:" + project + "@docker-dev"
	alphaInterim := SignalSource{
		ID: interimID, Kind: SignalMetrics, Provider: capability.ProviderKeycloak,
		Class: SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: "alpha", Network: "baseharbor-alpha-dev",
		Target: "keycloak:9000", Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}
	if err := UpdateSignal(alphaInterim); err != nil {
		t.Fatalf("write alpha interim source: %v", err)
	}
	if err := RegisterProviderSignals(ProviderSignalRegistration{
		ID:               registrationID,
		Descriptor:       capability.KeycloakIntegration,
		Class:            SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: "bravo",
		Enabled:          map[SignalKind]bool{SignalMetrics: true},
		Signals: map[string]ProviderSignalRuntime{"keycloak-metrics": {
			Network: "baseharbor-bravo-dev",
			Target:  "runtime://bh-target-bravo-identity-dev/keycloak@docker-dev:9000",
		}},
		// 0428-190: the transient, non-persisted ownership context of the
		// registering application (canonical runtime resource project plus
		// the environment metadata of the same runtime configuration).
		OwnershipAnchor:      "baseharbor-bravo-dev",
		OwnershipEnvironment: "dev",
		Legacy: &LegacyReconciliation{
			Source:            LegacySource{ID: LegacyKeycloakMetricsID, Providers: []capability.ProviderKind{capability.ProviderKeycloak}},
			Project:           project,
			CallerApplication: "bravo",
			// The interim ID collides with alpha's record by grammar, but the
			// owner binding keeps the foreign record verbatim.
			PreTarget: &PreTargetReconciliation{ID: interimID, Provider: capability.ProviderKeycloak, OwnerApplication: "bravo"},
		},
	}); err != nil {
		t.Fatalf("register bravo with pre-target convergence: %v", err)
	}
	sources, err := ListAll()
	if err != nil {
		t.Fatal(err)
	}
	var interimAfter *SignalSource
	bravoRecords := 0
	for i := range sources {
		if sources[i].ID == interimID && sources[i].Provider == capability.ProviderKeycloak {
			intermidAfter := sources[i]
			interimAfter = &intermidAfter
		}
		if sources[i].ID == registrationID && sources[i].Provider == capability.ProviderKeycloak {
			bravoRecords++
			if sources[i].OwnerApplication != "bravo" {
				t.Fatalf("bravo's registration lost its owner: %#v", sources[i])
			}
		}
	}
	if interimAfter == nil {
		t.Fatalf("alpha's interim record vanished - the collision grammar re-booked it: %#v", sources)
	}
	if *interimAfter != alphaInterim {
		t.Fatalf("alpha's interim record was altered by bravo's registration:\nbefore=%+v\nafter =%+v", alphaInterim, *interimAfter)
	}
	if bravoRecords != 1 {
		t.Fatalf("want exactly one bravo record under %q, got %d: %#v", registrationID, bravoRecords, sources)
	}
	for _, source := range sources {
		if source.ID == registrationID && source.OwnerApplication == "alpha" {
			t.Fatalf("alpha's interim record was re-booked onto bravo's target-scoped ID: %#v", source)
		}
	}
}
