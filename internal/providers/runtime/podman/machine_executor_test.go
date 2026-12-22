package podman

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// machineCall records one transport call with its exact arguments.
type machineCall struct {
	Op      string
	Name    string
	Args    []string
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

// recordingMachineTransport is a MachineTransport that records every call it
// receives and returns configured results. An invalid machine endpoint must
// never reach this transport.
type recordingMachineTransport struct {
	calls      []machineCall
	listResult []string
	listErr    error
	readResult []byte
	readErr    error
	runResult  string
	runErr     error
}

func (t *recordingMachineTransport) RunCommand(_ context.Context, name string, args []string, _ []string, input []byte) (string, error) {
	t.calls = append(t.calls, machineCall{Op: "run", Name: name, Args: append([]string{}, args...), Input: string(input)})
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
// EnsureUnitDir and WriteUnitFile calls in sorted order, then the daemon
// reload, with no direct host file writes.
func TestMachineExecutorInstallProjectRoutesUnitWrites(t *testing.T) {
	writeFakeCommand(t, "podman-system-generator", "exit 0\n")
	transport := &recordingMachineTransport{}
	useMachineExecutor(t, newTestMachineExecutor(t, machineTestBinding(), machineObserverFor(machineTestState()), transport))

	project := machineFlowProject()
	if err := quadletInstallProject(context.Background(), project); err != nil {
		t.Fatalf("quadletInstallProject() error = %v", err)
	}

	unitDir := "/home/machine-user/.config/containers/systemd"
	// Normalize the generator validation staging directory and the resolved
	// generator path so the recorded seam calls stay exact and deterministic.
	var normalized []string
	for _, call := range transport.calls {
		text := call.String()
		switch {
		case strings.HasPrefix(text, "ensure-dir dir=/tmp/baseharbor-quadlet-validate-"):
			text = "ensure-dir dir=<validate> perm=0700"
		case strings.HasPrefix(text, "write dir=/tmp/baseharbor-quadlet-validate-"):
			head, rest, _ := strings.Cut(text, " dir=/tmp/baseharbor-quadlet-validate-")
			_, tail, _ := strings.Cut(rest, " ")
			text = head + " dir=<validate> " + tail
		case strings.Contains(text, "podman-system-generator"):
			text = "run <generator> --user --dryrun"
		}
		normalized = append(normalized, text)
	}
	want := []string{
		// The install path ensures the VM unit directory and observes it.
		"ensure-dir dir=" + unitDir + " perm=0700",
		"list dir=" + unitDir,
		// Generator validation stages the project through the same seam.
		"ensure-dir dir=<validate> perm=0700",
		"write dir=<validate> file=flow-app.container content=[Container]\nImage=flow:latest\n perm=0644",
		"write dir=<validate> file=flow-app.env content=FLOW_KEY=value\n perm=0600",
		"run <generator> --user --dryrun",
		// The installed listing observes the VM unit directory again.
		"list dir=" + unitDir,
		// The install writes the sorted project files into the VM unit
		// directory, then reloads systemd.
		"ensure-dir dir=" + unitDir + " perm=0700",
		"write dir=" + unitDir + " file=flow-app.container content=[Container]\nImage=flow:latest\n perm=0644",
		"write dir=" + unitDir + " file=flow-app.env content=FLOW_KEY=value\n perm=0600",
		"run systemctl --user daemon-reload",
	}
	if len(normalized) != len(want) {
		t.Fatalf("install recorded calls:\n%s\nwant:\n%s", strings.Join(normalized, "\n"), strings.Join(want, "\n"))
	}
	for i := range want {
		if normalized[i] != want[i] {
			t.Errorf("install call %d = %q, want %q", i, normalized[i], want[i])
		}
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
	want := []string{"machine", "ssh", "vm-01", "--", "systemctl", "--user", "start", "x.service"}
	got := readFakePodmanArgv(t, record)
	if strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("ssh argv = %q, want %q", got, want)
	}
}

func TestMachineSSHTransportCommandCarriesExplicitEnvironment(t *testing.T) {
	record := writeFakePodman(t, "")
	transport := NewMachineSSHTransport(MachineEndpointBinding{MachineName: "vm-01"})

	if _, err := transport.RunCommand(context.Background(), "systemctl", []string{"--user", "daemon-reload"}, []string{"FLOW_KEY=value"}, nil); err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	want := []string{"machine", "ssh", "vm-01", "--", "env", "FLOW_KEY=value", "systemctl", "--user", "daemon-reload"}
	got := readFakePodmanArgv(t, record)
	if strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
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
	want := []string{"machine", "ssh", "vm-01", "--", "sh", "-c", "mkdir -p -- '" + unitDir + "' && chmod 0700 -- '" + unitDir + "'"}
	got := readFakePodmanArgv(t, record)
	if strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("EnsureUnitDir argv = %q, want %q", got, want)
	}

	content := []byte("[Container]\nImage=flow:latest\n")
	if err := transport.WriteUnitFile(context.Background(), unitDir, "flow-app.container", content, 0o644); err != nil {
		t.Fatalf("WriteUnitFile() error = %v", err)
	}
	got = readFakePodmanArgv(t, record)
	scriptWant := "umask 077; cat > '" + unitDir + "/flow-app.container' && chmod 0644 -- '" + unitDir + "/flow-app.container'"
	want = []string{"machine", "ssh", "vm-01", "--", "sh", "-c", scriptWant}
	if strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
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
	want = []string{"machine", "ssh", "vm-01", "--", "sh", "-c", scriptWant}
	if strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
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
	want := []string{"machine", "ssh", "vm-01", "--", "cat", "/home/machine-user/.config/containers/systemd/flow-app.container"}
	if strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("ReadUnitFile argv = %q, want %q", got, want)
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
	if len(got) < 6 || got[4] != "sh" || got[5] != "-c" || !strings.HasPrefix(got[6], "[ -d ") {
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
