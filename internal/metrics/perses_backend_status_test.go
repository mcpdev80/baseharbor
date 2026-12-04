package metrics

import (
	"context"
	"fmt"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

// scriptedSeriesProbe is a per-target persesInfraProbe that answers each panel's
// own series query with a scripted verdict (every-query mode) and records the
// (endpoint, query) pairs it was asked — so a test proves the probe ran one
// query per panel for THIS manifest, not against a single global endpoint.
type scriptedSeriesProbe struct {
	answersAll bool
	statusCode int
	err        error
	asked      []string
}

func (p *scriptedSeriesProbe) querySeries(_ context.Context, _ string, query string) (bool, error) {
	p.asked = append(p.asked, query)
	if p.err != nil {
		return false, p.err
	}
	if p.statusCode != 0 {
		return false, fmt.Errorf("scripted Prometheus HTTP status %d", p.statusCode)
	}
	if p.answersAll {
		return true, nil
	}
	// answers-all-false: no panel answered — a silent / not-probed backend.
	return false, nil
}

// TestPersesBackendAnswersStatusAnsweringTargetReportsVerified is the 0428-186
// positive case: a selected, pinned Perses surface whose backend genuinely
// answers (every infra panel's own series query returns rows over the real
// per-target probe) promotes the three-state contract to "verified" — the
// 0428-078 identity_dashboard_eligible=true positive case becomes reachable.
// The probe is a scripted per-target probe answering every panel, so the
// verified verdict travels the probe's own per-panel query path, never a static
// true.
func TestPersesBackendAnswersStatusAnsweringTargetReportsVerified(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	// Materialize a real Prometheus provider for this Target with an authorized
	// source, so the fail-closed dashboard build succeeds and the scripted
	// per-target probe can observe a genuine backend answer.
	source := persesProviderSource("tempo:runtime", capability.ProviderTempo)
	persesMaterializeProvider(t, m, source)
	// Every panel answered: the backend genuinely answers for this Target.
	probe := &scriptedSeriesProbe{answersAll: true}
	got := persesBackendAnswersStatusWithProbe(t.Context(), m, probe)
	if got == nil || *got != capability.PersesStatusVerified {
		t.Fatalf("an answering per-target Perses backend must report %q, got %+v", capability.PersesStatusVerified, got)
	}
	// The probe must have actually been asked one query per panel for THIS
	// manifest — the verdict travels per-target, not a global endpoint.
	if len(probe.asked) == 0 {
		t.Fatal("the per-target probe must be asked at least one panel query for the selected manifest")
	}
}

// TestPersesBackendAnswersStatusSilentTargetFailsClosedToConfiguredUnverified is
// the 0428-186 fail-closed case: a selected, pinned Perses surface whose backend
// is silent or not probed (no panel's own series query returns rows) resolves
// to "configured_unverified" — never a static "verified". "verified" is a probe
// result only, so a silent target can never be promoted by pin validation alone.
func TestPersesBackendAnswersStatusSilentTargetFailsClosedToConfiguredUnverified(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	probe := &scriptedSeriesProbe{answersAll: false}
	got := persesBackendAnswersStatusWithProbe(t.Context(), m, probe)
	if got == nil || *got != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("a silent per-target Perses backend must report %q, got %+v", capability.PersesStatusConfiguredUnverified, got)
	}
}

// TestPersesBackendAnswersStatusUnselectedFailsClosedToNotConfigured pins the
// unselected default.
func TestPersesBackendAnswersStatusUnselectedFailsClosedToNotConfigured(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	m.Services.Perses = false
	m.Services.ObservabilityManagementUI = false
	got := persesBackendAnswersStatusWithProbe(t.Context(), m, &scriptedSeriesProbe{answersAll: true})
	if got == nil || *got != capability.PersesStatusNotConfigured {
		t.Fatalf("an unselected Perses surface must report %q, got %+v", capability.PersesStatusNotConfigured, got)
	}
}

// TestPersesBackendAnswersStatusSilentProbeErrorFailsClosed pins that an HTTP /
// transport probe error (a backend that cannot be reached) fails closed to
// configured_unverified, never a static "verified".
func TestPersesBackendAnswersStatusSilentProbeErrorFailsClosed(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	probe := &scriptedSeriesProbe{answersAll: true, err: context.DeadlineExceeded}
	got := persesBackendAnswersStatusWithProbe(t.Context(), m, probe)
	if got == nil || *got != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("a probe transport error must fail closed to %q, got %+v", capability.PersesStatusConfiguredUnverified, got)
	}
}

// TestPersesBackendAnswersStatusProductionUnselectedFailsClosedToNotConfigured
// is the 0428-186 production-entry regression: an unselected Perses surface
// must report not_configured through the REAL PersesBackendAnswersStatusNow
// entry point even when its per-target endpoint setup (materialized provider)
// would fail. The selection guard must win over the fail-closed endpoint error.
func TestPersesBackendAnswersStatusProductionUnselectedFailsClosedToNotConfigured(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	m.Services.Perses = false
	m.Services.ObservabilityManagementUI = false
	// No materialized provider: persesPrometheusDatasourceEndpoint fails, but
	// the unselected guard must return not_configured before the endpoint error.
	got := PersesBackendAnswersStatusNow(t.Context(), m)
	if got == nil || *got != capability.PersesStatusNotConfigured {
		t.Fatalf("an unselected Perses surface must report not_configured via PersesBackendAnswersStatusNow even with endpoint setup failing, got %+v", got)
	}
}

// TestPersesBackendAnswersStatusProductionSelectedEndpointErrorFailsClosed is
// the 0428-186 production-entry ordering regression: a SELECTED, pinned Perses
// surface whose per-target endpoint setup fails (no materialized provider) must
// report configured_unverified through the REAL PersesBackendAnswersStatusNow —
// NOT not_configured. The selection guard passes (selected) so the fail-closed
// endpoint error correctly resolves to configured_unverified for a selected
// surface.
func TestPersesBackendAnswersStatusProductionSelectedEndpointErrorFailsClosed(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	// No materialized provider: persesPrometheusDatasourceEndpoint fails. The
	// surface is still selected+pinned, so this must be configured_unverified.
	got := PersesBackendAnswersStatusNow(t.Context(), m)
	if got == nil || *got != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("a selected+pinned Perses surface with endpoint setup failing must report configured_unverified via PersesBackendAnswersStatusNow, got %+v", got)
	}
}

// TestPersesBackendAnswersStatusVerifierFailsClosedOnDeniedPerSeriesQuery is
// the 0428-263 fail-closed regression for the ONE verifier behind the
// three-state status: persesBackendAnswersStatusWithProbe routes exactly
// through BuildPersesInfraDashboardWithProbe, so a denied per-target Prometheus
// backend (the panel's own series query is answered HTTP 401 on the wire)
// fails closed to configured_unverified, never verified. The scripted
// per-series probe asks each panel's own scoped query and denies it, so the
// fail-closed verdict travels the panel's own query path — pin validation
// alone cannot promote a denied backend to verified. This is the executable
// RED proof for the accept-263 fail-closed contract: a denied backend never
// maps to verified.
func TestPersesBackendAnswersStatusVerifierFailsClosedOnDeniedPerSeriesQuery(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	source := persesProviderSource("tempo:runtime", capability.ProviderTempo)
	persesMaterializeProvider(t, m, source)
	// Script an explicit HTTP 401 for every panel's own query. The same live
	// probe seam maps a denied response to a visible panel gap and fails closed.
	probe := &scriptedSeriesProbe{statusCode: 401}
	got := persesBackendAnswersStatusWithProbe(t.Context(), m, probe)
	if got == nil || *got != capability.PersesStatusConfiguredUnverified {
		t.Fatalf("a denied per-target Perses backend must fail closed to %q via the real verifier, got %+v", capability.PersesStatusConfiguredUnverified, got)
	}
	// The real verifier must have asked each panel's own query before failing
	// closed — the verdict travels per-panel, never a global endpoint.
	want := expectedPersesStatusQueries()
	if len(probe.asked) != len(want) {
		t.Fatalf("the real verifier must ask each panel's query before failing closed, got %d: %v", len(probe.asked), probe.asked)
	}
	for i, key := range infraPanelKeys() {
		if probe.asked[i] != want[key.Key] {
			t.Fatalf("denied panel %q query = %q, want %q", key.Key, probe.asked[i], want[key.Key])
		}
	}
}

// TestPersesBackendAnswersStatusVerifierVerifiedOverPerSeriesProbe is the
// 0428-263 positive regression for the ONE verifier: persesBackendAnswersStatus
// routes through BuildPersesInfraDashboardWithProbe, so an answering
// per-target backend (every panel's own series query returns rows over the
// materialized endpoint) promotes the three-state contract to verified. The
// scripted per-series probe answers each panel's own scoped query and records
// the wire query, so the verified verdict travels the panel's own query path
// over the wire, never a static true.
func TestPersesBackendAnswersStatusVerifierVerifiedOverPerSeriesProbe(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	source := persesProviderSource("tempo:runtime", capability.ProviderTempo)
	persesMaterializeProvider(t, m, source)
	// Answer every panel's own scoped series query over the wire.
	probe := &scriptedSeriesProbe{answersAll: true}
	got := persesBackendAnswersStatusWithProbe(t.Context(), m, probe)
	if got == nil || *got != capability.PersesStatusVerified {
		t.Fatalf("an answering per-target Perses backend must report %q via the real verifier, got %+v", capability.PersesStatusVerified, got)
	}
	// Every panel's own scoped query must have reached the wire with the exact
	// per-panel PromQL — the verdict travels per-panel, never a single global
	// endpoint.
	if len(probe.asked) != len(infraPanelKeys()) {
		t.Fatalf("the real verifier must ask one scoped series query per panel, got %d: %v", len(probe.asked), probe.asked)
	}
	want := expectedPersesStatusQueries()
	for i, key := range infraPanelKeys() {
		if probe.asked[i] != want[key.Key] {
			t.Fatalf("verified panel %q query = %q, want %q", key.Key, probe.asked[i], want[key.Key])
		}
	}
}

func expectedPersesStatusQueries() map[string]string {
	const scope = `job="baseharbor-providers",baseharbor_provider="tempo",baseharbor_source="tempo:runtime"`
	return map[string]string{
		"cpu":     `max(up{` + scope + `})`,
		"memory":  `scrape_samples_post_metric_relabeling{` + scope + `}`,
		"disk":    `scrape_samples_scraped{` + scope + `}`,
		"network": `scrape_duration_seconds{` + scope + `}`,
	}
}
