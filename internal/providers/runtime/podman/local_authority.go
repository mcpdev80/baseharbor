package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Observe the same native CLI selection and environment used by this provider,
// rather than proving an alternate --remote=false engine. Podman documents
// host.serviceIsRemote and host.security.rootless in its info JSON contract:
// https://docs.podman.io/en/latest/markdown/podman-info.1.html
func (p Provider) VerifyLocalRuntimeAuthority(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	path, err := exec.LookPath("podman")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, "info", "--format", "json")
	cmd.Env = runtimeCommandEnv(path)
	data, err := cmd.Output()
	if err != nil {
		return errors.New("selected Podman engine authority could not be observed")
	}
	return verifyLocalAuthorityInfo(data)
}

func verifyLocalAuthorityInfo(data []byte) error {
	var info struct {
		Host struct {
			OS       string `json:"os"`
			Remote   *bool  `json:"serviceIsRemote"`
			Security struct {
				Rootless *bool `json:"rootless"`
			} `json:"security"`
		} `json:"host"`
	}
	if len(data) > 1<<20 || json.Unmarshal(data, &info) != nil || info.Host.OS != "linux" || info.Host.Remote == nil || *info.Host.Remote || info.Host.Security.Rootless == nil || !*info.Host.Security.Rootless {
		return errors.New("selected Podman engine is not a verified native rootless Linux authority")
	}
	return nil
}

// MachineState represents the observed state of a Podman machine.
type MachineState struct {
	Name    string `json:"Name"`
	Running bool   `json:"Running"`
	Owner   string `json:"Owner"`
}

// MachineEndpointError represents a failure in machine endpoint validation.
type MachineEndpointError struct {
	MachineName string
	Reason      string
}

func (e *MachineEndpointError) Error() string {
	return fmt.Sprintf("machine endpoint validation failed for %q: %s", e.MachineName, e.Reason)
}

// ValidateMachineEndpoint checks if the provided state corresponds to a valid machine endpoint.
// It ensures the machine is running, exists, and matches the expected ownership if specified.
func ValidateMachineEndpoint(state *MachineState, expectedOwner string) error {
	if state == nil {
		return fmt.Errorf("machine state is nil")
	}

	name := strings.TrimSpace(state.Name)
	if name == "" {
		return &MachineEndpointError{Reason: "machine name is missing"}
	}

	if !state.Running {
		return &MachineEndpointError{
			MachineName: name,
			Reason:      "machine is not running",
		}
	}

	if expectedOwner != "" {
		actualOwner := strings.TrimSpace(state.Owner)
		if actualOwner == "" {
			return &MachineEndpointError{
				MachineName: name,
				Reason:      "machine owner is unknown but ownership is required",
			}
		}
		if !strings.EqualFold(actualOwner, strings.TrimSpace(expectedOwner)) {
			return &MachineEndpointError{
				MachineName: name,
				Reason:      fmt.Sprintf("machine owner mismatch: got %q, want %q", actualOwner, expectedOwner),
			}
		}
	}

	return nil
}

// ParseMachineStates parses JSON output from `podman machine inspect` or similar commands.
// It expects a JSON array of machine objects.
func ParseMachineStates(data []byte) ([]MachineState, error) {
	var states []MachineState
	// Try to unmarshal as a single object first (podman machine inspect single)
	if err := json.Unmarshal(data, &states); err == nil {
		return states, nil
	}

	// Try as a single object
	var single MachineState
	if err := json.Unmarshal(data, &single); err != nil {
		return nil, fmt.Errorf("failed to parse machine state JSON: %w", err)
	}
	return []MachineState{single}, nil
}
