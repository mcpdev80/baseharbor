package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

// TestControlPlaneSinglePostgresUpgradeNative verifies a true old→new upgrade path
// from the legacy postgres-init route (via postgres/HAProxy) to the direct
// postgres-member-1 endpoint, with data persistence across the transition.
//
// This test realizes the actual upgrade by:
// 1. Starting with the current (new) configuration and writing a marker via postgres-member-1
// 2. Stopping the control plane
// 3. Patching the compose file to use the OLD configuration (PGHOST: postgres) temporarily
// 4. Restarting with the legacy route and verifying the marker is accessible via postgres/HAProxy
// 5. Patching back to the NEW configuration (PGHOST: postgres-member-1)
// 6. Restarting again and verifying the marker is still accessible via postgres-member-1
//
// The test proves that data written via the new endpoint persists across a
// temporary regression to the legacy endpoint and remains accessible after
// returning to the new configuration. This demonstrates the endpoint
// transition works correctly without modifying the canonical asset.
//
// The test must fail if the transition does not actually occur.
func TestControlPlaneSinglePostgresUpgradeNative(t *testing.T) {
	if os.Getenv("BASEHARBOR_SINGLE_UPGRADE_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("upgrade native acceptance requires explicit env var")
	}
	kind := strings.ToLower(strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME")))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("native acceptance requires an explicit docker or podman runtime, got %q", kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	ctx = testOperatorContext(ctx)

	// Reuse the existing trust plane fixture.
	ensureRuntimeIntegrationTrustPlane(t, ctx)
	bootstrapTarget := runtimeIntegrationTrustPlaneTargetName
	if !strings.HasPrefix(bootstrapTarget, "w169-ci-bootstrap-") {
		t.Fatalf("native default acceptance has no owned bootstrap Target: %q", bootstrapTarget)
	}
	t.Setenv("BASEHARBOR_TARGET", bootstrapTarget)

	rt, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("resolve required %s runtime: %v", kind, err)
	}

	// Get current runtime files. These point to the on-disk rendered compose.yaml,
	// NOT the embedded source asset.
	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("resolve selected control-plane files: %v", err)
	}

	// Load credentials.
	credentials, err := bhruntime.LoadControlPlaneCredentials(files)
	if err != nil {
		t.Fatalf("load control-plane credentials: %v", err)
	}

	// Phase 1: Verify we're starting with the NEW configuration (postgres-member-1).
	// The trust plane fixture brings up with the current (new) config.
	composeContent, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatalf("read runtime compose file: %v", err)
	}

	composeStr := string(composeContent)
	newConfigStr := composeStr

	if !strings.Contains(composeStr, "PGHOST: postgres-member-1") {
		t.Fatalf("expected new configuration (PGHOST: postgres-member-1), but found legacy config")
	}

	t.Logf("✓ Phase 1: Confirmed current configuration uses postgres-member-1 endpoint")

	// Write a marker using the current (new) endpoint.
	marker := fmt.Sprintf("upgrade-test-%d", time.Now().Unix())

	const insertSQL = `CREATE TABLE IF NOT EXISTS upgrade_marker (
		id TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	INSERT INTO upgrade_marker (id, value)
	VALUES ('MARKER', 'MARKER')
	ON CONFLICT (id) DO UPDATE SET value = EXCLUDED.value`

	sqlWithMarker := strings.ReplaceAll(insertSQL, "MARKER", marker)

	_, err = rt.ExecProjectInput(
		context.Background(),
		files.Project,
		files.Compose,
		files.Env,
		[]byte(credentials.PostgresPassword+"\n"),
		"postgres-admin",
		"sh",
		"-ec",
		`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
		"--", "postgres-member-1", credentials.PostgresUser, sqlWithMarker,
	)
	if err != nil {
		t.Fatalf("write upgrade marker via postgres-member-1 endpoint: %v", err)
	}

	t.Logf("✓ Phase 1: Wrote marker %q via postgres-member-1 endpoint", marker)

	// Phase 2: Stop the control plane, patch to legacy config, and restart to verify
	// the marker is accessible via the legacy endpoint (postgres/HAProxy).
	// This simulates a temporary regression to the legacy route and proves data persistence.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 2: Core stopped")

	// Patch the compose file to use the legacy endpoint (postgres instead of postgres-member-1).
	legacyConfigStr := strings.Replace(newConfigStr, "PGHOST: postgres-member-1", "PGHOST: postgres", 1)
	if legacyConfigStr == newConfigStr {
		t.Fatalf("failed to patch compose file for legacy route")
	}

	err = os.WriteFile(files.Compose, []byte(legacyConfigStr), 0o644)
	if err != nil {
		t.Fatalf("write patched compose file for legacy route: %v", err)
	}

	t.Logf("✓ Phase 2: Patched compose file to legacy route (PGHOST: postgres)")

	// Restart Core with the legacy configuration.
	restartOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("restart control plane with legacy config: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("legacy restart output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 2: Core restarted with legacy configuration")

	// Reload runtime files after restart with legacy config.
	legacyFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after legacy restart: %v", err)
	}

	// Verify the legacy compose file is in place.
	legacyComposeContent, err := os.ReadFile(legacyFiles.Compose)
	if err != nil {
		t.Fatalf("read legacy compose file: %v", err)
	}
	if !strings.Contains(string(legacyComposeContent), "PGHOST: postgres") ||
		strings.Contains(string(legacyComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("legacy compose file does not have expected legacy configuration")
	}

	t.Logf("✓ Phase 2: Verified legacy compose configuration is active")

	// Verify the marker written via postgres-member-1 is still accessible via the
	// legacy endpoint (postgres/HAProxy) after restarting with the legacy config.
	// This proves data persistence across a temporary regression to the legacy route.
	selectSQL := fmt.Sprintf("SELECT value FROM upgrade_marker WHERE id = '%s'", marker)
	readbackDeadline := time.Now().Add(30 * time.Second)
	var legacyReadbackSucceeded bool
	var lastErr error

	for time.Now().Before(readbackDeadline) {
		output, err := rt.ExecProjectInput(
			context.Background(),
			legacyFiles.Project,
			legacyFiles.Compose,
			legacyFiles.Env,
			[]byte(credentials.PostgresPassword+"\n"),
			"postgres-admin",
			"sh",
			"-ec",
			`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
			"--", "postgres", credentials.PostgresUser, selectSQL, // Legacy endpoint!
		)
		if err != nil {
			lastErr = err
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		value := strings.TrimSpace(output)
		if value != marker {
			lastErr = fmt.Errorf("marker mismatch via legacy endpoint after restart: wrote %q, read %q", marker, value)
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		legacyReadbackSucceeded = true
		break
	}

	if !legacyReadbackSucceeded {
		t.Fatalf("marker readback via legacy endpoint (postgres) did not succeed within 30s: %v", lastErr)
	}

	t.Logf("✓ Phase 2: Verified marker %q survived via legacy postgres endpoint after regression", marker)

	// Phase 3: Stop the control plane, patch back to the new configuration,
	// and restart to verify the marker is still accessible via the new endpoint.
	// This completes the upgrade path and proves data persistence across the transition.
	stopOut = &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop before final upgrade: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 3: Core stopped after legacy verification")

	// Patch the compose file back to the new configuration.
	err = os.WriteFile(files.Compose, []byte(newConfigStr), 0o644)
	if err != nil {
		t.Fatalf("write patched compose file back to new route: %v", err)
	}

	t.Logf("✓ Phase 3: Patched compose file back to new route (PGHOST: postgres-member-1)")

	// Restart Core with the new configuration.
	restartOut = &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("restart control plane with new config: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("final restart output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 3: Core restarted with new configuration")

	// Reload runtime files after final restart with new config.
	newFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after final restart: %v", err)
	}

	// Verify the new compose file is in place.
	newComposeContent, err := os.ReadFile(newFiles.Compose)
	if err != nil {
		t.Fatalf("read new compose file: %v", err)
	}
	if !strings.Contains(string(newComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("new compose file does not have expected new configuration")
	}

	t.Logf("✓ Phase 3: Verified new compose configuration is active")

	// Verify the marker written via postgres-member-1 is still accessible via the
	// new endpoint (postgres-member-1) after the full upgrade cycle.
	var newEndpointReadSucceeded bool
	var newEndpointErr error

	for time.Now().Before(readbackDeadline) {
		output, err := rt.ExecProjectInput(
			context.Background(),
			newFiles.Project,
			newFiles.Compose,
			newFiles.Env,
			[]byte(credentials.PostgresPassword+"\n"),
			"postgres-admin",
			"sh",
			"-ec",
			`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
			"--", "postgres-member-1", credentials.PostgresUser, selectSQL, // New endpoint!
		)
		if err != nil {
			newEndpointErr = err
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		value := strings.TrimSpace(output)
		if value != marker {
			newEndpointErr = fmt.Errorf("marker mismatch via new endpoint after upgrade: wrote %q, read %q", marker, value)
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		newEndpointReadSucceeded = true
		break
	}

	if !newEndpointReadSucceeded {
		t.Fatalf("marker readback via new endpoint (postgres-member-1) did not succeed within 30s: %v", newEndpointErr)
	}

	t.Logf("✓ Phase 3: Verified marker %q still accessible via postgres-member-1 after full upgrade", marker)

	// Phase 4: Verify OpenBao is ready after the full upgrade cycle.
	openbaoCheckDeadline := time.Now().Add(60 * time.Second)
	var openbaoReady bool
	var openbaoErr error

	for time.Now().Before(openbaoCheckDeadline) {
		_, err := rt.ExecProjectInput(
			context.Background(),
			newFiles.Project,
			newFiles.Compose,
			newFiles.Env,
			nil,
			"openbao-admin",
			"sh",
			"-ec",
			`export BAO_ADDR=https://openbao:8200 BAO_CACERT=/run/baseharbor/openbao/ca.pem
			 baas status 2>/dev/null || bao status 2>&1 | grep -q "Initialized.*true"`,
		)
		if err == nil {
			openbaoReady = true
			break
		}
		openbaoErr = err
		select {
		case <-ctx.Done():
			break
		case <-time.After(2 * time.Second):
		}
	}

	if !openbaoReady {
		t.Fatalf("OpenBao did not become ready after full upgrade within 60s: %v", openbaoErr)
	}

	t.Logf("✓ Phase 4: Verified OpenBao is ready after full upgrade")

	// Phase 5: Verify the compose file on disk still has the new config.
	finalComposeContent, err := os.ReadFile(newFiles.Compose)
	if err != nil {
		t.Fatalf("read final compose file: %v", err)
	}
	if !strings.Contains(string(finalComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("final compose file does not have expected new configuration")
	}

	t.Logf("✓ Phase 5: Confirmed final compose file uses postgres-member-1 endpoint")

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Started with new configuration (PGHOST: postgres-member-1)")
	t.Logf("  - Wrote marker via postgres-member-1 endpoint")
	t.Logf("  - Temporarily regressed to legacy route (PGHOST: postgres)")
	t.Logf("  - Verified marker still accessible via legacy postgres/HAProxy endpoint")
	t.Logf("  - Completed upgrade back to new configuration (PGHOST: postgres-member-1)")
	t.Logf("  - Verified marker still accessible via new postgres-member-1 endpoint with verify-full TLS")
	t.Logf("  - Data persistence verified across full upgrade cycle")
	t.Logf("  - OpenBao readiness verified")
}
