package podman

import (
	"testing"
)

func TestValidateMachineEndpoint(t *testing.T) {
	tests := []struct {
		name          string
		state         *MachineState
		expectedOwner string
		wantErr       bool
		errContains   string
	}{
		{
			name:          "valid running machine",
			state:         &MachineState{Name: "podman-machine-01", Running: true, Owner: "user1"},
			expectedOwner: "user1",
			wantErr:       false,
		},
		{
			name:          "valid running machine case insensitive owner",
			state:         &MachineState{Name: "podman-machine-01", Running: true, Owner: "User1"},
			expectedOwner: "user1",
			wantErr:       false,
		},
		{
			name:          "nil state",
			state:         nil,
			expectedOwner: "user1",
			wantErr:       true,
			errContains:   "machine state is nil",
		},
		{
			name:          "missing machine name",
			state:         &MachineState{Name: "", Running: true, Owner: "user1"},
			expectedOwner: "user1",
			wantErr:       true,
			errContains:   "machine name is missing",
		},
		{
			name:          "stopped machine",
			state:         &MachineState{Name: "podman-machine-01", Running: false, Owner: "user1"},
			expectedOwner: "user1",
			wantErr:       true,
			errContains:   "machine is not running",
		},
		{
			name:          "unknown owner when required",
			state:         &MachineState{Name: "podman-machine-01", Running: true, Owner: ""},
			expectedOwner: "user1",
			wantErr:       true,
			errContains:   "machine owner is unknown",
		},
		{
			name:          "mismatched owner",
			state:         &MachineState{Name: "podman-machine-01", Running: true, Owner: "user2"},
			expectedOwner: "user1",
			wantErr:       true,
			errContains:   "machine owner mismatch",
		},
		{
			name:          "no expected owner required allows unknown owner",
			state:         &MachineState{Name: "podman-machine-01", Running: true, Owner: ""},
			expectedOwner: "",
			wantErr:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateMachineEndpoint(tt.state, tt.expectedOwner)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateMachineEndpoint() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr && tt.errContains != "" {
				if err == nil || !contains(err.Error(), tt.errContains) {
					t.Errorf("ValidateMachineEndpoint() error = %v, should contain %v", err, tt.errContains)
				}
			}
		})
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsHelper(s, substr))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestParseMachineStates(t *testing.T) {
	validJSON := `[{"Name": "machine1", "Running": true, "Owner": "user1"}, {"Name": "machine2", "Running": false, "Owner": "user2"}]`
	states, err := ParseMachineStates([]byte(validJSON))
	if err != nil {
		t.Fatalf("ParseMachineStates() unexpected error: %v", err)
	}
	if len(states) != 2 {
		t.Errorf("ParseMachineStates() got %d states, want 2", len(states))
	}
	if states[0].Name != "machine1" {
		t.Errorf("ParseMachineStates() states[0].Name = %s, want machine1", states[0].Name)
	}

	singleJSON := `{"Name": "single", "Running": true, "Owner": "user1"}`
	states, err = ParseMachineStates([]byte(singleJSON))
	if err != nil {
		t.Fatalf("ParseMachineStates() unexpected error: %v", err)
	}
	if len(states) != 1 {
		t.Errorf("ParseMachineStates() got %d states, want 1", len(states))
	}

	invalidJSON := `not json`
	_, err = ParseMachineStates([]byte(invalidJSON))
	if err == nil {
		t.Error("ParseMachineStates() expected error for invalid JSON, got nil")
	}
}
