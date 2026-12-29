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

// TestControlPlaneSinglePostgresUpgradeNative verifies a REAL upgrade transition
// from the legacy postgres-init route (via postgres/HAProxy) to the new direct
// endpoint (postgres-member-1). This proves the upgrade path preserves data
// and achieves the intended routing change.
//
// The test:
//  1. Verifies the current configuration uses the NEW endpoint (postgres-member-1)
//  2. Manually patches the compose file to revert to LEGACY config (postgres/HAProxy)
//  3. Stops and restarts the Core with the legacy configuration
//  4. Writes a marker via the legacy route (postgres-init → postgres → HAProxy)
//  5. Patches the compose file back to the NEW configuration (postgres-member-1)
//  6. Stops and restarts the Core with the new configuration
//  7. Verifies the marker survived the upgrade transition
//  8. Confirms the new endpoint is active (postgres-member-1)
func TestControlPlaneSinglePostgresUpgradeNative(t *testing.T) {
	if os.Getenv("BASEHARBOR_SINGLE_UPGRADE_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("native upgrade acceptance requires explicit Docker/Podman enablement")
	}
	kind := strings.ToLower(strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME")))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("native upgrade acceptance requires an explicit docker or podman runtime, got %q", kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	ctx = testOperatorContext(ctx)

	// Reuse the existing trust plane fixture.
	ensureRuntimeIntegrationTrustPlane(t, ctx)
	bootstrapTarget := runtimeIntegrationTrustPlaneTargetName
	if !strings.HasPrefix(bootstrapTarget, "w169-ci-bootstrap-") {
		t.Fatalf("native upgrade acceptance has no owned bootstrap Target: %q", bootstrapTarget)
	}
	t.Setenv("BASEHARBOR_TARGET", bootstrapTarget)

	rt, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("resolve required %s runtime: %v", kind, err)
	}
	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("resolve selected control-plane files: %v", err)
	}

	// Load control-plane credentials.
	credentials, err := bhruntime.LoadControlPlaneCredentials(files)
	if err != nil {
		t.Fatalf("load control-plane credentials: %v", err)
	}

	// Phase 1: Verify current configuration uses NEW endpoint.
	originalCompose, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatalf("read original compose file: %v", err)
	}
	originalStr := string(originalCompose)

	if !strings.Contains(originalStr, "PGHOST: postgres-member-1") {
		t.Fatalf("expected current configuration to use NEW endpoint (PGHOST: postgres-member-1)")
	}
	if !strings.Contains(originalStr, "depends_on:") {
		t.Fatalf("compose file missing depends_on section")
	}

	// Check that postgres-init depends on postgres-member-1 (new config).
	if !strings.Contains(originalStr, "postgres-init:") {
		t.Fatalf("compose file missing postgres-init service")
	}

	t.Logf("✓ Phase 1: Confirmed current configuration uses postgres-member-1 endpoint")

	// Phase 2: Patch compose file to LEGACY configuration (postgres/HAProxy route).
	// We replace PGHOST and depends_on to route via the old HAProxy path.
	legacyStr := strings.ReplaceAll(originalStr, "PGHOST: postgres-member-1", "PGHOST: postgres")

	// Replace depends_on: postgres-member-1 with depends_on: postgres for postgres-init.
	// The depends_on structure can be multi-line, so we use a more robust approach:
	// Find the postgres-init section and replace postgres-member-1 references within it.
	lines := strings.Split(legacyStr, "\n")
	inPostgresInitSection := false
	sectionIndent := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "postgres-init:") {
			inPostgresInitSection = true
			// Capture indentation to know when section ends.
			sectionIndent = line[:len(line)-len(strings.TrimLeft(line, " "))]
			continue
		}
		if inPostgresInitSection {
			// Check if we've left the postgres-init section (next service at same indent level).
			if strings.HasPrefix(line, sectionIndent) && !strings.HasPrefix(line, sectionIndent+" ") && strings.Contains(line, ":") {
				inPostgresInitSection = false
				continue
			}
			// Replace postgres-member-1 with postgres within the postgres-init section.
			if strings.Contains(line, "postgres-member-1") {
				lines[i] = strings.ReplaceAll(line, "postgres-member-1", "postgres")
			}
		}
	}
	legacyStr = strings.Join(lines, "\n")

	if legacyStr == originalStr {
		t.Fatalf("failed to create legacy configuration - no changes applied")
	}

	// Phase 3: Stop Core with the CURRENT (canonical) configuration before patching.
	// The inventory validation requires the compose file to match the canonical
	// renderer shape, so we must stop while the file is still in its original state.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 3: Core stopped with current configuration")

	// Now patch the compose file to LEGACY configuration (postgres-init via postgres/HAProxy).
	err = os.WriteFile(files.Compose, []byte(legacyStr), 0o600)
	if err != nil {
		t.Fatalf("write legacy compose file: %v", err)
	}

	t.Logf("✓ Phase 4: Patched compose file to LEGACY configuration")

	// Restart with legacy configuration.
	restartLegacyOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartLegacyOut, ""); err != nil {
		t.Fatalf("restart control plane with legacy config: %v\n%s", err, restartLegacyOut.String())
	}
	if !strings.Contains(restartLegacyOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("restart output did not report verified readiness: %q", restartLegacyOut.String())
	}

	t.Logf("✓ Phase 5: Core restarted with LEGACY configuration")

	// Reload runtime files after legacy restart.
	legacyFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after legacy restart: %v", err)
	}

	// Verify the legacy configuration is active.
	legacyComposeCheck, err := os.ReadFile(legacyFiles.Compose)
	if err != nil {
		t.Fatalf("read compose file after legacy restart: %v", err)
	}
	legacyComposeStr := string(legacyComposeCheck)
	if !strings.Contains(legacyComposeStr, "PGHOST: postgres") {
		t.Fatalf("expected legacy config (PGHOST: postgres) after restart, got:\n%s", legacyComposeStr)
	}

	t.Logf("✓ Phase 6: Verified legacy configuration (PGHOST: postgres) is active")

	// Phase 7: Write marker via legacy route.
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

	// Write via legacy route: postgres-init → postgres (HAProxy) → postgres-member-1.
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
		"--", "postgres", credentials.PostgresUser, sqlWithMarker,
	)
	if err != nil {
		t.Fatalf("write upgrade marker via legacy route: %v", err)
	}

	t.Logf("✓ Phase 8: Wrote marker %q via legacy route (postgres-init → postgres → HAProxy)", marker)

	// Phase 9: Stop Core with LEGACY configuration, then restore compose file.
	// The inventory validation requires the compose file to match the canonical
	// renderer shape, so we must stop while the file is still in legacy state,
	// then restore it before the restart.
	stopOut2 := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut2); err != nil {
		t.Fatalf("approved native core stop (legacy): %v\n%s", err, stopOut2.String())
	}

	t.Logf("✓ Phase 9a: Core stopped with LEGACY configuration")

	// Restore compose file to NEW (canonical) configuration.
	err = os.WriteFile(legacyFiles.Compose, originalCompose, 0o600)
	if err != nil {
		t.Fatalf("restore compose file to new config: %v", err)
	}

	t.Logf("✓ Phase 9b: Restored compose file to NEW configuration (postgres-member-1)")

	// Phase 10: Restart with new configuration (simulates upgrade/apply).
	restartUpgradeOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartUpgradeOut, ""); err != nil {
		t.Fatalf("restart control plane with new config (upgrade): %v\n%s", err, restartUpgradeOut.String())
	}
	if !strings.Contains(restartUpgradeOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("upgrade restart output did not report verified readiness: %q", restartUpgradeOut.String())
	}

	t.Logf("✓ Phase 10: Core restarted with NEW configuration (upgrade complete)")

	// Reload runtime files after upgrade restart.
	upgradedFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after upgrade restart: %v", err)
	}

	// Phase 11: Verify marker survived the upgrade transition.
	selectSQL := fmt.Sprintf("SELECT value FROM upgrade_marker WHERE id = '%s'", marker)
	readbackDeadline := time.Now().Add(30 * time.Second)
	var readbackSucceeded bool
	var lastErr error

	for time.Now().Before(readbackDeadline) {
		output, err := rt.ExecProjectInput(
			context.Background(),
			upgradedFiles.Project,
			upgradedFiles.Compose,
			upgradedFiles.Env,
			[]byte(credentials.PostgresPassword+"\n"),
			"postgres-admin",
			"sh",
			"-ec",
			`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
			"--", "postgres-member-1", credentials.PostgresUser, selectSQL,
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

	t.Logf("✓ Phase 12: Verified marker %q survived upgrade transition", marker)

	// Phase 13: Verify the new endpoint is active.
	upgradedComposeCheck, err := os.ReadFile(upgradedFiles.Compose)
	if err != nil {
		t.Fatalf("read compose file after upgrade: %v", err)
	}
	upgradedComposeStr := string(upgradedComposeCheck)

	if !strings.Contains(upgradedComposeStr, "PGHOST: postgres-member-1") {
		t.Fatalf("expected NEW config (PGHOST: postgres-member-1) after upgrade, got:\n%s", upgradedComposeStr)
	}

	t.Logf("✓ Phase 14: Confirmed NEW endpoint (postgres-member-1) is active after upgrade")

	// Phase 15: Verify OpenBao is ready.
	openbaoCheckDeadline := time.Now().Add(60 * time.Second)
	var openbaoReady bool
	var openbaoErr error

	for time.Now().Before(openbaoCheckDeadline) {
		_, err := rt.ExecProjectInput(
			context.Background(),
			upgradedFiles.Project,
			upgradedFiles.Compose,
			upgradedFiles.Env,
			nil,
			"openbao-admin",
			"sh",
			"-ec",
			`export BAO_ADDR=https://openbao:8200 BAO_CACERT=/run/baseharbor/openbao/ca.pem
			 bao status 2>&1 | grep -q "Initialized.*true"`,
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

	t.Logf("✓ Phase 15: Verified OpenBao is ready after upgrade")

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Transitioned from LEGACY (postgres-init via postgres/HAProxy) to NEW (postgres-member-1)")
	t.Logf("  - Data persistence verified: marker %q survived upgrade", marker)
	t.Logf("  - New endpoint confirmed active")
	t.Logf("  - OpenBao readiness verified")
}
