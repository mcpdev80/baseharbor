package podman

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuadletLogsHandlesMissingContainers(t *testing.T) {
	// Create a temporary directory for our test
	tmpDir := t.TempDir()

	// Create a fake podman command that simulates missing containers
	fakePodman := filepath.Join(tmpDir, "podman")
	err := os.WriteFile(fakePodman, []byte(`#!/bin/bash
if [[ "$1" == "logs" ]]; then
  # podman logs --tail 120 <container>
  # $1=logs, $2=--tail, $3=120, $4=<container>
  container="$4"
  if [[ "$container" == "missing-container" ]]; then
    echo "Error: no such container" >&2
    exit 1
  fi
  echo "log output for $container"
  exit 0
fi
exit 0
`), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	project := QuadletProject{
		Project: "test-project",
		Containers: map[string]string{
			"service1": "container1",
			"service2": "missing-container",
			"service3": "container3",
		},
	}

	ctx := context.Background()
	logs, err := quadletLogs(ctx, fakePodman, project, nil)

	// The function should not fail even when some containers are missing
	if err != nil {
		t.Fatalf("quadletLogs should not fail on missing containers, got: %v", err)
	}

	// Should contain logs for container1 and container3
	if !strings.Contains(logs, "log output for container1") {
		t.Errorf("expected logs for container1, got: %s", logs)
	}
	if !strings.Contains(logs, "log output for container3") {
		t.Errorf("expected logs for container3, got: %s", logs)
	}

	// Should contain error for missing-container
	if !strings.Contains(logs, "ERROR: podman logs missing-container") {
		t.Errorf("expected error message for missing-container, got: %s", logs)
	}
}

func TestQuadletLogsHandlesPartialWorkload(t *testing.T) {
	tmpDir := t.TempDir()

	fakePodman := filepath.Join(tmpDir, "podman")
	err := os.WriteFile(fakePodman, []byte(`#!/bin/bash
# podman logs --tail 120 <container>
# $1=logs, $2=--tail, $3=120, $4=<container>
echo "logs for $4"
exit 0
`), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a partial workload where some services are not in the project
	project := QuadletProject{
		Project: "test-project",
		Containers: map[string]string{
			"service1": "container1",
		},
	}

	ctx := context.Background()
	// Request logs for services that don't exist in the project
	logs, err := quadletLogs(ctx, fakePodman, project, []string{"service1", "service2", "service3"})

	if err != nil {
		t.Fatalf("quadletLogs should handle partial workloads, got: %v", err)
	}

	// Should contain logs for service1
	if !strings.Contains(logs, "logs for container1") {
		t.Errorf("expected logs for service1, got: %s", logs)
	}

	// service2 and service3 should be skipped (not in project.Containers)
	if strings.Contains(logs, "service2") || strings.Contains(logs, "service3") {
		t.Errorf("should not have entries for services not in project, got: %s", logs)
	}
}
