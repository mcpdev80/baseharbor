package metrics

import (
	"context"
	"fmt"
)

// reloadMembers sends SIGHUP to each Prometheus member container to reload
// its configuration without restarting the process. This avoids the HTTP
// lifecycle endpoint dependency and works with both Docker and rootless
// Podman.
func (r *runtimePrometheusRealization) reloadMembers(ctx context.Context, files ProviderFiles, placement Placement) error {
	if placement.Members == 0 {
		return nil
	}

	// Determine the compose service name for the Prometheus member.
	// The service is named "prometheus" in the compose file.
	serviceName := ProviderService

	// Send SIGHUP to the Prometheus process inside the container.
	// The kill command with -HUP sends the SIGHUP signal.
	// We use sh -c to ensure the signal is sent to the main process.
	_, err := r.runtime.ExecProject(
		ctx,
		placement.Project,
		files.Compose,
		files.Env,
		serviceName,
		"sh", "-c", "kill -HUP 1",
	)
	if err != nil {
		return fmt.Errorf("reload Prometheus members via SIGHUP: %w", err)
	}

	// Verify the reload was successful by checking the Prometheus logs
	// or waiting briefly for the configuration to be reloaded.
	// For now, we assume success if the exec command succeeded.
	// In a production implementation, we might want to:
	// 1. Check the container logs for "Reloaded file" messages
	// 2. Query the /-/ready endpoint to ensure Prometheus is still healthy
	// 3. Verify the configuration was actually reloaded

	return nil
}
