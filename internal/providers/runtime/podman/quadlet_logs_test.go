package podman

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Card 0429-052 reviewer regression: quadletLogs is the regular fail-closed
// log contract of LogsProject/LogsProjectFilesEnv. Best-effort collection is
// exclusive to the quadletDiagnostics diagnostic path and must not leak into
// the regular callers.

func fakeQuadletPodmanLogs(t *testing.T, script string) string {
	t.Helper()
	fakePodman := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(fakePodman, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return fakePodman
}

func TestQuadletLogsFailsClosedOnMissingContainer(t *testing.T) {
	fakePodman := fakeQuadletPodmanLogs(t, `#!/bin/bash
echo "logs for $4"
`)
	project := QuadletProject{
		Project:    "test-project",
		Containers: map[string]string{"service1": "container1"},
	}
	logs, err := quadletLogs(context.Background(), fakePodman, project, []string{"service1", "service2"})
	if err == nil {
		t.Fatalf("quadletLogs must fail for a service outside the project, got logs %q", logs)
	}
	if !strings.Contains(err.Error(), `Quadlet service "service2" is not part of project test-project`) {
		t.Fatalf("unexpected missing-container error: %v", err)
	}
	if logs != "" {
		t.Fatalf("fail-closed contract must not return partial logs, got %q", logs)
	}
}

func TestQuadletLogsFailsClosedOnLogsError(t *testing.T) {
	fakePodman := fakeQuadletPodmanLogs(t, `#!/bin/bash
if [[ "$4" == "missing-container" ]]; then
  echo "Error: no such container" >&2
  exit 1
fi
echo "log output for $4"
`)
	project := QuadletProject{
		Project: "test-project",
		Containers: map[string]string{
			"service1": "container1",
			"service2": "missing-container",
		},
	}
	logs, err := quadletLogs(context.Background(), fakePodman, project, nil)
	if err == nil {
		t.Fatalf("quadletLogs must propagate podman logs failures, got logs %q", logs)
	}
	if !strings.Contains(err.Error(), "podman logs missing-container") || !strings.Contains(err.Error(), "no such container") {
		t.Fatalf("unexpected logs error contract: %v", err)
	}
}

func TestQuadletLogsBestEffortKeepsDiagnosticCollection(t *testing.T) {
	fakePodman := fakeQuadletPodmanLogs(t, `#!/bin/bash
if [[ "$4" == "missing-container" ]]; then
  echo "Error: no such container" >&2
  exit 1
fi
echo "log output for $4"
`)
	project := QuadletProject{
		Project: "test-project",
		Containers: map[string]string{
			"service1": "container1",
			"service2": "missing-container",
			"service3": "container3",
		},
	}
	logs := quadletLogsBestEffort(context.Background(), fakePodman, project, nil)
	if !strings.Contains(logs, "log output for container1") || !strings.Contains(logs, "log output for container3") {
		t.Fatalf("best-effort diagnostics lost surviving service logs: %s", logs)
	}
	if !strings.Contains(logs, "ERROR: podman logs missing-container") {
		t.Fatalf("best-effort diagnostics must report the failed container inline: %s", logs)
	}
}

func TestQuadletLogsBestEffortReportsPartialWorkload(t *testing.T) {
	fakePodman := fakeQuadletPodmanLogs(t, `#!/bin/bash
echo "logs for $4"
`)
	project := QuadletProject{
		Project:    "test-project",
		Containers: map[string]string{"service1": "container1"},
	}
	logs := quadletLogsBestEffort(context.Background(), fakePodman, project, []string{"service1", "service2"})
	if !strings.Contains(logs, "logs for container1") {
		t.Fatalf("best-effort diagnostics lost the present service: %s", logs)
	}
	if !strings.Contains(logs, `ERROR: service "service2" is not part of project "test-project"`) {
		t.Fatalf("best-effort diagnostics must report the missing service inline: %s", logs)
	}
}
