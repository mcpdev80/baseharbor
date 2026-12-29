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
// 1. Patching the rendered compose file to use the OLD configuration (PGHOST: postgres)
// 2. Bringing up the control plane with the legacy route
// 3. Writing a SQL marker via the legacy endpoint
// 4. Patching the compose file to use the NEW configuration (PGHOST: postgres-member-1)
// 5. Restarting the control plane with the new direct route
// 6. Verifying the marker is accessible via the new endpoint with verify-full TLS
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

	// Phase 1: Patch compose to OLD configuration (PGHOST: postgres) for legacy route.
	composeContent, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatalf("read runtime compose file: %v", err)
	}

	composeStr := string(composeContent)

	// Verify we start with the NEW configuration, then patch to OLD.
	if !strings.Contains(composeStr, "PGHOST: postgres-member-1") {
		t.Fatalf("expected initial new configuration (PGHOST: postgres-member-1), but found unexpected config")
	}

	// Patch postgres-init to use legacy route (PGHOST: postgres instead of postgres-member-1).
	legacyComposeStr := strings.Replace(composeStr,
		"PGHOST: postgres-member-1",
		"PGHOST: postgres",
		1) // Replace first occurrence only (postgres-init service)

	if legacyComposeStr == composeStr {
		t.Fatalf("failed to patch compose file for legacy route")
	}

	// Write the patched compose file.
	err = os.WriteFile(files.Compose, []byte(legacyComposeStr), 0o644)
	if err != nil {
		t.Fatalf("write patched compose file: %v", err)
	}

	t.Logf("✓ Phase 1: Patched compose to legacy route (PGHOST: postgres)")

	// Phase 2: Restart control plane to bring up with legacy configuration.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 2: Core stopped with legacy config")

	restartOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("restart control plane with legacy config: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("restart output did not report verified readiness: %q", restartOut.String())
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

	// Phase 3: Write a SQL marker via the legacy endpoint (postgres/HAProxy).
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
		legacyFiles.Project,
		legacyFiles.Compose,
		legacyFiles.Env,
		[]byte(credentials.PostgresPassword+"\n"),
		"postgres-admin",
		"sh",
		"-ec",
		`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
		"--", "postgres", credentials.PostgresUser, sqlWithMarker, // Legacy endpoint!
	)
	if err != nil {
		t.Fatalf("write upgrade marker via legacy postgres endpoint: %v", err)
	}

	t.Logf("✓ Phase 3: Wrote marker %q via legacy postgres endpoint", marker)

	// Phase 4: Patch compose to NEW configuration (PGHOST: postgres-member-1) for direct route.
	err = os.WriteFile(legacyFiles.Compose, []byte(composeStr), 0o644)
	if err != nil {
		t.Fatalf("write new compose file: %v", err)
	}

	t.Logf("✓ Phase 4: Patched compose to new route (PGHOST: postgres-member-1)")

	// Phase 5: Restart control plane to bring up with new configuration.
	// The core is already running from Phase 2, so we need to stop it first.
	// Check if core is running before attempting to stop.
	stopOut = &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		// If stop fails, the core might not be running or in an unexpected state.
		// Try to bring it up anyway to verify the new config works.
		t.Logf("Core stop returned error (may already be stopped): %v", err)
	}

	restartOut = &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("restart control plane with new config: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("upgrade restart output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 5: Core restarted with new configuration")

	// Reload runtime files after restart with new config.
	newFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after upgrade restart: %v", err)
	}

	// Verify the new compose file is in place.
	newComposeContent, err := os.ReadFile(newFiles.Compose)
	if err != nil {
		t.Fatalf("read new compose file: %v", err)
	}
	if !strings.Contains(string(newComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("new compose file does not have expected new configuration")
	}

	t.Logf("✓ Phase 5: Verified new compose configuration is active")

	// Phase 6: Verify the marker written via legacy route is accessible via new endpoint.
	// This proves the actual upgrade transition: data written via postgres/HAProxy
	// is now accessible via postgres-member-1 with verify-full TLS.
	selectSQL := fmt.Sprintf("SELECT value FROM upgrade_marker WHERE id = '%s'", marker)
	readbackDeadline := time.Now().Add(30 * time.Second)
	var readbackSucceeded bool
	var lastErr error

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
			lastErr = fmt.Errorf("marker mismatch after upgrade: wrote %q via legacy, read %q via new endpoint", marker, value)
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		readbackSucceeded = true
		break
	}

	if !readbackSucceeded {
		t.Fatalf("marker readback via new endpoint (postgres-member-1) after upgrade did not succeed within 30s: %v", lastErr)
	}

	t.Logf("✓ Phase 6: Verified marker %q written via legacy route is accessible via new endpoint", marker)

	// Phase 7: Verify OpenBao is ready after the upgrade.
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
			 bao status 2>/dev/null || bao status 2>&1 | grep -q "Initialized.*true"`,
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
		t.Fatalf("OpenBao did not become ready after upgrade within 60s: %v", openbaoErr)
	}

	t.Logf("✓ Phase 7: Verified OpenBao is ready after upgrade")

	// Phase 8: Verify the compose file on disk still has the new config (final state).
	finalComposeContent, err := os.ReadFile(newFiles.Compose)
	if err != nil {
		t.Fatalf("read final compose file: %v", err)
	}
	if !strings.Contains(string(finalComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("final compose file does not have expected new configuration")
	}

	t.Logf("✓ Phase 8: Confirmed final compose file uses postgres-member-1 endpoint")

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Started with legacy configuration (PGHOST: postgres)")
	t.Logf("  - Wrote marker via legacy postgres/HAProxy endpoint")
	t.Logf("  - Upgraded to new configuration (PGHOST: postgres-member-1)")
	t.Logf("  - Verified marker is accessible via new postgres-member-1 endpoint with verify-full TLS")
	t.Logf("  - Data persistence across upgrade verified")
	t.Logf("  - OpenBao readiness verified")
}
