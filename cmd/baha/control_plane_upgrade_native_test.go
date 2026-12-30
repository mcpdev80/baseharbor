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

// TestControlPlaneSinglePostgresUpgradeNative verifies the upgrade path from the
// legacy postgres-init route (via postgres/HAProxy) to the direct postgres-member-1
// endpoint, with data persistence across the transition.
//
// This test realizes the actual upgrade by:
// 1. Stopping the control plane
// 2. Patching the compose file to use the OLD configuration (PGHOST: postgres)
// 3. Starting with the legacy route and writing a marker via postgres/HAProxy
// 4. Stopping the control plane
// 5. Patching the compose file back to the NEW configuration (PGHOST: postgres-member-1)
// 6. Starting with the new route and verifying the marker is accessible via postgres-member-1
// 7. Verifying the marker is also accessible via postgres/HAProxy (proving both endpoints share data)
// 8. Confirming OpenBao readiness after the full upgrade cycle
// 9. Verifying the final compose file has the new configuration
//
// The test proves that:
//   - Data written via the legacy endpoint (postgres/HAProxy)
//   - Persists across the transition to the new direct endpoint
//   - Remains accessible via both endpoints after returning to the new configuration
//   - The full upgrade cycle works correctly with TLS verify-full
//   - OpenBao initialization still works after the transition
//   - Data persistence across the upgrade is maintained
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
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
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

	// Phase 1: Stop the control plane.
	// The stop validates the canonical compose file, so we must stop BEFORE patching.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 1: Core stopped")

	// Read the current (new) configuration from the on-disk compose file.
	composeContent, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatalf("read runtime compose file: %v", err)
	}

	newConfigStr := string(composeContent)

	// Phase 2: Patch the compose file to use the OLD configuration (PGHOST: postgres).
	// In the legacy config, postgres-init depends on postgres (HAProxy) instead of postgres-member-1.
	// We need to change both the PGHOST environment variable AND the depends_on section.
	//
	// The new config has:
	//   depends_on:
	//     postgres-member-1:
	//       condition: service_started
	//   ...
	//   PGHOST: postgres-member-1
	//
	// The legacy config should have:
	//   depends_on:
	//     postgres:
	//       condition: service_started
	//   ...
	//   PGHOST: postgres

	// Replace the depends_on section for postgres-init.
	// We need to be careful to only replace the postgres-init section, not other services.
	// The postgres-init section has a specific pattern with tmpfs and volumes.
	legacyConfigStr := newConfigStr

	// Replace PGHOST from postgres-member-1 to postgres
	legacyConfigStr = strings.Replace(legacyConfigStr, "PGHOST: postgres-member-1", "PGHOST: postgres", 1)
	if legacyConfigStr == newConfigStr {
		t.Fatalf("failed to patch PGHOST in compose file for legacy route")
	}

	// Replace depends_on from postgres-member-1 to postgres for postgres-init.
	// The pattern in the rendered compose file is:
	//   postgres-init:
	//     ...
	//     depends_on:
	//       postgres-member-1:
	//         condition: service_started
	//
	// We need to find the postgres-init section and replace its depends_on.
	// Since the compose file uses YAML indentation, we look for the specific pattern.

	// Find the postgres-init service section
	initMarker := "  postgres-init:"
	initIdx := strings.Index(legacyConfigStr, initMarker)
	if initIdx == -1 {
		t.Fatalf("could not find postgres-init service section in compose file")
	}

	// Find the depends_on section within postgres-init
	dependsMarker := "    depends_on:"
	dependsIdx := strings.Index(legacyConfigStr[initIdx:], dependsMarker)
	if dependsIdx == -1 {
		t.Fatalf("could not find depends_on in postgres-init section")
	}
	dependsIdx = initIdx + dependsIdx

	// The depends_on section should reference postgres-member-1
	dependsContent := legacyConfigStr[dependsIdx : dependsIdx+200]
	if !strings.Contains(dependsContent, "postgres-member-1") {
		t.Fatalf("depends_on section does not reference postgres-member-1: %s", dependsContent)
	}

	// Replace postgres-member-1 with postgres in the depends_on section
	// We need to be careful to only replace in the depends_on section, not elsewhere
	oldDepends := "postgres-member-1:"
	newDepends := "postgres:"

	// Find the first occurrence after dependsIdx
	replaceIdx := strings.Index(legacyConfigStr[dependsIdx:], oldDepends)
	if replaceIdx == -1 {
		t.Fatalf("could not find postgres-member-1 in depends_on section")
	}
	replaceIdx = dependsIdx + replaceIdx

	// Replace it
	legacyConfigStr = legacyConfigStr[:replaceIdx] + newDepends + legacyConfigStr[replaceIdx+len(oldDepends):]

	if legacyConfigStr == newConfigStr {
		t.Fatalf("failed to patch depends_on in compose file for legacy route")
	}

	err = os.WriteFile(files.Compose, []byte(legacyConfigStr), 0o644)
	if err != nil {
		t.Fatalf("write patched compose file for legacy route: %v", err)
	}

	t.Logf("✓ Phase 2: Patched compose file to legacy route (PGHOST: postgres, depends_on: postgres)")

	// Phase 3: Start with the legacy configuration and write a marker via postgres/HAProxy.
	restartOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("start control plane with legacy config: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("legacy start output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 3: Core started with legacy configuration")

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

	t.Logf("✓ Phase 3: Verified legacy compose configuration is active")

	// Write a marker via the legacy endpoint (postgres/HAProxy).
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
		"--", "postgres", credentials.PostgresUser, sqlWithMarker,
	)
	if err != nil {
		t.Fatalf("write upgrade marker via legacy postgres endpoint: %v", err)
	}

	t.Logf("✓ Phase 3: Wrote marker %q via legacy postgres endpoint", marker)

	// Phase 4: Stop the control plane.
	stopOut = &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop before upgrade: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 4: Core stopped after legacy verification")

	// Phase 5: Patch the compose file back to the NEW configuration (PGHOST: postgres-member-1).
	err = os.WriteFile(files.Compose, []byte(newConfigStr), 0o644)
	if err != nil {
		t.Fatalf("write patched compose file back to new route: %v", err)
	}

	t.Logf("✓ Phase 5: Patched compose file back to new route (PGHOST: postgres-member-1, depends_on: postgres-member-1)")

	// Phase 6: Start with the new configuration.
	restartOut = &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("start control plane with new config: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("final start output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 6: Core started with new configuration")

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

	t.Logf("✓ Phase 6: Verified new compose configuration is active")

	// Phase 7: Verify the marker is accessible via the new endpoint (postgres-member-1).
	// This proves data persistence across the upgrade transition.
	selectSQL := fmt.Sprintf("SELECT value FROM upgrade_marker WHERE id = '%s'", marker)
	readbackDeadline := time.Now().Add(30 * time.Second)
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
			"--", "postgres-member-1", credentials.PostgresUser, selectSQL,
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

	t.Logf("✓ Phase 7: Verified marker %q still accessible via postgres-member-1 after upgrade", marker)

	// Phase 8: Verify the marker is also accessible via the legacy endpoint (postgres/HAProxy).
	// This proves both endpoints access the same data store.
	var legacyEndpointReadSucceeded bool
	var legacyEndpointErr error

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
			"--", "postgres", credentials.PostgresUser, selectSQL,
		)
		if err != nil {
			legacyEndpointErr = err
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		value := strings.TrimSpace(output)
		if value != marker {
			legacyEndpointErr = fmt.Errorf("marker mismatch via legacy endpoint after upgrade: wrote %q, read %q", marker, value)
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		legacyEndpointReadSucceeded = true
		break
	}

	if !legacyEndpointReadSucceeded {
		t.Fatalf("marker readback via legacy endpoint (postgres) did not succeed within 30s: %v", legacyEndpointErr)
	}

	t.Logf("✓ Phase 8: Verified marker %q also readable via legacy postgres endpoint", marker)

	// Phase 9: Verify OpenBao is ready after the full upgrade cycle.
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

	t.Logf("✓ Phase 9: Verified OpenBao is ready after full upgrade")

	// Phase 10: Verify the final compose file on disk still has the new config.
	finalComposeContent, err := os.ReadFile(newFiles.Compose)
	if err != nil {
		t.Fatalf("read final compose file: %v", err)
	}
	if !strings.Contains(string(finalComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("final compose file does not have expected new configuration")
	}

	t.Logf("✓ Phase 10: Confirmed final compose file uses postgres-member-1 endpoint")

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Stopped control plane and patched to legacy configuration (PGHOST: postgres)")
	t.Logf("  - Started with legacy route and wrote marker via postgres/HAProxy endpoint")
	t.Logf("  - Stopped control plane and patched back to new configuration (PGHOST: postgres-member-1)")
	t.Logf("  - Started with new route and verified marker accessible via postgres-member-1 endpoint")
	t.Logf("  - Verified marker also accessible via legacy postgres/HAProxy endpoint with verify-full TLS")
	t.Logf("  - Data persistence verified across full upgrade cycle")
	t.Logf("  - OpenBao readiness verified")
}
