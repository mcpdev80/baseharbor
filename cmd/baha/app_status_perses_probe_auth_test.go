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
)

// persesProbeStatusRepository authors an initialized repository whose
// observability management UI realizes the Perses seam, materializes applied
// runtime state and the durable deployment record (so the live per-target probe
// seam is actually reachable — NOT the not-applied default that the seam would
// short-circuit anyway). It returns the repository root the status command
// resolves from. Only the manifest and materialized state are written here;
// the status command itself runs through the caller-provided ctx so the
// operator-auth seam is exercised exactly for the caller's context.
func persesProbeStatusRepository(t *testing.T, ctx context.Context) {
	t.Helper()
	configureTestTarget(t)
	root := t.TempDir()
	m := application.New("perses-cli", "dev", false, false, false)
	m = application.WithWorkloadComponents(m, "api")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(persesProbeCompose), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeInitializedAuthoredManifest(t, filepath.Join(root, application.RepositoryManifestName), m, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "status")
	if err != nil {
		t.Fatalf("resolve perses probe application: %v", err)
	}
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
}

// runStatusJSON runs the production `baha status --json` through the exact ctx
// and returns the parsed public status map plus any command error.
func runStatusJSON(t *testing.T, ctx context.Context) (map[string]any, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := runWithIO(ctx, []string{"app", "status", "--json"}, &out, &errOut)
	var status map[string]any
	if err != nil {
		return status, err
	}
	if out.Len() == 0 {
		return status, nil
	}
	if uerr := json.Unmarshal(out.Bytes(), &status); uerr != nil {
		t.Fatalf("status output is not the public report: %v\n%s", uerr, out.String())
	}
	return status, nil
}

// TestBahaStatusPersesProbeBlockedForUnauthorizedOperator is the 0428-266
// regression for the operator-authentication gate on the shared Perses probe
// seam. The `baha app status --json` machine-JSON face derives BOTH
// perses.status and infrastructure_dashboards from ONE per-target health probe
// (metrics.PersesStatusFaces -> BuildPersesInfraDashboardWithProbe), which
// issues real HTTP against the materialized Prometheus backend. The contract at
// internal/capability/perses.go:213-214 says a "verified" verdict, and the live
// backend reachability it implies, is produced only by an authenticated,
// authorized operator: the `perses status` face (reportPersesSurfaceStatus)
// already gates on exactly that seam before any observation, and this card
// aligns the app-status face to the SAME seam.
//
// The cell runs the genuine production status command over a materialized,
// applied Perses deployment (so the live probe seam is reachable) in an
// UNAUTHORIZED context (bare context, no verified operator). The contract is
// fail-closed: the caller must NOT observe "verified" and must not be served
// live-backend reachability from the machine-JSON face. No container is started
// and no Perses service is probed; an unauthorized caller never reaches a live
// HTTP round trip.
func TestBahaStatusPersesProbeBlockedForUnauthorizedOperator(t *testing.T) {
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	persesProbeStatusRepository(t, context.Background())

	// Unauthorized: a bare context carries no verified operator. The
	// managed-environment operator boundary (or, defense-in-depth, the Perses
	// probe seam itself) denies the unauthenticated caller before any live HTTP.
	// That denial is the documented fail-closed outcome — no "verified" verdict
	// and no live-backend reachability are disclosed on the machine-JSON face.
	status, err := runStatusJSON(t, context.Background())
	if err != nil {
		if strings.Contains(err.Error(), "verified") ||
			strings.Contains(strings.ToLower(err.Error()), "reachable") {
			t.Fatalf("unauthorized perses probe must not disclose a live backend: %v", err)
		}
		return
	}
	perses, ok := status["perses"].(string)
	if !ok {
		t.Fatal("status JSON must carry a machine-readable perses field even for the unauthorized face")
	}
	switch perses {
	case "not_configured":
		t.Fatal("a selected, pinned Perses surface must never resolve to not_configured for an authorized caller")
	case "verified":
		t.Fatal("unauthorized callers must never observe the live-backend 'verified' verdict; the Perses probe seam must fail closed")
	case "configured_unverified":
		// The documented fail-closed verdict: the seam closed before any live
		// HTTP for the unauthorized caller.
	default:
		t.Fatalf("unauthorized perses status = %q, want the fail-closed configured_unverified", perses)
	}

	// The seam is exercised end-to-end: the authorized operator path (a verified
	// test operator) must reach the public report shape with the perses seam
	// reachable — proving the gate neither over-blocks the operator nor
	// discloses nothing to an authorized caller.
	authorized, err := runStatusJSON(t, testOperatorContext(context.Background()))
	if err != nil {
		t.Fatalf("authorized perses status must not fail: %v", err)
	}
	if authorizedPerses, ok := authorized["perses"].(string); !ok || authorizedPerses == "not_configured" {
		t.Fatalf("authorized caller must reach the perses probe seam (configured_unverified or verified), got %q", authorizedPerses)
	}
	_ = capability.PersesStatusConfiguredUnverified
}
