//go:build darwin

package darwin_test

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// darwinRecordingTransport records every machine operation the conformance
// executor realizes inside the VM. An invalid machine endpoint must never
// reach this transport.
type darwinRecordingTransport struct {
	calls []string
}

func (t *darwinRecordingTransport) RunCommand(_ context.Context, name string, args []string, _ []string, _ []byte) (string, error) {
	t.calls = append(t.calls, "run "+name+" "+strings.Join(args, " "))
	return "", nil
}

func (t *darwinRecordingTransport) EnsureUnitDir(_ context.Context, unitDir string, perm os.FileMode) error {
	t.calls = append(t.calls, fmt.Sprintf("ensure-dir %s %04o", unitDir, perm))
	return nil
}

func (t *darwinRecordingTransport) ReadUnitFile(_ context.Context, unitDir, name string) ([]byte, error) {
	t.calls = append(t.calls, "read "+unitDir+"/"+name)
	return nil, nil
}

func (t *darwinRecordingTransport) WriteUnitFile(_ context.Context, unitDir, name string, content []byte, perm os.FileMode) error {
	t.calls = append(t.calls, fmt.Sprintf("write %s/%s %04o %s", unitDir, name, perm, content))
	return nil
}

func (t *darwinRecordingTransport) RemoveUnitFile(_ context.Context, unitDir, name string) error {
	t.calls = append(t.calls, "remove "+unitDir+"/"+name)
	return nil
}

func (t *darwinRecordingTransport) ListUnitFiles(_ context.Context, unitDir string) ([]string, error) {
	t.calls = append(t.calls, "list "+unitDir)
	return nil, nil
}

func (t *darwinRecordingTransport) MakeTempUnitDir(_ context.Context) (string, error) {
	t.calls = append(t.calls, "make-temp-dir")
	return "/tmp/baseharbor-quadlet-validate-darwin", nil
}

func (t *darwinRecordingTransport) RemoveUnitDir(_ context.Context, unitDir string) error {
	t.calls = append(t.calls, "remove-dir "+unitDir)
	return nil
}

func (t *darwinRecordingTransport) GeneratorPath(_ context.Context) (string, error) {
	t.calls = append(t.calls, "generator-path")
	return "/usr/lib/systemd/system-generators/podman-system-generator", nil
}

// darwinMachineExecutorFixture binds the conformance identity to the machine
// executor exactly like a selected Target binding does.
func darwinMachineExecutorFixture(t *testing.T, state *podman.MachineState, binding podman.MachineEndpointBinding) (podman.Executor, *darwinRecordingTransport) {
	t.Helper()
	transport := &darwinRecordingTransport{}
	observer := podman.MachineObserver(func(context.Context) ([]podman.MachineState, error) {
		if state == nil {
			return nil, nil
		}
		return []podman.MachineState{*state}, nil
	})
	executor, err := podman.NewMachineExecutor(binding, observer, transport)
	if err != nil {
		t.Fatalf("podman.NewMachineExecutor() error = %v", err)
	}
	return executor, transport
}

// TestDarwinMachineExecutorOwnedEndpointOperations proves on the hosted
// Darwin runner that an owned, running machine endpoint realizes the exact
// Unit-Write, Start and Remove operations inside the VM.
func TestDarwinMachineExecutorOwnedEndpointOperations(t *testing.T) {
	state := darwinStateForExecutor()
	binding := darwinBindingForExecutor(state.Name)
	executor, transport := darwinMachineExecutorFixture(t, &state, binding)

	unitDir := "/home/" + darwinFixtureOwner + "/.config/containers/systemd"
	ctx := context.Background()
	if dir, err := executor.UnitDir(); err != nil || dir != unitDir {
		t.Fatalf("UnitDir() = %q, %v; want %q", dir, err, unitDir)
	}
	if err := executor.WriteUnitFile(ctx, unitDir, "owned-app.container", []byte("[Container]\nImage=owned:latest\n"), 0o644); err != nil {
		t.Fatalf("WriteUnitFile() error = %v", err)
	}
	if _, err := executor.RunCommand(ctx, "systemctl", []string{"--user", "start", "owned-app.service"}, nil, nil); err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	if err := executor.RemoveUnitFile(ctx, unitDir, "owned-app.container"); err != nil {
		t.Fatalf("RemoveUnitFile() error = %v", err)
	}
	tempDir, err := executor.MakeTempUnitDir(ctx)
	if err != nil {
		t.Fatalf("MakeTempUnitDir() error = %v", err)
	}
	if err := executor.RemoveUnitDir(ctx, tempDir); err != nil {
		t.Fatalf("RemoveUnitDir() error = %v", err)
	}
	if _, err := executor.QuadletGeneratorPath(ctx); err != nil {
		t.Fatalf("QuadletGeneratorPath() error = %v", err)
	}

	want := []string{
		"write " + unitDir + "/owned-app.container 0644 [Container]\nImage=owned:latest\n",
		"run systemctl --user start owned-app.service",
		"remove " + unitDir + "/owned-app.container",
		"make-temp-dir",
		"remove-dir /tmp/baseharbor-quadlet-validate-darwin",
		"generator-path",
	}
	if len(transport.calls) != len(want) {
		t.Fatalf("recorded %d machine calls, want %d: %v", len(transport.calls), len(want), transport.calls)
	}
	for i := range want {
		if transport.calls[i] != want[i] {
			t.Errorf("machine call %d = %q, want %q", i, transport.calls[i], want[i])
		}
	}
}

// TestDarwinMachineExecutorInvalidEndpointZeroCalls proves that invalid
// machine endpoints fail with the typed machine endpoint diagnosis before any
// VM operation and perform zero machine calls on the hosted Darwin runner.
func TestDarwinMachineExecutorInvalidEndpointZeroCalls(t *testing.T) {
	valid := darwinStateForExecutor()
	stopped := valid
	stopped.Running = false
	foreign := valid
	foreign.Owner = "intruder"
	unattributable := podman.MachineState{}

	tests := []struct {
		name    string
		state   *podman.MachineState
		binding podman.MachineEndpointBinding
	}{
		{name: "stopped darwin machine", state: &stopped, binding: darwinBindingForExecutor(valid.Name)},
		{name: "foreign darwin machine", state: &foreign, binding: darwinBindingForExecutor(valid.Name)},
		{name: "unattributable darwin machine", state: &unattributable, binding: darwinBindingForExecutor(valid.Name)},
		{name: "missing darwin binding", state: &valid, binding: podman.MachineEndpointBinding{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			executor, transport := darwinMachineExecutorFixture(t, tt.state, tt.binding)
			unitDir := "/home/" + darwinFixtureOwner + "/.config/containers/systemd"
			ctx := context.Background()

			operations := map[string]func() error{
				"WriteUnitFile": func() error { return executor.WriteUnitFile(ctx, unitDir, "owned-app.container", nil, 0o644) },
				"Start": func() error {
					_, err := executor.RunCommand(ctx, "systemctl", []string{"--user", "start", "owned-app.service"}, nil, nil)
					return err
				},
				"RemoveUnitFile":       func() error { return executor.RemoveUnitFile(ctx, unitDir, "owned-app.container") },
				"MakeTempUnitDir":      func() error { _, err := executor.MakeTempUnitDir(ctx); return err },
				"RemoveUnitDir":        func() error { return executor.RemoveUnitDir(ctx, "/tmp/x") },
				"QuadletGeneratorPath": func() error { _, err := executor.QuadletGeneratorPath(ctx); return err },
			}
			for name, operation := range operations {
				err := operation()
				if err == nil {
					t.Fatalf("%s() with invalid darwin endpoint: expected an error, got nil", name)
				}
				var unsupported *hostplatform.Unsupported
				if !errors.As(err, &unsupported) {
					t.Fatalf("%s() error = %T, want *hostplatform.Unsupported", name, err)
				}
				hostplatformtest.CheckUnsupported(t, err)
			}
			if len(transport.calls) != 0 {
				t.Fatalf("invalid darwin endpoint performed %d machine calls: %v", len(transport.calls), transport.calls)
			}
		})
	}
}

func darwinStateForExecutor() podman.MachineState {
	return podman.MachineState{
		Name:     "darwin-vm-01",
		Running:  true,
		Owner:    darwinFixtureOwner,
		Endpoint: "machine://darwin-vm-01",
		Socket:   "/run/user/501/podman/machine/darwin-vm-01/api.sock",
	}
}

func darwinBindingForExecutor(name string) podman.MachineEndpointBinding {
	return podman.MachineEndpointBinding{
		MachineName: name,
		Owner:       darwinFixtureOwner,
		Endpoint:    "machine://darwin-vm-01",
		Socket:      "/run/user/501/podman/machine/darwin-vm-01/api.sock",
	}
}
