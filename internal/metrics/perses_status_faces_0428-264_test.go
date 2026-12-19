package metrics

import (
	"context"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

// Card 0428-264 self-consistency regression for the shared single probe behind
// the two Perses status faces in one `baha app status --json` render.
//
// Before 0428-264 the status face (`perses.status`) and the availability face
// (`infrastructure_dashboards`) each ran their own probe, so a partial panel
// gap could drift between the two fields and a "verified" perses.status could
// coexist with an all-unavailable availability face for the same manifest.
// PersesStatusFaces now runs ONE probe and derives BOTH faces from that single
// result, so the two cannot disagree.
//
// Every derivation test below drives the REAL entry point
// PersesStatusFaces through persesStatusProbeFn — the one seam both faces
// share — so a scripted probe result flows through the production derivation
// exactly as a live backend answer would. No test reaches into the
// derivation helper directly and no test runs a second probe path.

// scriptedProbeCounting counts how many times the shared probe seam was
// consulted, so a test can prove the render runs exactly one probe.
type scriptedProbeCounting struct {
	calls *int
	res   PersesInfraDashboardResult
	err   error
}

func (s scriptedProbeCounting) query(context.Context, application.Manifest) (PersesInfraDashboardResult, error) {
	*s.calls++
	return s.res, s.err
}

// partialGapResult builds a shared probe result for m with a scripted partial
// panel gap: the answered panel keys answer present, the remaining panels are
// missing. It is the per-panel evidence shape PersesStatusFaces derives both
// faces from.
func partialGapResult(t *testing.T, m application.Manifest, answered []string) PersesInfraDashboardResult {
	t.Helper()
	sources := []observability.MetricsSource{persesProviderSource("tempo:runtime", capability.ProviderTempo)}
	queries := persesInfraQueriesOf(t, m, sources)
	answeredQueries := map[string]bool{}
	for _, a := range answered {
		answeredQueries[a] = true
	}
	var signals []PersesInfraPanelSignal
	for _, key := range infraPanelKeys() {
		q := queries[key.Key]
		signals = append(signals, PersesInfraPanelSignal{
			Panel: key.Key, Query: q, MissingSignal: !answeredQueries[q],
		})
	}
	return PersesInfraDashboardResult{Signals: signals}
}

// scriptFacesProbe installs the scripted shared probe behind PersesStatusFaces
// and returns both derived faces, asserting the render consulted the shared
// seam exactly ONCE. Deriving the faces through this helper is what makes the
// one-probe proof real: a second probe path in the same render would show up
// here as calls != 1.
func scriptFacesProbe(t *testing.T, res PersesInfraDashboardResult, err error) (persesStatus *capability.PersesStatus, infrastructureDashboards map[string]PersesInfraDashboardAvailabilityEntry) {
	t.Helper()
	calls := 0
	restore := SetPersesStatusProbeForTests(scriptedProbeCounting{calls: &calls, res: res, err: err}.query)
	t.Cleanup(restore)
	// The 0428-266 operator-auth gate keeps the live per-target Perses probe
	// behind a verified operator, so this test must present one or it would
	// measure the gate instead of the shared derivation.
	ctx := operatorauth.WithVerifiedTestOperator(t.Context())
	persesStatus, infrastructureDashboards = PersesStatusFaces(ctx, persesPrometheusDatasourceManifest())
	if calls != 1 {
		t.Fatalf("both status faces must derive from ONE shared probe execution per render, got %d probe consults", calls)
	}
	return persesStatus, infrastructureDashboards
}

// TestPersesStatusFacesSharesOneProbePartialPanelGap is the 0428-264 partial
// panel-gap regression driven through the real PersesStatusFaces entry point:
// the shared probe answers a subset of the four infra panels. The answered
// panels are `available` in infrastructure_dashboards while the missing panels
// are `unavailable`; perses.status resolves to configured_unverified (a
// partial gap is not fully verified) — never a fabricated verified that would
// hide the gap. Both faces come from the SAME single probe result, so a panel
// the status face counts as answered is available in infrastructure_dashboards
// and the two cannot disagree.
func TestPersesStatusFacesSharesOneProbePartialPanelGap(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	m := persesPrometheusDatasourceManifest()
	source := persesProviderSource("tempo:runtime", capability.ProviderTempo)
	persesMaterializeProvider(t, m, source)
	queries := persesInfraQueriesOf(t, m, []observability.MetricsSource{source})

	res := partialGapResult(t, m, []string{queries["cpu"], queries["disk"], queries["network"]})
	persesStatus, infra := scriptFacesProbe(t, res, nil)

	// The three-state face: a partial gap is not fully verified, so the status
	// face resolves to configured_unverified (never a fabricated verified that
	// would hide the gap). The availability face still shows which panels
	// answered, so the two faces agree on the gap.
	if isVerified(persesStatus) {
		t.Fatalf("a partial-panel gap must not resolve perses.status to verified, got %v", persesStatus)
	}
	if persesStatus == nil || *persesStatus != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("a partial-panel gap must resolve perses.status to %q, got %v", capability.PersesStatusConfiguredUnverified, persesStatus)
	}

	// Both faces expose all four panels, derived from the SAME shared result.
	if len(infra) != len(infraPanelKeys()) {
		t.Fatalf("infrastructure_dashboards must expose all four panels, got %d", len(infra))
	}

	// The answered panels are available; the missing memory panel is unavailable.
	for _, key := range []string{"cpu", "memory", "disk", "network"} {
		entry, ok := infra[key]
		if !ok {
			t.Fatalf("panel %q missing from the shared availability face", key)
		}
		if key != "memory" {
			if entry.Available != PersesInfraDashboardAvailable || entry.Reason != "" {
				t.Fatalf("answered panel %q must be available without a gap reason, got %+v", key, entry)
			}
			continue
		}
		if entry.Available != PersesInfraDashboardUnavailable || entry.Reason == "" {
			t.Fatalf("missing panel %q must be unavailable with a reason, got %+v", key, entry)
		}
	}

	// The two faces agree panel-by-panel on the SHARED result: every panel the
	// availability face calls available is a panel the shared probe answered,
	// and the availability face is neither empty nor all-unavailable while the
	// status face names a non-verified verdict derived from the same result.
	answered := map[string]bool{}
	for _, signal := range res.Signals {
		answered[signal.Panel] = !signal.MissingSignal
	}
	for key, entry := range infra {
		want := PersesInfraDashboardUnavailable
		if answered[key] {
			want = PersesInfraDashboardAvailable
		}
		if entry.Available != want {
			t.Fatalf("panel %q availability = %q, but the shared probe answered=%v for it", key, entry.Available, answered[key])
		}
	}

	// Self-consistency invariant: a verified perses.status must never coexist
	// with an all-unavailable availability face for the same manifest. The
	// availability face here shows one gap, so the invariant holds.
	if isVerified(persesStatus) {
		allUnavailable := true
		for _, entry := range infra {
			if entry.Available != PersesInfraDashboardUnavailable {
				allUnavailable = false
				break
			}
		}
		if allUnavailable {
			t.Fatal("a verified perses.status must never coexist with an all-unavailable availability face for the same manifest")
		}
	}
}

// TestPersesStatusFacesSharesOneProbeFullyAnsweredVerifies is the positive
// counterpart through the SAME shared probe seam: a render whose single probe
// answered EVERY panel resolves perses.status to verified and every panel to
// available, from that one result.
func TestPersesStatusFacesSharesOneProbeFullyAnsweredVerifies(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	m := persesPrometheusDatasourceManifest()
	source := persesProviderSource("tempo:runtime", capability.ProviderTempo)
	persesMaterializeProvider(t, m, source)
	queries := persesInfraQueriesOf(t, m, []observability.MetricsSource{source})

	var answered []string
	for _, key := range []string{"cpu", "memory", "disk", "network"} {
		answered = append(answered, queries[key])
	}
	persesStatus, infra := scriptFacesProbe(t, partialGapResult(t, m, answered), nil)

	if !isVerified(persesStatus) {
		t.Fatalf("a fully answered shared probe must resolve perses.status to verified, got %v", persesStatus)
	}
	for _, key := range []string{"cpu", "memory", "disk", "network"} {
		entry, ok := infra[key]
		if !ok {
			t.Fatalf("panel %q missing from the shared availability face", key)
		}
		if entry.Available != PersesInfraDashboardAvailable {
			t.Fatalf("a fully answered shared probe must leave panel %q available, got %+v", key, entry)
		}
	}
}

// TestPersesStatusFacesSharedSilentBackendBothFailClosed pins that a fully
// silent shared backend fails BOTH faces closed together from the SAME single
// probe result: perses.status resolves to configured_unverified (never
// verified) and every panel is an explicit unavailable entry — the
// verified/all-unavailable drift is impossible because both derive from one
// all-missing shared result.
func TestPersesStatusFacesSharedSilentBackendBothFailClosed(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	m := persesPrometheusDatasourceManifest()
	silent := partialGapResult(t, m, nil)
	persesStatus, infra := scriptFacesProbe(t, silent, nil)

	if isVerified(persesStatus) {
		t.Fatal("a silent shared backend must not resolve perses.status to verified")
	}
	if persesStatus == nil || *persesStatus != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("a silent shared backend must resolve perses.status to %q, got %v", capability.PersesStatusConfiguredUnverified, persesStatus)
	}
	if len(infra) != len(infraPanelKeys()) {
		t.Fatalf("a silent shared backend must expose every panel as unavailable, got %d entries", len(infra))
	}
	for key, entry := range infra {
		if entry.Available != PersesInfraDashboardUnavailable || entry.Reason == "" {
			t.Fatalf("panel %q must be unavailable with a reason on a silent shared backend, got %+v", key, entry)
		}
	}
	// The invariant: an all-unavailability face must never be paired with a
	// verified status.
	if isVerified(persesStatus) {
		t.Fatal("an all-unavailable availability face must never coexist with a verified perses.status")
	}
}

// TestPersesStatusFacesSharedDeniedBackendBothFailClosed pins that a denied
// shared probe (transport error, e.g. HTTP 401 to each panel) fails both faces
// closed together from that single probe result: perses.status to
// configured_unverified and every panel to an explicit unavailable entry with
// the shared error reason.
func TestPersesStatusFacesSharedDeniedBackendBothFailClosed(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	persesStatus, infra := scriptFacesProbe(t, PersesInfraDashboardResult{}, &PersesInfraDashboardError{Detail: "denied"})

	if isVerified(persesStatus) {
		t.Fatal("a denied shared probe must not resolve perses.status to verified")
	}
	if persesStatus == nil || *persesStatus != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("a denied shared probe must resolve perses.status to %q, got %v", capability.PersesStatusConfiguredUnverified, persesStatus)
	}
	for key, entry := range infra {
		if entry.Available != PersesInfraDashboardUnavailable || entry.Reason == "" {
			t.Fatalf("panel %q must be unavailable with a reason on a denied shared probe, got %+v", key, entry)
		}
	}
}

// TestPersesStatusFacesUnselectedExposesNeitherFace is guarded at the entry
// point; this pins the shared entry gate for the unselected surface, including
// that no shared probe runs at all for it.
func TestPersesStatusFacesUnselectedExposesNeitherFace(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	m := persesPrometheusDatasourceManifest()
	m.Services.Perses = false
	m.Services.ObservabilityManagementUI = false
	// The shared manifest gate lives in PersesStatusFaces before any probe runs;
	// an unselected surface short-circuits there and exposes neither face.
	if isUnselected(m) != true {
		t.Fatal("fixture must be unselected")
	}
	calls := 0
	restore := SetPersesStatusProbeForTests(scriptedProbeCounting{calls: &calls, err: nil}.query)
	t.Cleanup(restore)
	persesStatus, infra := PersesStatusFaces(operatorauth.WithVerifiedTestOperator(t.Context()), m)
	if calls != 0 {
		t.Fatalf("an unselected surface must not run the shared probe, got %d consults", calls)
	}
	if persesStatus == nil || *persesStatus != capability.PersesStatusNotConfigured {
		t.Fatalf("an unselected surface must expose not_configured, got %v", persesStatus)
	}
	if len(infra) != 0 {
		t.Fatalf("an unselected surface must expose no infrastructure_dashboards face, got %+v", infra)
	}
}

// isUnselected reports the shared manifest gate of both status faces.
func isUnselected(m application.Manifest) bool {
	return !m.Services.ObservabilityManagementUI || !m.Services.Perses
}

// isVerified reports whether the three-state status pointer names verified.
func isVerified(s *capability.PersesStatus) bool {
	return s != nil && *s == capability.PersesStatusVerified
}
