package metrics

import (
	"context"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

// Shared per-panel probe behind BOTH Perses status faces (card 0428-264).
//
// One `baha app status --json` render exposes two Perses faces: the
// three-state perses.status and the infrastructure_dashboards availability
// map. Before this card each face ran its OWN probe, so a partial panel gap
// could drift between the two fields and a "verified" perses.status could
// coexist with an all-unavailable availability face for one manifest.
//
// This file owns the single probe execution and the derivation of BOTH faces
// from that one result, so the two faces read the same per-panel truth and
// cannot disagree.

// persesStatusProbeFn is the ONE shared per-panel probe behind BOTH Perses
// status faces (card 0428-264). It defaults to the real production probe, so a
// status render always resolves the materialized Prometheus endpoint and runs
// one real /api/v1/query per panel. It is a variable only so a test binary can
// script per-panel answers through the same seam the production path uses.
var persesStatusProbeFn = persesStatusProbeOnce

// SetPersesStatusProbeForTests installs a scripted per-panel probe behind BOTH
// Perses status faces for the duration of a test and returns the restore
// function. It is the test instrument for the shared-probe self-consistency
// proof (card 0428-264): a caller drives a real render with scripted partial
// panel answers instead of a live backend, through exactly the one seam the
// production path uses.
//
// The table is a test instrument by construction, in the sense of the existing
// SetManagedGatewayAliasResolverForTests precedent (0428-091): only this
// function writes it, it replaces the WHOLE probe (never a per-panel patch of
// the real one), a nil probe restores the production default, and no
// production code path ever calls it. Restore MUST run (t.Cleanup) so a later
// render in the same process cannot inherit a scripted probe.
func SetPersesStatusProbeForTests(probe func(context.Context, application.Manifest) (PersesInfraDashboardResult, error)) (restore func()) {
	if probe == nil {
		probe = persesStatusProbeOnce
	}
	prev := persesStatusProbeFn
	persesStatusProbeFn = probe
	return func() { persesStatusProbeFn = prev }
}

// persesStatusProbeOnce resolves the materialized Prometheus endpoint and the
// per-target HTTP client for m and runs the SINGLE per-panel probe exactly
// once, returning the shared PersesInfraDashboardResult. Both the three-state
// perses.status face and the infrastructure_dashboards availability face derive
// from this one result inside a single render, so the two faces cannot probe
// twice and drift (card 0428-264). The production CLI infra-dashboards entry
// point routes through VerifyPersesInfraDashboard, which uses the same builder,
// so it also lands on this one round-trip path.
func persesStatusProbeOnce(ctx context.Context, m application.Manifest) (PersesInfraDashboardResult, error) {
	files, _, err := persesPrometheusDatasourceEndpoint(m)
	if err != nil {
		return PersesInfraDashboardResult{}, &PersesInfraDashboardError{Detail: err.Error()}
	}
	client, err := providerHTTPClient(m, files)
	if err != nil {
		return PersesInfraDashboardResult{}, &PersesInfraDashboardError{Detail: err.Error()}
	}
	return BuildPersesInfraDashboardWithProbe(m, httpClientSeriesProbe{client: client})
}

// PersesStatusFaces derives the three-state perses.status AND the
// infrastructure_dashboards availability map from ONE probe execution for m, so
// both status faces in a single render read the same per-panel result and
// cannot disagree (card 0428-264). The returned persesStatus is the
// three-state contract derived from the shared result: a selected+pinned
// surface whose EVERY panel answered maps to verified, a PARTIAL panel gap maps
// to configured_unverified (the gap stays visible on the status face instead of
// being hidden behind an otherwise "verified" render), a silent or denied
// backend maps to configured_unverified, and an unselected surface maps to
// not_configured. The returned availability map mirrors the shared result's
// per-panel verdicts one-to-one (answered -> available, unanswered ->
// unavailable), so both faces always read the SAME per-panel truth: a panel the
// status face counts as answered is available in infrastructure_dashboards, a
// missing panel is unavailable there, and a verified status therefore never
// coexists with an all-unavailable availability face for the same manifest.
// When the shared probe fails closed (unselected, unpinned, missing/denied
// datasource), both faces fail closed together: persesStatus names the
// three-state verdict and every panel becomes an explicit unavailable entry,
// never a fabricated availability.
//
// The single probe runs through persesStatusProbeFn, the one seam both faces
// share, so there is no second HTTP probe path in the same render.
func PersesStatusFaces(ctx context.Context, m application.Manifest) (persesStatus *capability.PersesStatus, infrastructureDashboards map[string]PersesInfraDashboardAvailabilityEntry) {
	// Unselected surface exposes neither face — the shared manifest gate of
	// both contracts.
	if !m.Services.ObservabilityManagementUI || !m.Services.Perses {
		return persesStatusNotConfigured(), nil
	}
	// Operator-authentication gate BEFORE the live per-target Perses probe. The
	// three-state contract (internal/capability/perses.go:213-214) says a
	// "verified" verdict, and the live backend reachability it implies, is
	// produced only by an authenticated, authorized operator. PersesStatusFaces
	// is the ONE shared probe behind BOTH the perses.status face and the
	// infrastructure_dashboards availability face on the `baha app status
	// --json` machine-JSON render, and it issues real HTTP against the
	// materialized Prometheus backend. The `perses status` face
	// (reportPersesSurfaceStatus) already gates on exactly this operator seam
	// before any observation, so this probe seam MUST gate the same way: an
	// unauthorized caller fails closed to the documented configured_unverified
	// verdict with no live HTTP, never discloses live-backend reachability and
	// never reports verified. The availability face still exposes the full
	// per-panel inventory (card 0428-142 / infrastructure_dashboards), all
	// explicitly unavailable with a fail-closed reason — never a fabricated
	// available panel from a live backend an unauthorized caller could not reach.
	if _, ok := operatorauth.PrincipalFromContext(ctx); !ok {
		return persesStatusConfiguredUnverified(), failClosedInfraDashboards("operator authentication required: the Perses probe runs only for an authenticated, authorized operator")
	}
	res, err := persesStatusProbeFn(ctx, m)
	return derivePersesStatusFaces(res, err)
}

// derivePersesStatusFaces maps a SINGLE shared probe result onto BOTH status
// faces so they can never disagree (card 0428-264). The three-state status and
// the availability map are derived from the same res/err in one step:
//   - a shared-probe error fails both closed — perses.status to
//     configured_unverified and every panel to an explicit unavailable entry;
//   - a result with any missing panel (or no panels) resolves perses.status to
//     configured_unverified; only a result with no missing panels resolves it
//     to verified;
//   - the availability face mirrors every panel's per-panel verdict from the
//     SAME result, so a verified status never coexists with an all-unavailable
//     availability face for the same manifest.
func derivePersesStatusFaces(res PersesInfraDashboardResult, err error) (persesStatus *capability.PersesStatus, infrastructureDashboards map[string]PersesInfraDashboardAvailabilityEntry) {
	if err != nil {
		// Fail closed on every shared-probe error: the three-state face names
		// the configured_unverified verdict and every panel becomes an explicit
		// unavailable entry with the concrete reason.
		reason := err.Error()
		infraOut := make(map[string]PersesInfraDashboardAvailabilityEntry, len(infraPanelKeys()))
		for _, key := range infraPanelKeys() {
			infraOut[key.Key] = PersesInfraDashboardAvailabilityEntry{
				Key: key.Key, Backend: string(capability.ProviderPrometheus),
				Available: PersesInfraDashboardUnavailable, Reason: reason,
			}
		}
		return persesStatusConfiguredUnverified(), infraOut
	}
	// The shared single probe result: the three-state status derives from it,
	// and the availability face mirrors every panel's per-panel verdict.
	if res.MissingSignalCount() != 0 || len(res.Signals) == 0 {
		persesStatus = persesStatusConfiguredUnverified()
	} else {
		persesStatus = persesStatusVerified()
	}
	infraOut := make(map[string]PersesInfraDashboardAvailabilityEntry, len(res.Signals))
	for _, signal := range res.Signals {
		entry := PersesInfraDashboardAvailabilityEntry{
			Key: signal.Panel, Backend: string(capability.ProviderPrometheus),
			Available: PersesInfraDashboardAvailable, Query: signal.Query,
			Datasource: PersesInfraDatasourceName,
		}
		if signal.MissingSignal {
			entry.Available = PersesInfraDashboardUnavailable
			entry.Reason = "the panel's own series query answered no rows on the materialized Prometheus backend (explicit per-panel gap, never a silent 0)"
		}
		infraOut[entry.Key] = entry
	}
	return persesStatus, infraOut
}
