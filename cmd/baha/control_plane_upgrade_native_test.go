package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

// TestControlPlaneSinglePostgresUpgradeNative verifies the upgrade path from the
// an existing single-Core installation across an old->new CLI upgrade, with
// data persistence and the retained canonical postgres/HAProxy route.
//
// Card 0430-011 keeps the canonical single route for postgres-init through the
// postgres HAProxy gateway. The gateway owns the only published loopback SQL
// bind that every management DSN consumer anchors on, so the route is retained
// rather than switched to a direct postgres-member-1 endpoint. This test proves
// the upgrade still works on that retained route and that the data volume and
// ownership survive the transition.
//
// This test realizes the actual upgrade by:
//  1. Using a fresh isolated target with legacy assets from the pinned develop SHA
//  2. Bootstrapping with the legacy CLI (PGHOST: postgres, depends_on: postgres)
//  3. Writing a SQL marker via the postgres/HAProxy endpoint with verify-full TLS
//  4. Stopping the legacy control plane using the canonical ownership/consent path
//  5. Starting the control plane with the candidate CLI on the retained route
//  6. Verifying the marker is readable over the stable TLS DSN (postgres/HAProxy)
//  7. Verifying the marker is also readable via a direct postgres-member-1 read
//     (same compose network; the CA SAN covers it) without pretending the
//     bootstrap route changed
//  8. Confirming OpenBao readiness after the full upgrade cycle
//
// The test proves that:
//   - Data written via the stable TLS DSN using the OLD CLI persists across the
//     upgrade performed by the NEW CLI on the retained route
//   - The owner shape stays canonical so the production stop/start path admits
//     the already installed instance (no owner-shape mismatch)
//   - The full upgrade cycle works correctly with TLS verify-full
//   - OpenBao initialization still works after the transition
//   - The product-supported upgrade path is exercised, not just a config flip
//
// The test must fail if the upgrade does not actually run through the production
// path, if the marker is not preserved, or if the retained owner shape is not
// admitted by the canonical stop/start inventory.
//
// CRITICAL: This test uses the production CLI path, not direct provider manipulation.
// The legacy binary is built from the pinned base SHA (61eb01da88256f97c16a52342f552ae9ce4af646).
// The candidate CLI is built from the current worktree.
func TestControlPlaneSinglePostgresUpgradeNative(t *testing.T) {
	if os.Getenv("BASEHARBOR_SINGLE_UPGRADE_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("upgrade native acceptance requires explicit env var")
	}
	kind := strings.ToLower(strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME")))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("native acceptance requires an explicit docker or podman runtime, got %q", kind)
	}

	// Check if a legacy binary path is provided (for CI executor integration).
	// This is mandatory when the upgrade test is explicitly enabled.
	legacyBinPath := os.Getenv("BASEHARBOR_LEGACY_BINARY_PATH")
	if legacyBinPath == "" {
		t.Fatalf("upgrade native acceptance requires BASEHARBOR_LEGACY_BINARY_PATH environment variable (legacy CLI binary)")
	}

	// Verify the legacy binary exists and is executable.
	if _, err := os.Stat(legacyBinPath); os.IsNotExist(err) {
		t.Fatalf("legacy binary path does not exist: %s", legacyBinPath)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	ctx = testOperatorContext(ctx)

	// Provision ORAS infrastructure (without starting a Core).
	if err := provisionORASForIntegrationCell(ctx); err != nil {
		t.Fatalf("provision ORAS for upgrade test: %v", err)
	}

	// Create a fresh isolated target for this upgrade test.
	// This ensures the test uses its own target with the legacy binary,
	// not any other target that might have candidate assets.
	upgradeTarget := fmt.Sprintf("w169-ci-upgrade-%d-%s", os.Getpid(), kind)

	// Ensure cleanup of this target even on error paths, BEFORE any
	// provisioning happens. This is critical to avoid leaving orphaned
	// resources if the test fails partway through.
	var targetCreated bool
	defer func() {
		if !targetCreated {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cleanupCancel()
		cleanupCtx = testOperatorContext(cleanupCtx)
		// Use t.Setenv for the cleanup to ensure proper restoration.
		t.Setenv("BASEHARBOR_TARGET", upgradeTarget)
		var cleanupOut bytes.Buffer
		_ = runWithIOAsTestOperator(cleanupCtx, []string{"target", "destroy", upgradeTarget, "--yes"}, &cleanupOut, &cleanupOut)
	}()

	rt, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("resolve required %s runtime: %v", kind, err)
	}

	// Register the isolated target explicitly before selection, ensuring it is bound to the matrix provider.
	var targetOut bytes.Buffer
	if err := createRuntimeIntegrationBootstrapTarget(t, ctx, upgradeTarget, kind, &targetOut); err != nil {
		t.Fatalf("register upgrade test target %s: %v\n%s", upgradeTarget, err, targetOut.String())
	}
	targetCreated = true

	// Set the target for this test using t.Setenv for proper restoration.
	t.Setenv("BASEHARBOR_TARGET", upgradeTarget)

	// Phase 1: Bootstrap with the legacy binary.
	// The legacy binary has the old configuration embedded (PGHOST: postgres, depends_on: postgres).
	// We use the regular bootstrap process but with the legacy binary.
	// Use the public route 'platform local up --yes' as the internal flag --control-plane-only is not available in the legacy CLI.
	legacyBootstrapOut := &bytes.Buffer{}
	legacyBootstrapCmd := exec.Command(legacyBinPath, "platform", "local", "up", "--yes")
	legacyBootstrapCmd.Env = append(os.Environ(), "BASEHARBOR_TARGET="+upgradeTarget)
	legacyBootstrapCmd.Stdout = legacyBootstrapOut
	legacyBootstrapCmd.Stderr = legacyBootstrapOut

	if err := legacyBootstrapCmd.Run(); err != nil {
		t.Fatalf("legacy binary bootstrap failed: %v\n%s", err, legacyBootstrapOut.String())
	}
	if !strings.Contains(legacyBootstrapOut.String(), "BaseHarbor Core READY: SQL + Secrets + Identity.") {
		t.Fatalf("legacy bootstrap did not report verified readiness: %q", legacyBootstrapOut.String())
	}

	t.Logf("✓ Phase 1: Bootstrapped with legacy binary (PGHOST: postgres)")

	// Get runtime files after legacy bootstrap.
	legacyFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after legacy bootstrap: %v", err)
	}

	// Load credentials.
	credentials, err := bhruntime.LoadControlPlaneCredentials(legacyFiles)
	if err != nil {
		t.Fatalf("load control-plane credentials: %v", err)
	}

	// Phase 2: Verify the bootstrap wrote the canonical route (PGHOST: postgres).
	// The legacy build and the candidate retain the same route, so this is the
	// shared canonical owner shape the upgrade must preserve.
	legacyComposeContent, err := os.ReadFile(legacyFiles.Compose)
	if err != nil {
		t.Fatalf("read bootstrap compose file: %v", err)
	}
	if !strings.Contains(string(legacyComposeContent), "PGHOST: postgres\n") {
		t.Fatalf("bootstrap compose file does not have the canonical PGHOST: postgres configuration")
	}
	if strings.Contains(string(legacyComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("bootstrap compose file unexpectedly points PGHOST at a direct member")
	}

	t.Logf("✓ Phase 2: Verified the canonical route is active (PGHOST: postgres)")

	// Phase 3: Write a marker via the stable TLS DSN (the postgres/HAProxy gateway).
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
		t.Fatalf("write upgrade marker via stable TLS DSN: %v", err)
	}

	t.Logf("✓ Phase 3: Wrote marker %q via the stable TLS DSN with verify-full TLS", marker)

	// Phase 4: Stop the legacy control plane through the ownership/consent-checked
	// path. approvedNativeCoreStop builds the data-preserving stop plan, supplies
	// the provider-change consent for that exact plan, and drives the same
	// production runtimeDown code path the CLI dispatches to. It validates that
	// the on-disk owner shape is canonical (the retained route) and preserves the
	// target/network/volume owner while stopping the runtime.
	stopOut := &bytes.Buffer{}
	if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
		t.Fatalf("stop legacy control plane via ownership/consent-checked path: %v\n%s", err, stopOut.String())
	}

	t.Logf("✓ Phase 4: Stopped legacy control plane via ownership/consent-checked path")

	// Phase 5: Start with the candidate binary on the retained canonical route.
	// The candidate renders the same postgres/HAProxy route as the legacy build,
	// so the owner shape stays canonical across the upgrade. We use the
	// production CLI path to start, which reconciles the runtime while
	// preserving the same target/network/volume owner.
	restartOut := &bytes.Buffer{}
	if err := runWithIOAsTestOperator(ctx, []string{"platform", "local", "up", "--yes"}, restartOut, restartOut); err != nil {
		t.Fatalf("start control plane with candidate config via production path: %v\n%s", err, restartOut.String())
	}
	if !strings.Contains(restartOut.String(), "BaseHarbor Core READY: SQL + Secrets + Identity.") {
		t.Fatalf("final start output did not report verified readiness: %q", restartOut.String())
	}

	t.Logf("✓ Phase 5: Started with candidate config on the retained route (PGHOST: postgres)")

	// Reload runtime files after final restart.
	newFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("load runtime files after final restart: %v", err)
	}

	// Phase 6: Verify the candidate kept the retained canonical route. The owner
	// shape must be unchanged so the instance stays stoppable/recoverable.
	newComposeContent, err := os.ReadFile(newFiles.Compose)
	if err != nil {
		t.Fatalf("read new compose file: %v", err)
	}
	if !strings.Contains(string(newComposeContent), "PGHOST: postgres\n") {
		t.Fatalf("new compose file does not retain the canonical PGHOST: postgres route")
	}
	if strings.Contains(string(newComposeContent), "PGHOST: postgres-member-1") {
		t.Fatalf("new compose file unexpectedly switched PGHOST to a direct member; the proxy route is retained")
	}

	t.Logf("✓ Phase 6: Verified the retained canonical route is active (PGHOST: postgres)")

	// Phase 7: Verify the marker is readable over the stable TLS DSN (the retained
	// postgres/HAProxy gateway). This is the primary upgrade persistence proof.
	selectSQL := fmt.Sprintf("SELECT value FROM upgrade_marker WHERE id = '%s'", marker)
	readbackDeadline := time.Now().Add(30 * time.Second)
	var stableDSNReadSucceeded bool
	var stableDSNErr error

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
			stableDSNErr = err
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		value := strings.TrimSpace(output)
		if value != marker {
			stableDSNErr = fmt.Errorf("marker mismatch via stable TLS DSN after upgrade: wrote %q, read %q", marker, value)
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		stableDSNReadSucceeded = true
		break
	}

	if !stableDSNReadSucceeded {
		t.Fatalf("marker readback via stable TLS DSN (postgres) did not succeed within 30s: %v", stableDSNErr)
	}

	t.Logf("✓ Phase 7: Verified marker %q still readable over the stable TLS DSN after upgrade", marker)

	// Phase 8: Verify the marker is also readable via a direct postgres-member-1
	// read. This is an optional direct-endpoint check on the same compose network
	// (the bootstrap CA SAN covers the member hostname). It does not imply the
	// bootstrap route changed; the stable management DSN remains the gateway.
	var directMemberReadSucceeded bool
	var directMemberErr error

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
			directMemberErr = err
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		value := strings.TrimSpace(output)
		if value != marker {
			directMemberErr = fmt.Errorf("marker mismatch via direct member read after upgrade: wrote %q, read %q", marker, value)
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}

		directMemberReadSucceeded = true
		break
	}

	if !directMemberReadSucceeded {
		t.Fatalf("marker readback via direct member endpoint (postgres-member-1) did not succeed within 30s: %v", directMemberErr)
	}

	t.Logf("✓ Phase 8: Verified marker %q also readable via direct member endpoint (postgres-member-1)", marker)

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

	t.Logf("✓ Upgrade test completed successfully:")
	t.Logf("  - Bootstrapped with legacy binary (PGHOST: postgres, depends_on: postgres)")
	t.Logf("  - Wrote marker via the stable TLS DSN (postgres/HAProxy) with verify-full TLS")
	t.Logf("  - Stopped legacy control plane via the ownership/consent-checked path")
	t.Logf("  - Started with the candidate binary on the retained route (PGHOST: postgres)")
	t.Logf("  - Verified marker readable over the stable TLS DSN after upgrade")
	t.Logf("  - Verified marker also readable via direct member endpoint (postgres-member-1)")
	t.Logf("  - Data persistence verified across full upgrade cycle")
	t.Logf("  - OpenBao readiness verified")
}

// TestControlPlaneSinglePostgresUpgradeFixture verifies, with a small offline
// fixture, that the candidate renderer keeps the retained canonical route and
// that the rendered owner shape is admitted by the canonical inventory. This is
// the renderer-level evidence that an upgraded single-Core installation stays on
// the postgres/HAProxy route and remains stoppable/recoverable. It does not
// require a real runtime and runs in CI as a lightweight regression check.
//
// It verifies:
//  1. The candidate renderer produces the retained canonical route (PGHOST:
//     postgres, depends_on: postgres) for postgres-init
//  2. The renderer does not switch postgres-init to a direct member endpoint
//  3. The canonical inventory admits the rendered owner shape (no mismatch)
func TestControlPlaneSinglePostgresUpgradeFixture(t *testing.T) {
	if os.Getenv("BASEHARBOR_SINGLE_UPGRADE_FIXTURE_ACCEPTANCE") != "1" {
		t.Skip("upgrade fixture acceptance requires explicit env var")
	}

	// Create a temporary state directory for the fixture.
	stateDir, err := os.MkdirTemp("", "baseharbor-upgrade-fixture-")
	if err != nil {
		t.Fatalf("create fixture state directory: %v", err)
	}
	defer os.RemoveAll(stateDir)

	// Phase 1: Render the bootstrap files with the current renderer.
	ports := bhruntime.Ports{Postgres: 5432, OpenBao: 8200}
	files, err := bhruntime.EnsureFilesForProjectAndResources(stateDir, "fixture-upgrade", "fixture-upgrade", ports, false)
	if err != nil {
		t.Fatalf("render bootstrap files: %v", err)
	}

	// Phase 2: Read the rendered compose file.
	composeContent, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatalf("read rendered compose: %v", err)
	}

	// Phase 3: Verify the retained canonical route is present.
	composeText := string(composeContent)
	if !strings.Contains(composeText, "PGHOST: postgres\n") {
		t.Fatalf("candidate renderer does not retain the canonical PGHOST: postgres route")
	}
	if !strings.Contains(composeText, "depends_on:\n      postgres:\n        condition: service_started") {
		t.Fatalf("candidate renderer does not retain the canonical depends_on: postgres route")
	}

	// Phase 4: Verify the renderer does not switch to a direct member endpoint.
	if strings.Contains(composeText, "PGHOST: postgres-member-1") {
		t.Fatalf("candidate renderer unexpectedly switched PGHOST to a direct member; the proxy route is retained")
	}

	// Phase 5: Verify the canonical inventory admits the rendered owner shape.
	inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(stateDir, "fixture-upgrade")
	if err != nil {
		t.Fatalf("canonical inventory must admit the retained owner shape: %v", err)
	}
	if inventory.Files.Compose == "" {
		t.Fatalf("inventory has no compose file")
	}

	t.Logf("✓ Fixture test verified the candidate renderer retains the canonical route")
	t.Logf("  - PGHOST: postgres present")
	t.Logf("  - depends_on: postgres present")
	t.Logf("  - No direct-member PGHOST switch")
	t.Logf("  - Runtime inventory successfully loaded")
}

// TestControlPlaneSinglePostgresUpgradeFixtureNegative verifies the fail-closed
// owner guarantee: a rendered owner shape that no longer matches the canonical
// route must be rejected by the canonical inventory rather than silently
// accepted. This is the negative counterpart to the upgrade fixture and is the
// ownership property that keeps an upgraded installation from drifting.
func TestControlPlaneSinglePostgresUpgradeFixtureNegative(t *testing.T) {
	if os.Getenv("BASEHARBOR_SINGLE_UPGRADE_FIXTURE_ACCEPTANCE") != "1" {
		t.Skip("upgrade fixture acceptance requires explicit env var")
	}

	// Create a temporary state directory.
	stateDir, err := os.MkdirTemp("", "baseharbor-upgrade-fixture-negative-")
	if err != nil {
		t.Fatalf("create fixture state directory: %v", err)
	}
	defer os.RemoveAll(stateDir)

	// Phase 1: Render bootstrap files on the retained canonical route.
	ports := bhruntime.Ports{Postgres: 5432, OpenBao: 8200}
	files, err := bhruntime.EnsureFilesForProjectAndResources(stateDir, "fixture-negative", "fixture-negative", ports, false)
	if err != nil {
		t.Fatalf("render bootstrap files: %v", err)
	}

	// Phase 2: Corrupt the compose so postgres-init no longer matches the
	// canonical route. This simulates an owner shape that drifted from the
	// candidate renderer.
	composeContent, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatalf("read compose file: %v", err)
	}
	corrupted := strings.Replace(string(composeContent), "PGHOST: postgres\n", "PGHOST: invalid-host\n", 1)
	if corrupted == string(composeContent) {
		t.Fatalf("corruption did not apply to the rendered compose")
	}
	if err := os.WriteFile(files.Compose, []byte(corrupted), 0o600); err != nil {
		t.Fatalf("write corrupted compose: %v", err)
	}

	// Phase 3: The canonical inventory must reject the drifted owner shape.
	// Fail closed: accepting a non-canonical owner shape would let an upgraded
	// installation escape ownership verification.
	if _, err := bhruntime.ExistingControlPlaneRuntimeInventory(stateDir, "fixture-negative"); err == nil {
		t.Fatal("canonical inventory must reject a non-canonical owner shape, but it was accepted")
	} else {
		t.Logf("✓ Negative test: inventory correctly rejected the drifted owner shape: %v", err)
	}

	t.Logf("✓ Fixture negative test completed")
}
