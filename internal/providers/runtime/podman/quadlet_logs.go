package podman

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

// quadletLogs is the regular, fail-closed log contract used by LogsProject and
// LogsProjectFilesEnv: a requested service that is not part of the rendered
// project, or a failing podman logs invocation, is an error for the caller.
// Diagnostic collection must not relax this contract; the best-effort
// behaviour lives exclusively in quadletLogsBestEffort for quadletDiagnostics.
func quadletLogs(ctx context.Context, runtimeCommand string, project QuadletProject, services []string) (string, error) {
	if len(services) == 0 {
		for service := range project.Containers {
			services = append(services, service)
		}
	}
	sort.Strings(services)
	var result strings.Builder
	for _, service := range services {
		container, ok := project.Containers[service]
		if !ok {
			return "", fmt.Errorf("Quadlet service %q is not part of project %s", service, project.Project)
		}
		cmd := exec.CommandContext(ctx, runtimeCommand, "logs", "--tail", "120", container)
		cmd.Env = runtimeCommandEnv(runtimeCommand)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return result.String(), fmt.Errorf("podman logs %s: %s", container, strings.TrimSpace(stderr.String()))
		}
		if result.Len() > 0 {
			result.WriteByte('\n')
		}
		fmt.Fprintf(&result, "==> %s <==\n%s", service, stdout.String())
	}
	return result.String(), nil
}

// quadletLogsBestEffort is the diagnostic-only counterpart of quadletLogs for
// quadletDiagnostics: it never fails the whole diagnostic because one service
// is missing or one podman logs invocation fails. Missing containers are
// reported inline and collection continues, so the fail-closed lifecycle
// diagnostics still carry every observable service log before cleanup.
func quadletLogsBestEffort(ctx context.Context, runtimeCommand string, project QuadletProject, services []string) string {
	if len(services) == 0 {
		for service := range project.Containers {
			services = append(services, service)
		}
	}
	sort.Strings(services)
	var result strings.Builder
	for _, service := range services {
		container, ok := project.Containers[service]
		if !ok {
			if result.Len() > 0 {
				result.WriteByte('\n')
			}
			fmt.Fprintf(&result, "==> %s <==\nERROR: service %q is not part of project %q", service, service, project.Project)
			continue
		}
		cmd := exec.CommandContext(ctx, runtimeCommand, "logs", "--tail", "120", container)
		cmd.Env = runtimeCommandEnv(runtimeCommand)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			if result.Len() > 0 {
				result.WriteByte('\n')
			}
			fmt.Fprintf(&result, "==> %s <==\nERROR: podman logs %s: %s", service, container, strings.TrimSpace(stderr.String()))
			continue
		}
		if result.Len() > 0 {
			result.WriteByte('\n')
		}
		fmt.Fprintf(&result, "==> %s <==\n%s", service, stdout.String())
	}
	return result.String()
}
