package podman

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// verifyLocalAuthorityInfo must fail closed on malformed JSON — an opaque engine
// cannot be trusted.
func TestVerifyLocalAuthorityRejectsMalformedJSON(t *testing.T) {
	if err := verifyLocalAuthorityInfo([]byte("not json at all")); err == nil {
		t.Fatal("malformed podman info: expected a closed error, got nil")
	}
}

// a payload larger than the 1 MiB guard fails closed — oversized responses are
// not accepted.
func TestVerifyLocalAuthorityRejectsOversized(t *testing.T) {
	big := make([]byte, 1<<20+1)
	for i := range big {
		big[i] = 'x'
	}
	if err := verifyLocalAuthorityInfo(big); err == nil {
		t.Fatal("oversized podman info: expected a closed error, got nil")
	}
}

// the OS must be linux — a non-linux host is not a verified runtime authority.
func TestVerifyLocalAuthorityRequiresLinux(t *testing.T) {
	info := `{"host":{"os":"macos","serviceIsRemote":false,"security":{"rootless":true}}}`
	if err := verifyLocalAuthorityInfo([]byte(info)); err == nil {
		t.Fatal("non-linux os: expected a closed error, got nil")
	}
}

// a remote service is not a local authority — fail closed.
func TestVerifyLocalAuthorityRejectsRemoteService(t *testing.T) {
	info := `{"host":{"os":"linux","serviceIsRemote":true,"security":{"rootless":true}}}`
	if err := verifyLocalAuthorityInfo([]byte(info)); err == nil {
		t.Fatal("remote podman service: expected a closed error, got nil")
	}
}

// a root (non-rootless) engine is not a verified local rootless authority.
func TestVerifyLocalAuthorityRejectsRootEngine(t *testing.T) {
	info := `{"host":{"os":"linux","serviceIsRemote":false,"security":{"rootless":false}}}`
	if err := verifyLocalAuthorityInfo([]byte(info)); err == nil {
		t.Fatal("root podman engine: expected a closed error, got nil")
	}
}

// the happy path: a verified native rootless Linux podman authority passes.
func TestVerifyLocalAuthorityAcceptsRootlessLinux(t *testing.T) {
	info := `{"host":{"os":"linux","serviceIsRemote":false,"security":{"rootless":true}}}`
	if err := verifyLocalAuthorityInfo([]byte(info)); err != nil {
		t.Fatalf("verified rootless linux authority: unexpected error: %v", err)
	}
}

// a missing serviceIsRemote field fails closed — the authority is ambiguous.
func TestVerifyLocalAuthorityRequiresRemoteFlag(t *testing.T) {
	info := `{"host":{"os":"linux","security":{"rootless":true}}}`
	if err := verifyLocalAuthorityInfo([]byte(info)); err == nil {
		t.Fatal("missing serviceIsRemote: expected a closed error, got nil")
	}
}

// a missing rootless field fails closed.
func TestVerifyLocalAuthorityRequiresRootlessFlag(t *testing.T) {
	info := `{"host":{"os":"linux","serviceIsRemote":false}}}`
	if err := verifyLocalAuthorityInfo([]byte(info)); err == nil {
		t.Fatal("missing rootless: expected a closed error, got nil")
	}
}

// VerifyLocalRuntimeAuthority returns a closed error when podman is not found
// on PATH — no runtime, no local authority claim. The PATH override is restored
// after this test so it cannot leak into sibling tests in the package.
func TestVerifyLocalRuntimeAuthorityClosesWithoutPodman(t *testing.T) {
	original := os.Getenv("PATH")
	defer os.Setenv("PATH", original)
	t.Setenv("PATH", "/nonexistent-empty-path")

	if err := (Provider{}).VerifyLocalRuntimeAuthority(context.Background()); err == nil {
		t.Fatal("podman absent: expected a closed error, got nil")
	}
}

// a context deadline is honored and surfaces as a closed error.
func TestVerifyLocalRuntimeAuthorityHonorsDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	if err := (Provider{}).VerifyLocalRuntimeAuthority(ctx); err == nil {
		t.Fatal("expired context: expected a closed error, got nil")
	}
}

// The provider authority path accepts an engine without machines on the
// native engine authority alone: an empty machine observation is valid.
func TestVerifyObservedMachineEndpointsAcceptsEngineWithoutMachines(t *testing.T) {
	err := verifyObservedMachineEndpoints(context.Background(),
		func(context.Context) ([]MachineState, error) { return nil, nil },
		func() (string, error) { return "user1", nil })
	if err != nil {
		t.Fatalf("engine without machines: unexpected error: %v", err)
	}
}

// A safe, owned, running machine observed by the selected engine is accepted
// by the machine endpoint acceptance point of the provider path.
func TestVerifyObservedMachineEndpointsAcceptsSafeMachine(t *testing.T) {
	err := verifyObservedMachineEndpoints(context.Background(),
		func(context.Context) ([]MachineState, error) {
			return []MachineState{{
				Name: "podman-machine-01", Running: true, Owner: "user1",
				Endpoint: "unix:///machine-01.sock", Socket: "/run/user/1000/machine-01.sock",
			}}, nil
		},
		func() (string, error) { return "user1", nil })
	if err != nil {
		t.Fatalf("safe machine: unexpected error: %v", err)
	}
}

// The machine endpoint acceptance point rejects a stopped machine, an unsafe
// rootful or shared machine and a machine owned by another user with typed
// *hostplatform.Unsupported diagnostics.
func TestVerifyObservedMachineEndpointsRejectsUnsafeMachines(t *testing.T) {
	cases := []struct {
		name        string
		state       MachineState
		errContains string
	}{
		{
			name:        "stopped machine",
			state:       MachineState{Name: "m1", Running: false, Owner: "user1", Endpoint: "unix:///m1.sock", Socket: "/run/m1.sock"},
			errContains: "is not running",
		},
		{
			name:        "foreign machine",
			state:       MachineState{Name: "m1", Running: true, Owner: "user2", Endpoint: "unix:///m1.sock", Socket: "/run/m1.sock"},
			errContains: "instead of the selected owner",
		},
		{
			name:        "unknown owner",
			state:       MachineState{Name: "m1", Running: true, Endpoint: "unix:///m1.sock", Socket: "/run/m1.sock"},
			errContains: "has unknown ownership",
		},
		{
			name:        "missing endpoint",
			state:       MachineState{Name: "m1", Running: true, Owner: "user1", Socket: "/run/m1.sock"},
			errContains: "has no endpoint",
		},
		{
			name:        "rootful machine",
			state:       MachineState{Name: "m1", Running: true, Owner: "user1", Endpoint: "unix:///m1.sock", Socket: "/run/m1.sock", Rootful: true},
			errContains: "rootful",
		},
		{
			name:        "shared machine",
			state:       MachineState{Name: "m1", Running: true, Owner: "user1", Endpoint: "unix:///m1.sock", Socket: "/run/m1.sock", Shared: true},
			errContains: "shares its socket",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := tc.state
			err := verifyObservedMachineEndpoints(context.Background(),
				func(context.Context) ([]MachineState, error) { return []MachineState{state}, nil },
				func() (string, error) { return "user1", nil })
			if err == nil {
				t.Fatalf("%s: expected a closed error, got nil", tc.name)
			}
			var unsupported *hostplatform.Unsupported
			if !errors.As(err, &unsupported) {
				t.Fatalf("%s: error = %T, want *hostplatform.Unsupported", tc.name, err)
			}
			if !strings.Contains(err.Error(), tc.errContains) {
				t.Errorf("%s: error = %v, should contain %q", tc.name, err, tc.errContains)
			}
		})
	}
}

// A failing machine observation fails the acceptance point closed with the
// typed machine endpoint diagnosis instead of accepting the engine alone.
func TestVerifyObservedMachineEndpointsRejectsObservationFailure(t *testing.T) {
	err := verifyObservedMachineEndpoints(context.Background(),
		func(context.Context) ([]MachineState, error) { return nil, errors.New("machine list unavailable") },
		func() (string, error) { return "user1", nil })
	if err == nil {
		t.Fatal("observation failure: expected a closed error, got nil")
	}
	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) {
		t.Fatalf("observation failure: error = %T, want *hostplatform.Unsupported", err)
	}
	if !strings.Contains(err.Error(), "machine observation failed") {
		t.Errorf("observation failure: error = %v, should mention the failed observation", err)
	}
}
