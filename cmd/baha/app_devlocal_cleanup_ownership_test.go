package main

import (
	"bytes"
	"strings"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestDevLocalCleanupExclusiveSelectionPreservesForeignResources proves the
// ownership negative of the exclusive Dev-Local cleanup (card 0429-004): the
// destroy selection removes only resources exclusively owned by the
// application, while foreign containers, foreign data volumes, shared volumes
// and volumes with unverified ownership on the shared local engine are
// preserved. This mirrors the documented promise that removing one Dev-Local
// application leaves other applications and Target services untouched.
func TestDevLocalCleanupExclusiveSelectionPreservesForeignResources(t *testing.T) {
	const target = "devlocal"
	appProject := bhruntime.ApplicationProjectName(target, "myapp", "dev")
	sharedProject := bhruntime.SharedProjectName(target)

	// Containers on the shared local engine: the application's own workload,
	// the target-wide shared Core, a foreign application and an unrelated
	// owner. Only the target-owned projects may enter the cleanup selection.
	containers := []bhruntime.RuntimeContainer{
		{Name: appProject + "-app-1", Project: appProject, Service: "app"},
		{Name: sharedProject + "-postgres-1", Project: sharedProject, Service: "postgres"},
		{Name: "bh-other-myapp-dev-app-1", Project: "bh-other-myapp-dev", Service: "app"},
		{Name: "unrelated-1", Project: "someone-elses-project", Service: "x"},
	}
	owned := targetOwnedRuntimeContainers(target, containers)
	if len(owned) != 2 {
		t.Fatalf("owned containers = %d (%#v), want 2 (application workload + shared Core)", len(owned), owned)
	}
	for _, c := range owned {
		if c.Project != appProject && c.Project != sharedProject {
			t.Fatalf("cleanup selection included a foreign project %q", c.Project)
		}
	}

	// Data volumes: exclusively owned by the application versus foreign,
	// shared or unverified ownership, which must all be preserved.
	volumes := []bhruntime.RepositoryVolume{
		{Name: "devlocal-myapp-data", Project: appProject},
		{Name: "foreign-data", Project: "bh-other-myapp-dev"},
		{Name: "shared-data", Project: appProject, Shared: true, Reason: "shared consumer"},
		{Name: "orphan-data", Reason: "mounted volume without verified ownership"},
	}
	selected := exclusivelyOwnedRepositoryVolumes(volumes, appProject)
	if len(selected) != 1 || selected[0].Kind != "volume" || selected[0].Name != "devlocal-myapp-data" {
		t.Fatalf("exclusive volume selection = %+v, want only devlocal-myapp-data", selected)
	}

	// The operator-facing destroy report must name every preserved volume so
	// foreign and unverified data is never removed silently.
	var out bytes.Buffer
	renderRepositoryDestroyVolumes(&out, volumes, appProject)
	report := out.String()
	if !strings.Contains(report, "delete data volume: devlocal-myapp-data") {
		t.Errorf("destroy report misses the exclusively owned volume:\n%s", report)
	}
	for _, preserved := range []string{"foreign-data", "shared-data", "orphan-data"} {
		if !strings.Contains(report, "preserve volume: "+preserved) {
			t.Errorf("destroy report does not preserve %q:\n%s", preserved, report)
		}
	}
	for _, foreign := range []string{"foreign-data", "shared-data", "orphan-data"} {
		if strings.Contains(report, "delete data volume: "+foreign) {
			t.Errorf("destroy report marks preserved volume %q for deletion:\n%s", foreign, report)
		}
	}
}
