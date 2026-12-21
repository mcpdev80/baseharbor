package podman

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Executor abstracts command and file operations for the Podman provider.
// It enables the same Quadlet realization to run locally (Linux) or inside
// a Podman Machine VM (macOS) without changing the unit rendering or
// lifecycle semantics. The seam is provider-internal and not part of the
// Host Platform Contract.
type Executor interface {
	// RunCommand executes a command with the given arguments and environment.
	// It returns stdout on success or an error combining stderr and exit status.
	RunCommand(ctx context.Context, name string, args []string, env []string, input []byte) (string, error)

	// UnitDir returns the directory where Quadlet unit files are stored.
	// For local execution this is ~/.config/containers/systemd.
	UnitDir() (string, error)

	// ReadUnitFile reads the content of a Quadlet unit file.
	ReadUnitFile(unitDir, name string) ([]byte, error)

	// WriteUnitFile writes a Quadlet unit file.
	WriteUnitFile(unitDir, name string, content []byte, perm os.FileMode) error

	// RemoveUnitFile removes a Quadlet unit file.
	RemoveUnitFile(unitDir, name string) error

	// RuntimeEnv returns the environment for systemctl --user commands.
	// For local execution this includes XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS.
	RuntimeEnv() ([]string, error)
}

// localExecutor executes commands and file operations on the local host.
// This is the default implementation for Linux and preserves the exact
// behavior of the pre-seam code.
type localExecutor struct{}

func newLocalExecutor() Executor {
	return &localExecutor{}
}

func (e *localExecutor) RunCommand(ctx context.Context, name string, args []string, env []string, input []byte) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	if input != nil {
		cmd.Stdin = strings.NewReader(string(input))
	}
	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return string(output), &CommandError{
				Name:   name,
				Args:   args,
				Stderr: string(exitErr.Stderr),
				Err:    err,
			}
		}
		return "", err
	}
	return string(output), nil
}

func (e *localExecutor) UnitDir() (string, error) {
	return quadletUserUnitDir()
}

func (e *localExecutor) ReadUnitFile(unitDir, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(unitDir, name))
}

func (e *localExecutor) WriteUnitFile(unitDir, name string, content []byte, perm os.FileMode) error {
	return os.WriteFile(filepath.Join(unitDir, name), content, perm)
}

func (e *localExecutor) RemoveUnitFile(unitDir, name string) error {
	return os.Remove(filepath.Join(unitDir, name))
}

func (e *localExecutor) RuntimeEnv() ([]string, error) {
	return quadletUserRuntimeEnv(), nil
}

// CommandError captures failed command execution with context.
type CommandError struct {
	Name   string
	Args   []string
	Stderr string
	Err    error
}

func (e *CommandError) Error() string {
	if e.Stderr != "" {
		return e.Name + " " + strings.Join(e.Args, " ") + ": " + e.Stderr
	}
	return e.Name + " " + strings.Join(e.Args, " ") + ": " + e.Err.Error()
}

func (e *CommandError) Unwrap() error {
	return e.Err
}

// packageExecutor is the default executor for Quadlet operations.
// It can be replaced in tests to capture or mock command execution.
var packageExecutor Executor = newLocalExecutor()
