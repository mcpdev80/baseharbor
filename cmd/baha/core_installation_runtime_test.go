package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/development/pythonadapter"
	"github.com/mcpdev80/baseharbor/internal/identity"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
	"github.com/mcpdev80/baseharbor/internal/testsupport/containersecurity"
)

func TestCoreOnlyBootstrapRuntimeAcceptance(t *testing.T) {
	if os.Getenv("BASEHARBOR_CORE_BOOTSTRAP_ACCEPTANCE") != "1" {
		t.Skip("set BASEHARBOR_CORE_BOOTSTRAP_ACCEPTANCE=1 on an isolated Docker/Podman runtime")
	}
	command := "docker"
	format := "{{json .SecurityOptions}}"
	if os.Getenv("BASEHARBOR_TEST_RUNTIME") == "podman" {
		command, format = "podman", "{{.Host.Security.Rootless}}"
	}
	probeCtx, probeCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer probeCancel()
	rootless, err := exec.CommandContext(probeCtx, command, "info", "--format", format).Output()
	if err != nil || (command == "docker" && !strings.Contains(string(rootless), "rootless")) || (command == "podman" && strings.TrimSpace(string(rootless)) != "true") {
		t.Fatal("Core bootstrap acceptance requires a verified rootless runtime host")
	}
	roles := []coreinstallation.MachineRole{coreinstallation.Development, coreinstallation.Deployment}
	if os.Getenv("BASEHARBOR_FINAL_BUG_ACCEPTANCE") == "1" {
		roles = roles[:1]
	}
	for _, role := range roles {
		if !t.Run(string(role), func(t *testing.T) { runCoreOnlyBootstrapRuntime(t, role) }) {
			return
		}
	}
}

func runCoreOnlyBootstrapRuntime(t *testing.T, role coreinstallation.MachineRole) {
	runCoreOnlyBootstrapRuntimeWithHA(t, role, false)
}

func runCoreOnlyBootstrapRuntimeWithHA(t *testing.T, role coreinstallation.MachineRole, ha bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	var stateRoot string
	if os.Getenv("BASEHARBOR_FINAL_BUG_ACCEPTANCE") == "1" {
		stateRoot = t.TempDir()
	}
	// Bootstrap must begin without an installation identity. The ordinary target
	// helper seeds a ready owner for managed-deployment tests, which makes a real
	// first Core install correctly reject replacing that existing identity.
	runtimeProvider := os.Getenv("BASEHARBOR_TEST_RUNTIME")
	if runtimeProvider == "" {
		runtimeProvider = "docker"
	}
	target := configureIsolatedEmptyRuntimeTargetWithStateRoot(t, isolatedTargetName(t), runtimeProvider, stateRoot)
	t.Chdir(t.TempDir()) // Deliberately no repository or application contract.
	runtime, err := detectRuntimeForTarget(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	containers, err := runtime.ListRuntimeContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, container := range containers {
		if container.Project == targetRuntimeProjectName(target) {
			t.Fatal("isolated Core acceptance host required; existing project refused")
		}
	}
	var out bytes.Buffer
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cleanupCancel()
		cleanupCtx, err := coreBootstrapFixtureCleanupContext(cleanupCtx, target)
		if err != nil {
			t.Errorf("Core fixture cleanup authority refused; owners retained: %v", err)
			return
		}
		// Core Identity runs in a sibling project, so selected Core destruction
		// alone leaves a live same-engine owner that blocks the next role fixture.
		if err := approvedNativeFixtureCleanup(t, cleanupCtx, io.Discard); err != nil {
			t.Errorf("Core fixture cleanup failed; owners retained: %v", err)
		}
	}()
	sampler := startCoreMemorySampler(ctx, runtime, target.RuntimeProvider, targetRuntimeProjectName(target), bhruntime.SharedProjectName(target.Name), bhruntime.SharedProjectName(target.Name+"-core"))
	defer sampler.stop()
	opts := runtimeUpOptions{HA: ha, Yes: true, ControlPlaneOnly: true, MachineRole: role, RecoveryFile: filepath.Join(t.TempDir(), "recovery.json")}
	var preservedRecovery string
	if role == coreinstallation.Development {
		preservedRecovery, err = defaultTargetRecoveryFile(target.Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(preservedRecovery), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(preservedRecovery, []byte("previous installation recovery material\n"), 0600); err != nil {
			t.Fatal(err)
		}
		opts.RecoveryFile = ""
	}
	firstStart, cancelFirstStart := context.WithTimeout(withLocalInvocation(operatorauth.WithEnforcement(t.Context()), "cli"), 12*time.Minute)
	defer cancelFirstStart()
	first, err := installCore(firstStart, strings.NewReader(""), &out, opts)
	if err != nil {
		logCoreBootstrapFailure(t, runtime, target.Name, target.RuntimeProvider)
		t.Fatalf("Core-only bootstrap failed: %v", err)
	}
	if !first.Ready || first.IdentityIssuer == "" || first.Spec.MachineRole != role {
		t.Fatalf("Core not ready: %+v", first)
	}
	if _, err := installCore(firstStart, strings.NewReader(""), io.Discard, opts); err == nil {
		t.Fatal("an established Core accepted bootstrap authority without an operator")
	}
	preEnrollment, err := inspectControlPlane(firstStart)
	if err != nil || !preEnrollment.Ready || preEnrollment.Installation != nil || len(preEnrollment.Running) != 0 {
		t.Fatalf("local pre-enrollment inspection must expose only Core readiness: %+v %v", preEnrollment, err)
	}
	// The remaining runtime checks use the standard managed-operation test
	// actor after proving the independent local bootstrap boundary above.
	ctx = testOperatorContext(withTargetOverride(ctx, target.Name))
	report, err := inspectControlPlane(ctx)
	if err != nil || !report.Ready || report.Installation == nil || report.Installation.ID != first.ID {
		t.Fatalf("independent inspection failed: %+v %v", report, err)
	}
	verifyIndependentManagementProviderUnion(t, ctx, target, first)
	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	services := []string{"postgres", "openbao", "openbao-member-1"}
	for _, service := range services {
		if err := containersecurity.VerifyComposeService(ctx, files.Project, service, containersecurity.Requirements{ReadOnlyRootfs: true, DropAllCaps: true, NoNewPrivs: true}); err != nil {
			inventory, inventoryErr := runtime.ListRuntimeContainers(ctx)
			for _, container := range inventory {
				t.Logf("Runtime resource: project=%s service=%s running=%t", container.Project, container.Service, container.Running)
			}
			if inventoryErr != nil {
				t.Logf("Runtime inventory unavailable: %v", inventoryErr)
			}
			t.Fatal(err)
		}
	}
	if ha {
		// Native Spilo bootstraps as container root with a writable filesystem.
		// Its database process must still run as the unprivileged postgres user
		// inside the verified rootless host namespace. Do not impose the distinct
		// Single PostgreSQL image's container filesystem contract on Spilo.
		const processUID = `ps -eo comm=,uid= | awk '$1 == "postgres" { found=1; if ($2 == 0) bad=1 } END { exit (!found || bad) }'`
		if _, err := runtime.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-member-1", "sh", "-ec", processUID); err != nil {
			t.Fatalf("HA PostgreSQL database process must be non-root: %v", err)
		}
	} else {
		// The official postgres image starts its entrypoint as root to initialize
		// fresh volumes, then drops to postgres before launching the server. Check
		// both the bounded entrypoint settings and the actual server process.
		allowedEntrypointCaps := []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
		if os.Getenv("BASEHARBOR_TEST_RUNTIME") == "podman" {
			// Rootless Podman reports only DAC_READ_SEARCH in HostConfig.CapAdd
			// for this service, while its container-level effective-capability
			// list includes the bounded root-entrypoint grants below. The later
			// process check still requires postgres to have zero effective caps.
			allowedEntrypointCaps = []string{"DAC_READ_SEARCH"}
		}
		requirements := containersecurity.Requirements{
			ReadOnlyRootfs:      true,
			DropAllCaps:         true,
			NoNewPrivs:          true,
			AllowRootEntrypoint: true,
			AllowedCapAdd:       allowedEntrypointCaps,
		}
		if os.Getenv("BASEHARBOR_TEST_RUNTIME") == "podman" {
			requirements.AllowedEffectiveCaps = []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
		}
		if err := containersecurity.VerifyComposeService(ctx, files.Project, "postgres-member-1", requirements); err != nil {
			t.Fatalf("single PostgreSQL entrypoint security settings invalid: %v", err)
		}
		const processSecurity = `seen=0
for status in /proc/[0-9]*/status; do
  [ -r "$status" ] || continue
  name=$(awk '$1 == "Name:" { print $2; exit }' "$status" 2>/dev/null) || continue
  case "$name" in postgres*) ;; *) continue ;; esac
  uid=$(awk '$1 == "Uid:" { print $2; exit }' "$status" 2>/dev/null) || continue
  caps=$(awk '$1 == "CapEff:" { print $2; exit }' "$status" 2>/dev/null) || continue
  [ -n "$uid" ] && [ -n "$caps" ] || continue
  seen=1
  [ "$uid" != "0" ] || exit 1
  case "$caps" in *[!0]*) exit 1 ;; esac
done
		[ "$seen" = "1" ]`
		if _, err := runtime.ExecProject(ctx, files.Project, files.Compose, files.Env, "postgres-member-1", "sh", "-ec", processSecurity); err != nil {
			t.Fatalf("single PostgreSQL server processes must run non-root without effective capabilities: %v", err)
		}
	}
	second, err := installCore(ctx, strings.NewReader(""), &out, opts)
	if err != nil || !second.Ready || second.ID != first.ID {
		t.Fatalf("retry changed installation: %+v %v", second, err)
	}
	if err := requireApplicationCore(machineNoninteractiveContext(ctx), strings.NewReader(""), &out); err != nil {
		t.Fatalf("existing Core not reused: %v", err)
	}
	if _, err := os.Stat("baseharbor.yaml"); !os.IsNotExist(err) {
		t.Fatal("Core bootstrap created an Application")
	}
	dataDir, err := targetDataRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	// Secret-bearing provider environment files must not leak into human output.
	for _, env := range []string{files.Env, filepath.Join(dataDir, "providers", "keycloak", "shared", "core", "runtime.env")} {
		data, err := os.ReadFile(env)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok && len(value) >= 12 && (strings.Contains(key, "PASSWORD") || strings.Contains(key, "SECRET")) && strings.Contains(out.String(), value) {
				t.Fatal("bootstrap output contains a protected credential")
			}
		}
	}
	public, err := json.Marshal(map[string]any{"installation": first.ID, "role": role, "runtime": target.RuntimeProvider, "capabilities": first.Capabilities, "placement": first.Placement, "ready": true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Core-only verified result: %s", public)
	memory, err := sampler.evidence(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Core resource evidence: %s", memory)
	if preservedRecovery != "" {
		data, err := os.ReadFile(preservedRecovery)
		if err != nil || string(data) != "previous installation recovery material\n" {
			t.Fatal("fresh bootstrap changed previous recovery material")
		}
		current, source, err := resolveTargetRecoveryFile(ctx, "")
		if err != nil || current == preservedRecovery || source != "persisted target" {
			t.Fatalf("fresh recovery reference not persisted: %s %s %v", current, source, err)
		}
	}
	if os.Getenv("BASEHARBOR_CORE_IDENTITY_SQL_CA_ACCEPTANCE") == "1" {
		verifyInstalledCoreIdentitySQLCARotation(t, ctx, target, first, opts.RecoveryFile)
	}
	if role == coreinstallation.Development && os.Getenv("BASEHARBOR_DUAL_DOCKER_ACCEPTANCE") == "1" {
		verifyDualDockerCLIAndMCP(t, ctx, target)
	}
	if role == coreinstallation.Development && os.Getenv("BASEHARBOR_FINAL_BUG_ACCEPTANCE") == "1" {
		runFinalBugRuntimeRegression(t, ctx, target, opts)
	}
	if role == coreinstallation.Development && os.Getenv("BASEHARBOR_BUG_HUNT_LIFECYCLE_ACCEPTANCE") == "1" {
		runManagedProviderOnlyReadinessRegression(t, ctx)
		runManagedReadinessAndBackupRegression(t, ctx)
		runGeneratedSecretDeliveryRegression(t, ctx)
	}
}

// Core bootstrap teardown is a local test-fixture operation. Bind its cleanup
// identity to this test's only configured local Runtime Target; deployment-role
// Core owns a prod-scoped management consumer, so fixture teardown needs an
// explicit test operator membership. The destroy planner, exact-plan consent,
// and production authentication requirements remain unchanged.
func coreBootstrapFixtureCleanupContext(ctx context.Context, target deployment.ResolvedTarget) (context.Context, error) {
	if target.Name == "" || target.Scope != "local" || target.AccessProvider != "local" ||
		(target.RuntimeProvider != "docker" && target.RuntimeProvider != "podman") {
		return ctx, errors.New("Core fixture cleanup requires its local Docker or Podman Target")
	}
	if _, authenticated := operatorauth.PrincipalFromContext(ctx); authenticated {
		return ctx, errors.New("Core fixture cleanup must not reuse an unrelated operator principal")
	}
	cfg, err := deployment.LoadConfig()
	if err != nil {
		return ctx, err
	}
	if len(cfg.Targets) != 1 {
		return ctx, errors.New("Core fixture cleanup requires an isolated single-Target configuration")
	}
	resolved, err := cfg.ResolveTarget(target.Name, "")
	if err != nil || resolved.Name != target.Name || resolved.RuntimeProvider != target.RuntimeProvider ||
		resolved.AccessProvider != "local" || resolved.Scope != "local" || resolved.AccessReference != target.AccessReference {
		return ctx, errors.New("Core fixture cleanup Target no longer matches the verified local Runtime binding")
	}
	cleanup := machineNoninteractiveContext(withTargetOverride(ctx, target.Name))
	// Installation cleanup can include a production-scoped management consumer.
	// Give this test-only fixture teardown a bounded synthetic editor identity;
	// production auth and local-runtime authorization paths remain unchanged.
	principal := &identity.Principal{
		Issuer: "https://fixture.invalid", Subject: "core-bootstrap-cleanup",
		IssuerVerified: true, Groups: []string{"editor"},
	}
	cleanup = operatorauth.WithVerifiedPrincipal(cleanup, principal)
	cleanup = operatorauth.WithMembershipProvider(cleanup, &firstRunMembershipProvider{
		memberships: []tenancy.Membership{{TenantID: "core-bootstrap-fixture", Role: "editor"}},
	})
	return cleanup, nil
}

func TestCoreBootstrapFixtureCleanupContextIsBoundToItsLocalTarget(t *testing.T) {
	target := configureTestTargetEmpty(t)
	ctx, err := coreBootstrapFixtureCleanupContext(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if principal, authenticated := operatorauth.PrincipalFromContext(ctx); !authenticated || principal.Subject != "core-bootstrap-cleanup" || !principal.IssuerVerified {
		t.Fatal("fixture cleanup did not use its bounded test operator identity")
	}
	resolved, err := effectiveTarget(ctx)
	if err != nil || resolved.Name != target.Name || resolved.RuntimeProvider != target.RuntimeProvider || resolved.AccessProvider != "local" {
		t.Fatalf("fixture cleanup selected an unexpected Target: %+v %v", resolved, err)
	}
	// Assert through the production boundary the cleanup path really takes.
	// The fixture stamp here (WithVerifiedPrincipal -> WithMembershipProvider)
	// turned the green on at the previous err==nil check, but a verified
	// principal in a managed environment resolves claim membership before the
	// fail-closed branch at internal/operatorauth/authorization.go:285 is ever
	// reachable, so the green demonstrated the stamp, not production authority.
	// Run the same boundary the production cleanup path runs
	// (operator_auth_boundary.go:55) and name the authority mode that admitted
	// the operation; an unproven mode (e.g. an unstamped synthetic principal)
	// is rejected.
	if err := ensureOperatorAuthForBoundary(ctx, target.Name, "prod"); err != nil {
		t.Fatalf("fixture cleanup operator could not pass the operator-auth boundary for the managed teardown scope: %v", err)
	}
	if err := authorizeMCPOperation(ctx, "installation.destroy", target.Name, "prod", "", ""); err != nil {
		t.Fatalf("fixture cleanup operator could not authorize the managed teardown scope: %v", err)
	}
	if decision, ok := operatorauth.AuthorizationDecisionFromContext(ctx); ok {
		t.Logf("fixture cleanup admitted installation.destroy by operatorauth mode=%s subject=%s issuer=%s methods=%v",
			decision.Actor.Mode, decision.Actor.Subject, decision.Actor.Issuer, decision.Actor.Methods)
		if !decision.Allowed || decision.Operation != "installation.destroy" {
			t.Fatalf("fixture cleanup admitted an unexpected authorization decision: allowed=%t operation=%q", decision.Allowed, decision.Operation)
		}
		if decision.Actor.Mode != "authenticated" && decision.Actor.Mode != "local-runtime" {
			t.Fatalf("fixture cleanup admitted the managed teardown by an unproven operatorauth mode %q", decision.Actor.Mode)
		}
	} else {
		t.Fatal("fixture cleanup recorded no operatorauth authorization decision for installation.destroy")
	}
	remote := target
	remote.AccessProvider = "ssh"
	if _, err := coreBootstrapFixtureCleanupContext(context.Background(), remote); err == nil {
		t.Fatal("fixture cleanup accepted a remote Target")
	}
	withPrincipal := operatorauth.WithVerifiedPrincipal(context.Background(), &identity.Principal{Issuer: "https://issuer.example", Subject: "unrelated", IssuerVerified: true})
	if _, err := coreBootstrapFixtureCleanupContext(withPrincipal, target); err == nil {
		t.Fatal("fixture cleanup reused an unrelated verified principal")
	}
}

// Core bootstrap teardown proves its managed `installation.destroy` scope
// through the production destruction-planner authority seam (the same seam the
// real destroy path takes): the `installationApplicationScope` proof minted by
// `withInstallationApplicationScopes` (`cmd/baha/installation_application_scopes.go:20-45`)
// is what sets `operation = "installation.destroy"` in
// `buildApplicationDestructionPlan` (`cmd/baha/application_destroy_authorization.go:32-37`),
// NOT the operator-auth boundary. This proves reachability in both directions
// without touching the synthetic teardown stamp above: a confirmed destructive
// scope admits, and the same scope without consent fails closed with
// `impact-confirmation-required` before any runtime access.
func TestCoreBootstrapFixtureDestroyRunsThroughInstallationApplicationScope(t *testing.T) {
	r := retainedNativeBackendFixture(t)
	operatorCtx := machineNoninteractiveContext(testOperatorContext(t.Context()))
	plan, err := buildRuntimeDestroyImpact(operatorCtx, []targetDestroyInventory{{Target: r.Target}}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Applications) != 1 || plan.Applications[0].Scope.Owner.Owner != "application-deployment" ||
		!plan.Applications[0].Scope.Destructive {
		t.Fatal("aggregate destruction plan did not carry a destructive application-deployment child scope")
	}
	confirmed := &application.ProviderChangeConsent{PlanID: plan.Scope.PlanID, First: true, Second: true, DeleteData: true}
	ctx, err := withInstallationApplicationScopes(withProviderChangeConsent(operatorCtx, confirmed), plan)
	if err != nil {
		t.Fatalf("confirmed destructive installation.destroy scope refused: %v", err)
	}
	if _, err := authorizeApplicationDestruction(ctx, r, true, io.Discard); err != nil {
		t.Fatalf("confirmed installation.destroy child refused: %v", err)
	}
	t.Log("confirmed installation.destroy scope admitted through the destruction-planner seam")

	// A fresh fixture for the negative so the positive path's shared test state
	// (same XDG_CONFIG_HOME) cannot change which branch the missing-consent
	// call takes.
	negative := retainedNativeBackendFixture(t)
	negativePlan, negBuildErr := buildRuntimeDestroyImpact(operatorCtx, []targetDestroyInventory{{Target: negative.Target}}, nil, true)
	if negBuildErr != nil {
		t.Fatal(negBuildErr)
	}
	negCtx, negErr := withInstallationApplicationScopes(withProviderChangeConsent(operatorCtx, nil), negativePlan)
	if negErr == nil {
		t.Fatal("installation.destroy scope admitted without consent")
	}
	_ = negCtx
	var failure *machine.Error
	if !errors.As(negErr, &failure) || failure.CauseCode != "impact-confirmation-required" {
		t.Fatalf("missing consent did not fail closed with impact-confirmation-required: %v", negErr)
	}
	t.Log("missing consent rejected with impact-confirmation-required")
}

// Observe only this fixture's resources before deferred cleanup removes them.
// Emit lifecycle state and known error categories, never raw provider logs or
// credential-bearing environments.
func logCoreBootstrapFailure(t *testing.T, runtime bhruntime.RuntimeProvider, target, engine string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	containers, err := runtime.ListRuntimeContainers(ctx)
	if err != nil {
		t.Log("Core failure inventory unavailable")
		return
	}
	backend := bhruntime.NewCLIBackend(engine)
	projects := map[string]bool{bhruntime.SharedProjectName(target): true, bhruntime.SharedProjectName(target + "-core"): true}
	for _, container := range containers {
		if !projects[container.Project] {
			continue
		}
		t.Logf("Core failure resource: project=%s service=%s running=%t health=%s", container.Project, container.Service, container.Running, container.Health)
		if engine == "podman" {
			state, err := exec.CommandContext(ctx, "systemctl", "--user", "show", container.Project+"-"+container.Service+".service", "--property=ActiveState,SubState,Result,ExecMainStatus,ExecMainCode,ExecMainExitTimestampMonotonic", "--no-pager").Output()
			if err == nil {
				t.Logf("Core failure unit: service=%s %s", container.Service, strings.TrimSpace(string(state)))
			}
		}
		logs, err := backend.DirectOutput(ctx, "logs", "--tail", "60", container.ID)
		if err != nil {
			continue
		}
		for _, category := range []string{"permission denied", "Permission denied", "certificate verify failed", "could not translate host name", "password authentication failed", "Connection refused", "No such file or directory", "did not become ready", "OutOfMemoryError", "SQLState: 28P01", "SQLState: 08006"} {
			if strings.Contains(logs, category) {
				t.Logf("Core failure category: service=%s category=%s", container.Service, category)
			}
		}
	}
}

func runManagedProviderOnlyReadinessRegression(t *testing.T, ctx context.Context) {
	t.Helper()
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeShared))
	manifest := application.New("provider-only-readiness", "dev", true, false, false)
	if err := writeInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest, 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		// Exercise default provider-only retirement with no runtime directory,
		// then dispose of the isolated recovery owner before reusing its source.
		if err := destroySelectiveApplicationWithConsent(cleanup); err != nil {
			t.Errorf("provider-only retirement: %v", err)
			return
		}
		resetCoreBootstrapFixtureApplication(t, cleanup)
	}()
	var output runtimeAcceptanceOutput
	if err := runWithIOAsTestOperator(preparedCoreBootstrapFixtureConsent(t, ctx), []string{"app", "up"}, &output, &output); err != nil {
		t.Fatalf("provider-only apply: %v\n%s", err, output.String())
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "readiness regression")
	if err != nil {
		t.Fatal(err)
	}
	files := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
	runtime, err := detectRuntimeForApplication(ctx, resolved)
	if err != nil {
		t.Fatal(err)
	}
	containers, err := runtime.ListRuntimeContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, container := range containers {
		if container.Project == files.Project {
			t.Fatal("provider-only fixture unexpectedly has application-project containers")
		}
	}
	status, err := collectApplicationStatus(ctx, application.DefaultStore(), nil)
	if err != nil || !status.Ready {
		t.Fatalf("provider-only status: %+v %v", status, err)
	}
	output.Reset()
	if err := runWithIOAsTestOperator(ctx, []string{"app", "show", "--output", "json"}, &output, &output); err != nil {
		t.Fatal(err)
	}
	var overview applicationOverview
	if err := json.Unmarshal([]byte(output.String()), &overview); err != nil || !overview.Ready {
		t.Fatalf("provider-only app show disagrees with READY: %+v %v", overview, err)
	}
	verifyUnenrolledBootstrapApplicationDoctor(t, ctx, resolved)
	t.Log("Provider-only shared SQL: app show/status and Doctor runtime checks agree without any application-project container")
}

func verifyUnenrolledBootstrapApplicationDoctor(t *testing.T, ctx context.Context, resolved resolvedApplication) {
	t.Helper()
	// This Core bootstrap fixture uses the managed-operation test actor without
	// enrolling OIDC. Doctor must report that missing configuration independently
	// of successful provider, workload and other runtime checks.
	var output, stderr runtimeAcceptanceOutput
	err := runWithIOAsTestOperator(ctx, []string{"app", "doctor", "--output", "json"}, &output, &stderr)
	var result applicationDoctorResult
	if decodeErr := json.Unmarshal([]byte(output.String()), &result); decodeErr != nil {
		t.Fatalf("app doctor JSON: %v (command: %v)\n%s\n%s", decodeErr, err, output.String(), stderr.String())
	}
	if err == nil || result.Healthy || result.OperatorAuth.Status != "NOT_CONFIGURED" ||
		result.Target != resolved.Target.Name || result.ApplicationID != resolved.Manifest.ApplicationID {
		t.Fatalf("app doctor did not report the fixture's unenrolled operator: %v\n%s", err, output.String())
	}
	var failures []string
	for _, check := range result.Checks {
		if !check.OK {
			failures = append(failures, check.Name)
		}
	}
	if len(failures) != 1 || failures[0] != "operator authentication" {
		t.Fatalf("app doctor runtime checks failed: %v\n%s", failures, output.String())
	}
}

func runManagedReadinessAndBackupRegression(t *testing.T, ctx context.Context) {
	t.Helper()
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeShared))
	manifest := application.New("backup-broker-regression", "dev", true, false, false)
	manifest = application.WithWorkloadComponents(manifest, "api")
	manifest = application.WithRuntimePermission(manifest, "object-storage.s3/v1", []string{"api"}, "runtime.create", "runtime.get", "runtime.delete")
	if err := manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	if manifest.Services.Secrets || !application.RequiresRuntimeBroker(manifest) {
		t.Fatal("fixture must require a broker without application secrets")
	}
	if err := writeInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest, 0600); err != nil {
		t.Fatal(err)
	}
	compose := `services:
  api:
    image: docker.io/library/python:3.13-alpine
    command: ["python", "-m", "http.server", "8080"]
    healthcheck:
      test: ["CMD", "python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/')"]
      interval: 1s
      timeout: 3s
      retries: 30
`
	if err := os.WriteFile("compose.yaml", []byte(compose), 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		resetCoreBootstrapFixtureApplication(t, cleanup)
	}()
	var output runtimeAcceptanceOutput
	if err := runWithIOAsTestOperator(preparedCoreBootstrapFixtureConsent(t, ctx), []string{"app", "up"}, &output, &output); err != nil {
		runtime, runtimeErr := detectRuntimeForTarget(ctx, mustEffectiveTestTarget(t, ctx))
		if runtimeErr == nil {
			containers, _ := runtime.ListRuntimeContainers(ctx)
			backend := bhruntime.NewCLIBackend(os.Getenv("BASEHARBOR_TEST_RUNTIME"))
			for _, container := range containers {
				if !strings.HasPrefix(container.Service, "keycloak") {
					continue
				}
				logs, logErr := backend.DirectOutput(ctx, "logs", "--tail", "80", container.ID)
				if logErr != nil {
					continue
				}
				for _, category := range []string{"SQLState: 28P01", "SQLState: 08006", "password authentication failed", "SSLHandshakeException", "UnknownHostException", "Connection refused", "OutOfMemoryError", "failed to validate certificate", "permission denied"} {
					if strings.Contains(logs, category) {
						t.Logf("Identity diagnostic: service=%s category=%s", container.Service, category)
					}
				}
			}
		}
		var operational *machine.Error
		if errors.As(err, &operational) && operational.Cause != nil {
			resolved, resolveErr := resolveApplication(ctx, application.DefaultStore(), nil, "failure diagnostics")
			if resolveErr == nil {
				files, filesErr := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
				if filesErr == nil {
					environment, envErr := repositoryWorkloadEnvironment(ctx, resolved, files)
					if envErr == nil {
						t.Logf("Workload start diagnostic: %s", sanitizeWorkloadDiagnostic(operational.Cause.Error(), environment))
					}
				}
			}
		}
		t.Fatalf("managed fixture apply: %v\n%s", err, output.String())
	}
	check := func() {
		status, err := collectApplicationStatus(ctx, application.DefaultStore(), nil)
		if err != nil || !status.Ready {
			t.Fatalf("canonical readiness: %+v %v", status, err)
		}
		resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "bug hunt")
		if err != nil {
			t.Fatal(err)
		}
		overview, err := inspectApplicationOverview(ctx, resolved)
		if err != nil || !overview.Ready {
			t.Fatalf("overview disagrees with READY: %+v %v", overview, err)
		}
		verifyUnenrolledBootstrapApplicationDoctor(t, ctx, resolved)
	}
	check()
	password := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(password, []byte("native-regression-backup-password"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		archive := filepath.Join(t.TempDir(), name+".bhbackup")
		output.Reset()
		if err := runWithIOAsTestOperator(ctx, []string{"app", "data", "backup", "--password-file", password, "--output", archive}, &output, &output); err != nil {
			t.Fatalf("backup: %v\n%s", err, output.String())
		}
		info, err := os.Stat(archive)
		if err != nil || info.Size() == 0 {
			t.Fatal("backup archive missing")
		}
		check()
	}
	t.Log("Shared provider app show/status/doctor agree; two encrypted backups restore the runtime-permission broker without application secrets")
}

func mustEffectiveTestTarget(t *testing.T, ctx context.Context) deployment.ResolvedTarget {
	t.Helper()
	target, err := effectiveTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func runGeneratedSecretDeliveryRegression(t *testing.T, ctx context.Context) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "generated")
	registry, err := development.NewRegistry(pythonadapter.Adapter{})
	if err != nil {
		t.Fatal(err)
	}
	created, err := development.CreateApplication(root, development.NewApplicationRequest{Name: "generated-secret-regression", Adapter: pythonadapter.AdapterID, Capabilities: []capability.Kind{capability.SQL, capability.Secrets, capability.ExposureHTTP}, Secrets: []string{"API_TOKEN"}}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if !created.Validation.Satisfied {
		t.Fatalf("generated contract: %+v", created.Validation)
	}
	t.Chdir(root)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		resetCoreBootstrapFixtureApplication(t, cleanup)
	}()
	var output runtimeAcceptanceOutput
	err = runWithIOAsTestOperator(preparedCoreBootstrapFixtureConsent(t, ctx), []string{"platform", "local", "up", "--yes"}, &output, &output)
	var missing *machine.Error
	if !errors.As(err, &missing) || missing.Code != machine.ErrorRequiredSecretMissing {
		t.Fatalf("non-TTY first up must fail closed for missing secret: %v\n%s", err, output.String())
	}
	payload := []byte("native-generated-secret-value")
	secretPath := filepath.Join(t.TempDir(), "secret-input")
	if err := os.WriteFile(secretPath, payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := runWithIOAsTestOperator(ctx, []string{"app", "data", "secrets", "set", "API_TOKEN", "--file", secretPath}, &output, &output); err != nil {
		t.Fatalf("supply required managed secret: %v\n%s", err, output.String())
	}
	if err := runWithIOAsTestOperator(coreBootstrapFixtureConsent(t, ctx), []string{"platform", "local", "up", "--yes"}, &output, &output); err != nil {
		t.Fatalf("resume generated application: %v\n%s", err, output.String())
	}
	status, err := collectApplicationStatus(ctx, application.DefaultStore(), nil)
	if err != nil || !status.Ready {
		t.Fatalf("generated app not ready: %+v %v", status, err)
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "secret delivery regression")
	if err != nil {
		t.Fatal(err)
	}
	files, err := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	workload, found, err := application.MaterializeWorkload(root, resolved.Manifest, files)
	if err != nil || !found {
		t.Fatalf("generated workload missing: %v", err)
	}
	runtime, err := detectRuntimeForApplication(ctx, resolved, bhruntime.CapabilityServiceExec)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	program := "import hashlib,os; assert hashlib.sha256(os.environ['API_TOKEN'].encode()).hexdigest() == '" + hex.EncodeToString(sum[:]) + "'; print('managed delivery verified')"
	result, err := runtime.ExecProjectFiles(ctx, workload.Project, root, "app", []string{workload.Compose, workload.Override}, "python", "-c", program)
	if err != nil || strings.TrimSpace(result) != "managed delivery verified" {
		t.Fatalf("generated code did not receive normal managed-secret binding: %v", err)
	}
	if strings.Contains(output.String(), string(payload)) {
		t.Fatal("secret value appeared in CLI output")
	}
	t.Log("Generated native Python app receives its named managed secret after actionable non-TTY failure and resumes READY without source edits")
}

// stdout and stderr can write concurrently during runtime convergence. The
// acceptance recorder has the same concurrency guarantee as process streams.
type runtimeAcceptanceOutput struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *runtimeAcceptanceOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}
func (b *runtimeAcceptanceOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}
func (b *runtimeAcceptanceOutput) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buffer.Reset()
}

// Native fixtures review and acknowledge their actual current provider plan;
// ordinary --yes is never promoted to either independent acknowledgement.
func coreBootstrapFixtureConsent(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	resolved, err := resolveApplication(ctx, application.Store{}, nil, "apply")
	if err != nil {
		t.Fatal(err)
	}
	submission, _ := candidateSubmissionForResolvedApp(ctx, resolved)
	if submission.SourceRevision != "" {
		ctx = withCandidateConsentDigest(ctx, delivery.CandidateConsentDigest(submission))
	}
	plan, err := buildResolvedApplicationPlan(ctx, resolved)
	if err != nil {
		t.Fatal(err)
	}
	if impact := plan.ProviderPlan.Impact; impact != nil {
		return withProviderChangeConsent(ctx, &application.ProviderChangeConsent{PlanID: impact.PlanID, First: true, Second: true})
	}
	return ctx
}

func TestGeneratedBootstrapConsentRetainsCurrentIntent(t *testing.T) {
	configureTestTarget(t)
	root := filepath.Join(t.TempDir(), "generated")
	registry, err := development.NewRegistry(pythonadapter.Adapter{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = development.CreateApplication(root, development.NewApplicationRequest{Name: "generated-secret-regression", Adapter: pythonadapter.AdapterID, Capabilities: []capability.Kind{capability.SQL, capability.Secrets, capability.ExposureHTTP}, Secrets: []string{"API_TOKEN"}}, registry)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	verifyPreparedBootstrapFixtureConsent(t)
}

func TestProviderOnlyBootstrapConsentRetainsCurrentIntent(t *testing.T) {
	configureTestTarget(t)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeShared))
	t.Chdir(t.TempDir())
	manifest := application.New("provider-only-readiness", "dev", true, false, false)
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest)
	verifyPreparedBootstrapFixtureConsent(t)
}

func verifyPreparedBootstrapFixtureConsent(t *testing.T) {
	t.Helper()
	ctx := machineNoninteractiveContext(testOperatorContext(t.Context()))
	beforeInitialization := coreBootstrapFixtureConsent(t, ctx)
	consent := preparedCoreBootstrapFixtureConsent(t, ctx)
	resolved, err := resolveApplication(ctx, application.Store{}, nil, "apply")
	if err != nil {
		t.Fatal(err)
	}
	var conflict *machine.Error
	if err := authorizeApplicationProviderChanges(beforeInitialization, resolved, nil, &bytes.Buffer{}); !errors.As(err, &conflict) || conflict.Code != machine.ErrorConflict {
		t.Fatalf("deployment input initialization did not invalidate earlier consent: %v", err)
	}
	for attempt := 0; attempt < 4; attempt++ {
		resolved, err := resolveApplication(ctx, application.Store{}, nil, "apply")
		if err != nil {
			t.Fatal(err)
		}
		if err := revalidateApplicationProviderIntent(ctx, resolved); err != nil {
			t.Fatalf("unchanged prepared intent: %v", err)
		}
		if err := authorizeApplicationProviderChanges(consent, resolved, nil, &bytes.Buffer{}); err != nil {
			t.Fatalf("unchanged prepared consent: %v", err)
		}
	}
}

// Ordinary up resolves deployment inputs before entering application apply.
// A fixture must acknowledge the resulting owner/input state, not the proposal
// that existed before this normal preparation. It never retries stale consent.
func preparedCoreBootstrapFixtureConsent(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	if err := ensureRepositoryDeploymentInputsForUp(ctx, strings.NewReader(""), &bytes.Buffer{}, runtimeUpOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	return coreBootstrapFixtureConsent(t, ctx)
}

func resetCoreBootstrapFixtureApplication(t *testing.T, ctx context.Context) {
	t.Helper()
	current, err := resolveApplication(ctx, application.Store{}, nil, "destroy")
	if err != nil {
		t.Errorf("fixture reset owner: %v", err)
		return
	}
	plan, err := buildApplicationDestructionPlan(ctx, current, true)
	if err != nil {
		t.Errorf("fixture reset plan: %v", err)
		return
	}
	ack := &application.ProviderChangeConsent{PlanID: plan.Scope.PlanID, First: true, Second: true, DeleteData: true}
	var out runtimeAcceptanceOutput
	if err := runWithIOAsTestOperator(withProviderChangeConsent(ctx, ack), []string{"app", "setup", "destroy", "--yes"}, &out, &out); err != nil {
		t.Errorf("fixture reset failed; owner/source retained: %v\n%s", err, out.String())
	}
}
