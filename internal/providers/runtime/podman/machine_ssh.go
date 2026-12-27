package podman

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// machineSSHTransport is the production MachineTransport. It realizes every
// operation inside the verified machine with the engine's native
// `podman machine ssh` contract, using the same native CLI selection and
// environment as the engine authority check.
type machineSSHTransport struct {
	binding MachineEndpointBinding
	command string
}

// NewMachineSSHTransport returns the production transport for a machine
// endpoint binding. It performs no validation of its own: callers reach it
// exclusively through NewMachineExecutor, which validates the endpoint
// before every transport call.
func NewMachineSSHTransport(binding MachineEndpointBinding) MachineTransport {
	return machineSSHTransport{binding: binding}
}

func (t machineSSHTransport) ssh(ctx context.Context, argv []string, input []byte) (string, error) {
	command := t.command
	if command == "" {
		var err error
		command, err = exec.LookPath("podman")
		if err != nil {
			return "", err
		}
	}
	// The native SSH client joins all arguments into a shell command for
	// the guest. Quote each argument before that boundary, including the
	// complete script argument of sh -c.
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = machineShellQuote(arg)
	}
	full := []string{"machine", "ssh", t.binding.MachineName, "--", strings.Join(quoted, " ")}
	cmd := exec.CommandContext(ctx, command, full...)
	cmd.Env = runtimeCommandEnv(command)
	if t.command != "" {
		// Machine discovery and the native controller use the same host
		// config. The selected XDG roots were verified before transport.
		cmd.Env = os.Environ()
	}
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		commandErr := &CommandError{
			Name:   "podman",
			Args:   full[:4],
			Stderr: stderr.String(),
			Err:    runErr,
		}
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			commandErr.ExitCode = exit.ExitCode()
		}
		return stdout.String(), commandErr
	}
	return stdout.String(), nil
}

func (t machineSSHTransport) RunCommand(ctx context.Context, name string, args []string, env []string, input []byte) (string, error) {
	argv := append([]string{}, args...)
	argv = append([]string{name}, argv...)
	if len(env) > 0 {
		// The environment travels as explicit assignments so only the validated
		// environment reaches the machine session.
		wrapped := append([]string{"env"}, env...)
		wrapped = append(wrapped, argv...)
		argv = wrapped
	}
	return t.ssh(ctx, argv, input)
}

func (t machineSSHTransport) EnsureUnitDir(ctx context.Context, unitDir string, perm os.FileMode) error {
	script := fmt.Sprintf("mkdir -p -- %s && chmod %s -- %s",
		machineShellQuote(unitDir), machineOctalMode(perm, 0o777), machineShellQuote(unitDir))
	_, err := t.ssh(ctx, []string{"sh", "-c", script}, nil)
	return err
}

// machineUnitMissingExitCode is the distinctive exit status of the machine
// session ReadUnitFile script when the unit file does not exist. It lies far
// outside the status range cat itself produces, so the transport translates
// exactly "missing" into the os.ErrNotExist contract the unchanged and
// first-start checks rely on, instead of reporting a generic *CommandError.
const machineUnitMissingExitCode = 44

func (t machineSSHTransport) ReadUnitFile(ctx context.Context, unitDir, name string) ([]byte, error) {
	target := machineShellQuote(filepath.Join(unitDir, name))
	// The existence probe and the read travel as one machine session script,
	// so a missing unit file surfaces as os.ErrNotExist exactly like the
	// local executor's ENOENT result.
	script := fmt.Sprintf("[ -e %s ] || exit %d; cat -- %s", target, machineUnitMissingExitCode, target)
	output, err := t.ssh(ctx, []string{"sh", "-c", script}, nil)
	if err != nil {
		var commandErr *CommandError
		if errors.As(err, &commandErr) && commandErr.ExitCode == machineUnitMissingExitCode {
			return nil, fmt.Errorf("read unit file %s/%s: %w", unitDir, name, os.ErrNotExist)
		}
		return nil, err
	}
	return []byte(output), nil
}

func (t machineSSHTransport) WriteUnitFile(ctx context.Context, unitDir, name string, content []byte, perm os.FileMode) error {
	path := machineShellQuote(filepath.Join(unitDir, name))
	// The file is created with a private umask first and then set to the exact
	// unit mode, so no window exposes rendered unit content with loose
	// permissions.
	script := fmt.Sprintf("umask 077; cat > %s && chmod %s -- %s",
		path, machineOctalMode(perm, 0o777), path)
	_, err := t.ssh(ctx, []string{"sh", "-c", script}, content)
	return err
}

func (t machineSSHTransport) RemoveUnitFile(ctx context.Context, unitDir, name string) error {
	path := machineShellQuote(filepath.Join(unitDir, name))
	// Removing an already absent unit file succeeds; callers treat a missing
	// file as already removed.
	_, err := t.ssh(ctx, []string{"sh", "-c", fmt.Sprintf("[ ! -e %s ] || rm -- %s", path, path)}, nil)
	return err
}

func (t machineSSHTransport) ListUnitFiles(ctx context.Context, unitDir string) ([]string, error) {
	quoted := machineShellQuote(unitDir)
	script := fmt.Sprintf("[ -d %s ] || exit 0; find %s -maxdepth 1 -type f -printf '%%f\\n'", quoted, quoted)
	output, err := t.ssh(ctx, []string{"sh", "-c", script}, nil)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(output, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

func (t machineSSHTransport) MakeTempUnitDir(ctx context.Context) (string, error) {
	// mktemp -d creates the staging directory uniquely inside the VM, so no
	// host temporary directory is created and no VM staging directory leaks.
	output, err := t.ssh(ctx, []string{"sh", "-c", "mktemp -d /tmp/" + quadletValidateTempPrefix + "XXXXXX"}, nil)
	if err != nil {
		return "", err
	}
	dir := strings.TrimSpace(output)
	if dir == "" {
		return "", errors.New("machine session did not report a temporary unit directory")
	}
	return dir, nil
}

func (t machineSSHTransport) RemoveUnitDir(ctx context.Context, unitDir string) error {
	quoted := machineShellQuote(unitDir)
	_, err := t.ssh(ctx, []string{"sh", "-c", fmt.Sprintf("[ ! -e %s ] || rm -rf -- %s", quoted, quoted)}, nil)
	return err
}

func (t machineSSHTransport) GeneratorPath(ctx context.Context) (string, error) {
	// The generator is resolved inside the VM with the same probe order the
	// local executor applies on the host: PATH first, then the native Quadlet
	// generator locations. A Darwin host has no local generator; the VM does.
	script := "command -v podman-system-generator 2>/dev/null || " +
		"for p in /usr/lib/systemd/system-generators/podman-system-generator /usr/libexec/podman/quadlet; do " +
		"if [ -x \"$p\" ]; then printf '%s\\n' \"$p\"; exit 0; fi; done; exit 1"
	output, err := t.ssh(ctx, []string{"sh", "-c", script}, nil)
	if err != nil {
		return "", fmt.Errorf("resolve the Quadlet generator inside the machine VM: %w", err)
	}
	path := strings.TrimSpace(output)
	if path == "" {
		return "", errors.New("Podman Quadlet generator not found inside the machine VM")
	}
	return path, nil
}

// machineShellQuote quotes a value for a POSIX sh single-quoted argument.
func machineShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// machineOctalMode renders a file mode as the octal argument of chmod.
func machineOctalMode(perm os.FileMode, mask os.FileMode) string {
	return fmt.Sprintf("%04o", uint32(perm&mask))
}
