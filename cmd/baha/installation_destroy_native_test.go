package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestInstallationDestroyCurrentChildrenInterruptedVolumeAndRetry(t *testing.T) {
	if os.Getenv("BASEHARBOR_INSTALLATION_DESTROY_ACCEPTANCE") != "1" {
		t.Skip("requires isolated native installation destruction")
	}
	ctx, cancel := context.WithTimeout(machineNoninteractiveContext(t.Context()), 12*time.Minute)
	defer cancel()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	// Clear PG/Valkey placement overrides to ensure shared-mode is used.
	// This test requires Core, Dev-Authority, Typed-Consent, and Keycloak
	// to all be preserved in shared mode.
	t.Setenv("BASEHARBOR_PROVIDER_POSTGRESQL_SCOPE", "")
	t.Setenv("BASEHARBOR_PROVIDER_POSTGRESQL_SHARING_BOUNDARY", "")
	t.Setenv("BASEHARBOR_PROVIDER_POSTGRESQL_EXTERNAL_REFERENCE", "")
	t.Setenv("BASEHARBOR_PROVIDER_VALKEY_SCOPE", "")
	t.Setenv("BASEHARBOR_PROVIDER_VALKEY_SHARING_BOUNDARY", "")
	t.Setenv("BASEHARBOR_PROVIDER_VALKEY_EXTERNAL_REFERENCE", "")
	kind := os.Getenv("BASEHARBOR_TEST_RUNTIME")
	if kind != "docker" && kind != "podman" {
		t.Fatal("explicit native runtime required")
	}
	t.Cleanup(func() { cleanupInstallationDestroyNativeFixture(t, kind) })
	var out bytes.Buffer
	operator := operatorauth.TestPrincipal("https://issuer.example", "installation-destroy-operator")
	ctx = operatorauth.WithVerifiedTestOperatorPrincipalIfAbsent(ctx, operator)
	// Register this fresh local target as an authenticated operator. The local
	// runtime authority used by later workload operations does not authorize
	// target.create, which remains an operator-only management operation.
	if err := runWithIOAndOperator(ctx, []string{"target", "new", "installation-retry-native", "--runtime-provider", kind, "--access", "local", "--access-provider", "local", "--reference", "local", "--default"}, &out, &out, operator); err != nil {
		t.Fatal(err)
	}
	// A native installation destroy acceptance must first create the real
	// installation owner. A target registration and app init alone no longer
	// establish this authority; relying on them caused the gate to fail before
	// reaching the full destroy/retry scenario.
	core, err := installCore(ctx, strings.NewReader(""), &out, runtimeUpOptions{
		Yes: true, ControlPlaneOnly: true, MachineRole: coreinstallation.Development,
		RecoveryFile: filepath.Join(t.TempDir(), "recovery.json"),
	})
	if err != nil || !core.Ready {
		t.Fatalf("real Core bootstrap before installation destroy: ready=%t err=%v\n%s", core.Ready, err, out.String())
	}
	// This native fixture explicitly opts in to managed developer credentials.
	// A Core installation alone does not authorize silent local-credential
	// bootstrap when its managed OpenBao authority has no credential record.
	if _, _, err := configureDevelopmentCredentials(ctx, true, "", ""); err != nil {
		t.Fatalf("initialize consented developer credential authority: %v", err)
	}
	t.Chdir(t.TempDir())
	for name, data := range map[string]string{"compose.yaml": corelessHTTPWorkload, "baseharbor.yaml": "version: 1\napp:\n  name: installation-retry\n  environment: dev\nservices:\n  sql: true\n  identity: true\n"} {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := runWithIOAndOperator(ctx, []string{"app", "setup", "init", "--quick", "--json"}, &out, &out, operator); err != nil {
		t.Fatal(err)
	}
	// The canonical entrypoint settles repository inputs before it reports
	// the current provider plan. Prove it emits an exact source challenge
	// before performing the separately consented apply.
	var candidateDigest string
	err = runBackupFixtureWithConsent(ctx, "apply", func(applyCtx context.Context) error {
		if digest := candidateConsentOverride(applyCtx); digest != "" {
			candidateDigest = digest
			return nil
		}
		out.Reset()
		return runWithIOAndOperator(applyCtx, []string{"app", "up", "--skip-memory-preflight"}, &out, &out, operator)
	})
	if err != nil || candidateDigest == "" {
		t.Fatalf("expected pre-mutation candidate-consent challenge: %v\n%s", err, out.String())
	}
	err = runBackupFixtureWithConsent(ctx, "apply", func(applyCtx context.Context) error {
		args := []string{"app", "up", "--skip-memory-preflight"}
		if digest := candidateConsentOverride(applyCtx); digest != "" {
			args = append(args, "--confirm-candidate", digest)
		}
		out.Reset()
		return runWithIOAndOperator(applyCtx, args, &out, &out, operator)
	})
	if err != nil {
		t.Fatalf("consented native fixture apply: %v\n%s", err, out.String())
	}
	r, err := resolveApplication(ctx, application.Store{}, nil, "status")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := detectRuntimeForTarget(ctx, r.Target)
	if err != nil {
		t.Fatal(err)
	}
	// The real full-installation acceptance must prove the Keycloak side
	// of the Core as well as SQL, otherwise stale Identity containers may
	// survive an apparently successful destroy.
	identityFiles, identityExpected, err := identityprovider.ExistingKeycloakRuntimeInventoryAt(
		r.Manifest,
		capability.ProviderPlacement{Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor},
		r.TargetStateRoot, r.Target.Name,
	)
	if err != nil {
		t.Fatalf("managed Keycloak realization absent before destroy: %v", err)
	}
	identityBefore, err := provider.InspectProjectResources(ctx, identityFiles.Project, identityExpected)
	if err != nil {
		t.Fatal(err)
	}
	keycloakRunning := false
	for _, resource := range identityBefore {
		if resource.Kind == "container" {
			keycloakRunning = true
		}
	}
	if !keycloakRunning {
		t.Fatal("native destroy acceptance did not start an actual managed Keycloak container")
	}
	shared, err := application.ExistingSharedBackendInventoryAt(r.TargetStateRoot, r.Target.Name, "core")
	if err != nil {
		t.Fatal(err)
	}
	// Verify Core, Dev-Authority, Typed-Consent, and Keycloak are in shared mode.
	// This test requires that all Core-owned services use shared placement.
	if shared.CoreSQL == nil {
		t.Fatal("Core installation did not establish shared-mode PostgreSQL owner")
	}
	// A real Core installation owns PostgreSQL directly. The application's
	// shared inventory then references CoreSQL without duplicating its service.
	// Probe the canonical Core owner rather than assuming a standalone SQL
	// container is present in the application's shared Compose project.
	if shared.CoreSQL != nil {
		coreSQL, inventoryErr := bhruntime.ExistingControlPlaneRuntimeInventory(filepath.Dir(shared.CoreSQL.Compose), shared.CoreSQL.Project)
		if inventoryErr != nil || len(coreSQL.SQLServices) == 0 {
			t.Fatalf("canonical Core-owned SQL service unavailable: %v", inventoryErr)
		}
		shared.Files.Project = coreSQL.Files.Project
		shared.Files.Compose = coreSQL.Files.Compose
		shared.Files.Env = coreSQL.Files.Env
		// Use the canonical Core SQL client service, not the database daemon
		// (which does not provide the application-authenticated test client).
		client := ""
		for _, service := range coreSQL.SQLServices {
			if service == "postgres-admin" {
				client = service
				break
			}
		}
		if client == "" {
			t.Fatal("canonical Core SQL client service is unavailable")
		}
		shared.Services[capability.ProviderPostgreSQL] = []string{client}
		shared.Resources = coreSQL.Resources
	}
	var credentials [32]byte
	qualifySelectedBackendData(t, ctx, provider, r, shared, "sql", 0, &credentials)
	plan := func() runtimeDestroyImpact {
		t.Helper()
		targets, discovery := discoverFullDestroyTargets()
		if countFullDestroyBlockers(discovery) > 0 {
			t.Fatal(discovery)
		}
		inventories, err := collectFullDestroyInventory(ctx, targets)
		if err != nil {
			t.Fatal(err)
		}
		preserved := []fullDestroyResult{}
		for _, target := range targets {
			item, recoveryErr := preservedTargetRecovery(ctx, target)
			if recoveryErr != nil {
				t.Fatal(recoveryErr)
			}
			if item.Status != "" {
				preserved = append(preserved, item)
			}
		}
		p, err := buildRuntimeDestroyImpact(ctx, inventories, preserved, true)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := plan()
	if len(p.Applications) != 1 {
		t.Fatal("actual application reset absent from aggregate plan")
	}
	for _, ack := range []*application.ProviderChangeConsent{nil, {PlanID: p.Scope.PlanID, First: true, DeleteData: true}, {PlanID: p.Scope.PlanID, First: true, Second: true}} {
		if err := destroyInstallation(withProviderChangeConsent(ctx, ack), true, io.Discard, io.Discard); err == nil {
			t.Fatal("installation consent bypass")
		}
		qualifySelectedBackendData(t, ctx, provider, r, shared, "sql", 2, &credentials)
	}
	actual, err := provider.InspectProjectResources(ctx, shared.Files.Project, shared.Resources)
	if err != nil {
		t.Fatal(err)
	}
	volume := ""
	for _, resource := range actual {
		if resource.Kind == "volume" {
			volume = resource.Name
			break
		}
	}
	if volume == "" {
		t.Fatal("actual owned SQL volume absent")
	}
	foreign := "baha-foreign-installation-holder-" + filepath.Base(t.TempDir())
	native := func(args ...string) (string, error) {
		command := exec.CommandContext(ctx, kind, args...)
		if kind == "podman" {
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") && !strings.HasPrefix(entry, "XDG_DATA_HOME=") {
					command.Env = append(command.Env, entry)
				}
			}
		}
		data, err := command.CombinedOutput()
		return string(data), err
	}
	if _, err := native("run", "-d", "--name", foreign, "--label", "com.docker.compose.project="+foreign, "--user", "65000:65000", "--read-only", "--cap-drop", "ALL", "--network", "none", "--volume", volume+":/held:ro", "docker.io/library/alpine:3.24", "sh", "-ec", "exec sleep 600"); err != nil {
		t.Fatal("isolated foreign holder creation failed")
	}
	defer func() { _, _ = native("container", "rm", "--force", foreign) }()
	p = plan()
	ack := &application.ProviderChangeConsent{PlanID: p.Scope.PlanID, First: true, Second: true, DeleteData: true}
	if err := destroyInstallation(withProviderChangeConsent(ctx, ack), true, io.Discard, io.Discard); err == nil {
		t.Fatal("in-use owned volume deletion falsely succeeded")
	}
	if _, err := os.Stat(r.TargetStateRoot); err != nil {
		t.Fatal("partial installation destroy removed its retry owner")
	}
	if _, err := os.Stat(shared.Files.Env); err != nil {
		t.Fatal("failed native deletion lost protected shared owner")
	}
	if _, err := native("container", "inspect", foreign); err != nil {
		t.Fatal("aggregate deletion removed foreign holder")
	}
	t.Log("explicit full-installation reset reached native in-use volume failure; exact protected Target/shared owner and foreign holder retained; no data continuity claimed after separately consented destructive steps")
	if _, err := native("container", "rm", "--force", foreign); err != nil {
		t.Fatal("remove only isolated foreign fixture holder")
	}
	p = plan()
	ack = &application.ProviderChangeConsent{PlanID: p.Scope.PlanID, First: true, Second: true, DeleteData: true}
	if err := destroyInstallation(withProviderChangeConsent(ctx, ack), true, io.Discard, io.Discard); err != nil {
		t.Fatal("freshly acknowledged installation retry failed", err)
	}
	if _, err := native("volume", "inspect", volume); err == nil {
		t.Fatal("selected owned data volume survived successful deletion")
	}
	identityAfter, err := provider.ListOwnedProjectResources(ctx, identityFiles.Project)
	if err != nil {
		t.Fatal(err)
	}
	if len(identityAfter) != 0 {
		t.Fatalf("full installation destroy left owned Keycloak resources: %+v", identityAfter)
	}
	config, err := deployment.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatal("successful installation destroy retained configuration")
	}
	if _, err := os.Stat(r.TargetStateRoot); !os.IsNotExist(err) {
		t.Fatal("successful installation destroy retained selected owner")
	}
	t.Log("actual full-installation child reset, partial native deletion, preserved foreign authority and fresh current-plan retry completed; selected native data/configuration/owners absent")
}

// installationDestroyCommandRunner executes one engine CLI invocation for the
// installation-destroy fixture cleanup and returns its combined output. It is
// the command seam: the production path runs the real engine binary, while the
// unit regression injects a deterministic fake engine.
type installationDestroyCommandRunner func(ctx context.Context, runtime string, args ...string) (string, error)

// installationDestroyRuntimeCommand is the production command seam. For podman
// it strips inherited XDG_CONFIG_HOME/XDG_DATA_HOME overrides so the cleanup
// always addresses the isolated rootless engine storage instead of a foreign
// XDG root.
func installationDestroyRuntimeCommand(ctx context.Context, runtime string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, runtime, args...)
	if runtime == "podman" {
		env := make([]string, 0, len(os.Environ()))
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") && !strings.HasPrefix(entry, "XDG_DATA_HOME=") {
				env = append(env, entry)
			}
		}
		command.Env = env
	}
	output, err := command.CombinedOutput()
	return string(output), err
}

func cleanupInstallationDestroyNativeFixture(t *testing.T, runtime string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(machineNoninteractiveContext(context.Background()), 5*time.Minute)
	defer cancel()
	for _, violation := range cleanupInstallationDestroyNativeFixtureResources(ctx, runtime, installationDestroyRuntimeCommand) {
		t.Error(violation)
	}
}

// cleanupInstallationDestroyNativeFixtureResources performs the real
// ownership-scoped cleanup ordering: verified owned containers are stopped and
// removed first, then each network is removed only when no foreign endpoint
// remains, and finally volumes are removed. Any ownership violation is reported
// as a fail-closed violation and the unverified resource is preserved.
func cleanupInstallationDestroyNativeFixtureResources(ctx context.Context, runtime string, runner installationDestroyCommandRunner) []string {
	var violations []string
	// Capture all owned projects including app and dev-gateway projects.
	projects := []string{
		"bh-installation-retry-native-shared",
		"bh-installation-retry-native-core-shared",
		"baseharbor-installation-retry-native",
		"baseharbor-identity-core-installation-retry-native",
		"bh-installation-retry-native-installation-retry-dev",
		"bh-installation-retry-native-dev-gateway-dev",
	}
	owned := func(project string) bool {
		return slices.Contains(projects, project)
	}

	// Collect all container IDs, network IDs, and volume IDs across all projects.
	var allContainerIDs []string
	var allNetworkIDs []string
	var allVolumeIDs []string

	for _, project := range projects {
		label := "label=com.docker.compose.project=" + project

		// Collect containers
		output, err := runner(ctx, runtime, "ps", "-aq", "--filter", label)
		if err != nil {
			violations = append(violations, fmt.Sprintf("list containers for project %q: %v", project, err))
		} else if ids := strings.Fields(output); len(ids) > 0 {
			allContainerIDs = append(allContainerIDs, ids...)
		}

		// Collect networks
		output, err = runner(ctx, runtime, "network", "ls", "-q", "--filter", label)
		if err != nil {
			violations = append(violations, fmt.Sprintf("list networks for project %q: %v", project, err))
		} else if ids := strings.Fields(output); len(ids) > 0 {
			allNetworkIDs = append(allNetworkIDs, ids...)
		}

		// Collect volumes
		output, err = runner(ctx, runtime, "volume", "ls", "-q", "--filter", label)
		if err != nil {
			violations = append(violations, fmt.Sprintf("list volumes for project %q: %v", project, err))
		} else if ids := strings.Fields(output); len(ids) > 0 {
			allVolumeIDs = append(allVolumeIDs, ids...)
		}
	}

	// Phase 1: Stop and remove all verified owned containers WITHOUT --force.
	// This ensures we don't accidentally remove foreign containers.
	for _, containerID := range allContainerIDs {
		// Verify this container belongs to one of our projects by checking labels.
		inspectOutput, err := runner(ctx, runtime, "inspect", "--format", `{{index .Config.Labels "com.docker.compose.project"}}`, containerID)
		if err != nil {
			violations = append(violations, fmt.Sprintf("inspect container %s: %v", containerID, err))
			continue
		}
		containerProject := strings.TrimSpace(inspectOutput)
		if !owned(containerProject) {
			violations = append(violations, fmt.Sprintf("FAIL-CLOSED: container %s has project label %q which is not in owned projects %v; preserving it", containerID, containerProject, projects))
			continue
		}

		// Stop the container first (without --force). A container that is already
		// stopped fails here harmlessly; the removal below decides the outcome.
		_, _ = runner(ctx, runtime, "stop", containerID)

		// Remove the container (without --force to avoid race conditions).
		if output, err := runner(ctx, runtime, "rm", containerID); err != nil {
			violations = append(violations, fmt.Sprintf("remove container %s: %v: %s", containerID, err, strings.TrimSpace(output)))
		}
	}

	// Phase 2: Check for foreign endpoints on networks before removing them.
	// If any network has active endpoints from foreign projects, fail-closed.
	for _, networkID := range allNetworkIDs {
		// Inspect the network to see all connected containers.
		inspectOutput, err := runner(ctx, runtime, "network", "inspect", networkID)
		if err != nil {
			violations = append(violations, fmt.Sprintf("inspect network %s: %v", networkID, err))
			continue
		}

		// Parse the inspect output to find container connections.
		// Look for "Containers" section which lists connected containers.
		var inspectData []map[string]interface{}
		if err := json.Unmarshal([]byte(inspectOutput), &inspectData); err != nil || len(inspectData) == 0 {
			violations = append(violations, fmt.Sprintf("parse network inspect %s: %v", networkID, err))
			continue
		}

		containers, ok := inspectData[0]["Containers"].(map[string]interface{})
		if !ok {
			// No containers connected or unexpected format - safe to proceed.
			if output, err := runner(ctx, runtime, "network", "rm", networkID); err != nil {
				violations = append(violations, fmt.Sprintf("remove network %s: %v: %s", networkID, err, strings.TrimSpace(output)))
			}
			continue
		}

		// Check each connected container.
		foreignEndpoints := false
		for containerID := range containers {
			// Check if this container belongs to one of our projects.
			inspectOutput, err := runner(ctx, runtime, "inspect", "--format", `{{index .Config.Labels "com.docker.compose.project"}}`, containerID)
			if err != nil {
				violations = append(violations, fmt.Sprintf("FAIL-CLOSED: cannot inspect container %s on network %s: %v; preserving the network", containerID, networkID, err))
				foreignEndpoints = true
				break
			}
			containerProject := strings.TrimSpace(inspectOutput)
			if !owned(containerProject) {
				violations = append(violations, fmt.Sprintf("FAIL-CLOSED: network %s has foreign endpoint container %s (project %q); preserving the network", networkID, containerID, containerProject))
				foreignEndpoints = true
				break
			}
		}

		if !foreignEndpoints {
			if output, err := runner(ctx, runtime, "network", "rm", networkID); err != nil {
				violations = append(violations, fmt.Sprintf("remove network %s: %v: %s", networkID, err, strings.TrimSpace(output)))
			}
		}
	}

	// Phase 3: Remove volumes (only after containers are gone).
	if len(allVolumeIDs) > 0 {
		args := append([]string{"volume", "rm"}, allVolumeIDs...)
		if output, err := runner(ctx, runtime, args...); err != nil {
			violations = append(violations, fmt.Sprintf("remove volumes: %v: %s", err, strings.TrimSpace(output)))
		}
	}
	return violations
}

// installationDestroyFakeContainer is one fake engine container. project is the
// label returned by container inspect; filterProject is the compose project
// label its "ps --filter" lookup answers with (defaults to project when empty).
type installationDestroyFakeContainer struct {
	id            string
	project       string
	filterProject string
	network       string
	removed       bool
	stopCalls     int
	removeCalls   int
}

// installationDestroyFakeNetwork is one fake engine network owned by a compose
// project label.
type installationDestroyFakeNetwork struct {
	project string
	removed bool
}

// installationDestroyFakeEngine is a deterministic fake container engine for
// the installation-destroy cleanup regression. It records every engine call in
// order so the regression can prove the ownership-scoped cleanup ordering
// without a real runtime.
type installationDestroyFakeEngine struct {
	containers map[string]*installationDestroyFakeContainer
	networks   map[string]*installationDestroyFakeNetwork
	volumes    map[string]string // volume id -> owning compose project label
	calls      [][]string
}

func newInstallationDestroyFakeEngine() *installationDestroyFakeEngine {
	return &installationDestroyFakeEngine{
		containers: map[string]*installationDestroyFakeContainer{},
		networks:   map[string]*installationDestroyFakeNetwork{},
		volumes:    map[string]string{},
	}
}

// runner returns the command seam injected into the real cleanup helper.
func (e *installationDestroyFakeEngine) runner() installationDestroyCommandRunner {
	return func(_ context.Context, runtime string, args ...string) (string, error) {
		e.calls = append(e.calls, append([]string{runtime}, args...))
		if len(args) == 0 {
			return "", errors.New("engine call without arguments")
		}
		switch args[0] {
		case "ps":
			if len(args) != 4 || args[1] != "-aq" || args[2] != "--filter" {
				return "", fmt.Errorf("unexpected ps invocation: %v", args)
			}
			project := strings.TrimPrefix(args[3], "label=com.docker.compose.project=")
			var ids []string
			for _, id := range e.sortedContainerIDs() {
				container := e.containers[id]
				filterProject := container.filterProject
				if filterProject == "" {
					filterProject = container.project
				}
				if !container.removed && filterProject == project {
					ids = append(ids, id)
				}
			}
			return strings.Join(ids, "\n"), nil
		case "inspect":
			if len(args) != 4 || args[1] != "--format" {
				return "", fmt.Errorf("unexpected inspect invocation: %v", args)
			}
			container, ok := e.containers[args[3]]
			if !ok || container.removed {
				return "", fmt.Errorf("no such container: %s", args[3])
			}
			return container.project, nil
		case "stop":
			if len(args) != 2 {
				return "", fmt.Errorf("unexpected stop invocation: %v", args)
			}
			container, ok := e.containers[args[1]]
			if !ok || container.removed {
				return "", fmt.Errorf("no such container: %s", args[1])
			}
			container.stopCalls++
			return "", nil
		case "rm":
			if len(args) != 2 {
				return "", fmt.Errorf("unexpected rm invocation: %v", args)
			}
			container, ok := e.containers[args[1]]
			if !ok || container.removed {
				return "", fmt.Errorf("no such container: %s", args[1])
			}
			container.removeCalls++
			container.removed = true
			return "", nil
		case "network":
			return e.networkCommand(args)
		case "volume":
			return e.volumeCommand(args)
		}
		return "", fmt.Errorf("unexpected engine invocation: %v", args)
	}
}

func (e *installationDestroyFakeEngine) networkCommand(args []string) (string, error) {
	if len(args) < 2 {
		return "", fmt.Errorf("unexpected network invocation: %v", args)
	}
	switch args[1] {
	case "ls":
		if len(args) != 5 || args[2] != "-q" || args[3] != "--filter" {
			return "", fmt.Errorf("unexpected network ls invocation: %v", args)
		}
		project := strings.TrimPrefix(args[4], "label=com.docker.compose.project=")
		var ids []string
		for _, id := range e.sortedNetworkIDs() {
			network := e.networks[id]
			if !network.removed && network.project == project {
				ids = append(ids, id)
			}
		}
		return strings.Join(ids, "\n"), nil
	case "inspect":
		if len(args) != 3 {
			return "", fmt.Errorf("unexpected network inspect invocation: %v", args)
		}
		network, ok := e.networks[args[2]]
		if !ok || network.removed {
			return "", fmt.Errorf("no such network: %s", args[2])
		}
		containers := map[string]any{}
		for _, id := range e.sortedContainerIDs() {
			container := e.containers[id]
			if !container.removed && container.network == args[2] {
				containers[id] = map[string]any{"Name": "/" + id}
			}
		}
		data, err := json.Marshal([]map[string]any{{"Containers": containers}})
		if err != nil {
			return "", err
		}
		return string(data), nil
	case "rm":
		if len(args) != 3 {
			return "", fmt.Errorf("unexpected network rm invocation: %v", args)
		}
		network, ok := e.networks[args[2]]
		if !ok || network.removed {
			return "", fmt.Errorf("no such network: %s", args[2])
		}
		network.removed = true
		return "", nil
	}
	return "", fmt.Errorf("unexpected network invocation: %v", args)
}

func (e *installationDestroyFakeEngine) volumeCommand(args []string) (string, error) {
	if len(args) < 2 {
		return "", fmt.Errorf("unexpected volume invocation: %v", args)
	}
	switch args[1] {
	case "ls":
		if len(args) != 5 || args[2] != "-q" || args[3] != "--filter" {
			return "", fmt.Errorf("unexpected volume ls invocation: %v", args)
		}
		project := strings.TrimPrefix(args[4], "label=com.docker.compose.project=")
		var ids []string
		for _, id := range e.sortedVolumeIDs() {
			if e.volumes[id] == project {
				ids = append(ids, id)
			}
		}
		return strings.Join(ids, "\n"), nil
	case "rm":
		if len(args) < 3 {
			return "", fmt.Errorf("unexpected volume rm invocation: %v", args)
		}
		for _, id := range args[2:] {
			if _, ok := e.volumes[id]; !ok {
				return "", fmt.Errorf("no such volume: %s", id)
			}
			delete(e.volumes, id)
		}
		return "", nil
	}
	return "", fmt.Errorf("unexpected volume invocation: %v", args)
}

func (e *installationDestroyFakeEngine) sortedContainerIDs() []string {
	ids := make([]string, 0, len(e.containers))
	for id := range e.containers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (e *installationDestroyFakeEngine) sortedNetworkIDs() []string {
	ids := make([]string, 0, len(e.networks))
	for id := range e.networks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (e *installationDestroyFakeEngine) sortedVolumeIDs() []string {
	ids := make([]string, 0, len(e.volumes))
	for id := range e.volumes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// installationDestroyFakeCallIs reports whether one recorded engine call is
// exactly the runtime plus the given command arguments.
func installationDestroyFakeCallIs(call []string, command ...string) bool {
	if len(call) != len(command)+1 {
		return false
	}
	for i, want := range command {
		if call[i+1] != want {
			return false
		}
	}
	return true
}

// TestCleanupInstallationDestroyNativeFixtureCrossProjectEndpoints is an
// unguarded unit regression that drives the real ownership-scoped cleanup
// helper through the injected command-runner seam against a fake engine. It
// proves that owned cross-project containers (core, identity, app and
// dev-gateway) are stopped and removed before networks and volumes, that a
// foreign sentinel on an owned network fails closed and preserves the foreign
// container and the network, and that an unowned container fails closed.
func TestCleanupInstallationDestroyNativeFixtureCrossProjectEndpoints(t *testing.T) {
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), time.Minute)
	defer cancelCleanup()

	t.Run("owned cross-project containers are removed before networks and volumes", func(t *testing.T) {
		engine := newInstallationDestroyFakeEngine()
		networkID := "bh-test-shared-network"
		engine.networks[networkID] = &installationDestroyFakeNetwork{project: "bh-installation-retry-native-shared"}
		// Seed one owned container per owned project family: core, identity,
		// app and dev-gateway, plus the remaining owned projects.
		for _, project := range []string{
			"bh-installation-retry-native-shared",
			"bh-installation-retry-native-core-shared",
			"baseharbor-installation-retry-native",
			"baseharbor-identity-core-installation-retry-native",
			"bh-installation-retry-native-installation-retry-dev",
			"bh-installation-retry-native-dev-gateway-dev",
		} {
			id := "owned-" + project
			engine.containers[id] = &installationDestroyFakeContainer{
				id: id, project: project, network: networkID,
			}
		}
		engine.volumes["bh-test-shared-volume"] = "bh-installation-retry-native-shared"

		violations := cleanupInstallationDestroyNativeFixtureResources(cleanupCtx, "docker", engine.runner())
		if len(violations) != 0 {
			t.Fatalf("clean owned fixture reported violations: %v", violations)
		}
		for id, container := range engine.containers {
			if !container.removed || container.stopCalls != 1 || container.removeCalls != 1 {
				t.Errorf("owned container %s was not stopped and removed exactly once: %+v", id, *container)
			}
		}
		if !engine.networks[networkID].removed {
			t.Error("owned network survived a clean fixture cleanup")
		}
		if len(engine.volumes) != 0 {
			t.Errorf("owned volumes survived cleanup: %v", engine.volumes)
		}
		lastContainerRemoval := -1
		firstNetworkRemoval := -1
		volumeRemoval := -1
		for i, call := range engine.calls {
			switch {
			case len(call) == 3 && call[1] == "rm":
				lastContainerRemoval = i
			case len(call) >= 3 && call[1] == "network" && call[2] == "rm":
				if firstNetworkRemoval < 0 {
					firstNetworkRemoval = i
				}
			case len(call) >= 3 && call[1] == "volume" && call[2] == "rm":
				volumeRemoval = i
			}
		}
		if lastContainerRemoval < 0 || firstNetworkRemoval < 0 || volumeRemoval < 0 {
			t.Fatalf("cleanup did not remove containers, networks and volumes: %v", engine.calls)
		}
		if firstNetworkRemoval < lastContainerRemoval {
			t.Errorf("network removal call %d happened before the last container removal %d", firstNetworkRemoval, lastContainerRemoval)
		}
		if volumeRemoval < lastContainerRemoval {
			t.Errorf("volume removal call %d happened before the last container removal %d", volumeRemoval, lastContainerRemoval)
		}
		// Each container must be stopped before it is removed.
		for id := range engine.containers {
			stopIndex := -1
			removeIndex := -1
			for i, call := range engine.calls {
				if stopIndex < 0 && installationDestroyFakeCallIs(call, "stop", id) {
					stopIndex = i
				}
				if removeIndex < 0 && installationDestroyFakeCallIs(call, "rm", id) {
					removeIndex = i
				}
			}
			if stopIndex < 0 || removeIndex < 0 || stopIndex > removeIndex {
				t.Errorf("container %s was not stopped before removal (stop=%d rm=%d)", id, stopIndex, removeIndex)
			}
		}
	})

	t.Run("foreign sentinel on owned network fails closed and preserves foreign and network", func(t *testing.T) {
		engine := newInstallationDestroyFakeEngine()
		networkID := "bh-test-owned-network"
		engine.networks[networkID] = &installationDestroyFakeNetwork{project: "bh-installation-retry-native-shared"}
		ownedID := "bh-test-owned-container"
		engine.containers[ownedID] = &installationDestroyFakeContainer{
			id: ownedID, project: "bh-installation-retry-native-shared", network: networkID,
		}
		foreignID := "bh-test-foreign-sentinel"
		engine.containers[foreignID] = &installationDestroyFakeContainer{
			id: foreignID, project: "bh-test-foreign-project", network: networkID,
		}

		violations := cleanupInstallationDestroyNativeFixtureResources(cleanupCtx, "docker", engine.runner())
		if len(violations) == 0 {
			t.Fatal("foreign sentinel on an owned network did not fail closed")
		}
		joined := strings.Join(violations, "\n")
		if !strings.Contains(joined, foreignID) || !strings.Contains(joined, "FAIL-CLOSED") {
			t.Fatalf("violations do not name the fail-closed foreign sentinel: %v", violations)
		}
		foreign := engine.containers[foreignID]
		if foreign.removed || foreign.stopCalls != 0 || foreign.removeCalls != 0 {
			t.Errorf("foreign sentinel was touched: %+v", *foreign)
		}
		if engine.networks[networkID].removed {
			t.Error("owned network was removed despite its foreign endpoint")
		}
		if !engine.containers[ownedID].removed {
			t.Error("owned container was not removed before the fail-closed network check")
		}
	})

	t.Run("unowned container fails closed and is preserved", func(t *testing.T) {
		engine := newInstallationDestroyFakeEngine()
		staleID := "bh-test-stale-unowned"
		// The owned project filter surfaces the container, but its verified
		// project label belongs to an unowned project.
		engine.containers[staleID] = &installationDestroyFakeContainer{
			id: staleID, project: "bh-test-unowned-project",
			filterProject: "baseharbor-installation-retry-native",
		}

		violations := cleanupInstallationDestroyNativeFixtureResources(cleanupCtx, "docker", engine.runner())
		if len(violations) == 0 {
			t.Fatal("unowned container did not fail closed")
		}
		if !strings.Contains(strings.Join(violations, "\n"), staleID) {
			t.Fatalf("violation does not name the preserved container: %v", violations)
		}
		container := engine.containers[staleID]
		if container.removed || container.stopCalls != 0 || container.removeCalls != 0 {
			t.Errorf("unowned container was touched: %+v", *container)
		}
	})

	t.Run("production podman command seam strips inherited XDG overrides", func(t *testing.T) {
		binDir := t.TempDir()
		dumpFile := filepath.Join(t.TempDir(), "podman-env.txt")
		scriptPath := filepath.Join(binDir, "podman")
		script := "#!/bin/sh\nprintenv > \"$BAHA_SEAM_DUMP\"\n"
		if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("BAHA_SEAM_DUMP", dumpFile)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "foreign-config"))
		t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "foreign-data"))
		if _, err := installationDestroyRuntimeCommand(cleanupCtx, "podman", "version"); err != nil {
			t.Fatalf("podman seam invocation failed: %v", err)
		}
		dumped, err := os.ReadFile(dumpFile)
		if err != nil {
			t.Fatalf("seam podman shim did not run: %v", err)
		}
		for _, line := range strings.Split(string(dumped), "\n") {
			if strings.HasPrefix(line, "XDG_CONFIG_HOME=") || strings.HasPrefix(line, "XDG_DATA_HOME=") {
				t.Errorf("podman engine environment retained a foreign XDG override: %s", line)
			}
		}
	})
}
