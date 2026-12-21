//go:build darwin

package podman

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// TestDarwinMachineOwnership exercises the Darwin-specific machine ownership validation
// using the hostplatformtest conformance checks.
func TestDarwinMachineOwnership(t *testing.T) {
	// Create a validator that simulates Darwin machine ownership checks
	validator := func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, usePrivilegedFallback func()) error {
		if observed == nil {
			return hostplatform.NewUnsupported(
				"machine.validate",
				"platform ownership is unknown",
				"verify the target binding and endpoint ownership",
				"reselect the intended endpoint and verify its provenance before retrying",
			)
		}

		if observed.PlatformID() == "" {
			return hostplatform.NewUnsupported(
				"machine.validate",
				"platform ownership is unknown",
				"verify the target binding and endpoint ownership",
				"reselect the intended endpoint and verify its provenance before retrying",
			)
		}

		if expectedID != "" && observed.PlatformID() != expectedID {
			return hostplatform.NewUnsupported(
				"machine.validate",
				"platform identity mismatch",
				"verify the target binding and endpoint ownership",
				"reselect the intended endpoint and verify its provenance before retrying",
			)
		}

		useEndpoint()
		return nil
	}

	// Run the standard conformance checks
	hostplatformtest.CheckEndpointOwnership(t, validator)
}

// TestDarwinMachineEndpointValidation tests machine endpoint validation on Darwin
// with various states including running, stopped, and ownership mismatches.
func TestDarwinMachineEndpointValidation(t *testing.T) {
	tests := []struct {
		name          string
		state         *MachineState
		expectedOwner string
		wantErr       bool
		errType       string
	}{
		{
			name:          "valid running machine",
			state:         &MachineState{Name: "darwin-vm-01", Running: true, Owner: "user1"},
			expectedOwner: "user1",
			wantErr:       false,
		},
		{
			name:          "stopped machine on darwin",
			state:         &MachineState{Name: "darwin-vm-01", Running: false, Owner: "user1"},
			expectedOwner: "user1",
			wantErr:       true,
			errType:       "MachineEndpointError",
		},
		{
			name:          "ownership mismatch",
			state:         &MachineState{Name: "darwin-vm-01", Running: true, Owner: "user2"},
			expectedOwner: "user1",
			wantErr:       true,
			errType:       "MachineEndpointError",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateMachineEndpoint(tt.state, tt.expectedOwner)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateMachineEndpoint() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && err != nil {
				// Verify it's a MachineEndpointError
				if _, ok := err.(*MachineEndpointError); !ok {
					t.Errorf("expected *MachineEndpointError, got %T", err)
				}
			}
		})
	}
}

// TestDarwinUnsupportedError verifies that Darwin-specific errors are properly typed
// and provide actionable diagnostics.
func TestDarwinUnsupportedError(t *testing.T) {
	err := hostplatform.NewUnsupported(
		"machine.endpoint.validate",
		"darwin machine not running",
		"start the machine with podman machine start",
		"verify machine status and retry the operation",
	)

	hostplatformtest.CheckUnsupported(t, err)
}
