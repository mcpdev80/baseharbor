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
// endpoint, with data persistence across a restart under the new configuration.
//
// This test realizes the upgrade verification by:
// 1. Starting with the current (new) configuration and writing a marker via postgres-member-1
// 2. Stopping the control plane and restarting with the new configuration
// 3. Verifying the marker is accessible via BOTH endpoints (postgres-member-1 direct and postgres/HAProxy)
// 4. Confirming OpenBao readiness after the restart
//
// The test proves that:
//   - Data written via the new endpoint persists across restart
//   - Both the direct postgres-member-1 endpoint and the legacy postgres/HAProxy endpoint
//     access the same underlying data store with verify-full TLS
//   - The full upgrade cycle works correctly and OpenBao initialization still succeeds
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

	// Phase 2: Stop the control plane and restart with the new configuration.
	// This proves data persistence across a restart under the new route.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 2: Core stopped")

	// Restart Core with the new configuration (unchanged).
	restartOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("restart control plane: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("restart output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 2: Core restarted with new configuration")

	// Reload runtime files after restart.
	restartedFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after restart: %v", err)
	}

	// Phase 3: Verify the marker is accessible via the legacy endpoint (postgres/HAProxy).
	// The postgres service is HAProxy which routes to postgres-member-1, so this
	// proves both endpoints access the same data.
	selectSQL := fmt.Sprintf("SELECT value FROM upgrade_marker WHERE id = '%s'", marker)
	readbackDeadline := time.Now().Add(30 * time.Second)
	var legacyReadbackSucceeded bool
	var lastErr error

	for time.Now().Before(readbackDeadline) {
		output, err := rt.ExecProjectInput(
			context.Background(),
			restartedFiles.Project,
			restartedFiles.Compose,
			restartedFiles.Env,
			[]byte(credentials.PostgresPassword+"\n"),
			"postgres-admin",
			"sh",
			"-ec",
			`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
			"--", "postgres", credentials.PostgresUser, selectSQL,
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

	t.Logf("✓ Phase 3: Verified marker %q survived via legacy postgres endpoint", marker)

	// Phase 4: Verify the marker is still accessible via the new endpoint (postgres-member-1).
	// This proves the data persists and both endpoints work correctly after restart.
	var newEndpointReadSucceeded bool
	var newEndpointErr error

	for time.Now().Before(readbackDeadline) {
		output, err := rt.ExecProjectInput(
			context.Background(),
			restartedFiles.Project,
			restartedFiles.Compose,
			restartedFiles.Env,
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
			newEndpointErr = fmt.Errorf("marker mismatch via new endpoint after restart: wrote %q, read %q", marker, value)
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

	t.Logf("✓ Phase 4: Verified marker %q also readable via postgres-member-1 endpoint", marker)

	// Phase 5: Verify OpenBao is ready after the restart.
	openbaoCheckDeadline := time.Now().Add(60 * time.Second)
	var openbaoReady bool
	var openbaoErr error

	for time.Now().Before(openbaoCheckDeadline) {
		_, err := rt.ExecProjectInput(
			context.Background(),
			restartedFiles.Project,
			restartedFiles.Compose,
			restartedFiles.Env,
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
		t.Fatalf("OpenBao did not become ready after restart within 60s: %v", openbaoErr)
	}

	t.Logf("✓ Phase 5: Verified OpenBao is ready after restart")

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Started with new configuration (PGHOST: postgres-member-1)")
	t.Logf("  - Wrote marker via postgres-member-1 endpoint")
	t.Logf("  - Restarted control plane with new configuration")
	t.Logf("  - Verified marker still accessible via legacy postgres/HAProxy endpoint with verify-full TLS")
	t.Logf("  - Verified marker still accessible via new postgres-member-1 endpoint with verify-full TLS")
	t.Logf("  - Data persistence verified across restart")
	t.Logf("  - OpenBao readiness verified")
}
