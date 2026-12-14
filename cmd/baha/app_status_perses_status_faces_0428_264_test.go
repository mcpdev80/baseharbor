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
	"github.com/mcpdev80/baseharbor/internal/metrics"
)

// Card 0428-264 cmd/baha regression: the two Perses status faces in ONE
// `baha app status --json` render must agree, because both derive from a single
// shared probe result.
//
// This test drives the GENUINE production render — collectApplicationStatusResult
// through `baha app status --json` — with a SCRIPTED partial panel gap installed
// at the one seam both faces share (metrics.SetPersesStatusProbeForTests). It
// deliberately does NOT use the co-fill helper (persesInfraCoFillReport): that
// helper only authors a not-applied manifest and reads the fail-closed face, so
// it can never produce a partial panel gap and cannot prove the two faces agree
// on an answered/missing split.
//
// The scripted probe replaces the WHOLE per-panel probe, so the render's four
// panel verdicts come from the scripted per-panel answers exactly as they would
// from a live backend: the production derivation (derivePersesStatusFaces) maps
// them onto BOTH faces.

// persesSharedProbeFacesReport decodes the two Perses status faces out of one
// `baha app status --json` render.
type persesSharedProbeFacesReport struct {
	State                    string                                                   `json:"state"`
	Perses                   *string                                                  `json:"perses"`
	InfrastructureDashboards map[string]metrics.PersesInfraDashboardAvailabilityEntry `json:"infrastructure_dashboards"`
}

// persesSharedProbePanels is the four-panel infrastructure inventory the shared
// probe reports on, in the production panel order.
var persesSharedProbePanels = []string{"cpu", "memory", "disk", "network"}

// persesSharedProbeApp authors an initialized repository whose observability
// management UI realizes Perses with an application metrics source, keeping the
// not-applied face, and returns the resolved manifest. The 0428-264 fixture: the
// shared probe seam is scripted by the caller AFTER authoring, so the render
// resolves a real manifest rather than a hand-built result.
func persesSharedProbeApp(t *testing.T, ctx context.Context, name string) application.Manifest {
	t.Helper()
	configureTestTarget(t)
	root := t.TempDir()
	m := application.New(name, "dev", false, false, false)
	m = application.WithWorkloadComponents(m, "api")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	const compose = "services:\n  api:\n    image: alpine:3.22\n    command: [sleep, infinity]\n"
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeInitializedAuthoredManifest(t, filepath.Join(root, application.RepositoryManifestName), m, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "status")
	if err != nil {
		t.Fatalf("resolve shared-probe application: %v", err)
	}
	return resolved.Manifest
}

// persesScriptedSharedProbeResult builds the shared probe result the scripted
// seam returns: exactly the named panels answered, the remaining panels the
// explicit missing-signal gap. Each panel keeps its own verdict — never one
// generic answer spread over all panels.
func persesScriptedSharedProbeResult(t *testing.T, answered map[string]bool) metrics.PersesInfraDashboardResult {
	t.Helper()
	var signals []metrics.PersesInfraPanelSignal
	for i, key := range persesSharedProbePanels {
		signals = append(signals, metrics.PersesInfraPanelSignal{
			Panel:         key,
			Query:         "baseharbor-0428-264-scripted-" + key,
			MissingSignal: !answered[key],
		})
		_ = i
	}
	return metrics.PersesInfraDashboardResult{Signals: signals}
}

// runBahaAppStatusJSONRuns renders `baha app status --json` through the
// production entry as a verified test operator and returns the parsed report.
func runBahaAppStatusSharedProbeReport(t *testing.T, ctx context.Context) persesSharedProbeFacesReport {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runWithIOAsTestOperator(ctx, []string{"app", "status", "--json"}, &stdout, &stderr)
	if err != nil && !strings.Contains(err.Error(), "container runtime orchestration not found") {
		t.Fatalf("baha app status --json failed: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	var report persesSharedProbeFacesReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("baha app status --json output is not the public report: %v\n%s", err, stdout.String())
	}
	return report
}

// TestBahaAppStatusTwoFacesAgreeUnderScriptedPartialPanelGap is the 0428-264
// scripted partial-panel regression in cmd/baha: one genuine
// `baha app status --json` render whose shared probe answers cpu and network but
// NOT memory and disk. The two Perses faces must agree in that single render:
//
//   - every answered panel is `available` in infrastructure_dashboards;
//   - every missing panel is `unavailable` with a concrete reason;
//   - perses.status is configured_unverified, because a partial gap is not a
//     fully verified render — the gap stays visible on the status face instead
//     of being hidden behind a "verified" verdict;
//   - a verified status never coincides with an all-unavailable availability
//     face for the same manifest.
func TestBahaAppStatusTwoFacesAgreeUnderScriptedPartialPanelGap(t *testing.T) {
	ctx := context.Background()
	persesSharedProbeApp(t, ctx, "perses-shared-probe-gap")

	// Script the partial gap at the ONE shared probe seam both faces use, and
	// count the consults so a second probe path in this render would show up.
	scripted := persesScriptedSharedProbeResult(t, map[string]bool{"cpu": true, "network": true})
	calls := 0
	restore := metrics.SetPersesStatusProbeForTests(func(context.Context, application.Manifest) (metrics.PersesInfraDashboardResult, error) {
		calls++
		return scripted, nil
	})
	t.Cleanup(restore)

	report := runBahaAppStatusSharedProbeReport(t, ctx)

	// The shared probe ran EXACTLY ONCE for this render: the scripted answers are
	// what both faces derive from, and no second probe path ran alongside them.
	if calls != 1 {
		t.Fatalf("both Perses status faces must derive from ONE shared probe execution per render, got %d probe consults", calls)
	}

	// Both faces are present in the SAME render.
	if report.Perses == nil {
		t.Fatal("perses.status must be present in the render")
	}
	if len(report.InfrastructureDashboards) != len(persesSharedProbePanels) {
		t.Fatalf("infrastructure_dashboards must expose all four infra panels in the render, got %d: %+v", len(report.InfrastructureDashboards), report.InfrastructureDashboards)
	}

	// The two faces agree panel-by-panel with the scripted shared result.
	for _, key := range persesSharedProbePanels {
		entry, ok := report.InfrastructureDashboards[key]
		if !ok {
			t.Fatalf("panel %q must be present in the shared availability face", key)
		}
		if key == "cpu" || key == "network" {
			if entry.Available != "available" {
				t.Fatalf("answered panel %q must be available, got %+v", key, entry)
			}
			continue
		}
		if entry.Available != "unavailable" {
			t.Fatalf("missing panel %q must be unavailable, got %+v", key, entry)
		}
		if strings.TrimSpace(entry.Reason) == "" {
			t.Fatalf("missing panel %q must name the concrete gap reason", key)
		}
	}

	// The status face: a partial panel gap is NOT a verified render.
	if *report.Perses != "configured_unverified" {
		t.Fatalf("a partial-panel gap must resolve perses.status to configured_unverified, got %q", *report.Perses)
	}

	// The self-consistency invariant: a verified status never coincides with an
	// all-unavailable availability face for the same manifest.
	if *report.Perses == "verified" {
		allUnavailable := true
		for _, entry := range report.InfrastructureDashboards {
			if entry.Available != "unavailable" {
				allUnavailable = false
			}
		}
		if allUnavailable {
			t.Fatal("a verified perses.status must never coincide with an all-unavailable availability face for the same manifest")
		}
	}

	// The availability face keeps the two-verdict contract and the Prometheus
	// data owner on every panel.
	for key, entry := range report.InfrastructureDashboards {
		if entry.Backend != string(capability.ProviderPrometheus) {
			t.Fatalf("availability panel %q backend = %q, want the Prometheus data owner", key, entry.Backend)
		}
		if entry.Available != "available" && entry.Available != "unavailable" {
			t.Fatalf("availability panel %q = %q, not the two-verdict contract", key, entry.Available)
		}
	}
}

// TestBahaAppStatusTwoFacesFullyAnsweredShareOneProbeResult is the positive
// counterpart through the same genuine render: a shared probe answering every
// panel resolves perses.status to verified and every panel to available, both
// derived from that one result.
func TestBahaAppStatusTwoFacesFullyAnsweredShareOneProbeResult(t *testing.T) {
	ctx := context.Background()
	persesSharedProbeApp(t, ctx, "perses-shared-probe-full")

	scripted := persesScriptedSharedProbeResult(t, map[string]bool{"cpu": true, "memory": true, "disk": true, "network": true})
	restore := metrics.SetPersesStatusProbeForTests(func(context.Context, application.Manifest) (metrics.PersesInfraDashboardResult, error) {
		return scripted, nil
	})
	t.Cleanup(restore)

	report := runBahaAppStatusSharedProbeReport(t, ctx)
	if report.Perses == nil {
		t.Fatal("perses.status must be present in the render")
	}
	if *report.Perses != "verified" {
		t.Fatalf("a fully answered shared probe must resolve perses.status to verified, got %q", *report.Perses)
	}
	for _, key := range persesSharedProbePanels {
		entry, ok := report.InfrastructureDashboards[key]
		if !ok {
			t.Fatalf("panel %q must be present in the shared availability face", key)
		}
		if entry.Available != "available" {
			t.Fatalf("a fully answered shared probe must leave panel %q available, got %+v", key, entry)
		}
	}
}
