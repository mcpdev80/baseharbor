package podman

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// machineCall records one transport call with its exact arguments.
type machineCall struct {
	Op      string
	Name    string
	Args    []string
	Env     []string
	UnitDir string
	File    string
	Content string
	Perm    os.FileMode
	Input   string
}

func (c machineCall) String() string {
	parts := []string{c.Op}
	if c.Name != "" {
		parts = append(parts, c.Name)
	}
	if len(c.Args) > 0 {
		parts = append(parts, strings.Join(c.Args, " "))
	}
	if len(c.Env) > 0 {
		parts = append(parts, "env=["+strings.Join(c.Env, ",")+"]")
	}
	if c.UnitDir != "" {
		parts = append(parts, "dir="+c.UnitDir)
	}
	if c.File != "" {
		parts = append(parts, "file="+c.File)
	}
	if c.Content != "" {
		parts = append(parts, "content="+c.Content)
	}
	if c.Perm != 0 {
		parts = append(parts, fmt.Sprintf("perm=%04o", c.Perm))
	}
	if c.Input != "" {
		parts = append(parts, "input="+c.Input)
	}
	return strings.Join(parts, " ")
}

// Default deterministic results for the temporary staging directory and the
// in-VM generator resolution, so recorded seam calls stay exact and
// independent of any host temporary directory.
const (
	machineTestValidateDir = "/tmp/baseharbor-quadlet-validate-vm000000"
	machineTestGenerator   = "/usr/lib/systemd/system-generators/podman-system-generator"
)

// recordingMachineTransport is a MachineTransport that records every call it
// receives and returns configured results. An invalid machine endpoint must
// never reach this transport.
type recordingMachineTransport struct {
	calls           []machineCall
	listResult      []string
	listErr         error
	readResult      []byte
	readErr         error
	runResult       string
	runErr          error
	makeTempResult  string
	makeTempErr     error
	removeDirErr    error
	generatorResult string
	generatorErr    error
}

func (t *recordingMachineTransport) RunCommand(_ context.Context, name string, args []string, env []string, input []byte) (string, error) {
	t.calls = append(t.calls, machineCall{Op: "run", Name: name, Args: append([]string{}, args...), Env: append([]string{}, env...), Input: string(input)})
	return t.runResult, t.runErr
}

func (t *recordingMachineTransport) EnsureUnitDir(_ context.Context, unitDir string, perm os.FileMode) error {
	t.calls = append(t.calls, machineCall{Op: "ensure-dir", UnitDir: unitDir, Perm: perm})
	return nil
}

func (t *recordingMachineTransport) ReadUnitFile(_ context.Context, unitDir, name string) ([]byte, error) {
	t.calls = append(t.calls, machineCall{Op: "read", UnitDir: unitDir, File: name})
	return t.readResult, t.readErr
}

func (t *recordingMachineTransport) WriteUnitFile(_ context.Context, unitDir, name string, content []byte, perm os.FileMode) error {
	t.calls = append(t.calls, machineCall{Op: "write", UnitDir: unitDir, File: name, Content: string(content), Perm: perm})
	return nil
}

func (t *recordingMachineTransport) RemoveUnitFile(_ context.Context, unitDir, name string) error {
	t.calls = append(t.calls, machineCall{Op: "remove", UnitDir: unitDir, File: name})
	return nil
}

func (t *recordingMachineTransport) ListUnitFiles(_ context.Context, unitDir string) ([]string, error) {
	t.calls = append(t.calls, machineCall{Op: "list", UnitDir: unitDir})
	return t.listResult, t.listErr
}

func (t *recordingMachineTransport) MakeTempUnitDir(_ context.Context) (string, error) {
	t.calls = append(t.calls, machineCall{Op: "make-temp-dir"})
	if t.makeTempErr != nil {
		return "", t.makeTempErr
	}
	if t.makeTempResult != "" {
		return t.makeTempResult, nil
	}
	return machineTestValidateDir, nil
}

func (t *recordingMachineTransport) RemoveUnitDir(_ context.Context, unitDir string) error {
	t.calls = append(t.calls, machineCall{Op: "remove-dir", UnitDir: unitDir})
	return t.removeDirErr
}

func (t *recordingMachineTransport) GeneratorPath(_ context.Context) (string, error) {
	t.calls = append(t.calls, machineCall{Op: "generator-path"})
	if t.generatorErr != nil {
		return "", t.generatorErr
	}
	if t.generatorResult != "" {
		return t.generatorResult, nil
	}
	return machineTestGenerator, nil
}

func machineTestBinding() MachineEndpointBinding {
	return MachineEndpointBinding{
		MachineName: "darwin-vm-01",
		Owner:       "machine-user",
		Endpoint:    "machine://darwin-vm-01",
		Socket:      "/run/user/501/podman/machine/darwin-vm-01/api.sock",
	}
}

func machineTestState() MachineState {
	return MachineState{
		Name:     "darwin-vm-01",
		Running:  true,
		Owner:    "machine-user",
		Endpoint: "machine://darwin-vm-01",
		Socket:   "/run/user/501/podman/machine/darwin-vm-01/api.sock",
	}
}

func machineObserverFor(states ...MachineState) MachineObserver {
	return func(context.Context) ([]MachineState, error) { return states, nil }
}

func newTestMachineExecutor(t *testing.T, binding MachineEndpointBinding, observer MachineObserver, transport MachineTransport) Executor {
	t.Helper()
	executor, err := NewMachineExecutor(binding, observer, transport)
	if err != nil {
		t.Fatalf("NewMachineExecutor() error = %v", err)
	}
	return executor
}

func assertUnsupportedMachineEndpoint(t *testing.T, err error) {
	t.Helper()
	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) {
		t.Fatalf("error = %T (%v), want *hostplatform.Unsupported", err, err)
	}
	if unsupported.CapabilityName != machineEndpointCapability {
		t.Errorf("capability = %q, want %q", unsupported.CapabilityName, machineEndpointCapability)
	}
}

// TestMachineExecutorOwnedEndpointOperations proves that an owned, running
// VM endpoint realizes the exact Unit-Write/-Read/-Remove, directory and
// command calls through the transport.
func TestMachineExecutorOwnedEndpointOperations(t *testing.T) {
	transport := &recordingMachineTransport{
		listResult: []string{"other-project-app.container"},
		readResult: []byte("[Container]\nImage=test:latest\n"),
		runResult:  "active\n",
	}
	executor := newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport)
	ctx := context.Background()
	unitDir := "/home/machine-user/.config/containers/systemd"

	if err := executor.EnsureUnitDir(ctx, unitDir, 0o700); err != nil {
		t.Fatalf("EnsureUnitDir() error = %v", err)
	}
	if err := executor.WriteUnitFile(ctx, unitDir, "proj-app.container", []byte("[Container]\n"), 0o644); err != nil {
		t.Fatalf("WriteUnitFile() error = %v", err)
	}
	content, err := executor.ReadUnitFile(ctx, unitDir, "proj-app.container")
	if err != nil {
		t.Fatalf("ReadUnitFile() error = %v", err)
	}
	if string(content) != "[Container]\nImage=test:latest\n" {
		t.Errorf("ReadUnitFile() = %q", content)
	}
	names, err := executor.ListUnitFiles(ctx, unitDir)
	if err != nil {
		t.Fatalf("ListUnitFiles() error = %v", err)
	}
	if len(names) != 1 || names[0] != "other-project-app.container" {
		t.Errorf("ListUnitFiles() = %v", names)
	}
	if err := executor.RemoveUnitFile(ctx, unitDir, "proj-app.container"); err != nil {
		t.Fatalf("RemoveUnitFile() error = %v", err)
	}
	tempDir, err := executor.MakeTempUnitDir(ctx)
	if err != nil {
		t.Fatalf("MakeTempUnitDir() error = %v", err)
	}
	if tempDir != machineTestValidateDir {
		t.Errorf("MakeTempUnitDir() = %q, want %q", tempDir, machineTestValidateDir)
	}
	if err := executor.RemoveUnitDir(ctx, tempDir); err != nil {
		t.Fatalf("RemoveUnitDir() error = %v", err)
	}
	generator, err := executor.QuadletGeneratorPath(ctx)
	if err != nil {
		t.Fatalf("QuadletGeneratorPath() error = %v", err)
	}
	if generator != machineTestGenerator {
		t.Errorf("QuadletGeneratorPath() = %q, want %q", generator, machineTestGenerator)
	}
	output, err := executor.RunCommand(ctx, "systemctl", []string{"--user", "start", "proj-app.service"}, nil, nil)
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	if output != "active\n" {
		t.Errorf("RunCommand() output = %q", output)
	}
	env, err := executor.RuntimeEnv()
	if err != nil {
		t.Fatalf("RuntimeEnv() error = %v", err)
	}
	if len(env) != 0 {
		t.Errorf("RuntimeEnv() = %v, want no host environment inside the VM", env)
	}

	want := []machineCall{
		{Op: "ensure-dir", UnitDir: unitDir, Perm: 0o700},
		{Op: "write", UnitDir: unitDir, File: "proj-app.container", Content: "[Container]\n", Perm: 0o644},
		{Op: "read", UnitDir: unitDir, File: "proj-app.container"},
		{Op: "list", UnitDir: unitDir},
		{Op: "remove", UnitDir: unitDir, File: "proj-app.container"},
		{Op: "make-temp-dir"},
		{Op: "remove-dir", UnitDir: machineTestValidateDir},
		{Op: "generator-path"},
		{Op: "run", Name: "systemctl", Args: []string{"--user", "start", "proj-app.service"}},
	}
	if len(transport.calls) != len(want) {
		t.Fatalf("recorded %d transport calls, want %d: %v", len(transport.calls), len(want), transport.calls)
	}
	for i := range want {
		if transport.calls[i].String() != want[i].String() {
			t.Errorf("call %d = %q, want %q", i, transport.calls[i].String(), want[i].String())
		}
	}
}

// TestMachineExecutorInvalidEndpointZeroCalls proves that every invalid
// machine endpoint fails with the typed machine endpoint diagnosis before any
// VM operation and performs zero transport calls.
func TestMachineExecutorInvalidEndpointZeroCalls(t *testing.T) {
	invalid := func(mutate func(*MachineState)) MachineState {
		state := machineTestState()
		mutate(&state)
		return state
	}
	tests := []struct {
		name     string
		binding  MachineEndpointBinding
		observer MachineObserver
	}{
		{
			name:     "machine not observed",
			binding:  machineTestBinding(),
			observer: machineObserverFor(),
		},
		{
			name:     "observation failure",
			binding:  machineTestBinding(),
			observer: func(context.Context) ([]MachineState, error) { return nil, errors.New("engine unavailable") },
		},
		{
			name:     "missing binding",
			binding:  MachineEndpointBinding{},
			observer: machineObserverFor(machineTestState()),
		},
		{
			name: "machine name mismatch",
			binding: func() MachineEndpointBinding {
				b := machineTestBinding()
				b.MachineName = "other-vm"
				return b
			}(),
			observer: machineObserverFor(machineTestState()),
		},
		{
			name:     "stopped machine",
			binding:  machineTestBinding(),
			observer: machineObserverFor(invalid(func(s *MachineState) { s.Running = false })),
		},
		{
			name:     "foreign owner",
			binding:  machineTestBinding(),
			observer: machineObserverFor(invalid(func(s *MachineState) { s.Owner = "intruder" })),
		},
		{
			name:     "divergent endpoint",
			binding:  machineTestBinding(),
			observer: machineObserverFor(invalid(func(s *MachineState) { s.Endpoint = "machine://other-vm" })),
		},
		{
			name:     "divergent socket",
			binding:  machineTestBinding(),
			observer: machineObserverFor(invalid(func(s *MachineState) { s.Socket = "/run/user/501/podman/machine/other-vm/api.sock" })),
		},
		{
			name:     "rootful machine",
			binding:  machineTestBinding(),
			observer: machineObserverFor(invalid(func(s *MachineState) { s.Rootful = true })),
		},
		{
			name:     "shared machine",
			binding:  machineTestBinding(),
			observer: machineObserverFor(invalid(func(s *MachineState) { s.Shared = true })),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := &recordingMachineTransport{}
			executor := newTestMachineExecutor(t, tt.binding, tt.observer, transport)
			ctx := context.Background()
			unitDir := "/home/machine-user/.config/containers/systemd"

			operations := map[string]func() error{
				"EnsureUnitDir":  func() error { return executor.EnsureUnitDir(ctx, unitDir, 0o700) },
				"WriteUnitFile":  func() error { return executor.WriteUnitFile(ctx, unitDir, "x.container", nil, 0o644) },
				"ReadUnitFile":   func() error { _, err := executor.ReadUnitFile(ctx, unitDir, "x.container"); return err },
				"RemoveUnitFile": func() error { return executor.RemoveUnitFile(ctx, unitDir, "x.container") },
				"ListUnitFiles":  func() error { _, err := executor.ListUnitFiles(ctx, unitDir); return err },
				"RunCommand": func() error {
					_, err := executor.RunCommand(ctx, "systemctl", []string{"--user", "start", "x.service"}, nil, nil)
					return err
				},
				"MakeTempUnitDir":      func() error { _, err := executor.MakeTempUnitDir(ctx); return err },
				"RemoveUnitDir":        func() error { return executor.RemoveUnitDir(ctx, "/tmp/x") },
				"QuadletGeneratorPath": func() error { _, err := executor.QuadletGeneratorPath(ctx); return err },
			}
			for name, operation := range operations {
				err := operation()
				if err == nil {
					t.Fatalf("%s() with invalid endpoint: expected an error, got nil", name)
				}
				assertUnsupportedMachineEndpoint(t, err)
			}
			if len(transport.calls) != 0 {
				t.Fatalf("invalid endpoint performed %d transport calls: %v", len(transport.calls), transport.calls)
			}
		})
	}
}

// TestMachineExecutorUnitDirDerivation proves the VM unit directory follows
// the machine owner and refuses an owner-less binding.
func TestMachineExecutorUnitDirDerivation(t *testing.T) {
	transport := &recordingMachineTransport{}
	executor := newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport)
	dir, err := executor.UnitDir()
	if err != nil {
		t.Fatalf("UnitDir() error = %v", err)
	}
	want := filepath.Join("/home", "machine-user", ".config", "containers", "systemd")
	if dir != want {
		t.Errorf("UnitDir() = %q, want %q", dir, want)
	}
	if len(transport.calls) != 0 {
		t.Errorf("UnitDir() performed %d transport calls, want 0", len(transport.calls))
	}

	ownerless := machineTestBinding()
	ownerless.Owner = ""
	executor = newTestMachineExecutor(t, ownerless, machineObserverFor(machineTestState()), transport)
	if _, err := executor.UnitDir(); err == nil {
		t.Error("UnitDir() with owner-less binding: expected an error, got nil")
	}
}

// machineFlowProject renders a minimal deterministic project for the
// executor routing flows.
func machineFlowProject() QuadletProject {
	return QuadletProject{
		Project: "flow",
		Files: map[string]string{
			"flow-app.container": "[Container]\nImage=flow:latest\n",
			"flow-app.env":       "FLOW_KEY=value\n",
		},
		ServiceUnits: map[string]string{"app": "flow-app.service"},
	}
}

// useMachineExecutor swaps the package executor for the duration of a test.
func useMachineExecutor(t *testing.T, executor Executor) {
	t.Helper()
	original := packageExecutor
	packageExecutor = executor
	t.Cleanup(func() { packageExecutor = original })
}

// TestMachineExecutorInstallProjectRoutesUnitWrites proves the install path
// realizes its unit files exclusively through the machine executor: exact
// EnsureUnitDir and WriteUnitFile calls in sorted order, generator validation
// staged through the same seam and removed again, then the daemon reload, with
// no direct host file writes and no host temporary directory dependency. The
// staging directory and the generator path come from the transport, so the
// recorded calls are deterministic even when the host sets TMPDIR.
func TestMachineExecutorInstallProjectRoutesUnitWrites(t *testing.T) {
	transport := &recordingMachineTransport{}
	useMachineExecutor(t, newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport))

	project := machineFlowProject()
	if err := quadletInstallProject(context.Background(), project); err != nil {
		t.Fatalf("quadletInstallProject() error = %v", err)
	}

	unitDir := "/home/machine-user/.config/containers/systemd"
	validateDir := machineTestValidateDir
	generator := machineTestGenerator
	want := []machineCall{
		// The install path ensures the VM unit directory and observes it.
		{Op: "ensure-dir", UnitDir: unitDir, Perm: 0o700},
		{Op: "list", UnitDir: unitDir},
		// Generator validation stages the project through the same seam and
		// removes the staging directory again.
		{Op: "make-temp-dir"},
		{Op: "ensure-dir", UnitDir: validateDir, Perm: 0o700},
		{Op: "write", UnitDir: validateDir, File: "flow-app.container", Content: "[Container]\nImage=flow:latest\n", Perm: 0o644},
		{Op: "write", UnitDir: validateDir, File: "flow-app.env", Content: "FLOW_KEY=value\n", Perm: 0o600},
		{Op: "generator-path"},
		// The generator runs inside the VM with only the validated executor
		// environment plus the staging directory; no host environment leaks.
		{Op: "run", Name: generator, Args: []string{"--user", "--dryrun"}, Env: []string{"QUADLET_UNIT_DIRS=" + validateDir}},
		{Op: "remove-dir", UnitDir: validateDir},
		// The installed listing observes the VM unit directory again.
		{Op: "list", UnitDir: unitDir},
		// The install writes the sorted project files into the VM unit
		// directory, then reloads systemd.
		{Op: "ensure-dir", UnitDir: unitDir, Perm: 0o700},
		{Op: "write", UnitDir: unitDir, File: "flow-app.container", Content: "[Container]\nImage=flow:latest\n", Perm: 0o644},
		{Op: "write", UnitDir: unitDir, File: "flow-app.env", Content: "FLOW_KEY=value\n", Perm: 0o600},
		{Op: "run", Name: "systemctl", Args: []string{"--user", "daemon-reload"}},
	}
	if len(transport.calls) != len(want) {
		t.Fatalf("install recorded calls:\n%s\nwant:\n%s", machineCallsString(transport.calls), machineCallsString(want))
	}
	for i := range want {
		if transport.calls[i].String() != want[i].String() {
			t.Errorf("install call %d = %q, want %q", i, transport.calls[i].String(), want[i].String())
		}
	}
}

func machineCallsString(calls []machineCall) string {
	texts := make([]string, 0, len(calls))
	for _, call := range calls {
		texts = append(texts, call.String())
	}
	return strings.Join(texts, "\n")
}

// machineMissingUnitStartProject is a deterministic start-path project: the
// completed service keeps the container-existence observation out of the
// flow, and the absent Image directive keeps host-side image preparation out
// of the seam test.
func machineMissingUnitStartProject() QuadletProject {
	return QuadletProject{
		Project: "flow",
		Files: map[string]string{
			"flow-app.container": "[Container]\n",
			"flow-app.env":       "FLOW_KEY=value\n",
		},
		ServiceUnits:      map[string]string{"app": "flow-app.service"},
		CompletedServices: map[string]bool{"app": true},
	}
}

// TestMachineExecutorStartProjectModeWithMissingUnitFiles proves the
// first-start regression of the card 0429-008 Daredevil rework: when no unit
// file exists yet inside the VM, quadletStartProjectMode reads through the
// machine executor, receives os.ErrNotExist for every absent file and
// proceeds to install instead of failing with a generic command error.
func TestMachineExecutorStartProjectModeWithMissingUnitFiles(t *testing.T) {
	transport := &recordingMachineTransport{readErr: os.ErrNotExist}
	useMachineExecutor(t, newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport))

	if err := quadletStartProjectMode(context.Background(), machineMissingUnitStartProject(), nil, false); err != nil {
		t.Fatalf("quadletStartProjectMode() with missing unit files: error = %v", err)
	}

	unitDir := "/home/machine-user/.config/containers/systemd"
	// The production start path reads the project files through a map
	// iteration whose order Go randomizes; the contract is that exactly the
	// two absent project files are each read once, not in which order. The
	// sorted exact comparison rejects both a duplicated and a missing read.
	wantReads := []string{
		"read dir=" + unitDir + " file=flow-app.container",
		"read dir=" + unitDir + " file=flow-app.env",
	}
	slices.Sort(wantReads)
	var reads []string
	for _, call := range transport.calls {
		if call.Op == "read" {
			reads = append(reads, call.String())
		}
	}
	gotReads := slices.Clone(reads)
	slices.Sort(gotReads)
	if !slices.Equal(gotReads, wantReads) {
		t.Errorf("missing-file reads = %v, want exactly the two absent project files once each", gotReads)
	}
	// The install completed through the seam: the staging directory was
	// created and removed again, and systemd was reloaded.
	var sawMakeTemp, sawRemoveDir, sawReload bool
	for _, call := range transport.calls {
		switch {
		case call.Op == "make-temp-dir":
			sawMakeTemp = true
		case call.Op == "remove-dir" && call.UnitDir == machineTestValidateDir:
			sawRemoveDir = true
		case call.Op == "run" && call.Name == "systemctl" && strings.Join(call.Args, " ") == "--user daemon-reload":
			sawReload = true
		}
	}
	if !sawMakeTemp || !sawRemoveDir || !sawReload {
		t.Errorf("start path did not complete install+reload: calls = %v", transport.calls)
	}
}

// TestMachineExecutorStartProjectModeRealReadFailureFails proves a unit read
// failure that is not os.ErrNotExist remains fail-closed on the start path.
func TestMachineExecutorStartProjectModeRealReadFailureFails(t *testing.T) {
	transport := &recordingMachineTransport{readErr: errors.New("machine session broke")}
	useMachineExecutor(t, newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport))

	err := quadletStartProjectMode(context.Background(), machineMissingUnitStartProject(), nil, false)
	if err == nil {
		t.Fatal("quadletStartProjectMode() with a real read failure: expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "machine session broke") {
		t.Errorf("error = %v, want the real read failure", err)
	}
}

// TestMachineExecutorRemoveInstalledFilesRoutesUnitRemoval proves the
// remove path stops the units and removes the unit files through the machine
// executor, then reloads systemd.
func TestMachineExecutorRemoveInstalledFilesRoutesUnitRemoval(t *testing.T) {
	transport := &recordingMachineTransport{}
	useMachineExecutor(t, newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport))

	project := QuadletProject{
		Project: "flow",
		Files: map[string]string{
			"flow-app.container": "[Container]\nImage=flow:latest\n",
		},
		ServiceUnits: map[string]string{"app": "flow-app.service"},
	}
	quadletRemoveInstalledProjectFiles(context.Background(), project, nil)

	unitDir := "/home/machine-user/.config/containers/systemd"
	var runs, removes []string
	for _, call := range transport.calls {
		switch call.Op {
		case "run":
			runs = append(runs, call.String())
		case "remove":
			removes = append(removes, call.String())
		}
	}
	if len(runs) != 2 || runs[0] != "run systemctl --user stop flow-app.service" || runs[1] != "run systemctl --user daemon-reload" {
		t.Errorf("remove systemctl calls = %v", runs)
	}
	if len(removes) != 1 || removes[0] != "remove dir="+unitDir+" file=flow-app.container" {
		t.Errorf("remove unit calls = %v", removes)
	}
}

// TestMachineExecutorSystemctlStartRoutesThroughExecutor proves a systemctl
// start reaches the verified VM with the exact --user arguments and no host
// environment.
func TestMachineExecutorSystemctlStartRoutesThroughExecutor(t *testing.T) {
	transport := &recordingMachineTransport{}
	useMachineExecutor(t, newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport))

	if _, err := quadletSystemctl(context.Background(), nil, "start", "flow-app.service"); err != nil {
		t.Fatalf("quadletSystemctl() error = %v", err)
	}
	if len(transport.calls) != 1 {
		t.Fatalf("recorded %d calls, want 1: %v", len(transport.calls), transport.calls)
	}
	want := machineCall{Op: "run", Name: "systemctl", Args: []string{"--user", "--no-block", "start", "flow-app.service"}}
	if transport.calls[0].String() != want.String() {
		t.Errorf("start call = %q, want %q", transport.calls[0].String(), want.String())
	}
}

// TestMachineExecutorInvalidEndpointBlocksInstall proves the install path
// fails with the typed machine endpoint diagnosis and zero transport calls
// when the selected machine endpoint is invalid.
func TestMachineExecutorInvalidEndpointBlocksInstall(t *testing.T) {
	transport := &recordingMachineTransport{}
	stopped := machineTestState()
	stopped.Running = false
	useMachineExecutor(t, newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(stopped), transport))

	err := quadletInstallProject(context.Background(), machineFlowProject())
	if err == nil {
		t.Fatal("quadletInstallProject() with stopped machine: expected an error, got nil")
	}
	assertUnsupportedMachineEndpoint(t, err)
	if len(transport.calls) != 0 {
		t.Fatalf("invalid endpoint install performed %d transport calls: %v", len(transport.calls), transport.calls)
	}
}

// writeFakePodman installs a fake podman binary that records its argv and
// stdin into the file named by PODMAN_ARG_RECORD and optionally prints a
// fixed output. It returns the record file path.
func writeFakePodman(t *testing.T, output string) string {
	t.Helper()
	record := filepath.Join(t.TempDir(), "argv.txt")
	t.Setenv("PODMAN_ARG_RECORD", record)
	body := "printf '%s\\n' \"$@\" > \"$PODMAN_ARG_RECORD\"\n" +
		"cat >> \"$PODMAN_ARG_RECORD\"\n" +
		"printf '%s' '" + output + "'\n"
	writeFakeCommand(t, "podman", body)
	return record
}

func readFakePodmanArgv(t *testing.T, record string) []string {
	t.Helper()
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("fake podman did not record its argv: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// TestMachineSSHTransportCommandArgv proves the production transport runs
// commands inside the machine with the native podman machine ssh contract.
func TestMachineSSHTransportCommandArgv(t *testing.T) {
	record := writeFakePodman(t, "ok")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	output, err := transport.RunCommand(context.Background(), "systemctl", []string{"--user", "start", "x.service"}, nil, nil)
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	if output != "ok" {
		t.Errorf("RunCommand() output = %q, want %q", output, "ok")
	}
	want := []string{"machine", "ssh", "vm-01", "--", "'systemctl' '--user' 'start' 'x.service'"}
	got := readFakePodmanArgv(t, record)
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("ssh argv = %q, want %q", got, want)
	}
}

func TestMachineSSHTransportCommandCarriesExplicitEnvironment(t *testing.T) {
	record := writeFakePodman(t, "")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	if _, err := transport.RunCommand(context.Background(), "systemctl", []string{"--user", "daemon-reload"}, []string{"FLOW_KEY=value"}, nil); err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	want := []string{"machine", "ssh", "vm-01", "--", "'env' 'FLOW_KEY=value' 'systemctl' '--user' 'daemon-reload'"}
	got := readFakePodmanArgv(t, record)
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("ssh argv = %q, want %q", got, want)
	}
}

func TestMachineSSHTransportFileOperations(t *testing.T) {
	record := writeFakePodman(t, "")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})
	unitDir := "/home/machine-user/.config/containers/systemd"

	if err := transport.EnsureUnitDir(context.Background(), unitDir, 0o700); err != nil {
		t.Fatalf("EnsureUnitDir() error = %v", err)
	}
	want := []string{"machine", "ssh", "vm-01", "--", "'sh' '-c' " + machineShellQuote("mkdir -p -- '"+unitDir+"' && chmod 0700 -- '"+unitDir+"'")}
	got := readFakePodmanArgv(t, record)
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("EnsureUnitDir argv = %q, want %q", got, want)
	}

	content := []byte("[Container]\nImage=flow:latest\n")
	if err := transport.WriteUnitFile(context.Background(), unitDir, "flow-app.container", content, 0o644); err != nil {
		t.Fatalf("WriteUnitFile() error = %v", err)
	}
	got = readFakePodmanArgv(t, record)
	scriptWant := "umask 077; cat > '" + unitDir + "/flow-app.container' && chmod 0644 -- '" + unitDir + "/flow-app.container'"
	want = []string{"machine", "ssh", "vm-01", "--", "'sh' '-c' " + machineShellQuote(scriptWant)}
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("WriteUnitFile argv = %q, want %q", got, want)
	}
	// The unit content travels as stdin, never as a shell argument.
	if !strings.HasSuffix(string(dataOf(t, record)), string(content)) {
		t.Errorf("WriteUnitFile stdin = %q, want %q", dataOf(t, record), content)
	}

	if err := transport.RemoveUnitFile(context.Background(), unitDir, "flow-app.container"); err != nil {
		t.Fatalf("RemoveUnitFile() error = %v", err)
	}
	got = readFakePodmanArgv(t, record)
	scriptWant = "[ ! -e '" + unitDir + "/flow-app.container' ] || rm -- '" + unitDir + "/flow-app.container'"
	want = []string{"machine", "ssh", "vm-01", "--", "'sh' '-c' " + machineShellQuote(scriptWant)}
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("RemoveUnitFile argv = %q, want %q", got, want)
	}
}

func dataOf(t *testing.T, record string) []byte {
	t.Helper()
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("record file: %v", err)
	}
	return data
}

func TestMachineSSHTransportReadAndList(t *testing.T) {
	record := writeFakePodman(t, "[Container]\nImage=flow:latest\n")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	content, err := transport.ReadUnitFile(context.Background(), "/home/machine-user/.config/containers/systemd", "flow-app.container")
	if err != nil {
		t.Fatalf("ReadUnitFile() error = %v", err)
	}
	if string(content) != "[Container]\nImage=flow:latest\n" {
		t.Errorf("ReadUnitFile() = %q", content)
	}
	got := readFakePodmanArgv(t, record)
	unitPath := "/home/machine-user/.config/containers/systemd/flow-app.container"
	scriptWant := "[ -e '" + unitPath + "' ] || exit 44; cat -- '" + unitPath + "'"
	want := []string{"machine", "ssh", "vm-01", "--", "'sh' '-c' " + machineShellQuote(scriptWant)}
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("ReadUnitFile argv = %q, want %q", got, want)
	}
}

// TestMachineSSHTransportReadUnitFileMissingReportsNotExist proves the
// executor contract for a unit file that does not exist inside the VM: the
// distinctive missing-file exit status translates into an error matching
// os.ErrNotExist, exactly like the local executor's ENOENT result, so the
// unchanged and first-start checks treat absent units as missing instead of
// failing (card 0429-008 Daredevil rework item 1).
func TestMachineSSHTransportReadUnitFileMissingReportsNotExist(t *testing.T) {
	record := filepath.Join(t.TempDir(), "argv.txt")
	t.Setenv("PODMAN_ARG_RECORD", record)
	writeFakeCommand(t, "podman", "printf '%s\\n' \"$@\" > \"$PODMAN_ARG_RECORD\"\n"+
		"cat >> \"$PODMAN_ARG_RECORD\"\n"+
		"echo 'cat: /home/machine-user/.config/containers/systemd/gone.container: No such file or directory' >&2\n"+
		"exit 44\n")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	_, err := transport.ReadUnitFile(context.Background(), "/home/machine-user/.config/containers/systemd", "gone.container")
	if err == nil {
		t.Fatal("ReadUnitFile() for a missing unit file: expected an error, got nil")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadUnitFile() error = %v (%T), want it to match os.ErrNotExist", err, err)
	}
	got := readFakePodmanArgv(t, record)
	unitPath := "/home/machine-user/.config/containers/systemd/gone.container"
	scriptWant := "[ -e '" + unitPath + "' ] || exit 44; cat -- '" + unitPath + "'"
	want := []string{"machine", "ssh", "vm-01", "--", "'sh' '-c' " + machineShellQuote(scriptWant)}
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("ReadUnitFile argv = %q, want %q", got, want)
	}
}

// TestMachineSSHTransportReadUnitFileOtherFailuresStayReal proves a unit
// read failure that is not the missing-file status remains a real
// *CommandError and never degrades into os.ErrNotExist.
func TestMachineSSHTransportReadUnitFileOtherFailuresStayReal(t *testing.T) {
	t.Setenv("PODMAN_ARG_RECORD", filepath.Join(t.TempDir(), "argv.txt"))
	writeFakeCommand(t, "podman", "echo 'cat: read error' >&2\nexit 1\n")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	_, err := transport.ReadUnitFile(context.Background(), "/home/machine-user/.config/containers/systemd", "flow-app.container")
	if err == nil {
		t.Fatal("ReadUnitFile() with a failing machine session: expected an error, got nil")
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadUnitFile() error = %v, want a real failure, not os.ErrNotExist", err)
	}
	var commandErr *CommandError
	if !errors.As(err, &commandErr) {
		t.Fatalf("ReadUnitFile() error = %T, want *CommandError", err)
	}
}

// TestMachineSSHTransportTempDirAndGeneratorRouting proves the temporary
// validation staging directory and the generator resolution run inside the
// machine session with their native scripts.
func TestMachineSSHTransportTempDirAndGeneratorRouting(t *testing.T) {
	record := writeFakePodman(t, "/tmp/baseharbor-quadlet-validate-abc123\n")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	dir, err := transport.MakeTempUnitDir(context.Background())
	if err != nil {
		t.Fatalf("MakeTempUnitDir() error = %v", err)
	}
	if dir != "/tmp/baseharbor-quadlet-validate-abc123" {
		t.Errorf("MakeTempUnitDir() = %q", dir)
	}
	got := readFakePodmanArgv(t, record)
	want := []string{"machine", "ssh", "vm-01", "--", "'sh' '-c' 'mktemp -d /tmp/baseharbor-quadlet-validate-XXXXXX'"}
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("MakeTempUnitDir argv = %q, want %q", got, want)
	}

	if err := transport.RemoveUnitDir(context.Background(), "/tmp/baseharbor-quadlet-validate-abc123"); err != nil {
		t.Fatalf("RemoveUnitDir() error = %v", err)
	}
	got = readFakePodmanArgv(t, record)
	quoted := "'/tmp/baseharbor-quadlet-validate-abc123'"
	want = []string{"machine", "ssh", "vm-01", "--", "'sh' '-c' " + machineShellQuote("[ ! -e "+quoted+" ] || rm -rf -- "+quoted)}
	if len(got) < len(want) || strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("RemoveUnitDir argv = %q, want %q", got, want)
	}
}

// TestMachineSSHTransportGeneratorPathResolvesInsideVM proves the generator
// resolution reports the in-VM path and surfaces a machine failure as a real
// error instead of a host lookup (a Darwin host has no local generator).
func TestMachineSSHTransportGeneratorPathResolvesInsideVM(t *testing.T) {
	record := writeFakePodman(t, "/usr/lib/systemd/system-generators/podman-system-generator\n")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	path, err := transport.GeneratorPath(context.Background())
	if err != nil {
		t.Fatalf("GeneratorPath() error = %v", err)
	}
	if path != "/usr/lib/systemd/system-generators/podman-system-generator" {
		t.Errorf("GeneratorPath() = %q", path)
	}
	got := readFakePodmanArgv(t, record)
	if len(got) != 5 || !strings.HasPrefix(got[4], "'sh' '-c' ") || !strings.Contains(got[4], "podman-system-generator") {
		t.Errorf("GeneratorPath argv = %q", got)
	}

	t.Setenv("PODMAN_ARG_RECORD", filepath.Join(t.TempDir(), "argv.txt"))
	writeFakeCommand(t, "podman", "exit 1\n")
	if _, err := transport.GeneratorPath(context.Background()); err == nil {
		t.Fatal("GeneratorPath() with a failing machine session: expected an error, got nil")
	} else if !strings.Contains(err.Error(), "Quadlet generator") {
		t.Errorf("GeneratorPath() error = %v, want a generator resolution error", err)
	}
}

func TestMachineSSHTransportListParsesFileNames(t *testing.T) {
	record := writeFakePodman(t, "flow-app.container\nflow-app.env\nnested-dir\n")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	names, err := transport.ListUnitFiles(context.Background(), "/home/machine-user/.config/containers/systemd")
	if err != nil {
		t.Fatalf("ListUnitFiles() error = %v", err)
	}
	if len(names) != 3 || names[0] != "flow-app.container" || names[2] != "nested-dir" {
		t.Errorf("ListUnitFiles() = %v", names)
	}
	got := readFakePodmanArgv(t, record)
	if len(got) != 5 || !strings.HasPrefix(got[4], "'sh' '-c' '[ -d ") {
		t.Errorf("ListUnitFiles argv = %q", got)
	}
}

func TestMachineSSHTransportReportsCommandFailures(t *testing.T) {
	binDir := t.TempDir()
	record := filepath.Join(binDir, "argv.txt")
	t.Setenv("PODMAN_ARG_RECORD", record)
	writeFakeCommand(t, "podman", "echo machine-ssh-failed >&2\nexit 255\n")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	_, err := transport.RunCommand(context.Background(), "systemctl", []string{"--user", "start", "x.service"}, nil, nil)
	if err == nil {
		t.Fatal("RunCommand() expected an error for a failing machine session")
	}
	var commandErr *CommandError
	if !errors.As(err, &commandErr) {
		t.Fatalf("RunCommand() error = %T, want *CommandError", err)
	}
	if commandErr.ExitCode != 255 {
		t.Errorf("CommandError.ExitCode = %d, want 255", commandErr.ExitCode)
	}
	if !strings.Contains(commandErr.Stderr, "machine-ssh-failed") {
		t.Errorf("CommandError.Stderr = %q", commandErr.Stderr)
	}
}

func TestMachineDestroyRetiresOwnedBootDefinitionsWithoutNativeObjects(t *testing.T) {
	for _, project := range []string{"bh-fixture-demo-dev", "bh-fixture-shared"} {
		t.Run(project, func(t *testing.T) {
			provider, dir := machineDestroyFixture(t)
			testDestroyOwnedBootDefinitions(t, provider, dir, project, project == "bh-fixture-demo-dev")
		})
	}
}

func TestLocalDestroyRetiresOwnedBootDefinitionsWithoutNativeObjects(t *testing.T) {
	if hostplatform.IsDarwin() {
		t.Skip("the local Quadlet witness requires Linux stat and procfs")
	}
	t.Setenv("HOME", t.TempDir())
	dir, err := quadletUserUnitDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	commands := filepath.Join(t.TempDir(), "systemctl.log")
	t.Setenv("QUADLET_TEST_COMMANDS", commands)
	writeFakeCommand(t, "systemctl", `
printf '%s\n' "$*" >> "$QUADLET_TEST_COMMANDS"
case "$*" in
"--user show --property=LoadState --property=SourcePath bh-fixture-demo-dev-broker.service")
  printf 'LoadState=loaded\nSourcePath=%s/.config/containers/systemd/bh-fixture-demo-dev-broker.container\n' "$HOME" ;;
"--user stop bh-fixture-demo-dev-broker.service"|"--user daemon-reload") exit 0 ;;
*) exit 12 ;;
esac`)
	bin := writeFakeCommand(t, "podman", `case "$1 $2" in
"volume ls")
  if [ -n "${QUADLET_TEST_LIVE_VOLUME:-}" ]; then printf '%s\n' "$QUADLET_TEST_LIVE_VOLUME"; fi ;;
"volume inspect")
  printf '%s|bh-fixture-demo-dev|bh-fixture-demo-dev\n' "$QUADLET_TEST_LIVE_VOLUME" ;;
"volume rm") exit 12 ;;
ps\ *|container\ *|network\ *) exit 0 ;;
*) exit 12 ;;
esac`)
	provider := Provider{Compose: bhruntime.NewCLIBackend(filepath.Join(bin, "podman"))}
	testDestroyOwnedBootDefinitions(t, provider, dir, "bh-fixture-demo-dev", true)
	log, err := os.ReadFile(commands)
	if err != nil || !strings.Contains(string(log), "--user stop bh-fixture-demo-dev-broker.service\n--user daemon-reload\n") {
		t.Fatalf("verified local boot unit was not stopped and reloaded: %s (%v)", log, err)
	}
}

func TestLocalDestroyRefusesDifferentSystemdUnitSource(t *testing.T) {
	commands := filepath.Join(t.TempDir(), "systemctl.log")
	t.Setenv("QUADLET_TEST_COMMANDS", commands)
	writeFakeCommand(t, "systemctl", `
printf '%s\n' "$*" >> "$QUADLET_TEST_COMMANDS"
printf 'LoadState=loaded\nSourcePath=/external/manual.container\n'
`)
	path := filepath.Join(t.TempDir(), "bh-fixture-demo-dev-broker.container")
	if err := stopLocalQuadletOwner(context.Background(), path); !errors.Is(err, ErrResourceOwnership) {
		t.Fatalf("different effective unit owner must fail closed: %v", err)
	}
	log, err := os.ReadFile(commands)
	if err != nil || strings.Contains(string(log), " stop ") {
		t.Fatalf("foreign effective unit was sent a stop: %s (%v)", log, err)
	}
}

func testDestroyOwnedBootDefinitions(t *testing.T, provider Provider, dir, project string, stableImage bool) {
	t.Helper()
	network := project + "-observability"
	volume := project + "_state"
	kept := project + "_kept"
	broker := project + "-broker"
	image := "Image=" + broker + ".build\n"
	if stableImage {
		image = "Image=localhost/" + broker + ":quadlet\nPull=never\n"
	}
	container := "[Unit]\nDescription=BaseHarbor Quadlet service " + project + "/broker\n\n[Container]\n" +
		image + "ContainerName=" + broker + "\nEnvironmentFile=./" + broker + ".env\n" +
		"Label=com.docker.compose.project=" + project + "\nLabel=io.podman.compose.project=" + project + "\n" +
		"Label=com.docker.compose.service=broker\nLabel=io.podman.compose.service=broker\n"
	labels := "Label=com.docker.compose.project=" + project + "\nLabel=io.podman.compose.project=" + project + "\n"
	files := map[string]string{
		broker + ".container": container,
		broker + ".env":       "BROKER_BINDING=fixture\n",
		broker + ".build":     "[Unit]\nDescription=BaseHarbor Quadlet build for " + project + "/broker\n[Build]\nImageTag=localhost/" + broker + ":quadlet\n",
		quadletResourceUnitBase(project, "", network) + ".network": "[Network]\nNetworkName=" + network + "\n" + labels,
		quadletResourceUnitBase(project, "", volume) + ".volume":   "[Volume]\nVolumeName=" + volume + "\n" + labels,
		quadletResourceUnitBase(project, "", kept) + ".volume":     "[Volume]\nVolumeName=" + kept + "\n" + labels,
		project + "-foreign.container":                             "[Container]\nContainerName=unrelated\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	listed, err := provider.ListProjectResourcesForDestroy(ctx, project)
	if err != nil || len(listed) != 4 {
		t.Fatalf("destruction owner inventory = %v, %v", listed, err)
	}
	if provider.machine == nil {
		for _, resource := range listed {
			if resource.Kind != quadletUnitResourceKind {
				t.Fatalf("absent native object appeared in the Linux destruction preview: %+v", resource)
			}
		}
	}
	workload := []ProjectResource{{Kind: "container", Name: broker + "-1"}, {Kind: "network", Name: network}}
	if err := provider.DestroyOwnedProjectResources(ctx, project, workload); err != nil {
		t.Fatalf("remove selected workload materials: %v", err)
	}
	for _, name := range []string{broker + ".container", broker + ".env", broker + ".build", quadletResourceUnitBase(project, "", network) + ".network"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("destroy left selected Quadlet boot owner %s: %v", name, err)
		}
	}
	selectedVolume := ProjectResource{Kind: "volume", Name: volume}
	retainedVolume := ProjectResource{Kind: "volume", Name: kept}
	if provider.machine == nil {
		selectedVolume = ProjectResource{Kind: quadletUnitResourceKind, Name: quadletResourceUnitBase(project, "", volume) + ".volume"}
		retainedVolume = ProjectResource{Kind: quadletUnitResourceKind, Name: quadletResourceUnitBase(project, "", kept) + ".volume"}
	}
	if err := provider.DestroyOwnedProjectResources(ctx, project, []ProjectResource{selectedVolume}); err != nil {
		t.Fatalf("remove separately selected data volume boot owner: %v", err)
	}
	listed, err = provider.ListProjectResourcesForDestroy(ctx, project)
	if err != nil || len(listed) != 1 || listed[0] != retainedVolume {
		t.Fatalf("remaining destructive inventory = %v, %v", listed, err)
	}
	if provider.machine == nil {
		t.Setenv("QUADLET_TEST_LIVE_VOLUME", kept)
		if err := provider.DestroyOwnedProjectResources(ctx, project, listed); !errors.Is(err, ErrResourceOwnership) {
			t.Fatalf("a volume that appeared after the unit-only preview must be preserved: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, retainedVolume.Name)); err != nil {
			t.Fatalf("definition of a newly live volume was removed: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, project+"-foreign.container")); err != nil {
		t.Fatalf("foreign colonamed Quadlet must be preserved: %v", err)
	}
}

func TestMachineDestroyRejectsConflictingRewrittenBuildOwner(t *testing.T) {
	provider, dir := machineDestroyFixture(t)
	project, service := "bh-fixture-demo-dev", "demo-app"
	base := project + "-" + service
	tag := "localhost/" + base + ":quadlet"
	primary := "[Unit]\nDescription=BaseHarbor Quadlet service " + project + "/" + service + "\n\n[Container]\n" +
		"Image=" + tag + "\nPull=never\nContainerName=" + base + "\n" +
		"Label=com.docker.compose.project=" + project + "\nLabel=io.podman.compose.project=" + project + "\n" +
		"Label=com.docker.compose.service=" + service + "\nLabel=io.podman.compose.service=" + service + "\n"
	companion := "[Unit]\nDescription=BaseHarbor Quadlet build for bh-foreign/demo-app\n[Build]\nImageTag=" + tag + "\n"
	for filename, content := range map[string]string{base + ".container": primary, base + ".build": companion} {
		if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := provider.DestroyOwnedProjectResources(context.Background(), project, []ProjectResource{{Kind: "container", Name: base}})
	if !errors.Is(err, ErrResourceOwnership) {
		t.Fatalf("conflicting companion owner: %v", err)
	}
	for filename, content := range map[string]string{base + ".container": primary, base + ".build": companion} {
		got, err := os.ReadFile(filepath.Join(dir, filename))
		if err != nil || string(got) != content {
			t.Fatalf("changed or removed %s after conflicting owner: %v", filename, err)
		}
	}
}

func TestMachineDestroyRejectsChangedGuestDefinition(t *testing.T) {
	provider, dir := machineDestroyFixture(t)
	path := filepath.Join(dir, "owned.network")
	original := []byte("[Network]\nNetworkName=owned\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	snapshots, err := provider.machineQuadletSnapshots(ctx, dir, []string{"owned.network"})
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, "replacement.network")
	if err := os.WriteFile(replacement, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if err := provider.removeMachineQuadletDefinition(ctx, snapshots["owned.network"].definition); err == nil {
		t.Fatal("same-content replacement inode was retired")
	}
	snapshots, err = provider.machineQuadletSnapshots(ctx, dir, []string{"owned.network"})
	if err != nil {
		t.Fatal(err)
	}
	changed := []byte("[Network]\nNetworkName=foreign\n")
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := provider.removeMachineQuadletDefinition(ctx, snapshots["owned.network"].definition); err == nil {
		t.Fatal("changed content on the same inode was retired")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(changed) {
		t.Fatalf("replacement definition was not preserved: %q, %v", got, err)
	}
}

func machineDestroyFixture(t *testing.T) (Provider, string) {
	t.Helper()
	if hostplatform.IsDarwin() {
		t.Skip("the local transport fixture runs the Linux guest stat and procfs checks")
	}
	writeFakeCommand(t, "systemctl", `case "$*" in
	"--user daemon-reload") exit 0 ;;
	*) exit 12 ;;
esac`)
	bin := writeFakeCommand(t, "podman", `
if [ "$1" = machine ] && [ "$2" = ssh ] && [ "$4" = -- ]; then
	exec /bin/sh -c "$5"
fi
case "$1" in
	ps|container|network|volume) exit 0 ;;
	*) exit 12 ;;
esac
`)
	binding := machineTestBinding()
	executor := newTestMachineExecutor(t, binding, machineObserverFor(machineTestState()), NewMachineSSHTransport(binding)).(*machineExecutor)
	dir := t.TempDir()
	executor.unitDir = dir
	return Provider{
		Compose: bhruntime.NewCLIBackend(filepath.Join(bin, "podman")),
		machine: &localMachine{MachineEndpointBinding: binding}, executor: executor,
	}, dir
}
