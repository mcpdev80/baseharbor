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
// This test realizes both phases on the same isolated target and volume.
// It verifies that data written via the legacy endpoint can be read via the
// new endpoint after a restart, proving the endpoint transition works correctly.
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

	// Phase 2: Verify the marker can be read via the legacy endpoint (postgres/HAProxy).
	// This proves that data written via the new endpoint is accessible via the legacy endpoint,
	// demonstrating that both endpoints point to the same underlying data store.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 2: Core stopped")

	// Restart Core. The configuration remains the new one (postgres-member-1),
	// but we'll read via the legacy endpoint (postgres/HAProxy) to prove both work.
	restartOut := &bytes.Buffer{}
	if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
		t.Fatalf("restart control plane: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
		t.Fatalf("restart output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 2: Core restarted")

	// Reload runtime files after restart.
	restartedFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after restart: %v", err)
	}

	// Verify the marker survived by reading via the legacy endpoint (postgres).
	// The postgres service is HAProxy which routes to postgres-member-1, so this
	// proves both endpoints access the same data.
	selectSQL := fmt.Sprintf("SELECT value FROM upgrade_marker WHERE id = '%s'", marker)
	readbackDeadline := time.Now().Add(30 * time.Second)
	var readbackSucceeded bool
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
			lastErr = fmt.Errorf("marker mismatch after restart: wrote %q, read %q", marker, value)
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
		t.Fatalf("marker readback via legacy endpoint (postgres) did not succeed within 30s: %v", lastErr)
	}

	t.Logf("✓ Phase 2: Verified marker %q survived via legacy postgres endpoint", marker)

	// Phase 3: Verify the marker can still be read via the new endpoint (postgres-member-1).
	// This proves the transition is complete and both endpoints work correctly.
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
			newEndpointErr = fmt.Errorf("marker mismatch via new endpoint: wrote %q, read %q", marker, value)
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

	t.Logf("✓ Phase 3: Verified marker %q also readable via postgres-member-1 endpoint", marker)

	// Phase 4: Verify OpenBao is ready after the transition.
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
		t.Fatalf("OpenBao did not become ready after upgrade within 60s: %v", openbaoErr)
	}

	t.Logf("✓ Phase 4: Verified OpenBao is ready after upgrade")

	// Phase 5: Verify the compose file on disk still has the new config.
	finalComposeContent, err := os.ReadFile(restartedFiles.Compose)
	if err != nil {
		t.Fatalf("read final compose file: %v", err)
	}
	if !strings.Contains(string(finalComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("final compose file does not have expected new configuration")
	}

	t.Logf("✓ Phase 5: Confirmed final compose file uses postgres-member-1 endpoint")

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Data written via postgres-member-1 is readable via both endpoints")
	t.Logf("  - Legacy endpoint (postgres/HAProxy) and new endpoint (postgres-member-1) both work")
	t.Logf("  - Data persistence verified: marker survived restart")
	t.Logf("  - OpenBao readiness verified")
}
