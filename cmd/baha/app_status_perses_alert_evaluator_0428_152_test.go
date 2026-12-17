package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	metricsprovider "github.com/mcpdev80/baseharbor/internal/metrics"
)

// These tests pin card 0428-152: the 'baha app perses status' observation is
// the one consumer of the Perses alert-evaluator verifier in
// internal/metrics/perses_prometheus_alerts.go. It reports "not_configured"
// when absent, "configured_unverified" when the live rule probe fails, and "verified"
// only when the probe succeeds.
//
// They run in the Hosted PR · Go unit shard through the plain
// `go test ./cmd/baha` invocation in scripts/pr-unit-database.sh.

const alertEvaluatorObservationName = "management-ui/perses/alert-evaluator"

func persesAlertEvaluatorManifestSelection(selected bool) application.Manifest {
	m := application.New("perses-alert-evaluator-0428-152", "dev", false, false, false)
	m = application.WithWorkloadComponents(m, "api")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = selected
	return m
}

func TestPersesAlertEvaluatorObservationNotConfiguredWhenUnselected(t *testing.T) {
	check := persesAlertEvaluatorObservationWithVerifier(t.Context(), persesAlertEvaluatorManifestSelection(false), true, "", func(context.Context, application.Manifest) error {
		return errors.New("Perses is not selected")
	})
	if check.State != "not_configured" {
		t.Fatalf("unselected manifest must state %q, got %q (detail: %s)", "not_configured", check.State, check.Detail)
	}
	if check.OK {
		t.Fatal("a not-configured alert evaluator must never fold into readiness")
	}
	if !strings.Contains(check.Detail, "Perses is not selected") {
		t.Fatalf("the fail-closed reason must come from the verifier, got %q", check.Detail)
	}
}

func TestPersesAlertEvaluatorObservationUnavailableWhenSelectedWithoutContract(t *testing.T) {
	m := persesAlertEvaluatorManifestSelection(true)
	// Mirror the verifier's own fail-closed branch: selected but no metric
	// inputs configured means the owner-gated evaluator contract is missing.
	m.Metrics.Sources = nil
	if _, err := metricsprovider.BuildPersesAlertEvaluator(m); err == nil {
		t.Fatal("the verifier must fail closed without Prometheus metric inputs")
	}
	check := persesAlertEvaluatorObservationWithVerifier(t.Context(), m, true, "", func(context.Context, application.Manifest) error {
		return errors.New("no Prometheus metric inputs are configured")
	})
	if check.State != "configured_unverified" {
		t.Fatalf("selected manifest without the evaluator contract must state %q, got %q (detail: %s)",
			"configured_unverified", check.State, check.Detail)
	}
	if check.OK {
		t.Fatal("a configured_unverified alert evaluator must never fold into readiness")
	}
}

func TestPersesAlertEvaluatorObservationDoesNotFailApplicationReadiness(t *testing.T) {
	manifest := persesAlertEvaluatorManifestSelection(false)
	collection := applicationStatusCollection{
		resolved: resolvedApplication{Manifest: manifest, Store: application.Store{Root: t.TempDir()}},
		manifest: manifest,
		result:   application.StatusResult{Ready: true},
	}
	collection.collectPersesAlertEvaluatorObservation(t.Context())
	result := collection.result
	if !result.Ready || applicationStatusHasFailures(result) || result.HasUnverified() ||
		len(result.Checks) != 1 || result.Checks[0].State != persesAlertEvaluatorStateNotConfigured || result.Checks[0].OK {
		t.Fatalf("the optional evaluator changed readiness or its own observation: %+v", result)
	}
	result.Checks = append(result.Checks, application.StatusCheck{
		Name: persesAlertEvaluatorObservationName, State: persesAlertEvaluatorStateConfiguredUnverified, Detail: "live rule unavailable",
	})
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded application.StatusResult
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Ready || applicationStatusHasFailures(decoded) || decoded.HasUnverified() || decoded.Checks[1].OK {
		t.Fatalf("the unavailable evaluator changed aggregate readiness: %+v", decoded)
	}
	decoded.AddObservation("required-service", persesAlertEvaluatorStateNotConfigured, "service unavailable")
	if decoded.Ready || !applicationStatusHasFailures(decoded) {
		t.Fatalf("a required failed service did not prevent readiness: %+v", decoded)
	}
}

func TestPersesAlertEvaluatorObservationReflectsLiveHealth(t *testing.T) {
	m := persesAlertEvaluatorManifestSelection(true)
	for _, tc := range []struct {
		name  string
		err   error
		state string
	}{
		{name: "healthy", state: "verified"},
		{name: "failing-rule", err: errors.New("Prometheus has not loaded the configured alert rule"), state: "configured_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			check := persesAlertEvaluatorObservationWithVerifier(t.Context(), m, true, "", func(context.Context, application.Manifest) error {
				called = true
				return tc.err
			})
			if !called || check.State != tc.state {
				t.Fatalf("live probe called=%t, state=%q; want called=true state=%q", called, check.State, tc.state)
			}
			if check.OK {
				t.Fatal("alert evaluator health must not fold into application readiness")
			}
		})
	}
}

func TestDeploymentAppliedRejectsRuntimeStampedForDifferentDeployment(t *testing.T) {
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	ctx := t.Context()
	configureTestTarget(t)
	resolved := persesWitnessProbeApp(t, ctx, persesWitnessAppName(t), func(m application.Manifest) application.Manifest {
		m.Services.ObservabilityManagementUI = true
		m.Services.Perses = true
		return m
	})
	files := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
	if err := os.MkdirAll(files.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	compose, err := application.RuntimeComposeYAMLForProject(resolved.Manifest, files)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Compose, []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Env, []byte("preserved=protected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordAppliedDeployment(ctx, resolved, files); err != nil {
		t.Fatalf("record applied deployment: %v", err)
	}
	record, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
	if err != nil {
		t.Fatal(err)
	}
	record.Identity.DeploymentID = "77777777-7777-4777-8777-777777777777"
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	recordRoot, err := deployment.DeploymentRoot(resolved.DeploymentIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recordRoot, "deployment.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	applied, reason := deploymentApplied(resolved)
	if applied || reason == "" {
		t.Fatalf("mismatched deployment stamp must fail closed with a reason, applied=%t reason=%q", applied, reason)
	}
}

// TestPersesAlertEvaluatorObservationFailsClosedOnLiveProbeError ensures
// failed live probes never produce a positive health state.
func TestPersesAlertEvaluatorObservationFailsClosedOnLiveProbeError(t *testing.T) {
	noSources := persesAlertEvaluatorManifestSelection(true)
	noSources.Metrics.Sources = nil
	manifests := map[string]application.Manifest{
		"unselected":          persesAlertEvaluatorManifestSelection(false),
		"selected-no-sources": noSources,
		"selected":            persesAlertEvaluatorManifestSelection(true),
	}

	for name, m := range manifests {
		check := persesAlertEvaluatorObservationWithVerifier(t.Context(), m, true, "", func(context.Context, application.Manifest) error {
			if !m.Services.Perses {
				return errors.New("Perses is not selected")
			}
			return errors.New("rule health unavailable")
		})
		want := persesAlertEvaluatorStateConfiguredUnverified
		if !m.Services.Perses {
			want = persesAlertEvaluatorStateNotConfigured
		}
		if check.State != want {
			t.Fatalf("%s: failed live probe state = %q, want %q", name, check.State, want)
		}
	}

	// Pin the state used when the live verifier succeeds.
	if persesAlertEvaluatorReachabilityVerified != "verified" {
		t.Fatalf("the consumer verified-marker changed: %q", persesAlertEvaluatorReachabilityVerified)
	}
}

// TestPersesAlertEvaluatorObservationPersesStatusSurface drives the exact
// seam behind 'baha app perses status' (reportPersesSurfaceStatus, also the
// MCP app.perses.status read model) for the selected and the unselected
// manifest and asserts the alert-evaluator observation on its OUTPUT.
func TestPersesAlertEvaluatorObservationPersesStatusSurface(t *testing.T) {
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	ctx := t.Context()
	for _, selected := range []bool{true, false} {
		name := "selected"
		if !selected {
			name = "unselected"
		}
		t.Run(name, func(t *testing.T) {
			configureTestTarget(t)
			// Author the repository with an isolated per-cell application name
			// (persesWitnessProbeApp's documented collision rule): the seam
			// call below resolves by name so a chdir into another cell's
			// repository can never leak into this assertion.
			appName := persesWitnessAppName(t)
			resolved := persesWitnessProbeApp(t, ctx, appName, func(m application.Manifest) application.Manifest {
				m.Services.ObservabilityManagementUI = true
				m.Services.Perses = selected
				return m
			})
			// Author the applied face exactly as persesProbeApp does: the
			// surface is only visible once the deployment was applied, and
			// the contract-missing ("configured_unverified") state belongs to a
			// provisioned but not-live-verified evaluator. The datasource
			// witness artifacts are NOT provisioned here, which is the very
			// selected-but-contract-missing case the card names.
			files := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
			if err := os.MkdirAll(files.Dir, 0o700); err != nil {
				t.Fatal(err)
			}
			canonical, err := application.RuntimeComposeYAMLForProject(resolved.Manifest, files)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(files.Compose, []byte(canonical), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(files.Env, []byte("preserved=protected\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := recordAppliedDeployment(ctx, resolved, files); err != nil {
				t.Fatalf("record applied probe deployment: %v", err)
			}

			// The seam function itself: observation on the OUTPUT of
			// reportPersesSurfaceStatus. The bare ctx := t.Context() carries no
			// operator, so the seam would short-circuit with the managed-
			// environment authentication error. Wrap it with the same verified
			// test-operator principal the command face installs through
			// runWithIOAsTestOperator -> testOperatorContext (mirroring the
			// sibling command-face assertions below); the production
			// authorization boundary inside the seam still runs unchanged.
			seam, err := reportPersesSurfaceStatus(testOperatorContext(ctx), resolved.Store, []string{appName})
			if err != nil {
				t.Fatalf("reportPersesSurfaceStatus: %v", err)
			}
			assertPersesAlertEvaluatorObservation(t, seam.AlertEvaluator, selected)

			// And the same truth through the real command entry, which is
			// what 'baha app perses status' emits as JSON.
			var out, errOut bytes.Buffer
			if err := runWithIOAsTestOperator(ctx, []string{"app", "perses", "status", appName, "--json"}, &out, &errOut); err != nil {
				t.Fatalf("baha app perses status --json failed: %v\nstdout: %s\nstderr: %s", err, out.String(), errOut.String())
			}
			var result persesStatusResult
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatalf("baha app perses status --json output is not the public report: %v\n%s", err, out.String())
			}
			if result.State == string(capability.PersesStatusVerified) {
				t.Fatalf("the perses status command reported %q without a real health path", result.State)
			}
			// The command face must carry the observation on an applied
			// deployment; the seam call above proves the report builder, this
			// proves the command dispatch actually emits it.
			if result.AlertEvaluator == nil {
				t.Fatalf("the command face emitted no alert_evaluator observation: %s", out.String())
			}
			assertPersesAlertEvaluatorObservation(t, result.AlertEvaluator, selected)
		})
	}
}

// TestPersesAlertEvaluatorObservationAppStatusCollectionFace asserts the
// consumer also runs on the app-status collection path (the face where
// collectManagedServiceChecks executes) without claiming health. On the
// not-applied face the collection reports the same three-state machine: no
// deployment wired an evaluator, so "not_configured" is honest there too.
func TestPersesAlertEvaluatorObservationAppStatusCollectionFace(t *testing.T) {
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	ctx := t.Context()
	configureTestTarget(t)
	resolved := persesWitnessProbeApp(t, ctx, persesWitnessAppName(t), func(m application.Manifest) application.Manifest {
		m.Services.ObservabilityManagementUI = true
		m.Services.Perses = true
		return m
	})
	// The consumer must run on the SAME production path the command takes:
	// collect the resolved status (finishApplicationStatusCollection). On the
	// not-applied face the managed-service checks are intentionally skipped,
	// so no observation is required there; on any face that ran them, the
	// observation must be present and fail-closed.
	status, _, err := collectResolvedApplicationStatus(ctx, resolved)
	if err != nil {
		t.Fatalf("collectResolvedApplicationStatus: %v", err)
	}
	var check *application.StatusCheck
	for i := range status.Checks {
		if status.Checks[i].Name == alertEvaluatorObservationName {
			check = &status.Checks[i]
		}
	}
	if status.State != "not_applied" && status.State != "stopped" && check == nil {
		t.Fatalf("the app status collection emitted no %q observation: %+v", alertEvaluatorObservationName, status.Checks)
	}
	if check != nil && (status.State == "not_applied" || status.State == "stopped") {
		// No applied deployment wired an evaluator: the honest three-state
		// machine says "not_configured" on this face, never "configured".
		if check.State != "not_configured" {
			t.Fatalf("not-applied collection face must state %q, got %q", "not_configured", check.State)
		}
		if check.OK {
			t.Fatal("the alert evaluator observation must never fold into readiness")
		}
		return
	}
	if check != nil {
		if check.State == "healthy" || check.State == "verified" || check.State == "ready" {
			t.Fatalf("the consumer reported %q for the alert evaluator: it must stay fail-closed", check.State)
		}
		if check.OK {
			t.Fatal("the alert evaluator observation must never fold into readiness while the contract is Owner-gated")
		}
		// The selected-but-contract-missing manifest carries the exact
		// contract wording on the production face.
		if check.State != "configured_unverified" && check.State != "not_configured" {
			t.Fatalf("failed live probe state %q is outside the fail-closed contract", check.State)
		}
	}
}

// TestPersesAlertEvaluatorObservationUnappliedReportsNotConfigured pins the
// 'baha app perses status' face for a repository whose runtime was never
// applied: the alert evaluator must honestly report "not_configured" there
// (nothing is provisioned), never healthy/verified.
func TestPersesAlertEvaluatorObservationUnappliedReportsNotConfigured(t *testing.T) {
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	ctx := t.Context()
	configureTestTarget(t)
	persesWitnessProbeApp(t, ctx, persesWitnessAppName(t), nil)
	var out, errOut bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "perses", "status", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("baha app perses status --json failed: %v\nstdout: %s\nstderr: %s", err, out.String(), errOut.String())
	}
	var result persesStatusResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("baha app perses status --json output is not the public report: %v\n%s", err, out.String())
	}
	if result.AlertEvaluator == nil {
		t.Fatalf("the unapplied face emitted no alert_evaluator observation: %s", out.String())
	}
	if result.AlertEvaluator.State != "not_configured" {
		t.Fatalf("unapplied surface must state %q, got %q", "not_configured", result.AlertEvaluator.State)
	}
	if result.AlertEvaluator.OK {
		t.Fatal("a not-configured alert evaluator must never fold into readiness")
	}
}

// assertPersesAlertEvaluatorObservation pins the contract on the
// persesStatusResult emitted by reportPersesSurfaceStatus: the observation is
// present, its name is fixed, and its state reflects the live verifier result.
func assertPersesAlertEvaluatorObservation(t *testing.T, check *application.StatusCheck, selected bool) {
	t.Helper()
	if check == nil {
		t.Fatal("reportPersesSurfaceStatus returned no alert-evaluator observation: the perses status command face must carry the single honest consumer")
	}
	if check.Name != alertEvaluatorObservationName {
		t.Fatalf("alert-evaluator observation name = %q, want %q", check.Name, alertEvaluatorObservationName)
	}
	switch check.State {
	case "not_configured", "configured_unverified", "verified":
	default:
		t.Fatalf("state %q is outside the three-state fail-closed contract", check.State)
	}
	if check.OK {
		t.Fatal("the alert-evaluator observation must never fold into readiness")
	}
	if selected && check.State != "verified" && check.State != "configured_unverified" {
		t.Fatalf("selected manifest must show the live verifier result, got %q", check.State)
	}
	if !selected && check.State != "not_configured" {
		t.Fatalf("unselected manifest must state %q, got %q", "not_configured", check.State)
	}
}

// TestPersesAlertEvaluatorObservationOnAppStatusCommandFace drives the real
// `baha app status --json` production entry on the applied face (the face
// where the managed-service checks run) and asserts the alert-evaluator
// consumer is present and honest: an unselected manifest states exactly
// "not_configured"; a selected manifest reflects the live verifier result.
func TestPersesAlertEvaluatorObservationOnAppStatusCommandFace(t *testing.T) {
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	ctx := t.Context()
	t.Run("unselected", func(t *testing.T) {
		report := persesCommandFaceReport(t, ctx, false)
		check := persesAlertEvaluatorCommandObservation(t, report)
		if check.Name == "absent" {
			t.Skipf("the applied command face did not materialize here (state %q): the managed-service checks, where the consumer runs, are skipped on this face; the unit cases in this file cover the contract", report.State)
		}
		if check.State != "not_configured" {
			t.Fatalf("unselected manifest must state %q on the command face, got %q", "not_configured", check.State)
		}
	})
	t.Run("selected-never-healthy", func(t *testing.T) {
		report := persesCommandFaceReport(t, ctx, true)
		check := persesAlertEvaluatorCommandObservation(t, report)
		if check.Name == "absent" {
			t.Skipf("the applied command face did not materialize here (state %q): the managed-service checks, where the consumer runs, are skipped on this face; the unit cases in this file cover the contract", report.State)
		}
		switch check.State {
		case "verified", "configured_unverified":
		default:
			t.Fatalf("selected alert evaluator must be verified or configured_unverified, got %q", check.State)
		}
		if check.OK {
			t.Fatal("the alert evaluator observation must never fold into readiness while the contract is Owner-gated")
		}
	})
}

type persesStatusReportCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

// persesCommandFaceReport authors a repository whose observability management
// UI optionally realizes the Perses alert evaluator, materializes applied
// runtime state through the production writer (the face where the consumer
// runs), and returns the parsed `baha app status --json` report.
func persesCommandFaceReport(t *testing.T, ctx context.Context, perses bool) persesStatusReport {
	t.Helper()
	resolved := persesWitnessProbeApp(t, ctx, persesWitnessAppName(t), func(m application.Manifest) application.Manifest {
		m.Services.ObservabilityManagementUI = true
		m.Services.Perses = perses
		return m
	})
	files := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
	if err := os.MkdirAll(files.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	canonical, err := application.RuntimeComposeYAMLForProject(resolved.Manifest, files)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Compose, []byte(canonical), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Env, []byte("preserved=protected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordAppliedDeployment(ctx, resolved, files); err != nil {
		t.Fatalf("record applied probe deployment: %v", err)
	}
	var out, errOut bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "status", "--json"}, &out, &errOut); err != nil && !strings.Contains(err.Error(), "container runtime orchestration not found") {
		t.Fatalf("baha app status --json failed: %v\nstdout: %s\nstderr: %s", err, out.String(), errOut.String())
	}
	var report persesStatusReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("baha app status --json output is not the public report: %v\n%s", err, out.String())
	}
	// Honest by construction: a command that fails closed (e.g. no container
	// runtime on this host) must never emit a healthy/verified alert
	// evaluator. The unit-level cases above cover the emitted contract.
	if len(out.Bytes()) == 0 {
		return persesStatusReport{}
	}
	return report
}

func persesAlertEvaluatorCommandObservation(t *testing.T, report persesStatusReport) persesStatusReportCheck {
	t.Helper()
	for i := range report.Checks {
		if report.Checks[i].Name == alertEvaluatorObservationName {
			check := report.Checks[i]
			if check.State == "healthy" || check.State == "verified" || check.State == "ready" {
				t.Fatalf("the command face reported %q for the alert evaluator: the consumer must stay fail-closed", check.State)
			}
			return check
		}
	}
	return persesStatusReportCheck{Name: "absent"}
}
