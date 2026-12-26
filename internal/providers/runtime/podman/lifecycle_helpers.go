package podman

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

func podmanNetworkHasActiveConsumers(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "network is being used") ||
		strings.Contains(message, "has associated containers") ||
		strings.Contains(message, "active endpoints")
}

func (p PodmanProvider) ContainerLogConfigProjectService(context.Context, string, string) (string, string, error) {
	return "", "", nil
}

func (p PodmanProvider) ProjectServiceLogDriver(ctx context.Context, project, service string) (string, error) {
	project = strings.TrimSpace(project)
	service = strings.TrimSpace(service)
	if project == "" || service == "" {
		return "", errors.New("project and service are required")
	}
	containers, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return "", err
	}
	for _, container := range containers {
		if container.Project == project && container.Service == service && container.Running {
			return "journald", nil
		}
	}
	return "", fmt.Errorf("running service %s/%s was not found", project, service)
}

func (p PodmanProvider) providerSourceFiles(workdir string, composeFiles []string) ([]string, error) {
	return quadletResolveComposeFiles(workdir, composeFiles)
}

func (p PodmanProvider) workdirFor(composeFile string) string {
	if strings.TrimSpace(composeFile) == "" {
		return ""
	}
	return filepath.Dir(composeFile)
}

// DiagnosticsProjectFilesEnv captures the same fail-closed lifecycle
// diagnostics as DiagnosticsProject from several compose files and an explicit
// workload environment. The workload readiness failure path (card 0429-052)
// uses it before cleanup removes provider resources, so a readiness timeout
// reports container, health and Quadlet state instead of failing without
// diagnosis.
func (p PodmanProvider) DiagnosticsProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) string {
	resolved, resolveErr := quadletResolveComposeFiles(workdir, composeFiles)
	if resolveErr != nil {
		return p.quadletDiagnostics(ctx, project, QuadletProject{}, resolveErr)
	}
	q, renderErr := quadletRenderProjectFiles(resolved, environment, project, nil)
	return p.quadletDiagnostics(ctx, project, q, renderErr)
}

// quadletDiagnostics assembles the shared fail-closed diagnostic block from an
// already-rendered Quadlet project: container status, per-unit systemctl state,
// per-container health and recent logs. DiagnosticsProject and
// DiagnosticsProjectFilesEnv both funnel through it so the single-file and
// multi-file workload paths report identical structure.
func (p PodmanProvider) quadletDiagnostics(ctx context.Context, project string, q QuadletProject, renderErr error) string {
	ctx = p.quadletContext(ctx)
	status, statusErr := p.StatusProject(ctx, project, "", "")
	var b strings.Builder
	if renderErr != nil {
		fmt.Fprintf(&b, "Quadlet render failed: %v\n", renderErr)
	}
	if statusErr != nil {
		fmt.Fprintf(&b, "Quadlet status failed: %v\n", statusErr)
	} else {
		fmt.Fprintf(&b, "Quadlet status:\n%s\n", status)
	}
	if renderErr == nil {
		units := make([]string, 0, len(q.ServiceUnits))
		for _, unit := range q.ServiceUnits {
			units = append(units, unit)
		}
		sort.Strings(units)
		for _, unit := range units {
			unitStatus, _ := quadletSystemctlCombined(ctx, "status", "--no-pager", "--full", unit)
			if strings.TrimSpace(unitStatus) != "" {
				fmt.Fprintf(&b, "Quadlet unit %s:\n%s\n", unit, strings.TrimSpace(unitStatus))
			}
		}
		services := make([]string, 0, len(q.Containers))
		for service := range q.Containers {
			services = append(services, service)
		}
		sort.Strings(services)
		for _, service := range services {
			container := q.Containers[service]
			cmd := podmanRuntimeCommand(ctx, p.CommandPath(), "inspect", "--format", "{{json .State.Health}}", container)
			cmd.Env = runtimeCommandEnv(p.CommandPath())
			if health, err := cmd.CombinedOutput(); err == nil && strings.TrimSpace(string(health)) != "" {
				fmt.Fprintf(&b, "Podman health %s:\n%s\n", service, strings.TrimSpace(string(health)))
			}
		}
		// Diagnostic collection is best-effort by contract: one missing
		// container or failing podman logs call must not discard the logs of
		// the remaining services. The regular fail-closed quadletLogs contract
		// stays untouched for LogsProject/LogsProjectFilesEnv callers.
		if logs := quadletLogsBestEffort(ctx, p.CommandPath(), q, nil); strings.TrimSpace(logs) != "" {
			fmt.Fprintf(&b, "Quadlet logs:\n%s\n", logs)
		}
	} else {
		fmt.Fprintf(&b, "Quadlet logs failed: %v\n", renderErr)
	}
	return strings.TrimSpace(b.String())
}
