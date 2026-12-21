package podman

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	readContent, err := executor.ReadUnitFile(unitDir, unitName)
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
	if err := executor.WriteUnitFile(unitDir, unitName, content, 0o644); err != nil {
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
	if err := executor.RemoveUnitFile(unitDir, unitName); err != nil {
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
