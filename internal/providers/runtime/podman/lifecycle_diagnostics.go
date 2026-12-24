package podman

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

func (p PodmanProvider) DiagnosticsProject(ctx context.Context, project, composeFile, envFile string) string {
	q, renderErr := quadletRenderProject(composeFile, envFile, project)
	return p.quadletDiagnostics(ctx, project, q, renderErr)
}

// DiagnosticsProjectFilesEnv captures the same fail-closed lifecycle
// diagnostics as DiagnosticsProject from several compose files and an explicit
// workload environment. The workload readiness failure path (card 0429-052)
// uses it before cleanup removes provider resources, so a readiness timeout
// reports container, health and Quadlet state instead of failing without
// diagnosis.
func (p PodmanProvider) DiagnosticsProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) string {
	q, renderErr := quadletRenderProjectFiles(composeFiles, environment, project, nil)
	return p.quadletDiagnostics(ctx, project, q, renderErr)
}

func (p PodmanProvider) quadletDiagnostics(ctx context.Context, project string, q QuadletProject, renderErr error) string {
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
			cmd := exec.CommandContext(ctx, p.CommandPath(), "inspect", "--format", "{{json .State.Health}}", container)
			cmd.Env = runtimeCommandEnv(p.CommandPath())
			if health, err := cmd.CombinedOutput(); err == nil && strings.TrimSpace(string(health)) != "" {
				fmt.Fprintf(&b, "Podman health %s:\n%s\n", service, strings.TrimSpace(string(health)))
			}
		}
		logs, logsErr := quadletLogs(ctx, p.CommandPath(), q, nil)
		if logsErr != nil {
			fmt.Fprintf(&b, "Quadlet logs failed: %v\n", logsErr)
		} else {
			fmt.Fprintf(&b, "Quadlet logs:\n%s\n", logs)
		}
	} else {
		fmt.Fprintf(&b, "Quadlet logs failed: %v\n", renderErr)
	}
	return strings.TrimSpace(b.String())
}
