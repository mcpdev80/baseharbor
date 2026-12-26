package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/applicationsecret"
	"github.com/mcpdev80/baseharbor/internal/machine"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
)

type sharedSecretsRuntimeApplication struct {
	root     string
	resolved resolvedApplication
	secret   [32]byte
}

func TestSharedSecretsRuntimeFixtureUsesActualSourceOnlyInitialization(t *testing.T) {
	configureTestTarget(t)
	root := t.TempDir()
	t.Chdir(root)
	if err := os.WriteFile("compose.yaml", []byte(corelessHTTPWorkload), 0600); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false, true} {
		writeSharedSecretsRuntimeIntent(t, root, enabled)
		authored, err := os.ReadFile("baseharbor.yaml")
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := application.ParseYAML(string(authored))
		if err != nil || manifest.ApplicationID != "" || manifest.Services.Secrets != enabled || len(manifest.Workload.Components) != 1 || manifest.Workload.Components[0] != "api" {
			t.Fatalf("invalid shared Secrets fixture: enabled=%t error=%v", enabled, err)
		}
		var output bytes.Buffer
		if err := runWithIOAsTestOperator(machineNoninteractiveContext(t.Context()), []string{"app", "setup", "init", "--quick", "--json"}, &output, &output); err != nil {
			t.Fatalf("actual source-only shared Secrets initialization: %v", err)
		}
		resolved, err := resolveApplication(t.Context(), application.Store{}, nil, "plan")
		if err != nil || resolved.Manifest.ApplicationID == "" || resolved.Manifest.Services.Secrets != enabled {
			t.Fatalf("source-only fixture lacks resolved system identity/intent: %v", err)
		}
		after, err := os.ReadFile("baseharbor.yaml")
		if err != nil || !bytes.Equal(after, authored) {
			t.Fatal("source-only initialization rewrote developer-authored input")
		}
	}
}

func writeSharedSecretsRuntimeIntent(t *testing.T, root string, enabled bool) {
	t.Helper()
	content := fmt.Sprintf("version: 1\napp:\n  name: shared-secrets-sibling\n  environment: dev\nworkload:\n  components:\n    - api\nservices:\n  secrets: %t\n", enabled)
	if enabled {
		content += "secrets:\n  required:\n    - name: API_TOKEN\n      generate:\n        type: hex\n        bytes: 32\n"
	}
	if err := os.WriteFile(filepath.Join(root, "baseharbor.yaml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func createSharedSecretsRuntimeApplication(t *testing.T, ctx context.Context, provider bhruntime.RuntimeProvider, providerRoot, firstID string) *sharedSecretsRuntimeApplication {
	t.Helper()
	sibling := &sharedSecretsRuntimeApplication{root: t.TempDir()}
	if err := os.WriteFile(filepath.Join(sibling.root, "compose.yaml"), []byte(corelessHTTPWorkload), 0600); err != nil {
		t.Fatal(err)
	}
	writeSharedSecretsRuntimeIntent(t, sibling.root, true)
	inSelectiveIdentityRepository(t, sibling.root, func() {
		var output bytes.Buffer
		if err := runWithIOAsTestOperator(ctx, []string{"app", "setup", "init", "--quick", "--json"}, &output, &output); err != nil {
			t.Fatalf("initialize shared Secrets sibling: %v", err)
		}
		applySelectiveIdentityIntent(t, ctx)
		sibling.refresh(t, ctx)
	})
	if sibling.resolved.Manifest.ApplicationID == firstID {
		t.Fatal("two authored applications share the same system identity")
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(machineNoninteractiveContext(context.Background()), 3*time.Minute)
		defer cancel()
		inSelectiveIdentityRepository(t, sibling.root, func() {
			files := application.RuntimeFilesFor(sibling.resolved.Store, sibling.resolved.Manifest)
			if application.RequiresRuntimeBroker(sibling.resolved.Manifest) {
				if _, err := runtimebroker.RetireContainer(cleanup, provider, sibling.resolved.Manifest, files); err != nil && !os.IsNotExist(err) {
					t.Errorf("isolated sibling broker cleanup: %v", err)
				}
			}
			if err := destroySelectiveApplicationWithConsent(cleanup); err != nil {
				var failure *machine.Error
				if errors.As(err, &failure) {
					t.Errorf("isolated sibling workload cleanup: %v (cause=%s resource=%s)", err, failure.CauseCode, failure.Resource)
				} else {
					t.Errorf("isolated sibling workload cleanup: %v", err)
				}
			}
		})
	})
	sibling.secret = sibling.readSecret(t, ctx, provider, providerRoot)
	return sibling
}

func (s *sharedSecretsRuntimeApplication) refresh(t *testing.T, ctx context.Context) {
	t.Helper()
	current, err := resolveApplication(ctx, application.Store{}, nil, "status")
	if err != nil {
		t.Fatal(err)
	}
	status, _, err := collectResolvedApplicationStatus(ctx, current)
	if err != nil || !status.Ready || current.DeploymentRecord == nil || !current.DeploymentRecord.Observed.Ready || current.DeploymentRecord.Applied.GeneratedState["previous_intent"] != "" {
		t.Fatal("shared Secrets sibling has no verified converged deployment")
	}
	if s.resolved.Manifest.ApplicationID != "" && s.resolved.Manifest.ApplicationID != current.Manifest.ApplicationID {
		t.Fatal("shared Secrets sibling identity changed")
	}
	s.resolved = current
}

func (s *sharedSecretsRuntimeApplication) readSecret(t *testing.T, ctx context.Context, provider bhruntime.RuntimeProvider, root string) [32]byte {
	t.Helper()
	inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, bhruntime.SharedProjectName(s.resolved.Target.Name))
	if err != nil {
		t.Fatal(err)
	}
	files := application.RuntimeFilesFor(s.resolved.Store, s.resolved.Manifest)
	service := applicationsecret.NewForApplicationRuntime(s.resolved.Store, provider, inventory.Files, s.resolved.Manifest, files)
	value, err := service.Get(ctx, s.resolved.Manifest.Name, "API_TOKEN")
	if err != nil || len(value) == 0 {
		t.Fatal("shared Secrets sibling secret is not actually readable through its own protected scope")
	}
	digest := sha256.Sum256(value)
	clear(value)
	return digest
}

func (s *sharedSecretsRuntimeApplication) verifySecret(t *testing.T, ctx context.Context, provider bhruntime.RuntimeProvider, root string) {
	t.Helper()
	inSelectiveIdentityRepository(t, s.root, func() { s.refresh(t, ctx) })
	if s.readSecret(t, ctx, provider, root) != s.secret {
		t.Fatal("removing the other application changed the sibling secret")
	}
	t.Log("two apps: first Secrets removal preserves actual sibling readiness, owned broker and readable unchanged secret")
}

func (s *sharedSecretsRuntimeApplication) removeLastConsumer(t *testing.T, ctx context.Context, provider bhruntime.RuntimeProvider, root string, volumes []bhruntime.ProjectResource, originalEnv [32]byte, firstProject string, baseline map[string]bhruntime.RuntimeContainer) {
	t.Helper()
	writeSharedSecretsRuntimeIntent(t, s.root, false)
	inSelectiveIdentityRepository(t, s.root, func() {
		applySelectiveIdentityIntent(t, ctx)
		s.refresh(t, ctx)
	})
	inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, bhruntime.SharedProjectName(s.resolved.Target.Name))
	if err != nil {
		t.Fatal(err)
	}
	actual, err := provider.InspectProjectResources(ctx, inventory.Files.Project, inventory.Resources)
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range actual {
		if resource.Kind == "container" {
			t.Fatal("last Secrets consumer removal left unneeded provider runtime")
		}
	}
	for _, volume := range volumes {
		if !application.ResourceNamedExists(actual, volume) {
			t.Fatal("last Secrets consumer removal deleted retained data")
		}
	}
	data, err := os.ReadFile(inventory.Files.Env)
	if err != nil || sha256.Sum256(data) != originalEnv {
		t.Fatal("last Secrets consumer removal changed retained recovery/configuration material")
	}
	containers, err := provider.ListRuntimeContainers(ctx)
	if err != nil {
		t.Fatalf("inspect native workload inventory after last Secrets removal: %v", err)
	}
	siblingProject := application.RuntimeFilesFor(s.resolved.Store, s.resolved.Manifest).Project
	if err := verifySharedSecretsWorkloads(provider.Kind(), containers, baseline, firstProject, siblingProject); err != nil {
		t.Fatalf("last Secrets removal did not preserve the two requested workloads and the native baseline: %v", err)
	}
	t.Logf("two apps: last Secrets removal left exactly two running workloads and the unchanged native baseline; retained owned data volumes=%d", len(volumes))
}

func verifySharedSecretsWorkloads(kind bhruntime.ProviderKind, containers []bhruntime.RuntimeContainer, baseline map[string]bhruntime.RuntimeContainer, firstProject, siblingProject string) error {
	if firstProject == "" || siblingProject == "" || firstProject == siblingProject {
		return fmt.Errorf("expected two distinct workload projects")
	}
	if _, changed := runtimeContainerBaselineDiff(containers, baseline); len(changed) != 0 {
		return fmt.Errorf("pre-existing runtime containers changed: %v", changed)
	}
	counts := map[string]int{firstProject: 0, siblingProject: 0}
	for _, container := range containers {
		if _, existed := baseline[container.ID]; existed {
			continue
		}
		project := container.Project
		workload := bhruntime.ProjectResource{Kind: "container", Name: project + "-api-1"}
		if _, expected := counts[project]; !expected || !container.Running ||
			!bhruntime.ContainerMatchesProjectResource(kind, container, project, workload) {
			return fmt.Errorf("unexpected native container after last removal: project=%s service=%s running=%t", project, container.Service, container.Running)
		}
		counts[project]++
	}
	if counts[firstProject] != 1 || counts[siblingProject] != 1 {
		return fmt.Errorf("expected one running workload per project, observed %v", counts)
	}
	return nil
}

func TestSharedSecretsRetirementPreservesBaselineAndExactWorkloads(t *testing.T) {
	registry := bhruntime.RuntimeContainer{ID: "registry-id", Name: "baseharbor-pre-release-registry", Running: true}
	baseline := runtimeContainerSnapshotSet([]bhruntime.RuntimeContainer{registry})
	for _, kind := range []bhruntime.ProviderKind{bhruntime.ProviderDocker, bhruntime.ProviderPodman} {
		t.Run(string(kind), func(t *testing.T) {
			suffix := "-api-1"
			if kind == bhruntime.ProviderPodman {
				suffix = "-api"
			}
			first := bhruntime.RuntimeContainer{ID: "first-id", Name: "first" + suffix, Project: "first", Service: "api", Running: true}
			sibling := bhruntime.RuntimeContainer{ID: "sibling-id", Name: "sibling" + suffix, Project: "sibling", Service: "api", Running: true}
			stopped := sibling
			stopped.Running = false
			changedRegistry := registry
			changedRegistry.Running = false
			duplicate := first
			duplicate.ID = "different-id"
			extra := bhruntime.RuntimeContainer{ID: "broker-id", Name: "sibling-broker-1", Project: "sibling", Service: "broker", Running: true}
			for _, test := range []struct {
				name       string
				containers []bhruntime.RuntimeContainer
				wantError  bool
			}{
				{"unchanged registry and both workloads", []bhruntime.RuntimeContainer{registry, first, sibling}, false},
				{"missing baseline", []bhruntime.RuntimeContainer{first, sibling}, true},
				{"changed baseline", []bhruntime.RuntimeContainer{changedRegistry, first, sibling}, true},
				{"stopped sibling", []bhruntime.RuntimeContainer{registry, first, stopped}, true},
				{"duplicate app instead of sibling", []bhruntime.RuntimeContainer{registry, first, duplicate}, true},
				{"leftover broker", []bhruntime.RuntimeContainer{registry, first, sibling, extra}, true},
			} {
				t.Run(test.name, func(t *testing.T) {
					err := verifySharedSecretsWorkloads(kind, test.containers, baseline, "first", "sibling")
					if (err != nil) != test.wantError {
						t.Fatalf("inventory verification returned %v, want error %t", err, test.wantError)
					}
				})
			}
		})
	}
}
