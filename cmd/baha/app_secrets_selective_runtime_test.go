package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/applicationsecret"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
)

func TestSelectiveSecretsRuntimeAddRemoveReAdd(t *testing.T) {
	runSelectiveSecretsRuntimeLifecycle(t, false)
}

func TestSharedSecretsRuntimePreservesSiblingAndRetiresLastConsumer(t *testing.T) {
	runSelectiveSecretsRuntimeLifecycle(t, true)
}

func runSelectiveSecretsRuntimeLifecycle(t *testing.T, shared bool) {
	if os.Getenv("BASEHARBOR_SECRETS_LIFECYCLE_ACCEPTANCE") != "1" {
		t.Skip("requires isolated exact-SHA Docker/rootless Podman Secrets acceptance with matching runtime image")
	}
	ctx, cancel := context.WithTimeout(machineNoninteractiveContext(context.Background()), 15*time.Minute)
	defer cancel()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	// Secrets uses the managed provider registry, which requires a durable
	// installation owner. Seed a synthetic owner for the exact selected runtime,
	// but run no Core services on the host so this exercises the Coreless
	// workload path.
	target := configureTestTargetEmpty(t)
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	definition := cfg.Targets[target.Name]
	if os.Getenv("BASEHARBOR_TEST_RUNTIME") == "podman" {
		definition.Runtime.Provider = "podman"
	}
	// Keep the configured Target name so the installation owner remains bound
	// to the Target used by the managed provider registry.
	cfg.Targets[target.Name] = definition
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	target, err = cfg.ResolveTarget(target.Name, "")
	if err != nil {
		t.Fatal(err)
	}
	root := seedProviderRuntimeOwner(t, ctx, target.Name, target.RuntimeProvider, false)
	provider, err := detectRuntimeForTarget(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	initialOwner, err := coreinstallation.Load(root)
	if err != nil || !initialOwner.Ready || initialOwner.Spec.Target != target.Name {
		t.Fatalf("load synthetic provider-registry owner: %+v %v", initialOwner, err)
	}
	project := targetRuntimeProjectName(target)
	assertSecretsFixtureProjectsEmpty(t, ctx, provider, target)
	baselineContainers, err := provider.ListRuntimeContainers(ctx)
	if err != nil {
		t.Fatal("inventory isolated Secrets runtime baseline", err)
	}
	baselineIDs := runtimeContainerIDSet(baselineContainers)
	baselineSnapshot := runtimeContainerSnapshotSet(baselineContainers)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("compose.yaml", []byte(corelessHTTPWorkload), 0600); err != nil {
		t.Fatal(err)
	}
	writeIntent := func(enabled bool) {
		content := fmt.Sprintf("version: 1\napp:\n  name: selective-secrets\n  environment: dev\nworkload:\n  components:\n    - api\nservices:\n  secrets: %t\n", enabled)
		if enabled {
			content += "secrets:\n  required:\n    - name: API_TOKEN\n      generate:\n        type: hex\n        bytes: 32\n"
		}
		if err := os.WriteFile("baseharbor.yaml", []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeIntent(true)
	var output bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "setup", "init", "--quick", "--json"}, &output, &output); err != nil {
		t.Fatalf("initialize Secrets-only workload: %v\n%s", err, output.String())
	}
	initialized, err := resolveApplication(ctx, application.Store{}, nil, "plan")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(machineNoninteractiveContext(context.Background()), 3*time.Minute)
		defer stop()
		defer assertSecretsFixtureProjectsEmpty(t, cleanup, provider, target)
		if current, err := resolveApplication(cleanup, application.Store{}, nil, "status"); err == nil {
			owners, err := applicationBrokerOwners(current)
			if err != nil {
				t.Errorf("inspect isolated Secrets broker intent: %v", err)
			}
			for _, owner := range owners {
				if !owner.existing || owner.store.Root != current.Store.Root ||
					owner.manifest.ApplicationID != current.Manifest.ApplicationID ||
					owner.manifest.Environment != current.Manifest.Environment {
					continue
				}
				appFiles := application.RuntimeFilesFor(owner.store, owner.manifest)
				if _, err := runtimebroker.RetireContainer(cleanup, provider, owner.manifest, appFiles); err != nil && !os.IsNotExist(err) {
					t.Errorf("isolated Secrets broker retirement: %v", err)
				}
			}
		}
		if err := destroySelectiveApplicationWithConsent(cleanup); err != nil {
			t.Errorf("isolated Secrets workload cleanup: %v", err)
			return
		}
		inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, project)
		if os.IsNotExist(err) {
			return // The postcondition still checks for a partially created native project.
		}
		if err != nil {
			t.Errorf("inspect isolated Secrets provider inventory: %v", err)
			return
		}
		owner, err := coreinstallation.Load(root)
		if err != nil || !owner.Ready || owner.ID != initialOwner.ID || owner.Spec != initialOwner.Spec ||
			!hasAppControlPlaneOrigin(root, project, owner.ID, appControlPlaneTargetBinding(target)) {
			t.Errorf("preserve Secrets provider resources without the original verified application-only owner: %v", err)
			return
		}
		native, ok := provider.(bhruntime.RuntimeServiceRetirementProvider)
		if !ok {
			t.Error("native Secrets retirement unsupported")
			return
		}
		var containers, retained []bhruntime.ProjectResource
		for _, resource := range inventory.Resources {
			if resource.Kind == "container" {
				containers = append(containers, resource)
			} else {
				retained = append(retained, resource)
			}
		}
		if _, err := bhruntime.RetireOwnedServices(cleanup, native, project, inventory.Resources, containers); err != nil {
			t.Errorf("isolated Secrets module retirement: %v", err)
			return
		}
		observed, err := provider.ListRuntimeContainers(cleanup)
		if err != nil {
			t.Errorf("inspect isolated Secrets cleanup: %v", err)
			return
		}
		if created, changed := runtimeContainerBaselineDiff(observed, baselineSnapshot); len(created) != 0 || len(changed) != 0 {
			t.Errorf("isolated Secrets cleanup did not preserve the runtime baseline: test-created=%v baseline-changed-or-removed=%v", created, changed)
			return
		}
		// Retirement deliberately preserves persistent resources. Only the
		// final fixture cleanup may delete the canonical application-only set.
		if err := provider.DestroyOwnedProjectResources(cleanup, project, retained); err != nil {
			t.Errorf("remove isolated Secrets provider networks and volumes: %v", err)
		}
	})
	var originalSecret, originalEnv [32]byte
	var volumes []bhruntime.ProjectResource
	var sibling *sharedSecretsRuntimeApplication
	for phase, enabled := range []bool{true, false, true} {
		if shared && phase == 1 {
			sibling = createSharedSecretsRuntimeApplication(t, ctx, provider, root, initialized.Manifest.ApplicationID)
		}
		writeIntent(enabled)
		if phase == 2 {
			selected, err := resolveApplication(ctx, application.Store{}, nil, "apply")
			if err != nil {
				t.Fatal(err)
			}
			if !isRetiredCorelessSecretsRuntime(ctx, selected) {
				t.Fatal("repository app up cannot prove retirement of the actual app-only provider projection")
			}
		}
		applySelectiveIdentityIntent(t, ctx)
		current, err := resolveApplication(ctx, application.Store{}, nil, "status")
		if err != nil {
			t.Fatal(err)
		}
		status, _, err := collectResolvedApplicationStatus(ctx, current)
		if err != nil || !status.Ready || current.Manifest.ApplicationID != initialized.Manifest.ApplicationID {
			t.Fatalf("Secrets phase=%d readiness/identity: %+v %v", phase, status, err)
		}
		if current.DeploymentRecord == nil || !current.DeploymentRecord.Observed.Ready || current.DeploymentRecord.Applied.GeneratedState["previous_intent"] != "" {
			t.Fatal("Secrets apply lacks verified converged deployment record")
		}
		// The first apply allocates the canonical deployment owner. Never use
		// an earlier read's unpersisted deployment proposal for secret access,
		// native inventory or cleanup.
		appFiles := application.RuntimeFilesFor(current.Store, current.Manifest)
		owner, err := coreinstallation.Load(root)
		if err != nil || owner.ID != initialOwner.ID || owner.Spec != initialOwner.Spec {
			t.Fatalf("Secrets capability changed its authoritative installation owner: before=%+v after=%+v err=%v", initialOwner, owner, err)
		}
		if !hasAppControlPlaneOrigin(root, targetRuntimeProjectName(target), owner.ID, appControlPlaneTargetBinding(current.Target)) {
			t.Fatalf("Secrets phase=%d lost verified application-only control-plane origin", phase)
		}
		inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, bhruntime.SharedProjectName(target.Name))
		if err != nil {
			t.Fatal(err)
		}
		actual, err := provider.InspectProjectResources(ctx, inventory.Files.Project, inventory.Resources)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(inventory.Files.Env)
		if err != nil {
			t.Fatal(err)
		}
		if phase == 0 {
			originalEnv = sha256.Sum256(data)
			for _, resource := range actual {
				if resource.Kind == "volume" {
					volumes = append(volumes, resource)
				}
			}
			if len(volumes) == 0 {
				t.Fatal("selected Secrets dependency has no actual owned data volume")
			}
		} else if originalEnv != sha256.Sum256(data) {
			t.Fatal("Secrets change replaced protected provider credential/configuration material")
		}
		for _, volume := range volumes {
			if !application.ResourceNamedExists(actual, volume) {
				t.Fatal("Secrets removal lost retained owned data volume")
			}
		}
		if enabled {
			service := applicationsecret.NewForApplicationRuntime(current.Store, provider, inventory.Files, current.Manifest, appFiles)
			value, err := service.Get(ctx, current.Manifest.Name, "API_TOKEN")
			if err != nil || len(value) == 0 {
				t.Fatal("generated application secret is not actually readable through the owned application scope")
			}
			if phase == 0 {
				originalSecret = sha256.Sum256(value)
			} else if originalSecret != sha256.Sum256(value) {
				t.Fatal("Secrets re-add lost or regenerated retained application secret")
			}
			clear(value)
		}
		containers, err := provider.ListRuntimeContainers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, changed := runtimeContainerBaselineDiff(containers, baselineSnapshot)
		if len(changed) != 0 {
			t.Fatalf("pre-existing runtime containers changed during Secrets phase %d: %v", phase, changed)
		}
		providerCount, brokerCount := 0, 0
		siblingBrokerCount, siblingWorkloadCount := 0, 0
		for _, container := range runtimeContainersNotInBaseline(containers, baselineIDs) {
			matched := false
			if sibling != nil {
				files := application.RuntimeFilesFor(sibling.resolved.Store, sibling.resolved.Manifest)
				project := runtimebroker.ProjectNameForRuntime(sibling.resolved.Manifest, files)
				if bhruntime.ContainerMatchesProjectResource(provider.Kind(), container, project, bhruntime.ProjectResource{Kind: "container", Name: project + "-broker-1"}) {
					siblingBrokerCount++
					matched = true
				}
				if bhruntime.ContainerMatchesProjectResource(provider.Kind(), container, files.Project, bhruntime.ProjectResource{Kind: "container", Name: files.Project + "-api-1"}) {
					siblingWorkloadCount++
					matched = true
				}
			}
			for _, resource := range inventory.Resources {
				if resource.Kind == "container" && bhruntime.ContainerMatchesProjectResource(provider.Kind(), container, inventory.Files.Project, resource) {
					providerCount++
					matched = true
				}
			}
			broker := bhruntime.ProjectResource{Kind: "container", Name: runtimebroker.ProjectNameForRuntime(current.Manifest, appFiles) + "-broker-1"}
			if bhruntime.ContainerMatchesProjectResource(provider.Kind(), container, runtimebroker.ProjectNameForRuntime(current.Manifest, appFiles), broker) {
				brokerCount++
				matched = true
			}
			workload := bhruntime.ProjectResource{Kind: "container", Name: appFiles.Project + "-api-1"}
			if !matched && !bhruntime.ContainerMatchesProjectResource(provider.Kind(), container, appFiles.Project, workload) {
				t.Fatalf("Secrets-only materialized unrequested project=%s service=%s", container.Project, container.Service)
			}
		}
		needed := enabled || (sibling != nil && phase == 1)
		if (needed && providerCount == 0) || (!needed && providerCount != 0) || (enabled && brokerCount != 1) || (!enabled && brokerCount != 0) {
			t.Fatalf("Secrets phase=%d need=%t actual provider=%d broker=%d", phase, enabled, providerCount, brokerCount)
		}
		if sibling != nil && (siblingWorkloadCount != 1 || (phase == 1 && siblingBrokerCount != 1) || (phase == 2 && siblingBrokerCount != 0)) {
			t.Fatal("shared Secrets change did not preserve the sibling workload and requested broker lifecycle")
		}
		if provider.Kind() == bhruntime.ProviderPodman {
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			for _, resource := range append(append([]bhruntime.ProjectResource{}, inventory.Resources...), bhruntime.ProjectResource{Kind: "container", Name: runtimebroker.ProjectNameForRuntime(current.Manifest, appFiles) + "-broker-1"}) {
				if resource.Kind != "container" {
					continue
				}
				_, err := os.Lstat(filepath.Join(home, ".config", "containers", "systemd", strings.TrimSuffix(resource.Name, "-1")+".container"))
				resourceNeeded := needed
				if resource.Name == runtimebroker.ProjectNameForRuntime(current.Manifest, appFiles)+"-broker-1" {
					resourceNeeded = enabled
				}
				if (resourceNeeded && err != nil) || (!resourceNeeded && !os.IsNotExist(err)) {
					t.Fatalf("Secrets phase=%d actual boot definition differs from selected need: %v", phase, err)
				}
			}
		}
		if sibling != nil && phase == 1 {
			sibling.verifySecret(t, ctx, provider, root)
			sibling.removeLastConsumer(t, ctx, provider, root, volumes, originalEnv, appFiles.Project, baselineSnapshot)
		}
		t.Logf("runtime=%s Secrets phase=%d need=%t actual provider=%d broker=%d total=%d retained owned data volumes=%d; stable system ID and verified deployment", provider.Kind(), phase, enabled, providerCount, brokerCount, len(containers), len(volumes))
	}
	current, err := resolveApplication(ctx, application.Store{}, nil, "status")
	if err != nil {
		t.Fatal(err)
	}
	qualifySecretsDefaultRuntimeRetirement(t, ctx, provider, root, current, originalSecret, originalEnv, volumes)
	t.Log("generated app secret actually read before removal and after re-add: protected retained value unchanged, no plaintext output")
}

// Keep the same Target across the two named tests so a leaked project is visible.
func assertSecretsFixtureProjectsEmpty(t *testing.T, ctx context.Context, provider bhruntime.RuntimeProvider, target deployment.ResolvedTarget) {
	t.Helper()
	project := targetRuntimeProjectName(target)
	for _, name := range []string{project, bhruntime.TargetInstallationProject(target.Name)} {
		resources, err := provider.ListOwnedProjectResources(ctx, name)
		if err != nil || len(resources) != 0 {
			t.Fatalf("Secrets fixture requires an empty native project %s: resources=%v err=%v", name, resources, err)
		}
	}
	// The guard checks this physical name even if another project owns it.
	network := bhruntime.ProjectResource{
		Kind: "network", Name: bhruntime.ControlPlaneNetworkName(bhruntime.SharedResourceProjectName(target.Name)),
	}
	actual, err := provider.InspectProjectResources(ctx, project, []bhruntime.ProjectResource{network})
	if err != nil || len(actual) != 0 {
		t.Fatalf("Secrets fixture requires an absent Core default network: resources=%v err=%v", actual, err)
	}
}
