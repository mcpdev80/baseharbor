package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/exposure"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestInterruptedDevelopmentExposureChecksItsOwnNativeResources(t *testing.T) {
	configureTestTarget(t)
	t.Chdir(httpsAdoptionFixture(t, false))
	manifest := application.WithWorkloadComponents(application.New("demo", "dev", false, false, false), "demo-app")
	manifest = application.WithHTTPExposure(manifest, "demo-app", "demo-app", 8080, "https")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest)
	resolved, err := resolveApplication(t.Context(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatal(err)
	}
	if err := deployment.SaveDeploymentRecord(deployment.DeploymentRecord{
		Version: deployment.DeploymentRecordVersion, Identity: resolved.DeploymentIdentity,
		Observed: deployment.ObservedDeployment{State: "failed"},
	}); err != nil {
		t.Fatal(err)
	}
	files := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
	if err := os.MkdirAll(filepath.Dir(exposure.FilesFor(files).Dir), 0700); err != nil {
		t.Fatal(err)
	}
	project := exposure.ProjectNameForRuntime(resolved.Manifest, files)
	runtime := &interruptedExposureRuntime{project: project, resources: []bhruntime.ProjectResource{
		{Kind: "container", Name: project + "-broker"},
	}}
	previous := retainedProviderRuntimeForApplication
	retainedProviderRuntimeForApplication = func(context.Context, resolvedApplication) (bhruntime.RuntimeProvider, error) {
		return runtime, nil
	}
	t.Cleanup(func() { retainedProviderRuntimeForApplication = previous })
	absent, err := interruptedDevelopmentExposureVerifiedAbsent(t.Context(), resolved)
	if err != nil || !absent || len(runtime.expected) != 2 {
		t.Fatalf("verified absent exposure alongside a broker: absent=%v expected=%v err=%v", absent, runtime.expected, err)
	}
	runtime.resources = append(runtime.resources, bhruntime.ProjectResource{
		Kind: "quadlet-unit", Name: project + "-baseharbor-internal-exposure-demo-app.container",
	})
	if absent, err := interruptedDevelopmentExposureVerifiedAbsent(t.Context(), resolved); err != nil || absent {
		t.Fatalf("exposure with a retained boot definition: absent=%v err=%v", absent, err)
	}
	runtime.inspectErr = errors.New("foreign container at the expected identity")
	if absent, err := interruptedDevelopmentExposureVerifiedAbsent(t.Context(), resolved); !errors.Is(err, runtime.inspectErr) || absent {
		t.Fatalf("ambiguous native owner accepted: absent=%v err=%v", absent, err)
	}
}

type interruptedExposureRuntime struct {
	bhruntime.RuntimeProvider
	project    string
	resources  []bhruntime.ProjectResource
	expected   []bhruntime.ProjectResource
	inspectErr error
}

func (*interruptedExposureRuntime) Kind() bhruntime.ProviderKind { return bhruntime.ProviderPodman }

func (r *interruptedExposureRuntime) InspectProjectResources(_ context.Context, _ string, expected []bhruntime.ProjectResource) ([]bhruntime.ProjectResource, error) {
	r.expected = expected
	return nil, r.inspectErr
}

func (r *interruptedExposureRuntime) ListOwnedProjectResources(_ context.Context, project string) ([]bhruntime.ProjectResource, error) {
	if project == r.project {
		return r.resources, nil
	}
	return nil, nil
}

func TestMissingExposureProjectionRequiresProtectedLocalDirectories(t *testing.T) {
	root := t.TempDir()
	runtime := filepath.Join(root, "runtime")
	providers := filepath.Join(runtime, "providers")
	caddy := filepath.Join(providers, "caddy")
	if err := os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	if missing, err := missingExposureProjection(runtime, caddy); err != nil || !missing {
		t.Fatalf("missing providers directory was not recognized: missing=%v err=%v", missing, err)
	}
	if err := os.Mkdir(providers, 0700); err != nil {
		t.Fatal(err)
	}
	if missing, err := missingExposureProjection(runtime, caddy); err != nil || !missing {
		t.Fatalf("missing Caddy projection was not recognized: missing=%v err=%v", missing, err)
	}
	if err := os.Symlink(filepath.Join(root, "foreign"), caddy); err != nil {
		t.Fatal(err)
	}
	if _, err := missingExposureProjection(runtime, caddy); err == nil {
		t.Fatal("redirected Caddy projection was treated as absent")
	}
}

type orphanExposureRuntime struct {
	resources  []bhruntime.ProjectResource
	containers []bhruntime.RuntimeContainer
	removed    []bhruntime.ProjectResource
}

func (r *orphanExposureRuntime) InspectProjectResources(_ context.Context, _ string, _ []bhruntime.ProjectResource) ([]bhruntime.ProjectResource, error) {
	return append([]bhruntime.ProjectResource{}, r.resources...), nil
}

func (r *orphanExposureRuntime) ListRuntimeContainers(context.Context) ([]bhruntime.RuntimeContainer, error) {
	return append([]bhruntime.RuntimeContainer{}, r.containers...), nil
}

func (r *orphanExposureRuntime) RetireOwnedProjectContainers(_ context.Context, project string, resources []bhruntime.ProjectResource) error {
	r.removed = append([]bhruntime.ProjectResource{}, resources...)
	wanted := map[bhruntime.ProjectResource]bool{}
	for _, resource := range resources {
		wanted[resource] = true
	}
	kept := r.resources[:0]
	for _, resource := range r.resources {
		if !wanted[resource] {
			kept = append(kept, resource)
		}
	}
	r.resources = kept
	for i := range r.containers {
		if r.containers[i].Project == project {
			r.containers[i].Running = false
		}
	}
	return nil
}

func TestRetireOrphanedExposureProjectWhenOnlyOwnedCaddyContainersRemain(t *testing.T) {
	project := "bh-demo-dev"
	container := bhruntime.ProjectResource{Kind: "container", Name: project + "-baseharbor-internal-exposure-public-1"}
	runtime := &orphanExposureRuntime{
		resources:  []bhruntime.ProjectResource{container},
		containers: []bhruntime.RuntimeContainer{{Name: container.Name, Project: project, Service: "baseharbor-internal-exposure-public", Running: true}},
	}
	removed, err := retireOrphanedExposureResources(context.Background(), runtime, project, runtime.resources)
	if err != nil || !reflect.DeepEqual(removed, []bhruntime.ProjectResource{container}) || len(runtime.resources) != 0 || !reflect.DeepEqual(runtime.removed, []bhruntime.ProjectResource{container}) {
		t.Fatalf("orphaned owned Caddy container was not safely retired: removed=%#v remaining=%#v selected=%#v err=%v", removed, runtime.resources, runtime.removed, err)
	}
}

func TestRetireOrphanedExposureProjectAcceptsVerifiedAbsence(t *testing.T) {
	removed, err := retireOrphanedExposureResources(context.Background(), nil, "bh-demo-dev", nil)
	if err != nil || len(removed) != 0 {
		t.Fatalf("empty per-app exposure projection was not accepted: %#v %v", removed, err)
	}
}

func TestRetireOrphanedExposureProjectKeepsUnrelatedResourcesAndRemovesOnlyCanonicalCaddy(t *testing.T) {
	project := "bh-demo-dev"
	caddy := bhruntime.ProjectResource{Kind: "container", Name: project + "-baseharbor-internal-exposure-public-1"}
	network := bhruntime.ProjectResource{Kind: "network", Name: project + "-observability"}
	volume := bhruntime.ProjectResource{Kind: "volume", Name: project + "-data"}
	runtime := &orphanExposureRuntime{resources: []bhruntime.ProjectResource{caddy, network, volume}}
	removed, err := retireOrphanedExposureResources(context.Background(), runtime, project, runtime.resources)
	if err != nil || !reflect.DeepEqual(removed, []bhruntime.ProjectResource{caddy}) {
		t.Fatalf("orphaned Caddy retirement failed or selected unrelated resources: removed=%#v err=%v", removed, err)
	}
	if !reflect.DeepEqual(runtime.removed, []bhruntime.ProjectResource{caddy}) || !reflect.DeepEqual(runtime.resources, []bhruntime.ProjectResource{network, volume}) {
		t.Fatalf("unrelated project resources were not preserved: removed=%#v remaining=%#v", runtime.removed, runtime.resources)
	}
}
