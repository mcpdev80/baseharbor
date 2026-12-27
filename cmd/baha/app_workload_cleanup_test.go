package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
)

func TestVerifyRepositoryWorkloadCleanupAllowsPreservedNetworks(t *testing.T) {
	if err := verifyRepositoryWorkloadCleanup([]bhruntime.ProjectResource{
		{Kind: "network", Name: "observability"},
	}); err != nil {
		t.Fatalf("preserved network rejected: %v", err)
	}
}

func TestVerifyRepositoryWorkloadCleanupRejectsRemainingContainers(t *testing.T) {
	if err := verifyRepositoryWorkloadCleanup([]bhruntime.ProjectResource{
		{Kind: "container", Name: "demo-app"},
	}); err == nil {
		t.Fatal("remaining workload container was accepted")
	}
}

func TestApplicationDestroyVerifiesBrokerObservabilityNetworkRemoval(t *testing.T) {
	m := application.New("example", "dev", false, false, true)
	files := application.RuntimeFiles{Dir: t.TempDir(), Namespace: "selected"}
	for _, name := range []string{"broker.compose.yaml", "broker-image"} {
		if err := os.WriteFile(filepath.Join(files.Dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	project := runtimebroker.ProjectNameForRuntime(m, files)
	network := bhruntime.ProjectResource{Kind: "network", Name: runtimebroker.ObservabilityNetworkNameForRuntime(m, files)}
	for _, attached := range []bool{false, true} {
		runtime := &brokerNetworkDestroyRuntime{t: t, project: project, network: network, present: true, attached: attached}
		execution := &applicationDestroyExecution{manifest: m, files: files, compose: runtime}
		if err := execution.inventoryBrokerObservabilityNetwork(t.Context()); err != nil {
			t.Fatal(err)
		}
		err := execution.removeBrokerObservabilityNetwork(t.Context())
		if (err != nil) != attached || runtime.present != attached || runtime.removals != 1 {
			t.Fatalf("attached=%v: network still present=%v, removals=%d, error=%v", attached, runtime.present, runtime.removals, err)
		}
		if !attached {
			if err := execution.inventoryBrokerObservabilityNetwork(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := execution.removeBrokerObservabilityNetwork(t.Context()); err != nil || runtime.removals != 1 {
				t.Fatalf("already absent network attempted removal again: removals=%d, error=%v", runtime.removals, err)
			}
		}
	}
}

type brokerNetworkDestroyRuntime struct {
	bhruntime.RuntimeProvider
	t        *testing.T
	project  string
	network  bhruntime.ProjectResource
	present  bool
	attached bool
	removals int
}

func (r *brokerNetworkDestroyRuntime) InspectProjectResources(_ context.Context, project string, resources []bhruntime.ProjectResource) ([]bhruntime.ProjectResource, error) {
	r.checkSelection(project, resources)
	if !r.present {
		return nil, nil
	}
	return resources, nil
}

func (r *brokerNetworkDestroyRuntime) DestroyOwnedProjectResources(_ context.Context, project string, resources []bhruntime.ProjectResource) error {
	r.checkSelection(project, resources)
	r.removals++
	r.present = r.attached
	return nil
}

func (r *brokerNetworkDestroyRuntime) checkSelection(project string, resources []bhruntime.ProjectResource) {
	r.t.Helper()
	if project != r.project || !slices.Equal(resources, []bhruntime.ProjectResource{r.network}) {
		r.t.Fatalf("unexpected broker cleanup scope: %s %v", project, resources)
	}
}
