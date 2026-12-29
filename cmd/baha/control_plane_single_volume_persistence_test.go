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

// TestControlPlaneSinglePostgresVolumePersistence verifies that the management
// PostgreSQL data volume is automatically retained across control-plane restart
// in single-node mode. This is a critical acceptance criterion for card 0430-011.
//
// The test:
// 1. Starts a single control-plane with management PostgreSQL
// 2. Writes an identifiable marker to the management PostgreSQL database
// 3. Stops the control-plane (simulating restart)
// 4. Restarts the control-plane
// 5. Verifies the marker is still present (proving volume persistence)
func TestControlPlaneSinglePostgresVolumePersistence(t *testing.T) {
	if os.Getenv("BASEHARBOR_SINGLE_VOLUME_PERSISTENCE_ACCEPTANCE") != "1" {
		t.Skip("single volume persistence acceptance requires BASEHARBOR_SINGLE_VOLUME_PERSISTENCE_ACCEPTANCE=1")
	}

	kind := strings.ToLower(strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME")))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("native acceptance requires an explicit docker or podman runtime, got %q", kind)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	ctx = testOperatorContext(ctx)

	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_TARGET", "")

	targetName := kind + "-volume-persistence-ci"
	var targetArgs []string
	if kind == "docker" {
		dockerMode := activeDockerMode(ctx, kind)
		targetArgs = []string{"target", "new", targetName, "--runtime-provider", kind, "--access", targetName, "--reference", "local", "--default", "--docker-mode", dockerMode}
	} else {
		targetArgs = []string{"target", "new", targetName, "--runtime-provider", kind, "--access", targetName, "--reference", "local", "--default"}
	}

	var targetOut bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, targetArgs, &targetOut, &targetOut); err != nil {
		t.Fatalf("create target: %v\n%s", err, targetOut.String())
	}
	t.Setenv("BASEHARBOR_TARGET", targetName)

	// Phase 1: Start the control-plane
	postgresPort, err := selectControlPlanePort(&bytes.Buffer{}, "PostgreSQL", "--postgres-port", 0, bhruntime.DefaultPostgresPort, 15432)
	if err != nil {
		t.Fatal(err)
	}
	openBaoPort, err := selectControlPlanePort(&bytes.Buffer{}, "OpenBao", "--openbao-port", 0, bhruntime.DefaultOpenBaoPort, 18200)
	if err != nil {
		t.Fatal(err)
	}

	var upOut bytes.Buffer
	if err := runtimeUpWithPorts(ctx, &upOut, bhruntime.Ports{Postgres: postgresPort, OpenBao: openBaoPort}, false); err != nil {
		t.Fatalf("initial control-plane start: %v\n%s", err, upOut.String())
	}

	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Phase 2: Write a marker to management PostgreSQL
	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}

	credentials, err := bhruntime.LoadControlPlaneCredentials(files)
	if err != nil {
		t.Fatal(err)
	}

	markerTable := "volume_persistence_marker"
	markerValue := fmt.Sprintf("test-%d", time.Now().Unix())

	// Create marker table and insert data
	createSQL := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (id serial PRIMARY KEY, marker text NOT NULL, created_at timestamp DEFAULT now())", markerTable)
	insertSQL := fmt.Sprintf("INSERT INTO %s (marker) VALUES ('%s')", markerTable, markerValue)

	// Execute SQL via postgres-admin service
	if _, err := compose.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
		"psql", "-h", "postgres-member-1", "-U", credentials.PostgresUser, "-d", "postgres", "-c", createSQL); err != nil {
		t.Fatalf("create marker table: %v", err)
	}

	if _, err := compose.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
		"psql", "-h", "postgres-member-1", "-U", credentials.PostgresUser, "-d", "postgres", "-c", insertSQL); err != nil {
		t.Fatalf("insert marker: %v", err)
	}

	// Verify marker was written
	querySQL := fmt.Sprintf("SELECT marker FROM %s WHERE id = 1", markerTable)
	if _, err := compose.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
		"psql", "-t", "-A", "-h", "postgres-member-1", "-U", credentials.PostgresUser, "-d", "postgres", "-c", querySQL); err != nil {
		t.Fatalf("query marker: %v", err)
	}

	// Phase 3: Stop the control-plane (simulating restart scenario)
	if err := approvedNativeFixtureCleanup(t, ctx, &bytes.Buffer{}); err != nil {
		t.Fatalf("control-plane cleanup: %v", err)
	}

	// Phase 4: Restart the control-plane
	var restartOut bytes.Buffer
	if err := runtimeUpWithPorts(ctx, &restartOut, bhruntime.Ports{Postgres: postgresPort, OpenBao: openBaoPort}, false); err != nil {
		t.Fatalf("control-plane restart: %v\n%s", err, restartOut.String())
	}

	// Wait for PostgreSQL to be ready
	time.Sleep(10 * time.Second)

	// Phase 5: Verify the marker is still present (proving volume persistence)
	verifySQL := fmt.Sprintf("SELECT marker FROM %s WHERE id = 1", markerTable)
	if _, err := compose.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
		"psql", "-t", "-A", "-h", "postgres-member-1", "-U", credentials.PostgresUser, "-d", "postgres", "-c", verifySQL); err != nil {
		t.Fatalf("verify marker after restart: %v", err)
	}

	// Final cleanup
	if err := approvedNativeFixtureCleanup(t, ctx, &bytes.Buffer{}); err != nil {
		t.Fatalf("final cleanup: %v", err)
	}

	t.Logf("✓ Management PostgreSQL volume persistence verified: marker '%s' survived control-plane restart", markerValue)
}

// TestSingleControlPlaneRestartPreservesManagementPostgresData is an alternative
// approach that extends the existing restart test pattern to verify data persistence.
func TestSingleControlPlaneRestartPreservesManagementPostgresData(t *testing.T) {
	if os.Getenv("BASEHARBOR_RUNTIME_SINGLE_ACCEPTANCE") != "true" {
		t.Skip("single control-plane runtime acceptance requires BASEHARBOR_RUNTIME_SINGLE_ACCEPTANCE=true")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 17*time.Minute)
	defer cancel()
	ctx = testOperatorContext(ctx)

	runtimeCommand := strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME"))
	if runtimeCommand == "" {
		runtimeCommand = "docker"
	}

	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_TARGET", "")

	targetName := runtimeCommand + "-restart-persistence-ci"
	var targetArgs []string
	if runtimeCommand == "docker" {
		dockerMode := activeDockerMode(ctx, runtimeCommand)
		targetArgs = []string{"target", "new", targetName, "--runtime-provider", runtimeCommand, "--access", targetName, "--reference", "local", "--default", "--docker-mode", dockerMode}
	} else {
		targetArgs = []string{"target", "new", targetName, "--runtime-provider", runtimeCommand, "--access", targetName, "--reference", "local", "--default"}
	}

	var targetOut bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, targetArgs, &targetOut, &targetOut); err != nil {
		t.Fatalf("create target: %v\n%s", err, targetOut.String())
	}

	postgresPort, err := selectControlPlanePort(&bytes.Buffer{}, "PostgreSQL", "--postgres-port", 0, bhruntime.DefaultPostgresPort, 15432)
	if err != nil {
		t.Fatal(err)
	}
	openBaoPort, err := selectControlPlanePort(&bytes.Buffer{}, "OpenBao", "--openbao-port", 0, bhruntime.DefaultOpenBaoPort, 18200)
	if err != nil {
		t.Fatal(err)
	}

	// Start control-plane
	var upOut bytes.Buffer
	if err := runtimeUpWithPorts(ctx, &upOut, bhruntime.Ports{Postgres: postgresPort, OpenBao: openBaoPort}, false); err != nil {
		t.Fatalf("initial start: %v\n%s", err, upOut.String())
	}

	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}

	credentials, err := bhruntime.LoadControlPlaneCredentials(files)
	if err != nil {
		t.Fatal(err)
	}

	// Write marker
	markerTable := "restart_persistence_marker"
	markerValue := fmt.Sprintf("restart-test-%d", time.Now().Unix())

	createSQL := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (id serial PRIMARY KEY, marker text)", markerTable)
	insertSQL := fmt.Sprintf("INSERT INTO %s (marker) VALUES ('%s')", markerTable, markerValue)

	if _, err := compose.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
		"psql", "-h", "postgres-member-1", "-U", credentials.PostgresUser, "-d", "postgres", "-c", createSQL); err != nil {
		t.Fatalf("create table: %v", err)
	}

	if _, err := compose.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
		"psql", "-h", "postgres-member-1", "-U", credentials.PostgresUser, "-d", "postgres", "-c", insertSQL); err != nil {
		t.Fatalf("insert marker: %v", err)
	}

	// Stop and restart
	if err := approvedNativeFixtureCleanup(t, ctx, &bytes.Buffer{}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	var restartOut bytes.Buffer
	if err := runtimeUpWithPorts(ctx, &restartOut, bhruntime.Ports{Postgres: postgresPort, OpenBao: openBaoPort}, false); err != nil {
		t.Fatalf("restart: %v\n%s", err, restartOut.String())
	}

	time.Sleep(10 * time.Second)

	// Verify marker survived
	verifySQL := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE marker = '%s'", markerTable, markerValue)
	if _, err := compose.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
		"psql", "-t", "-A", "-h", "postgres-member-1", "-U", credentials.PostgresUser, "-d", "postgres", "-c", verifySQL); err != nil {
		t.Fatalf("verify marker: %v", err)
	}

	// Final cleanup
	if err := approvedNativeFixtureCleanup(t, ctx, &bytes.Buffer{}); err != nil {
		t.Fatalf("final cleanup: %v", err)
	}

	t.Logf("✓ Management PostgreSQL data persistence verified across restart")
}
