package podman

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeCommand installs an executable named name in a fresh directory
// prepended to PATH and returns the directory. The fake lets tests observe
// the exact environment the Executor hands to a command.
func writeFakeCommand(t *testing.T, name, body string) string {
	t.Helper()
	binDir := t.TempDir()
	path := filepath.Join(binDir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("failed to write fake %s: %v", name, err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return binDir
}

func TestLocalExecutorUnitDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	executor := newLocalExecutor()
	unitDir, err := executor.UnitDir()
	if err != nil {
		t.Fatalf("UnitDir() error = %v", err)
	}

	expected := filepath.Join(home, ".config", "containers", "systemd")
	if unitDir != expected {
		t.Errorf("UnitDir() = %q, want %q", unitDir, expected)
	}
}

func TestLocalExecutorUnitDirIsolatedFromXDGConfig(t *testing.T) {
	// Card 0429-018: the unit directory resolves from HOME, not from
	// XDG_CONFIG_HOME. Application-scoped XDG_CONFIG_HOME must not redirect
	// the Quadlet unit directory.
	home := t.TempDir()
	isolatedConfig := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", isolatedConfig)

	executor := newLocalExecutor()
	unitDir, err := executor.UnitDir()
	if err != nil {
		t.Fatalf("UnitDir() error = %v", err)
	}

	expected := filepath.Join(home, ".config", "containers", "systemd")
	if unitDir != expected {
		t.Errorf("UnitDir() = %q, want %q (must not use XDG_CONFIG_HOME)", unitDir, expected)
	}
}

func TestLocalExecutorRuntimeEnvIncludesXDGRuntimeDir(t *testing.T) {
	// Card 0429-018: when XDG_RUNTIME_DIR is not set, the runtime environment
	// must include it derived from the UID.
	// Unset both variables so quadletUserRuntimeEnv() derives them.
	os.Unsetenv("XDG_RUNTIME_DIR")
	os.Unsetenv("DBUS_SESSION_BUS_ADDRESS")

	executor := newLocalExecutor()
	env, err := executor.RuntimeEnv()
	if err != nil {
		t.Fatalf("RuntimeEnv() error = %v", err)
	}

	var foundRuntimeDir, foundDBus bool
	for _, entry := range env {
		if strings.HasPrefix(entry, "XDG_RUNTIME_DIR=") {
			value := strings.TrimPrefix(entry, "XDG_RUNTIME_DIR=")
			if value != "" {
				foundRuntimeDir = true
			}
		}
		if strings.HasPrefix(entry, "DBUS_SESSION_BUS_ADDRESS=") {
			value := strings.TrimPrefix(entry, "DBUS_SESSION_BUS_ADDRESS=")
			if value != "" {
				foundDBus = true
			}
		}
	}

	if !foundRuntimeDir {
		t.Error("XDG_RUNTIME_DIR not found with non-empty value in runtime environment")
	}
	if !foundDBus {
		t.Error("DBUS_SESSION_BUS_ADDRESS not found with non-empty value in runtime environment")
	}
}

func TestLocalExecutorRuntimeEnvPreservesExplicitXDGRuntimeDir(t *testing.T) {
	// Card 0429-018: when XDG_RUNTIME_DIR is explicitly set, the runtime
	// environment must preserve it without appending a duplicate.
	explicitRuntimeDir := filepath.Join(t.TempDir(), "explicit-runtime")
	os.MkdirAll(explicitRuntimeDir, 0o700)
	t.Setenv("XDG_RUNTIME_DIR", explicitRuntimeDir)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")

	executor := newLocalExecutor()
	env, err := executor.RuntimeEnv()
	if err != nil {
		t.Fatalf("RuntimeEnv() error = %v", err)
	}

	var runtimeDirValues []string
	for _, entry := range env {
		if strings.HasPrefix(entry, "XDG_RUNTIME_DIR=") {
			runtimeDirValues = append(runtimeDirValues, strings.TrimPrefix(entry, "XDG_RUNTIME_DIR="))
		}
	}

	if len(runtimeDirValues) != 1 {
		t.Errorf("expected exactly one XDG_RUNTIME_DIR entry, got %d", len(runtimeDirValues))
	}
	if len(runtimeDirValues) == 1 && runtimeDirValues[0] != explicitRuntimeDir {
		t.Errorf("XDG_RUNTIME_DIR = %q, want %q", runtimeDirValues[0], explicitRuntimeDir)
	}
}

func TestLocalExecutorReadUnitFile(t *testing.T) {
	unitDir := t.TempDir()
	unitName := "test.container"
	content := []byte("[Container]\nImage=test:latest\n")

	if err := os.WriteFile(filepath.Join(unitDir, unitName), content, 0o644); err != nil {
		t.Fatalf("failed to write test unit file: %v", err)
	}

	executor := newLocalExecutor()
	readContent, err := executor.ReadUnitFile(context.Background(), unitDir, unitName)
	if err != nil {
		t.Fatalf("ReadUnitFile() error = %v", err)
	}

	if string(readContent) != string(content) {
		t.Errorf("ReadUnitFile() = %q, want %q", string(readContent), string(content))
	}
}

func TestLocalExecutorWriteUnitFile(t *testing.T) {
	unitDir := t.TempDir()
	unitName := "test.container"
	content := []byte("[Container]\nImage=test:latest\n")

	executor := newLocalExecutor()
	if err := executor.WriteUnitFile(context.Background(), unitDir, unitName, content, 0o644); err != nil {
		t.Fatalf("WriteUnitFile() error = %v", err)
	}

	writtenContent, err := os.ReadFile(filepath.Join(unitDir, unitName))
	if err != nil {
		t.Fatalf("failed to read written unit file: %v", err)
	}

	if string(writtenContent) != string(content) {
		t.Errorf("written content = %q, want %q", string(writtenContent), string(content))
	}
}

func TestLocalExecutorRemoveUnitFile(t *testing.T) {
	unitDir := t.TempDir()
	unitName := "test.container"
	unitPath := filepath.Join(unitDir, unitName)

	if err := os.WriteFile(unitPath, []byte("test"), 0o644); err != nil {
		t.Fatalf("failed to write test unit file: %v", err)
	}

	executor := newLocalExecutor()
	if err := executor.RemoveUnitFile(context.Background(), unitDir, unitName); err != nil {
		t.Fatalf("RemoveUnitFile() error = %v", err)
	}

	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Error("unit file still exists after removal")
	}
}

func TestLocalExecutorRunCommandSuccess(t *testing.T) {
	ctx := context.Background()
	executor := newLocalExecutor()

	output, err := executor.RunCommand(ctx, "echo", []string{"test-output"}, nil, nil)
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}

	if strings.TrimSpace(output) != "test-output" {
		t.Errorf("RunCommand() output = %q, want %q", strings.TrimSpace(output), "test-output")
	}
}

func TestLocalExecutorRunCommandWithInput(t *testing.T) {
	ctx := context.Background()
	executor := newLocalExecutor()

	input := []byte("input-data\n")
	output, err := executor.RunCommand(ctx, "cat", nil, nil, input)
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}

	if string(output) != string(input) {
		t.Errorf("RunCommand() output = %q, want %q", string(output), string(input))
	}
}

func TestLocalExecutorRunCommandWithEnv(t *testing.T) {
	ctx := context.Background()
	executor := newLocalExecutor()

	env := []string{"TEST_ENV_VAR=hello-from-env"}
	output, err := executor.RunCommand(ctx, "printenv", []string{"TEST_ENV_VAR"}, env, nil)
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}

	if strings.TrimSpace(output) != "hello-from-env" {
		t.Errorf("RunCommand() output = %q, want %q", strings.TrimSpace(output), "hello-from-env")
	}
}

func TestLocalExecutorRunCommandFailure(t *testing.T) {
	ctx := context.Background()
	executor := newLocalExecutor()

	_, err := executor.RunCommand(ctx, "false", nil, nil, nil)
	if err == nil {
		t.Fatal("RunCommand() expected error for failing command")
	}

	cmdErr, ok := err.(*CommandError)
	if !ok {
		t.Fatalf("RunCommand() error type = %T, want *CommandError", err)
	}
	if cmdErr.Name != "false" {
		t.Errorf("CommandError.Name = %q, want %q", cmdErr.Name, "false")
	}
}

func TestLocalExecutorRunCommandNotFound(t *testing.T) {
	ctx := context.Background()
	executor := newLocalExecutor()

	_, err := executor.RunCommand(ctx, "definitely-not-a-real-command-12345", nil, nil, nil)
	if err == nil {
		t.Fatal("RunCommand() expected error for non-existent command")
	}

	if !strings.Contains(err.Error(), "definitely-not-a-real-command-12345") {
		t.Errorf("error should mention command name, got: %v", err)
	}
}

func TestLocalExecutorRunCommandPodmanFiltersXDGStorageEnv(t *testing.T) {
	// Card 0429-018 runtime gate (Executed podman · lifecycle): Podman
	// commands through the Executor must resolve the default host storage the
	// user systemd Quadlet units use. The application-scoped
	// XDG_CONFIG_HOME/XDG_DATA_HOME overrides are filtered exactly like
	// runtimeCommandEnv, while the rest of the runtime environment
	// (XDG_RUNTIME_DIR, explicit markers) is preserved. Without the filter a
	// probe such as podman volume exists would query an empty isolated
	// application storage and report resources systemd --user created as
	// missing.
	body := "printf 'XDG_CONFIG_HOME=[%s]\\n' \"${XDG_CONFIG_HOME-}\"\n" +
		"printf 'XDG_DATA_HOME=[%s]\\n' \"${XDG_DATA_HOME-}\"\n" +
		"printf 'XDG_RUNTIME_DIR=[%s]\\n' \"${XDG_RUNTIME_DIR-}\"\n" +
		"printf 'MARKER=[%s]\\n' \"${BASEHARBOR_ENV_MARKER-}\"\n"
	writeFakeCommand(t, "podman", body)
	runtimeDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	isolatedConfig := filepath.Join(t.TempDir(), "isolated-config")
	isolatedData := filepath.Join(t.TempDir(), "isolated-data")
	t.Setenv("XDG_CONFIG_HOME", isolatedConfig)
	t.Setenv("XDG_DATA_HOME", isolatedData)
	t.Setenv("BASEHARBOR_ENV_MARKER", "marker-value")

	executor := newLocalExecutor()
	env, err := executor.RuntimeEnv()
	if err != nil {
		t.Fatalf("RuntimeEnv() error = %v", err)
	}
	output, err := executor.RunCommand(context.Background(), "podman",
		[]string{"container", "exists", "demo"}, env, nil)
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	for _, line := range []string{
		"XDG_CONFIG_HOME=[]",
		"XDG_DATA_HOME=[]",
		"XDG_RUNTIME_DIR=[" + runtimeDir + "]",
		"MARKER=[marker-value]",
	} {
		if !strings.Contains(output, line) {
			t.Errorf("podman environment output missing %q; got:\n%s", line, output)
		}
	}
}

func TestLocalExecutorRunCommandNonPodmanKeepsXDGStorageEnv(t *testing.T) {
	// The storage-env filter applies to podman commands only. Non-podman
	// commands (for example systemctl --user) keep the full runtime
	// environment including the application-scoped XDG directories.
	writeFakeCommand(t, "systemctl", "printf 'XDG_DATA_HOME=[%s]\\n' \"${XDG_DATA_HOME-}\"\n")
	isolatedData := filepath.Join(t.TempDir(), "isolated-data")
	t.Setenv("XDG_DATA_HOME", isolatedData)

	executor := newLocalExecutor()
	env, err := executor.RuntimeEnv()
	if err != nil {
		t.Fatalf("RuntimeEnv() error = %v", err)
	}
	output, err := executor.RunCommand(context.Background(), "systemctl",
		[]string{"--user", "status"}, env, nil)
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	want := "XDG_DATA_HOME=[" + isolatedData + "]"
	if !strings.Contains(output, want) {
		t.Errorf("non-podman command lost its XDG_DATA_HOME; want %q; got:\n%s", want, output)
	}
}

func TestLocalExecutorRunCommandFailureReportsExitCode(t *testing.T) {
	// CommandError.ExitCode carries the process exit status so callers can
	// distinguish "resource does not exist" (podman exists exits 1) from real
	// failures. A signal-terminated command reports -1.
	ctx := context.Background()
	executor := newLocalExecutor()

	_, err := executor.RunCommand(ctx, "sh", []string{"-c", "exit 7"}, nil, nil)
	if err == nil {
		t.Fatal("RunCommand() expected error for failing command")
	}
	cmdErr, ok := err.(*CommandError)
	if !ok {
		t.Fatalf("RunCommand() error type = %T, want *CommandError", err)
	}
	if cmdErr.ExitCode != 7 {
		t.Errorf("CommandError.ExitCode = %d, want 7", cmdErr.ExitCode)
	}
}

// stubExecutor is a programmable Executor used to verify how the runtime
// resource probe interprets command failures.
type stubExecutor struct {
	runErr error
}

func (s *stubExecutor) RunCommand(ctx context.Context, name string, args []string, env []string, input []byte) (string, error) {
	return "", s.runErr
}

func (s *stubExecutor) UnitDir() (string, error) { return "", nil }

func (s *stubExecutor) ReadUnitFile(_ context.Context, unitDir, name string) ([]byte, error) {
	return nil, os.ErrNotExist
}

func (s *stubExecutor) WriteUnitFile(_ context.Context, unitDir, name string, content []byte, perm os.FileMode) error {
	return nil
}

func (s *stubExecutor) RemoveUnitFile(_ context.Context, unitDir, name string) error { return nil }

func (s *stubExecutor) EnsureUnitDir(_ context.Context, unitDir string, perm os.FileMode) error {
	return nil
}

func (s *stubExecutor) ListUnitFiles(_ context.Context, unitDir string) ([]string, error) {
	return nil, nil
}

func (s *stubExecutor) RuntimeEnv() ([]string, error) { return nil, nil }

func (s *stubExecutor) MakeTempUnitDir(_ context.Context) (string, error) {
	return "", nil
}

func (s *stubExecutor) RemoveUnitDir(_ context.Context, unitDir string) error {
	return nil
}

func (s *stubExecutor) QuadletGeneratorPath(_ context.Context) (string, error) {
	return "", nil
}

// TestLocalExecutorTempUnitDirLifecycle proves the local executor stages the
// generator validation directory under the host temporary directory and
// removes it completely again.
func TestLocalExecutorTempUnitDirLifecycle(t *testing.T) {
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	executor := newLocalExecutor()

	dir, err := executor.MakeTempUnitDir(context.Background())
	if err != nil {
		t.Fatalf("MakeTempUnitDir() error = %v", err)
	}
	if !strings.HasPrefix(filepath.Base(dir), quadletValidateTempPrefix) {
		t.Errorf("MakeTempUnitDir() = %q, want a %s* directory", dir, quadletValidateTempPrefix)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("MakeTempUnitDir() did not create the directory: %v", err)
	}
	if err := executor.WriteUnitFile(context.Background(), dir, "x.container", []byte("[Container]\n"), 0o644); err != nil {
		t.Fatalf("WriteUnitFile() error = %v", err)
	}
	if err := executor.RemoveUnitDir(context.Background(), dir); err != nil {
		t.Fatalf("RemoveUnitDir() error = %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("RemoveUnitDir() left the staging directory behind")
	}
}

// TestQuadletValidateProjectStagingFollowsTempDirAndCleansUp is the local
// regression for the Daredevil rework item 3: the generator validation
// staging directory follows the host temporary directory (TMPDIR) and is
// removed again, so no baseharbor-quadlet-validate-* directory leaks and the
// path never hardcodes /tmp.
func TestQuadletValidateProjectStagingFollowsTempDirAndCleansUp(t *testing.T) {
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	writeFakeCommand(t, "podman-system-generator", "exit 0\n")

	project := QuadletProject{
		Project: "staging",
		Files:   map[string]string{"staging-app.container": "[Container]\nImage=staging:latest\n"},
	}
	if err := quadletValidateProject(context.Background(), project); err != nil {
		t.Fatalf("quadletValidateProject() error = %v", err)
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("ReadDir(TMPDIR) error = %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), quadletValidateTempPrefix) {
			t.Errorf("validate staging directory leaked in TMPDIR: %s", entry.Name())
		}
	}
}

func TestQuadletRuntimeResourceExistsOnlyTreatsExitCodeOneAsMissing(t *testing.T) {
	// Card 0429-018 runtime gate: podman <kind> exists exits 1 when the
	// resource does not exist. Any other command failure is a real error and
	// must not be masked as "missing", otherwise a broken probe silently
	// degrades into restarting units for resources that do exist.
	original := packageExecutor
	t.Cleanup(func() { packageExecutor = original })

	tests := []struct {
		name      string
		runErr    error
		wantExist bool
		wantErr   bool
	}{
		{name: "resource exists", runErr: nil, wantExist: true},
		{
			name:      "exit code one means missing",
			runErr:    &CommandError{Name: "podman", Args: []string{"volume", "exists", "demo"}, ExitCode: 1},
			wantExist: false,
		},
		{
			name:    "exit code 125 is a real failure",
			runErr:  &CommandError{Name: "podman", Args: []string{"volume", "exists", "demo"}, ExitCode: 125},
			wantErr: true,
		},
		{
			name:    "signal termination is a real failure",
			runErr:  &CommandError{Name: "podman", Args: []string{"volume", "exists", "demo"}, ExitCode: -1},
			wantErr: true,
		},
		{
			name:    "non-command failure is a real failure",
			runErr:  errors.New("podman binary unavailable"),
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			packageExecutor = &stubExecutor{runErr: tt.runErr}
			exists, err := quadletRuntimeResourceExists(context.Background(), "volume", "demo")
			if exists != tt.wantExist {
				t.Errorf("quadletRuntimeResourceExists() exists = %v, want %v", exists, tt.wantExist)
			}
			if tt.wantErr && err == nil {
				t.Error("quadletRuntimeResourceExists() expected an error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("quadletRuntimeResourceExists() unexpected error = %v", err)
			}
		})
	}
}
