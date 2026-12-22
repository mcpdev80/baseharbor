//go:build darwin

package darwin_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
	"github.com/mcpdev80/baseharbor/internal/providers/runtime/podman"
)

// darwinFixtureOwner is the verified local user of the Darwin conformance
// fixtures.
const darwinFixtureOwner = "darwin-user"

// darwinMachineFixture derives the observed machine state from the
// conformance identity: the machine identity is the platform identity the
// engine reports, and a real observation fills the remaining fields from the
// selected engine. An empty identity means the engine could not attribute a
// machine, which the real validation must reject.
func darwinMachineFixture(observed hostplatform.PlatformIdentity) *podman.MachineState {
	id := ""
	if observed != nil {
		id = strings.TrimSpace(observed.PlatformID())
	}
	if id == "" {
		return &podman.MachineState{}
	}
	return &podman.MachineState{
		Name:     id,
		Running:  true,
		Owner:    darwinFixtureOwner,
		Endpoint: "machine://" + id,
		Socket:   "/run/user/501/podman/machine/" + id + "/api.sock",
	}
}

// darwinMachineBinding derives the expected binding from the conformance
// identity the same way a selected Target binding would: the empty identity
// is the missing binding the real validation must reject.
func darwinMachineBinding(expectedID string) podman.MachineEndpointBinding {
	id := strings.TrimSpace(expectedID)
	if id == "" {
		return podman.MachineEndpointBinding{}
	}
	return podman.MachineEndpointBinding{
		MachineName: id,
		Owner:       darwinFixtureOwner,
		Endpoint:    "machine://" + id,
		Socket:      "/run/user/501/podman/machine/" + id + "/api.sock",
	}
}

// TestDarwinMachineOwnership exercises the shared endpoint ownership contract
// against the real Podman machine endpoint check: the conformance identities
// are validated by podman.ValidateMachineEndpoint, the acceptance point wired into
// the provider authority path. A verified machine is accepted and used; an
// unknown, missing or mismatched machine binding fails with typed
// *hostplatform.Unsupported diagnostics instead of a privileged fallback.
func TestDarwinMachineOwnership(t *testing.T) {
	hostplatformtest.CheckEndpointOwnership(t, func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, _ func()) error {
		if err := podman.ValidateMachineEndpoint(darwinMachineFixture(observed), darwinMachineBinding(expectedID)); err != nil {
			return err
		}
		useEndpoint()
		return nil
	})
}

// TestDarwinMachineEndpointValidation tests the Darwin machine endpoint
// acceptance point with fixture states covering running machines, stopped
// machines, ownership mismatches, missing or divergent endpoints and sockets,
// and unsafe rootful/shared machines.
func TestDarwinMachineEndpointValidation(t *testing.T) {
	darwinState := func() *podman.MachineState {
		return &podman.MachineState{
			Name:     "darwin-vm-01",
			Running:  true,
			Owner:    darwinFixtureOwner,
			Endpoint: "machine://darwin-vm-01",
			Socket:   "/run/user/501/podman/machine/darwin-vm-01/api.sock",
		}
	}
	darwinBinding := func() podman.MachineEndpointBinding {
		return podman.MachineEndpointBinding{
			MachineName: "darwin-vm-01",
			Owner:       darwinFixtureOwner,
			Endpoint:    "machine://darwin-vm-01",
			Socket:      "/run/user/501/podman/machine/darwin-vm-01/api.sock",
		}
	}
	tests := []struct {
		name        string
		state       *podman.MachineState
		binding     podman.MachineEndpointBinding
		wantErr     bool
		errContains string
	}{
		{
			name:    "valid running darwin machine",
			state:   darwinState(),
			binding: darwinBinding(),
		},
		{
			name: "stopped machine on darwin",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Running = false
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "is not running",
		},
		{
			name: "ownership mismatch",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Owner = "other-user"
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "instead of the selected owner",
		},
		{
			name: "unknown ownership on darwin",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Owner = ""
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "has unknown ownership",
		},
		{
			name: "missing endpoint on darwin",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Endpoint = ""
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "has no endpoint",
		},
		{
			name: "divergent endpoint on darwin",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Endpoint = "machine://other-vm"
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "does not match the selected endpoint",
		},
		{
			name: "missing socket on darwin",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Socket = ""
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "has no socket",
		},
		{
			name: "divergent socket on darwin",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Socket = "/run/user/501/podman/machine/other-vm/api.sock"
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "does not match the selected socket",
		},
		{
			name: "rootful machine on darwin is rejected",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Rootful = true
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "rootful",
		},
		{
			name: "shared machine on darwin is rejected",
			state: func() *podman.MachineState {
				s := darwinState()
				s.Shared = true
				return s
			}(),
			binding:     darwinBinding(),
			wantErr:     true,
			errContains: "shares its socket",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := podman.ValidateMachineEndpoint(tt.state, tt.binding)
			if (err != nil) != tt.wantErr {
				t.Fatalf("podman.ValidateMachineEndpoint() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				return
			}
			if !strings.Contains(err.Error(), tt.errContains) {
				t.Errorf("podman.ValidateMachineEndpoint() error = %v, should contain %v", err, tt.errContains)
			}
		})
	}
}

// TestDarwinUnsupportedError verifies that every Darwin machine endpoint
// rejection is the typed machine endpoint diagnosis with actionable guidance.
func TestDarwinUnsupportedError(t *testing.T) {
	full := func() *podman.MachineState {
		return &podman.MachineState{
			Name:     "darwin-vm-01",
			Running:  true,
			Owner:    darwinFixtureOwner,
			Endpoint: "machine://darwin-vm-01",
			Socket:   "/run/user/501/podman/machine/darwin-vm-01/api.sock",
		}
	}
	stopped := full()
	stopped.Running = false
	rootful := full()
	rootful.Rootful = true
	shared := full()
	shared.Shared = true
	binding := podman.MachineEndpointBinding{
		MachineName: "darwin-vm-01",
		Owner:       darwinFixtureOwner,
		Endpoint:    "machine://darwin-vm-01",
		Socket:      "/run/user/501/podman/machine/darwin-vm-01/api.sock",
	}
	for _, state := range []*podman.MachineState{stopped, rootful, shared} {
		err := podman.ValidateMachineEndpoint(state, binding)
		if err == nil {
			t.Fatal("darwin machine rejection: expected an error, got nil")
		}
		var unsupported *hostplatform.Unsupported
		if !errors.As(err, &unsupported) {
			t.Fatalf("darwin machine rejection = %T, want *hostplatform.Unsupported", err)
		}
		hostplatformtest.CheckUnsupported(t, err)
	}
}
