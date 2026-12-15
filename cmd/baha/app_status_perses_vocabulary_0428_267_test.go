package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
)

// persesDocumentedStateVocabulary is the ONE canonical vocabulary every Perses
// status field emits (docs/spec/management-access-v1.md, EN and DE):
// not_configured / configured_unverified / verified. Card 0428-267: a consumer
// parsing `baha app status --json` or `baha app perses status --json` must
// never have to match divergent spellings (the historic not-configured /
// "not configured" / unreachable variants) for the same concept. This list is
// the spec's value set verbatim; if the code and the spec diverge again, this
// regression turns red on BOTH status surfaces.
var persesDocumentedStateVocabulary = map[string]bool{
	string(capability.PersesStatusNotConfigured):        true,
	string(capability.PersesStatusConfiguredUnverified): true,
	string(capability.PersesStatusVerified):             true,
}

// persesAppStatusVocabulary decodes the Perses status fields of the machine
// `baha app status --json` face: the three-state perses field, the
// per-backend witness and the alert-evaluator check. The deployment "state"
// key of that face is the application lifecycle state, NOT a Perses status
// field, so it is deliberately not decoded here.
type persesAppStatusVocabulary struct {
	Perses               *string                      `json:"perses"`
	PersesBackendWitness []persesBackendSignalVerdict `json:"perses_backend_witness"`
	Checks               []application.StatusCheck    `json:"checks"`
}

// persesSurfaceVocabulary decodes the Perses status fields of the
// `baha app perses status --json` face: the surface state, the per-backend
// witness under its own field name and the alert-evaluator observation.
type persesSurfaceVocabulary struct {
	State          string                       `json:"state"`
	BackendWitness []persesBackendSignalVerdict `json:"backend_witness"`
	AlertEvaluator *application.StatusCheck     `json:"alert_evaluator"`
}

// assertPersesVocabularyMembership fails on the first emitted Perses state
// string outside the documented vocabulary, naming the field it came from.
func assertPersesVocabularyMembership(t *testing.T, surface string, fields map[string]string) {
	t.Helper()
	for _, field := range []string{"state", "perses", "perses_backend_witness", "backend_witness", "alert_evaluator", "checks"} {
		state, ok := fields[field]
		if !ok || state == "" {
			continue
		}
		if !persesDocumentedStateVocabulary[state] {
			t.Fatalf("%s emits %s=%q, which is outside the documented Perses vocabulary {not_configured, configured_unverified, verified} (docs/spec/management-access-v1.md)", surface, field, state)
		}
	}
}

// persesVocabularyFields collects every emitted Perses state string of one
// rendered report into a field->state map for the membership assertion.
func persesVocabularyFields(report any, out map[string]string) {
	switch r := report.(type) {
	case persesAppStatusVocabulary:
		if r.Perses != nil {
			out["perses"] = *r.Perses
		}
		for _, v := range r.PersesBackendWitness {
			out["perses_backend_witness"] = string(v.State)
		}
		for _, c := range r.Checks {
			if c.Name == alertEvaluatorObservationName {
				out["checks"] = c.State
			}
		}
	case persesSurfaceVocabulary:
		out["state"] = r.State
		for _, v := range r.BackendWitness {
			out["backend_witness"] = string(v.State)
		}
		if r.AlertEvaluator != nil {
			out["alert_evaluator"] = r.AlertEvaluator.State
		}
	}
}

// TestPersesStatusSurfacesEmitOnlyDocumentedVocabulary is the card 0428-267
// regression: it renders BOTH status surfaces through the production CLI
// entry (the machine `baha app status --json` face and the
// `baha app perses status --json` face) and asserts every emitted Perses
// state string is a member of the documented vocabulary. It runs in the CI
// group covering cmd/baha ("PR · Go unit", Hosted CI).
func TestPersesStatusSurfacesEmitOnlyDocumentedVocabulary(t *testing.T) {
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	ctx := t.Context()
	configureTestTarget(t)
	persesWitnessProbeApp(t, ctx, persesWitnessAppName(t), func(m application.Manifest) application.Manifest {
		// Declare all three backend signals so the witness renders the full
		// declared-but-unproven fail-closed path on both faces.
		m = application.WithLogsCollection(m, "application")
		return application.WithOTLPTelemetry(m, "traces")
	})

	// Face 1: the machine `baha app status --json` result — the perses
	// three-state field, the backend witness and the alert-evaluator check.
	var appOut, appErr bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "status", "--json"}, &appOut, &appErr); err != nil && !strings.Contains(err.Error(), "container runtime orchestration not found") {
		t.Fatalf("baha app status --json failed: %v\nstdout: %s\nstderr: %s", err, appOut.String(), appErr.String())
	}
	var appReport persesAppStatusVocabulary
	if err := json.Unmarshal(appOut.Bytes(), &appReport); err != nil {
		t.Fatalf("baha app status --json output is not the public report: %v\n%s", err, appOut.String())
	}
	if len(appReport.PersesBackendWitness) == 0 {
		t.Fatalf("the app status face emitted no backend witness to check; got:\n%s", appOut.String())
	}
	appFields := map[string]string{}
	persesVocabularyFields(appReport, appFields)
	if len(appFields) == 0 {
		t.Fatalf("the app status face exposed no Perses status field at all; got:\n%s", appOut.String())
	}
	assertPersesVocabularyMembership(t, "baha app status --json", appFields)

	// Face 2: the `baha app perses status --json` result — the surface state,
	// the same witness under its own field name and the alert-evaluator
	// observation.
	var persesOut, persesErr bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "perses", "status", "--json"}, &persesOut, &persesErr); err != nil {
		t.Fatalf("baha app perses status --json failed: %v\nstdout: %s\nstderr: %s", err, persesOut.String(), persesErr.String())
	}
	var persesReport persesSurfaceVocabulary
	if err := json.Unmarshal(persesOut.Bytes(), &persesReport); err != nil {
		t.Fatalf("baha app perses status --json output is not the public report: %v\n%s", err, persesOut.String())
	}
	if len(persesReport.BackendWitness) == 0 {
		t.Fatalf("the perses status face emitted no backend witness to check; got:\n%s", persesOut.String())
	}
	persesFields := map[string]string{}
	persesVocabularyFields(persesReport, persesFields)
	assertPersesVocabularyMembership(t, "baha app perses status --json", persesFields)

	// Negative guard against the historic spellings: the membership assertion
	// above already rejects them; this names them explicitly so a regression
	// message points at the historic drift, not just at "unknown value".
	for _, forbidden := range []string{"not configured", "not-configured", "unreachable", "unavailable", "configured"} {
		if persesDocumentedStateVocabulary[forbidden] {
			t.Fatalf("test defect: historic spelling %q is inside the documented vocabulary", forbidden)
		}
		for surface, fields := range map[string]map[string]string{
			"baha app status --json":        appFields,
			"baha app perses status --json": persesFields,
		} {
			for field, state := range fields {
				if state == forbidden {
					t.Fatalf("%s emits %s=%q, the historic spelling; the canonical vocabulary is not_configured/configured_unverified/verified", surface, field, state)
				}
			}
		}
	}
}
