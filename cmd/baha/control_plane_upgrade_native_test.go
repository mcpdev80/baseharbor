package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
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
// The test:
// 1. Backs up the current compose asset
// 2. Replaces it with legacy configuration (PGHOST: postgres)
// 3. Restarts Core with legacy config
// 4. Writes a SQL marker via the legacy endpoint
// 5. Stops Core
// 6. Restores the new configuration (PGHOST: postgres-member-1)
// 7. Restarts Core with new config
// 8. Verifies the marker survived the upgrade
// 9. Confirms the new endpoint is active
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

	// Get current runtime files.
	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("resolve selected control-plane files: %v", err)
	}

	// Load credentials.
	credentials, err := bhruntime.LoadControlPlaneCredentials(files)
	if err != nil {
		t.Fatalf("load control-plane credentials: %v", err)
	}

	// Phase 1: Backup the current compose asset and verify it has the new config.
	assetPath := filepath.Join("..", "..", "internal", "runtime", "assets", "compose-single.yaml")
	originalAsset, err := os.ReadFile(assetPath)
	if err != nil {
		t.Fatalf("read compose asset: %v", err)
	}

	if !strings.Contains(string(originalAsset), "PGHOST: postgres-member-1") {
		t.Fatalf("compose asset does not have expected new configuration (PGHOST: postgres-member-1)")
	}

	// Create legacy variant by replacing postgres-member-1 with postgres in PGHOST context.
	legacyAsset := strings.Replace(string(originalAsset), "PGHOST: postgres-member-1", "PGHOST: postgres", 1)

	// Phase 2: Write legacy asset to disk.
	if err := os.WriteFile(assetPath, []byte(legacyAsset), 0o644); err != nil {
		t.Fatalf("write legacy compose asset: %v", err)
	}
	t.Logf("✓ Phase 2: Replaced compose asset with legacy configuration (PGHOST: postgres)")

	// Phase 3: Stop Core and restart with legacy config.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		// Restore asset before failing.
		_ = os.WriteFile(assetPath, originalAsset, 0o644)
		t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
	}

	restartLegacyOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartLegacyOut, ""); err != nil {
		// Restore asset before failing.
		_ = os.WriteFile(assetPath, originalAsset, 0o644)
		t.Fatalf("restart control plane with legacy config: %v\n%s", err, restartLegacyOut.String())
	}
	if !strings.Contains(restartLegacyOut.String(), "control-plane runtime started and ready") {
		_ = os.WriteFile(assetPath, originalAsset, 0o644)
		t.Fatalf("legacy restart output did not report verified readiness: %q", restartLegacyOut.String())
	}
	t.Logf("✓ Phase 3: Core restarted with legacy configuration")

	// Reload runtime files after legacy restart.
	legacyFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		_ = os.WriteFile(assetPath, originalAsset, 0o644)
		t.Fatalf("load runtime files after legacy restart: %v", err)
	}

	// Phase 4: Write a SQL marker via the legacy endpoint (postgres/HAProxy).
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
		_ = os.WriteFile(assetPath, originalAsset, 0o644)
		t.Fatalf("write upgrade marker via legacy endpoint: %v", err)
	}
	t.Logf("✓ Phase 4: Wrote marker %q via legacy postgres endpoint", marker)

	// Phase 5: Stop Core.
	stopOut2 := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut2); err != nil {
		_ = os.WriteFile(assetPath, originalAsset, 0o644)
		t.Fatalf("approved native core stop (after marker): %v\n%s", err, stopOut2.String())
	}
	t.Logf("✓ Phase 5: Core stopped")

	// Phase 6: Restore the new configuration.
	if err := os.WriteFile(assetPath, originalAsset, 0o644); err != nil {
		t.Fatalf("restore compose asset: %v", err)
	}
	t.Logf("✓ Phase 6: Restored compose asset to new configuration (PGHOST: postgres-member-1)")

	// Phase 7: Restart with new config.
	restartNewOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartNewOut, ""); err != nil {
		t.Fatalf("restart control plane with new config: %v\n%s", err, restartNewOut.String())
	}
	if !strings.Contains(restartNewOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("new restart output did not report verified readiness: %q", restartNewOut.String())
	}
	t.Logf("✓ Phase 7: Core restarted with new configuration")

	// Reload runtime files after new restart.
	newFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after new restart: %v", err)
	}

	// Phase 8: Verify the marker survived the upgrade via the new endpoint.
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
			lastErr = fmt.Errorf("marker mismatch after upgrade: wrote %q, read %q", marker, value)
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
		t.Fatalf("marker readback after upgrade did not succeed within 30s: %v", lastErr)
	}
	t.Logf("✓ Phase 8: Verified marker %q survived upgrade via postgres-member-1 endpoint", marker)

	// Phase 9: Verify OpenBao is ready.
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
		t.Fatalf("OpenBao did not become ready after upgrade within 60s: %v", openbaoErr)
	}
	t.Logf("✓ Phase 9: Verified OpenBao is ready after upgrade")

	// Phase 10: Verify the compose file on disk now has the new config.
	finalComposeContent, err := os.ReadFile(newFiles.Compose)
	if err != nil {
		t.Fatalf("read final compose file: %v", err)
	}
	if !strings.Contains(string(finalComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("final compose file does not have expected new configuration")
	}
	t.Logf("✓ Phase 10: Confirmed final compose file uses postgres-member-1 endpoint")

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Legacy → New transition verified")
	t.Logf("  - Data persistence verified: marker survived upgrade")
	t.Logf("  - New endpoint active: postgres-member-1")
	t.Logf("  - OpenBao readiness verified")
}
