package podman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"strings"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func (p PodmanProvider) execQuadletProject(ctx context.Context, project, composeFile, envFile, service string, input []byte, args ...string) (string, error) {
	ctx = p.quadletContext(ctx)
	quadlets, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return "", err
	}
	container, ok := quadlets.Containers[service]
	if !ok {
		return "", fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
	}
	output, lookupFailed, execErr := runQuadletExec(ctx, p.CommandPath(), container, "", input, args...)
	if !lookupFailed {
		return output, execErr
	}
	managedAdmin := service == openBaoAdminService && hasCanonicalOpenBaoAdminOwner(project, composeFile, envFile)
	if !managedAdmin && (input != nil || !openBaoMemberStatusArgs(service, args)) {
		return output, execErr
	}
	fallbackOutput, attempted, fallbackErr := p.execOpenBaoUserFallback(ctx, project, service, container, input, args...)
	if !attempted {
		return output, execErr
	}
	return fallbackOutput, fallbackErr
}

func quadletExec(ctx context.Context, runtimeCommand, container string, input []byte, args ...string) (string, error) {
	output, _, err := runQuadletExec(ctx, runtimeCommand, container, "", input, args...)
	return output, err
}

func quadletExecAs(ctx context.Context, runtimeCommand, container, user string, input []byte, args ...string) (string, error) {
	output, _, err := runQuadletExec(ctx, runtimeCommand, container, user, input, args...)
	return output, err
}

func runQuadletExec(ctx context.Context, runtimeCommand, container, user string, input []byte, args ...string) (string, bool, error) {
	full := []string{"exec"}
	if input != nil {
		full = append(full, "-i")
	}
	if user != "" {
		full = append(full, "--user", user)
	}
	full = append(full, container)
	full = append(full, args...)
	cmd := podmanRuntimeCommand(ctx, runtimeCommand, full...)
	cmd.Env = runtimeCommandEnv(runtimeCommand)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		var exit *exec.ExitError
		lookupFailed := false
		if errors.As(err, &exit) && stdout.Len() == 0 &&
			message == "Error: unable to find user openbao: no matching entries in passwd file" {
			// Native Podman can propagate -1 from exec preparation to the
			// process exit status (255), in addition to its generic 125.
			lookupFailed = exit.ExitCode() == 125 || exit.ExitCode() == 255
		}
		return stdout.String(), lookupFailed, fmt.Errorf("podman exec %s: %s", container, message)
	}
	return stdout.String(), false, nil
}

const (
	openBaoAdminService           = "openbao-admin"
	openBaoFallbackImageReference = "docker.io/openbao/openbao:2.7.1"
	openBaoFallbackImageID        = "8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5"
	openBaoFallbackImageDigest    = "sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf"
)

type openBaoContainerIdentity struct {
	ContainerID       string
	ContainerName     string
	Project           string
	Service           string
	Running           bool
	ConfigImage       string
	ImageName         string
	ImageID           string
	ImageDigest       string
	ConfiguredUser    string
	MountDestinations []string
}

const podmanOpenBaoInspectTemplate = `{{json .ID}}{{"\n"}}{{json .Name}}{{"\n"}}{{json .Config.Image}}{{"\n"}}{{json .ImageName}}{{"\n"}}{{json .Image}}{{"\n"}}{{json .ImageDigest}}{{"\n"}}{{json .Config.User}}{{"\n"}}{{range .Mounts}}{{json .Destination}}{{"\n"}}{{end}}`

const openBaoMemberStatusScript = "code=0\n" +
	"BAO_ADDR=https://127.0.0.1:8200 bao status -format=json || code=$?\n" +
	"if [ \"$code\" -eq 0 ] || [ \"$code\" -eq 2 ]; then exit 0; fi\n" +
	"exit \"$code\""

func openBaoMemberStatusArgs(service string, args []string) bool {
	return isOpenBaoMemberService(service) && len(args) == 3 && args[0] == "sh" && args[1] == "-c" && args[2] == openBaoMemberStatusScript
}

func hasCanonicalOpenBaoAdminOwner(project, composeFile, envFile string) bool {
	inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(filepath.Dir(composeFile), project)
	return err == nil && inventory.Files.Compose == composeFile && inventory.Files.Env == envFile
}

// inspectOpenBaoIdentity observes only the fields needed by the
// OpenBao fallback. It binds the generated Quadlet name to the existing
// project/service inventory, then inspects that inventory's immutable ID.
func (p PodmanProvider) inspectOpenBaoIdentity(ctx context.Context, project, service, expectedName string) (openBaoContainerIdentity, error) {
	project = strings.TrimSpace(project)
	if project == "" || expectedName == "" {
		return openBaoContainerIdentity{}, errors.New("a project and owned OpenBao container are required")
	}
	containers, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return openBaoContainerIdentity{}, err
	}
	var selected RuntimeContainer
	count := 0
	for _, container := range containers {
		if container.Project == project && container.Service == service {
			count++
			selected = container
		}
	}
	if count != 1 || selected.ID == "" || selected.Name != expectedName || !selected.Running {
		return openBaoContainerIdentity{}, errors.New("OpenBao service does not have one running Quadlet-owned project/service container")
	}
	out, err := p.DirectOutput(ctx, "container", "inspect", "--format", podmanOpenBaoInspectTemplate, selected.ID)
	if err != nil {
		return openBaoContainerIdentity{}, fmt.Errorf("inspect Podman OpenBao container by ID: %w", err)
	}
	parts := strings.Split(strings.TrimSpace(out), "\n")
	if len(parts) < 7 {
		return openBaoContainerIdentity{}, errors.New("Podman returned an incomplete OpenBao container identity")
	}
	values := make([]string, 7)
	for i := range values {
		if err := json.Unmarshal([]byte(parts[i]), &values[i]); err != nil {
			return openBaoContainerIdentity{}, errors.New("Podman returned an invalid OpenBao container identity")
		}
	}
	containerName := strings.TrimPrefix(values[1], "/")
	if values[0] != selected.ID || containerName != expectedName {
		return openBaoContainerIdentity{}, errors.New("Podman OpenBao container identity no longer matches its owned Quadlet container")
	}
	identity := openBaoContainerIdentity{
		ContainerID:    values[0],
		ContainerName:  containerName,
		Project:        project,
		Service:        service,
		Running:        selected.Running,
		ConfigImage:    values[2],
		ImageName:      values[3],
		ImageID:        values[4],
		ImageDigest:    values[5],
		ConfiguredUser: values[6],
	}
	for _, encoded := range parts[7:] {
		var destination string
		if err := json.Unmarshal([]byte(encoded), &destination); err != nil || !strings.HasPrefix(destination, "/") {
			return openBaoContainerIdentity{}, errors.New("Podman returned an invalid OpenBao mount destination")
		}
		identity.MountDestinations = append(identity.MountDestinations, path.Clean(destination))
	}
	return identity, nil
}

// execOpenBaoUserFallback keeps image/owner proof and numeric-user
// execution private to the Podman adapter.
func (p PodmanProvider) execOpenBaoUserFallback(ctx context.Context, project, service, container string, input []byte, args ...string) (output string, attempted bool, err error) {
	ctx = p.quadletContext(ctx)
	first, err := p.inspectOpenBaoIdentity(ctx, project, service, container)
	if err != nil || !first.verified() {
		return "", false, nil
	}
	current, err := p.inspectOpenBaoIdentity(ctx, project, service, container)
	if err != nil || !reflect.DeepEqual(current, first) {
		return "", false, nil
	}
	output, err = quadletExecAs(ctx, p.CommandPath(), first.ContainerID, "100:1000", input, args...)
	return output, true, err
}

// verified applies the single image allowlist and
// mount boundary used by the OpenBao-only numeric-user fallback.
func (identity openBaoContainerIdentity) verified() bool {
	if identity.ContainerID == "" || identity.ContainerName == "" || !identity.Running ||
		identity.ConfigImage != openBaoFallbackImageReference || identity.ImageName != openBaoFallbackImageReference ||
		strings.TrimPrefix(identity.ImageID, "sha256:") != openBaoFallbackImageID ||
		identity.ImageDigest != openBaoFallbackImageDigest || identity.ConfiguredUser != "openbao" {
		return false
	}
	for _, destination := range identity.MountDestinations {
		switch path.Clean(destination) {
		case "/etc", "/etc/passwd":
			return false
		}
	}
	return true
}

func isOpenBaoMemberService(service string) bool {
	switch service {
	case "openbao-member-1", "openbao-member-2", "openbao-member-3":
		return true
	default:
		return false
	}
}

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
	ReadUnitFile(ctx context.Context, unitDir, name string) ([]byte, error)

	// WriteUnitFile writes a Quadlet unit file.
	WriteUnitFile(ctx context.Context, unitDir, name string, content []byte, perm os.FileMode) error

	// RemoveUnitFile removes a Quadlet unit file.
	RemoveUnitFile(ctx context.Context, unitDir, name string) error

	// EnsureUnitDir creates the unit directory and its parents with the given
	// permissions when they do not exist yet. The install and validate paths
	// realize their unit directory exclusively through this seam.
	EnsureUnitDir(ctx context.Context, unitDir string, perm os.FileMode) error

	// ListUnitFiles returns the file names directly inside unitDir,
	// excluding subdirectories. A missing unitDir is an error; callers that
	// tolerate a missing unit directory decide that themselves.
	ListUnitFiles(ctx context.Context, unitDir string) ([]string, error)

	// RuntimeEnv returns the environment for systemctl --user commands.
	// For local execution this includes XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS.
	RuntimeEnv() ([]string, error)

	// MakeTempUnitDir creates a fresh, uniquely named temporary unit
	// directory and returns its path. The local executor realizes it on the
	// host; the machine executor realizes it inside the verified machine VM,
	// so the generator validation staging never depends on or leaks a host
	// temporary directory.
	MakeTempUnitDir(ctx context.Context) (string, error)

	// RemoveUnitDir removes a unit directory created through this seam,
	// including everything inside it. Callers use it to clean up the
	// generator validation staging directory.
	RemoveUnitDir(ctx context.Context, unitDir string) error

	// QuadletGeneratorPath resolves the podman-system-generator executable
	// for the active execution context: on the local host or inside the
	// verified machine VM. A Darwin host has no local generator; the machine
	// VM does.
	QuadletGeneratorPath(ctx context.Context) (string, error)
}

// quadletValidateTempPrefix names the temporary generator-validation staging
// directory in both execution contexts.
const quadletValidateTempPrefix = "baseharbor-quadlet-validate-"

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
	// Podman commands resolve the default host storage that the user systemd
	// Quadlet units use: the application-scoped XDG_CONFIG_HOME/XDG_DATA_HOME
	// overrides are filtered exactly like runtimeCommandEnv. Without an
	// explicit environment the process environment is filtered the same way
	// instead of being inherited implicitly.
	if len(env) == 0 {
		env = os.Environ()
	}
	cmd.Env = filterPodmanStorageEnv(name, env)
	if input != nil {
		cmd.Stdin = strings.NewReader(string(input))
	}
	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return string(output), &CommandError{
				Name:     name,
				Args:     args,
				ExitCode: exitErr.ExitCode(),
				Stderr:   string(exitErr.Stderr),
				Err:      err,
			}
		}
		return "", err
	}
	return string(output), nil
}

func (e *localExecutor) UnitDir() (string, error) {
	return quadletUserUnitDir()
}

func (e *localExecutor) ReadUnitFile(_ context.Context, unitDir, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(unitDir, name))
}

func (e *localExecutor) WriteUnitFile(_ context.Context, unitDir, name string, content []byte, perm os.FileMode) error {
	return os.WriteFile(filepath.Join(unitDir, name), content, perm)
}

func (e *localExecutor) RemoveUnitFile(_ context.Context, unitDir, name string) error {
	return os.Remove(filepath.Join(unitDir, name))
}

func (e *localExecutor) EnsureUnitDir(_ context.Context, unitDir string, perm os.FileMode) error {
	return os.MkdirAll(unitDir, perm)
}

func (e *localExecutor) ListUnitFiles(_ context.Context, unitDir string) ([]string, error) {
	entries, err := os.ReadDir(unitDir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
	}
	return names, nil
}

func (e *localExecutor) RuntimeEnv() ([]string, error) {
	return quadletUserRuntimeEnv(), nil
}

func (e *localExecutor) MakeTempUnitDir(_ context.Context) (string, error) {
	return os.MkdirTemp("", quadletValidateTempPrefix+"*")
}

func (e *localExecutor) RemoveUnitDir(_ context.Context, unitDir string) error {
	return os.RemoveAll(unitDir)
}

func (e *localExecutor) QuadletGeneratorPath(_ context.Context) (string, error) {
	return quadletGeneratorPath()
}

// MachineObserver observes the machine states reported by the selected
// engine. The production wiring observes the engine machine observation
// contract; hosted conformance fixtures inject recorded states so the real
// machine endpoint validation runs without a live VM.
type MachineObserver func(ctx context.Context) ([]MachineState, error)

// MachineTransport executes unit and command operations inside the Podman
// Machine VM selected by the endpoint binding. The transport is reached only
// after the machine executor has validated the endpoint binding against the
// observed machine state: an invalid endpoint fails with the typed
// *hostplatform.Unsupported diagnosis and never performs a transport call.
type MachineTransport interface {
	// RunCommand executes a command inside the verified machine VM.
	RunCommand(ctx context.Context, name string, args []string, env []string, input []byte) (string, error)

	// EnsureUnitDir creates the unit directory and its parents inside the VM.
	EnsureUnitDir(ctx context.Context, unitDir string, perm os.FileMode) error

	// ReadUnitFile reads a unit file from inside the VM.
	ReadUnitFile(ctx context.Context, unitDir, name string) ([]byte, error)

	// WriteUnitFile writes a unit file inside the VM.
	WriteUnitFile(ctx context.Context, unitDir, name string, content []byte, perm os.FileMode) error

	// RemoveUnitFile removes a unit file inside the VM.
	RemoveUnitFile(ctx context.Context, unitDir, name string) error

	// ListUnitFiles lists the file names directly inside the unit directory.
	ListUnitFiles(ctx context.Context, unitDir string) ([]string, error)

	// MakeTempUnitDir creates a uniquely named temporary unit directory
	// inside the VM and returns its path.
	MakeTempUnitDir(ctx context.Context) (string, error)

	// RemoveUnitDir removes a unit directory inside the VM, including
	// everything inside it.
	RemoveUnitDir(ctx context.Context, unitDir string) error

	// GeneratorPath resolves the podman-system-generator executable inside
	// the VM and returns its absolute path.
	GeneratorPath(ctx context.Context) (string, error)
}

// NewMachineExecutor returns the provider-internal Podman Machine executor.
// It realizes the same Quadlet seam as the local executor, but every unit
// and command operation runs inside the selected machine VM through the
// given transport. Before every VM operation the executor re-validates the
// endpoint binding against the observed machine state with
// ValidateMachineEndpoint: an invalid endpoint fails with the typed
// *hostplatform.Unsupported diagnosis and performs no transport call. The
// binding is never reinterpreted: discovery, ownership and endpoint
// acceptance stay with the provider authority path in local_authority.go.
func NewMachineExecutor(binding MachineEndpointBinding, observer MachineObserver, transport MachineTransport) (Executor, error) {
	if observer == nil {
		return nil, errors.New("a machine observer is required to validate the machine endpoint")
	}
	if transport == nil {
		return nil, errors.New("a machine transport is required to run machine operations")
	}
	return &machineExecutor{binding: binding, observer: observer, transport: transport}, nil
}

// machineExecutor is the Executor implementation for a verified Podman
// Machine endpoint. It adds no delivery semantics of its own: unit rendering,
// lifecycle and resource handling stay with the existing Quadlet path, which
// reaches the VM exclusively through this seam.
type machineExecutor struct {
	binding   MachineEndpointBinding
	observer  MachineObserver
	transport MachineTransport
	unitDir   string
}

// validate is the single acceptance point before every VM operation. It
// observes the machine states of the selected engine and runs the shared
// ValidateMachineEndpoint check against the expected binding. Every
// rejection is the typed machine endpoint diagnosis.
func (e *machineExecutor) validate(ctx context.Context) error {
	name := strings.TrimSpace(e.binding.MachineName)
	if name == "" {
		return machineEndpointUnsupported(
			"the machine executor has no selected machine binding",
			"select the machine endpoint before validating it",
			"bind the Podman Target to one machine and retry",
		)
	}
	states, err := e.observer(ctx)
	if err != nil {
		return machineEndpointUnsupported(
			"machine observation failed: "+err.Error(),
			"observe the machine states of the selected engine before validating its endpoint",
			"verify the selected Target's engine and its machine support, then retry",
		)
	}
	for i := range states {
		if strings.TrimSpace(states[i].Name) == name {
			return ValidateMachineEndpoint(&states[i], e.binding)
		}
	}
	return machineEndpointUnsupported(
		fmt.Sprintf("machine %q is not reported by the selected engine", name),
		"observe the machine states of the selected engine before validating its endpoint",
		"verify the selected machine exists and is running, then retry",
	)
}

func (e *machineExecutor) RunCommand(ctx context.Context, name string, args []string, env []string, input []byte) (string, error) {
	if err := e.validate(ctx); err != nil {
		return "", err
	}
	return e.transport.RunCommand(ctx, name, args, env, input)
}

func (e *machineExecutor) UnitDir() (string, error) {
	if e.unitDir != "" {
		return e.unitDir, nil
	}
	owner := strings.TrimSpace(e.binding.Owner)
	if owner == "" {
		return "", errors.New("the machine executor has no machine owner")
	}
	// A Podman Machine is a Linux VM whose user home mirrors the machine
	// owner; the rootless user Quadlet units live in ~/.config/containers/systemd.
	// UnitDir is a pure path derivation and performs no VM call; the first VM
	// operation still validates the endpoint binding.
	return filepath.Join("/home", owner, ".config", "containers", "systemd"), nil
}

func (e *machineExecutor) ReadUnitFile(ctx context.Context, unitDir, name string) ([]byte, error) {
	if err := e.validate(ctx); err != nil {
		return nil, err
	}
	return e.transport.ReadUnitFile(ctx, unitDir, name)
}

func (e *machineExecutor) WriteUnitFile(ctx context.Context, unitDir, name string, content []byte, perm os.FileMode) error {
	if err := e.validate(ctx); err != nil {
		return err
	}
	return e.transport.WriteUnitFile(ctx, unitDir, name, content, perm)
}

func (e *machineExecutor) RemoveUnitFile(ctx context.Context, unitDir, name string) error {
	if err := e.validate(ctx); err != nil {
		return err
	}
	return e.transport.RemoveUnitFile(ctx, unitDir, name)
}

func (e *machineExecutor) EnsureUnitDir(ctx context.Context, unitDir string, perm os.FileMode) error {
	if err := e.validate(ctx); err != nil {
		return err
	}
	return e.transport.EnsureUnitDir(ctx, unitDir, perm)
}

func (e *machineExecutor) ListUnitFiles(ctx context.Context, unitDir string) ([]string, error) {
	if err := e.validate(ctx); err != nil {
		return nil, err
	}
	return e.transport.ListUnitFiles(ctx, unitDir)
}

func (e *machineExecutor) MakeTempUnitDir(ctx context.Context) (string, error) {
	if err := e.validate(ctx); err != nil {
		return "", err
	}
	return e.transport.MakeTempUnitDir(ctx)
}

func (e *machineExecutor) RemoveUnitDir(ctx context.Context, unitDir string) error {
	if err := e.validate(ctx); err != nil {
		return err
	}
	return e.transport.RemoveUnitDir(ctx, unitDir)
}

func (e *machineExecutor) QuadletGeneratorPath(ctx context.Context) (string, error) {
	if err := e.validate(ctx); err != nil {
		return "", err
	}
	return e.transport.GeneratorPath(ctx)
}

func (e *machineExecutor) RuntimeEnv() ([]string, error) {
	// Commands inside the verified machine run in the machine's own session
	// environment. The host ambient environment must not leak into the VM, so
	// the executor reports no environment and the transport applies none.
	return nil, nil
}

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

// CommandError captures failed command execution with context. ExitCode is
// the process exit status; it is -1 when the command was terminated by a
// signal. Callers that must distinguish "resource does not exist" (podman
// exists exits 1) from real failures inspect ExitCode instead of treating
// every command failure as missing.
type CommandError struct {
	Name     string
	Args     []string
	ExitCode int
	Stderr   string
	Err      error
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

type machineRuntimeContextKey struct{}

func (p Provider) quadletContext(ctx context.Context) context.Context {
	if p.machine == nil {
		return ctx
	}
	if current, _ := ctx.Value(machineRuntimeContextKey{}).(*Provider); current != nil && current.machine == p.machine {
		return ctx
	}
	return context.WithValue(ctx, machineRuntimeContextKey{}, &p)
}

func quadletExecutor(ctx context.Context) Executor {
	if p, _ := ctx.Value(machineRuntimeContextKey{}).(*Provider); p != nil {
		return p.executor
	}
	return packageExecutor
}

func podmanRuntimeCommand(ctx context.Context, runtimeCommand string, args ...string) *exec.Cmd {
	if p, _ := ctx.Value(machineRuntimeContextKey{}).(*Provider); p != nil {
		return exec.CommandContext(ctx, p.CommandPath(), append([]string{"--url", "unix://" + p.machine.Socket}, args...)...)
	}
	return exec.CommandContext(ctx, runtimeCommand, args...)
}
