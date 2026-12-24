package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	platformopenbao "github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/testsupport/containersecurity"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

func TestExistingControlPlaneRestartRequiresAndUsesRecoveryFile(t *testing.T) {
	if os.Getenv("BASEHARBOR_RUNTIME_RESTART_ACCEPTANCE") != "true" {
		t.Skip("real control-plane restart acceptance requires BASEHARBOR_RUNTIME_RESTART_ACCEPTANCE=true")
	}

	runControlPlaneRestartAcceptance(t, true)
}

func TestSingleControlPlaneRestartRotationAndCleanup(t *testing.T) {
	if os.Getenv("BASEHARBOR_RUNTIME_SINGLE_ACCEPTANCE") != "true" {
		t.Skip("single control-plane runtime acceptance requires BASEHARBOR_RUNTIME_SINGLE_ACCEPTANCE=true")
	}
	runControlPlaneRestartAcceptance(t, false)
}

// activeDockerMode detects the mode of the container daemon that the active
// context resolves to. On GitHub-hosted runners (AppArmor blocks unprivileged
// user namespaces) the system daemon is rootful; on a real rootless-capable
// host it may be rootless. The target inherits this mode so the integration
// test verifies the actual engine on the host, not a hardcoded rootless
// assumption. Falls back to rootless when the engine cannot be probed
// (e.g. podman not installed on the runner).
func activeDockerMode(ctx context.Context, command string) string {
	selection, err := bhruntime.ResolveDockerEngine(ctx, command)
	if err != nil {
		// Engine unreachable or not installed — fall back to the documented
		// default. On GitHub-hosted runners this means the system daemon will
		// be selected (rootful) because hostDefaultEndpoint falls back there
		// when rootless is impossible.
		return "rootless"
	}
	return selection.Mode
}

func runControlPlaneRestartAcceptance(t *testing.T, ha bool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 17*time.Minute)
	defer cancel()
	// The helpers below call the runtime lifecycle directly instead of going
	// through runWithIOAsTestOperator for every step. Carry the same explicit
	// test operator context through start, stop, recovery, and cleanup.
	ctx = testOperatorContext(ctx)

	runtimeCommand := strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME"))
	if runtimeCommand == "" {
		runtimeCommand = "docker"
	}
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_TARGET", "")
	// Both engines need an explicit protected Target record. An implicit local
	// Docker default is sufficient for initial start, not for mutation admission.
	// For Docker targets we detect the active engine mode and pass it as
	// --docker-mode so the target verifies the actual daemon on the host
	// (rootless where available, rootful on GitHub-hosted runners where
	// AppArmor blocks unprivileged user namespaces). Podman targets do not
	// use Docker engine configuration.
	targetName := runtimeCommand + "-restart-ci"
	var targetArgs []string
	if runtimeCommand == "docker" {
		dockerMode := activeDockerMode(ctx, runtimeCommand)
		targetArgs = []string{"target", "new", targetName, "--runtime-provider", runtimeCommand, "--access", targetName, "--reference", "local", "--default", "--docker-mode", dockerMode}
	} else {
		targetArgs = []string{"target", "new", targetName, "--runtime-provider", runtimeCommand, "--access", targetName, "--reference", "local", "--default"}
	}
	var targetOut bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, targetArgs, &targetOut, &targetOut); err != nil {
		t.Fatalf("create restart target: %v\n%s", err, targetOut.String())
	}
	if output, err := exec.CommandContext(
		ctx,
		runtimeCommand, "ps", "-a",
		"--filter", "label=com.docker.compose.project=baseharbor",
		"--format", "{{.ID}}",
	).Output(); err == nil && strings.TrimSpace(string(output)) != "" {
		t.Skip("existing global BaseHarbor Compose project detected; restart acceptance requires an isolated host")
	}

	baselineVolumes, err := exec.CommandContext(ctx, runtimeCommand, "volume", "ls", "-q").Output()
	if err != nil {
		t.Fatalf("inventory baseline volumes: %v", err)
	}
	baseline := map[string]bool{}
	for _, name := range strings.Fields(string(baselineVolumes)) {
		baseline[name] = true
	}
	postgresPort, err := selectControlPlanePort(&bytes.Buffer{}, "PostgreSQL", "--postgres-port", 0, bhruntime.DefaultPostgresPort, 15432)
	if err != nil {
		t.Fatal(err)
	}
	openBaoPort, err := selectControlPlanePort(&bytes.Buffer{}, "OpenBao", "--openbao-port", 0, bhruntime.DefaultOpenBaoPort, 18200)
	if err != nil {
		t.Fatal(err)
	}
	if postgresPort == openBaoPort {
		t.Fatal("test selected identical control-plane ports")
	}

	var out bytes.Buffer
	if err := runtimeUpWithPorts(ctx, &out, bhruntime.Ports{Postgres: postgresPort, OpenBao: openBaoPort}, ha); err != nil {
		t.Fatalf("initial control-plane start: %v\n%s", err, out.String())
	}
	runtimeFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []string{"postgres", "openbao"} {
		if err := containersecurity.VerifyComposeService(ctx, runtimeFiles.Project, service, containersecurity.Requirements{
			ReadOnlyRootfs: true, DropAllCaps: true, NoNewPrivs: true,
		}); err != nil {
			t.Fatalf("%s runtime security: %v", service, err)
		}
	}

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files := runtimeFiles
	if files.HA != ha {
		t.Fatal("persisted control-plane topology differs from requested profile")
	}
	running, err := compose.RunningServicesProject(ctx, files.Project, files.Compose, files.Env)
	if err != nil {
		t.Fatal(err)
	}
	servers := 0
	for _, name := range running {
		if strings.HasPrefix(name, "postgres-member-") || strings.HasPrefix(name, "openbao-member-") {
			servers++
		}
		if !ha && (strings.Contains(name, "etcd") || strings.HasSuffix(name, "-2") || strings.HasSuffix(name, "-3")) {
			t.Fatalf("single control-plane started hidden HA service: %s", name)
		}
	}
	wantedServers := 2
	if ha {
		wantedServers = 6
	}
	if servers != wantedServers {
		t.Fatalf("running server count=%d want=%d", servers, wantedServers)
	}
	initialCredentials, err := bhruntime.LoadControlPlaneCredentials(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := probeControlPlanePostgresCredential(ctx, compose, files, initialCredentials.OpenBaoDBUser, initialCredentials.OpenBaoDBPassword, "openbao"); err != nil {
		t.Fatalf("OpenBao storage credential before bootstrap: %v", err)
	}
	recovery := filepath.Join(t.TempDir(), "openbao-recovery.json")
	if err := platformopenbao.Bootstrap(ctx, compose, files, recovery); err != nil {
		t.Fatalf("bootstrap OpenBao: %v", err)
	}

	cleanupComplete := false
	defer func() {
		if !cleanupComplete {
			var cleanupOutput bytes.Buffer
			// Retain the verified test operator established above: the original
			// context carries the authenticated principal and its enforcement.
			// Derive a fresh, finite cleanup context that survives the
			// canceled/expired test context instead of falling back to the
			// unauthenticated context.Background(), which drops the fixture's
			// operator and fails the protected teardown.
			closeCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancelCleanup()
			if err := approvedNativeFixtureCleanup(t, closeCtx, &cleanupOutput); err != nil {
				t.Errorf("native restart fixture cleanup after test: %v\n%s", err, cleanupOutput.String())
			}
		}
		_ = os.Remove(recovery)
	}()

	out.Reset()
	if err := approvedNativeCoreStop(t, ctx, &out); err != nil {
		t.Fatalf("control-plane down: %v\n%s", err, out.String())
	}

	if err := persistTargetRecoveryFileReference(ctx, recovery); err != nil {
		t.Fatalf("persist target recovery reference: %v", err)
	}
	// Simulate a target created before control-plane references were persisted.
	target, err := effectiveTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dataRoot, err := targetDataRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	registryPath := filepath.Join(dataRoot, "provider-registry.json")
	if err := os.Remove(registryPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}

	out.Reset()
	if err := runtimeUpExisting(ctx, &out, ""); err != nil {
		t.Fatalf("restart with persisted target recovery reference: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "OpenBao is sealed; unsealing from the operator recovery file") {
		t.Fatalf("restart did not report automatic shared OpenBao unseal: %q", out.String())
	}
	if !strings.Contains(out.String(), "control-plane runtime started and ready") {
		t.Fatalf("restart output did not report verified readiness: %q", out.String())
	}
	registry, err := (capability.RegistryStore{Path: registryPath}).Load()
	if err != nil {
		t.Fatal(err)
	}
	manifest := application.New("worker", "dev", false, false, false)
	manifest = application.WithWorkloadComponents(manifest, "api")
	manifest = application.WithRuntimePermission(manifest, string(capability.MetricsV1.ID), []string{"api"}, "runtime.get")
	roots, err := application.RuntimeDependencyRoots(manifest, registry)
	if err != nil || len(roots) != 1 || roots[0] != "openbao/control-plane" {
		t.Fatalf("restarted control plane broker dependency: %v, %v", roots, err)
	}
	if err := os.Remove(registryPath); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runtimeUpExisting(ctx, &out, ""); err != nil {
		t.Fatalf("up of an already-ready control plane: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "control-plane runtime already READY") {
		t.Fatalf("expected already-ready path: %q", out.String())
	}
	registry, err = (capability.RegistryStore{Path: registryPath}).Load()
	if err != nil {
		t.Fatal(err)
	}
	roots, err = application.RuntimeDependencyRoots(manifest, registry)
	if err != nil || len(roots) != 1 || roots[0] != "openbao/control-plane" {
		t.Fatalf("already-ready control plane broker dependency: %v, %v", roots, err)
	}

	state, err := platformopenbao.Inspect(ctx, compose, files)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Initialized || state.Sealed {
		t.Fatalf("OpenBao state after verified restart=%+v", state)
	}
	if err := platformopenbao.CheckManager(ctx, compose, files); err != nil {
		t.Fatalf("manager auth after verified restart: %v", err)
	}

	oldManager, err := platformopenbao.LoadAdminCredentials(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := platformopenbao.RotateManagerCredentials(ctx, compose, files); err != nil {
		t.Fatalf("rotate OpenBao manager credential: %v", err)
	}
	newManager, err := platformopenbao.LoadAdminCredentials(files)
	if err != nil {
		t.Fatal(err)
	}
	if newManager.RoleID != oldManager.RoleID || newManager.SecretID == oldManager.SecretID {
		t.Fatalf("OpenBao manager credential rotation did not preserve role/change SecretID")
	}
	if err := platformopenbao.CheckManager(ctx, compose, files); err != nil {
		t.Fatalf("manager auth after credential rotation: %v", err)
	}

	if err := rotateControlPlaneDatabaseCredentials(ctx, compose, files, recovery); err != nil {
		t.Fatalf("rotate control-plane database credentials: %v\n%s", err, compose.DiagnosticsProject(ctx, files.Project, files.Compose, files.Env))
	}
	if err := platformopenbao.CheckManager(ctx, compose, files); err != nil {
		t.Fatalf("manager auth after database credential rotation: %v", err)
	}
	if err := verifyOpenBaoManagementUI(ctx, files); err != nil {
		t.Fatalf("OpenBao management UI after database credential rotation: %v", err)
	}

	if err := rotateControlPlaneServiceCA(ctx, compose, files, recovery); err != nil {
		t.Fatalf("rotate control-plane service CA: %v", err)
	}
	if err := platformopenbao.CheckManager(ctx, compose, files); err != nil {
		t.Fatalf("manager auth after service CA rotation: %v", err)
	}

	if !ha {
		var destroyOut bytes.Buffer
		if err := approvedNativeFixtureCleanup(t, ctx, &destroyOut); err != nil {
			t.Fatalf("single control-plane cleanup: %v\n%s", err, destroyOut.String())
		}
		cleanupComplete = true
		resources, err := compose.ListOwnedProjectResources(ctx, files.ResourceProject)
		if err != nil || len(resources) != 0 {
			t.Fatalf("single control-plane retained owned resources: %v %v", resources, err)
		}
		remainingVolumes, err := exec.CommandContext(ctx, runtimeCommand, "volume", "ls", "-q").Output()
		if err != nil {
			t.Fatalf("inventory volumes after target cleanup: %v", err)
		}
		for _, name := range strings.Fields(string(remainingVolumes)) {
			if !baseline[name] {
				t.Fatalf("target cleanup retained newly created named or anonymous volume: %s", name)
			}
		}
		if _, err := os.Stat(recovery); err != nil {
			t.Fatal("destroy removed external operator recovery file")
		}
		return
	}

	environment := mustRuntimeEnvForHATest(t, files.Env)
	workdir := filepath.Dir(files.Compose)

	openBaoLeader := mustOpenBaoLeaderService(t, ctx, compose, files)
	if err := compose.StopProjectFilesSelected(ctx, files.Project, workdir, environment, []string{openBaoLeader}, files.Compose); err != nil {
		t.Fatalf("stop OpenBao leader %s: %v", openBaoLeader, err)
	}
	waitForOpenBaoHAAfterFailure(t, ctx, compose, files, "OpenBao leader failure")
	if err := compose.UpProjectFilesSelected(ctx, files.Project, workdir, environment, []string{openBaoLeader}, files.Compose); err != nil {
		t.Fatalf("restart OpenBao leader %s: %v", openBaoLeader, err)
	}
	waitForOpenBaoHAAfterFailure(t, ctx, compose, files, "OpenBao member recovery")

	postgresPrimary := mustPostgresPrimaryService(t, ctx, compose, files)
	if err := compose.StopProjectFilesSelected(ctx, files.Project, workdir, environment, []string{postgresPrimary}, files.Compose); err != nil {
		t.Fatalf("stop PostgreSQL primary %s: %v", postgresPrimary, err)
	}
	waitForPostgresHAAfterFailure(t, ctx, compose, files)
	waitForOpenBaoHAAfterFailure(t, ctx, compose, files, "PostgreSQL primary failure")
	if err := compose.UpProjectFilesSelected(ctx, files.Project, workdir, environment, []string{postgresPrimary}, files.Compose); err != nil {
		t.Fatalf("restart PostgreSQL member %s: %v", postgresPrimary, err)
	}
	waitForPostgresHAAfterFailure(t, ctx, compose, files)
	waitForOpenBaoHAAfterFailure(t, ctx, compose, files, "PostgreSQL member recovery")
	var destroyOut bytes.Buffer
	if err := approvedNativeFixtureCleanup(t, ctx, &destroyOut); err != nil {
		t.Fatalf("HA control-plane cleanup: %v\n%s", err, destroyOut.String())
	}
	cleanupComplete = true
}

func mustRuntimeEnvForHATest(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			t.Fatalf("invalid runtime env line %q", line)
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return values
}

func mustOpenBaoLeaderService(t *testing.T, ctx context.Context, runtime bhruntime.RuntimeProvider, files bhruntime.Files) string {
	t.Helper()
	for ordinal := 1; ordinal <= 3; ordinal++ {
		service := fmt.Sprintf("openbao-member-%d", ordinal)
		out, err := runtime.ExecProject(ctx, files.Project, files.Compose, files.Env, service,
			"sh", "-ec",
			"BAO_ADDR=https://127.0.0.1:8200 BAO_CACERT=/run/baseharbor/openbao/ca.pem bao read -field=is_self sys/leader",
		)
		if err == nil && strings.EqualFold(strings.TrimSpace(out), "true") {
			return service
		}
	}
	t.Fatal("no active OpenBao leader found")
	return ""
}

func mustPostgresPrimaryService(t *testing.T, ctx context.Context, runtime bhruntime.RuntimeProvider, files bhruntime.Files) string {
	t.Helper()
	const probe = "import urllib.request,sys;\ntry:\n r=urllib.request.urlopen('http://127.0.0.1:8008/primary', timeout=2); sys.exit(0 if r.status == 200 else 1)\nexcept Exception:\n sys.exit(1)"
	for ordinal := 1; ordinal <= 3; ordinal++ {
		service := fmt.Sprintf("postgres-member-%d", ordinal)
		if _, err := runtime.ExecProject(ctx, files.Project, files.Compose, files.Env, service, "python3", "-c", probe); err == nil {
			return service
		}
	}
	t.Fatal("no Patroni PostgreSQL primary found")
	return ""
}

func waitForOpenBaoHAAfterFailure(t *testing.T, ctx context.Context, runtime bhruntime.RuntimeProvider, files bhruntime.Files, phase string) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		state, err := platformopenbao.Inspect(ctx, runtime, files)
		if err == nil && state.Initialized && !state.Sealed {
			if err = platformopenbao.CheckManager(ctx, runtime, files); err == nil {
				if err = verifyOpenBaoManagementUI(ctx, files); err == nil {
					return
				}
			}
		}
		last = err
		time.Sleep(time.Second)
	}
	t.Fatalf("%s did not preserve OpenBao API/manager continuity: %v", phase, last)
}

func waitForPostgresHAAfterFailure(t *testing.T, ctx context.Context, runtime bhruntime.RuntimeProvider, files bhruntime.Files) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		_, last = runtime.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-admin",
			"sh", "-ec",
			"pg_isready -h postgres -p 5432 -U \"$BASEHARBOR_POSTGRES_USER\" -d \"$BASEHARBOR_POSTGRES_DB\"",
		)
		if last == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("stable PostgreSQL endpoint did not recover after primary failure: %v\n%s", last, runtime.DiagnosticsProject(ctx, files.Project, files.Compose, files.Env))
}

// TestDeferredFixtureCleanupRetainsTestOperatorOnCanceledContext guards the
// failure-path regression for card 0429-055: the deferred native fixture
// cleanup must keep the verified test operator the fixture established, even
// when the original test context has already been canceled. The product
// authorization path is fail-closed, so a cleanup context that drops the
// principal (for example by falling back to context.Background) can never
// authenticate teardown and leaves the fixture's owned runtime resources
// behind for the next test. This unit exercises only the derived-cleanup
// context shape on a canceled original context, without any destructive
// production fixture operation.
func TestDeferredFixtureCleanupRetainsTestOperatorOnCanceledContext(t *testing.T) {
	ctx := testOperatorContext(context.Background())
	principal, ok := operatorauth.PrincipalFromContext(ctx)
	if !ok {
		t.Fatalf("fixture did not establish a verified test operator: principal absent")
	}
	if !operatorauth.PrincipalsHaveVerifiedIdentity(principal) {
		t.Fatalf("fixture verified operator principal has no verified identity")
	}

	// Simulate the failing test: the original context is canceled before the
	// deferred cleanup runs.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()

	// The cleanup path derives a fresh, finite context from the canceled
	// original. It must not already be canceled and must carry a deadline.
	closeCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(cancelCtx), 2*time.Minute)
	defer cancelCleanup()

	select {
	case <-closeCtx.Done():
		t.Fatalf("derived cleanup context was already terminated before teardown")
	default:
	}

	if _, ok := closeCtx.Deadline(); !ok {
		t.Fatalf("derived cleanup context has no finite deadline, unlike the existing fixture teardown budget")
	}

	// The verified operator must survive the cancel/expiry of the original
	// context so the protected teardown can authenticate.
	residual, ok := operatorauth.PrincipalFromContext(closeCtx)
	if !ok {
		t.Fatalf("derived cleanup context lost the verified test operator principal")
	}
	if residual.Subject != principal.Subject || residual.Issuer != principal.Issuer {
		t.Fatalf("derived cleanup context changed the verified operator principal: was %s/%s, now %s/%s", principal.Issuer, principal.Subject, residual.Issuer, residual.Subject)
	}
	if !operatorauth.PrincipalsHaveVerifiedIdentity(residual) {
		t.Fatalf("derived cleanup context stripped verified identity from the preserved operator")
	}
}
