package podman

import (
	"context"
	"fmt"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// LinuxMemoryProbe measures the Linux guest of the verified local Machine
// selected by this provider.
func (p Provider) LinuxMemoryProbe(ctx context.Context) ([]byte, error) {
	if p.machine == nil || p.executor == nil {
		return nil, machineAuthorityError("no verified local Podman Machine is bound")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// The Machine executor revalidates the original host-side binding before
	// entering the guest. Keep the measurement only if the binding still
	// identifies the same running guest when the command returns.
	out, err := p.executor.RunCommand(ctx, "/bin/sh", []string{"-c", hostplatform.LinuxGuestMemoryProbeScript}, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("observe memory in the selected Podman Machine: %w", err)
	}
	if _, err := p.machine.observe(ctx); err != nil {
		return nil, err
	}
	return []byte(out), nil
}
