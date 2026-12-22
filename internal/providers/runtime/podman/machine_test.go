package podman

import (
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

func validMachineState() *MachineState {
	return &MachineState{
		Name:     "podman-machine-01",
		Running:  true,
		Owner:    "user1",
		Endpoint: "unix:///run/user/1000/podman/machine-01.sock",
		Socket:   "/run/user/1000/podman/machine-01.sock",
	}
}

func validMachineBinding() MachineEndpointBinding {
	return MachineEndpointBinding{
		MachineName: "podman-machine-01",
		Owner:       "user1",
		Endpoint:    "unix:///run/user/1000/podman/machine-01.sock",
		Socket:      "/run/user/1000/podman/machine-01.sock",
	}
}

func TestValidateMachineEndpoint(t *testing.T) {
	tests := []struct {
		name        string
		state       *MachineState
		binding     MachineEndpointBinding
		wantErr     bool
		errContains string
	}{
		{
			name:    "valid running machine",
			state:   validMachineState(),
			binding: validMachineBinding(),
		},
		{
			name: "valid running machine case insensitive owner",
			state: func() *MachineState {
				s := validMachineState()
				s.Owner = "User1"
				return s
			}(),
			binding: validMachineBinding(),
		},
		{
			name:        "nil state",
			state:       nil,
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "machine state is nil",
		},
		{
			name: "missing machine name",
			state: func() *MachineState {
				s := validMachineState()
				s.Name = "   "
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "machine state has no name",
		},
		{
			name:        "missing machine binding",
			state:       validMachineState(),
			binding:     MachineEndpointBinding{},
			wantErr:     true,
			errContains: "has no selected binding",
		},
		{
			name: "machine does not match the selected machine",
			state: func() *MachineState {
				s := validMachineState()
				s.Name = "podman-machine-02"
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "does not match the selected machine",
		},
		{
			name: "stopped machine",
			state: func() *MachineState {
				s := validMachineState()
				s.Running = false
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "is not running",
		},
		{
			name: "unknown owner",
			state: func() *MachineState {
				s := validMachineState()
				s.Owner = ""
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "has unknown ownership",
		},
		{
			name: "missing selected owner",
			state: func() *MachineState {
				s := validMachineState()
				s.Owner = "User1"
				return s
			}(),
			binding: func() MachineEndpointBinding {
				b := validMachineBinding()
				b.Owner = ""
				return b
			}(),
			wantErr:     true,
			errContains: "has no selected ownership",
		},
		{
			name: "mismatched owner",
			state: func() *MachineState {
				s := validMachineState()
				s.Owner = "user2"
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "instead of the selected owner",
		},
		{
			name: "missing endpoint",
			state: func() *MachineState {
				s := validMachineState()
				s.Endpoint = ""
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "has no endpoint",
		},
		{
			name:  "missing selected endpoint",
			state: validMachineState(),
			binding: func() MachineEndpointBinding {
				b := validMachineBinding()
				b.Endpoint = ""
				return b
			}(),
			wantErr:     true,
			errContains: "has no selected endpoint",
		},
		{
			name: "divergent endpoint",
			state: func() *MachineState {
				s := validMachineState()
				s.Endpoint = "unix:///run/user/1000/podman/other.sock"
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "does not match the selected endpoint",
		},
		{
			name: "missing socket",
			state: func() *MachineState {
				s := validMachineState()
				s.Socket = ""
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "has no socket",
		},
		{
			name:  "missing selected socket",
			state: validMachineState(),
			binding: func() MachineEndpointBinding {
				b := validMachineBinding()
				b.Socket = ""
				return b
			}(),
			wantErr:     true,
			errContains: "has no selected socket",
		},
		{
			name: "divergent socket",
			state: func() *MachineState {
				s := validMachineState()
				s.Socket = "/run/user/1000/podman/other.sock"
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "does not match the selected socket",
		},
		{
			name: "rootful machine is rejected",
			state: func() *MachineState {
				s := validMachineState()
				s.Rootful = true
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "rootful",
		},
		{
			name: "shared machine is rejected",
			state: func() *MachineState {
				s := validMachineState()
				s.Shared = true
				return s
			}(),
			binding:     validMachineBinding(),
			wantErr:     true,
			errContains: "shares its socket",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateMachineEndpoint(tt.state, tt.binding)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateMachineEndpoint() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				return
			}
			// Every rejection must be the typed machine endpoint diagnosis.
			var unsupported *hostplatform.Unsupported
			if !errors.As(err, &unsupported) {
				t.Fatalf("ValidateMachineEndpoint() error = %T, want *hostplatform.Unsupported", err)
			}
			if unsupported.CapabilityName != machineEndpointCapability {
				t.Errorf("capability = %q, want %q", unsupported.CapabilityName, machineEndpointCapability)
			}
			if !strings.Contains(err.Error(), tt.errContains) {
				t.Errorf("ValidateMachineEndpoint() error = %v, should contain %v", err, tt.errContains)
			}
		})
	}
}

func TestParseMachineStates(t *testing.T) {
	validJSON := `[{"Name": "machine1", "Running": true, "Owner": "user1", "Endpoint": "unix:///machine1.sock", "Socket": "/run/user/1000/machine1.sock"}, {"Name": "machine2", "Running": false, "Owner": "user2", "Endpoint": "unix:///machine2.sock", "Socket": "/run/user/1000/machine2.sock", "Rootful": true, "Shared": true}]`
	states, err := ParseMachineStates([]byte(validJSON))
	if err != nil {
		t.Fatalf("ParseMachineStates() unexpected error: %v", err)
	}
	if len(states) != 2 {
		t.Fatalf("ParseMachineStates() got %d states, want 2", len(states))
	}
	if states[0].Name != "machine1" || !states[0].Running || states[0].Owner != "user1" {
		t.Errorf("ParseMachineStates() states[0] = %+v, want machine1 running owned by user1", states[0])
	}
	if states[0].Endpoint != "unix:///machine1.sock" || states[0].Socket != "/run/user/1000/machine1.sock" {
		t.Errorf("ParseMachineStates() states[0] endpoint/socket = %+v, want the observed endpoint and socket", states[0])
	}
	if !states[1].Rootful || !states[1].Shared {
		t.Errorf("ParseMachineStates() states[1] sharing = rootful %v shared %v, want true true", states[1].Rootful, states[1].Shared)
	}

	singleJSON := `{"Name": "single", "Running": true, "Owner": "user1", "Endpoint": "unix:///single.sock", "Socket": "/run/user/1000/single.sock", "Rootful": false, "Shared": false}`
	states, err = ParseMachineStates([]byte(singleJSON))
	if err != nil {
		t.Fatalf("ParseMachineStates() unexpected error: %v", err)
	}
	if len(states) != 1 {
		t.Fatalf("ParseMachineStates() got %d states, want 1", len(states))
	}
	if states[0].Name != "single" || states[0].Endpoint != "unix:///single.sock" || states[0].Socket != "/run/user/1000/single.sock" {
		t.Errorf("ParseMachineStates() states[0] = %+v, want the single inspected machine", states[0])
	}

	// An engine without machines observes a valid empty list.
	emptyJSON := `[]`
	states, err = ParseMachineStates([]byte(emptyJSON))
	if err != nil {
		t.Fatalf("ParseMachineStates() unexpected error for empty list: %v", err)
	}
	if len(states) != 0 {
		t.Errorf("ParseMachineStates() got %d states, want 0", len(states))
	}

	invalidJSON := `not json`
	if _, err = ParseMachineStates([]byte(invalidJSON)); err == nil {
		t.Error("ParseMachineStates() expected error for invalid JSON, got nil")
	}
	if _, err = ParseMachineStates([]byte("")); err == nil {
		t.Error("ParseMachineStates() expected error for empty data, got nil")
	}
}
