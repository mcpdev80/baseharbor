package podman

import (
	"encoding/json"
	"fmt"
	"strings"
)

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
