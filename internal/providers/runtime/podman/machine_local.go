package podman

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type localMachineConnection struct {
	Name      string
	URI       string
	Identity  string
	IsMachine bool
	Default   bool
	ReadWrite bool
}

type localMachineInspect struct {
	Name, State string
	Rootful     *bool
	Created     time.Time
	LastUp      time.Time
	ConfigDir   struct{ Path string }
	SSHConfig   struct {
		IdentityPath, RemoteUsername string
		Port                         int
	}
	ConnectionInfo struct {
		PodmanSocket *struct{ Path string }
	}
}

type localMachine struct {
	MachineEndpointBinding
	command   string
	guestUID  int
	guestHome string
	created   time.Time
	lastUp    time.Time
	witness   [3]os.FileInfo
}

var machineIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func machineAuthorityError(cause string) error {
	return machineEndpointUnsupported(cause,
		"select a running, user-owned rootless Podman Machine as the default connection",
		"check podman system connection list and podman machine inspect; clear custom Podman connection overrides")
}

func selectDefaultMachine(data []byte) (localMachineConnection, error) {
	var rows []localMachineConnection
	if len(data) > 1<<20 || json.Unmarshal(data, &rows) != nil {
		return localMachineConnection{}, machineAuthorityError("Podman system connections could not be decoded")
	}
	var selected localMachineConnection
	count := 0
	for _, row := range rows {
		if row.Default {
			selected = row
			count++
		}
	}
	if count != 1 || !selected.IsMachine || !selected.ReadWrite || !machineIdentifier.MatchString(selected.Name) {
		return localMachineConnection{}, machineAuthorityError("Podman has no unambiguous default Machine connection")
	}
	return selected, nil
}

func validateLocalMachineConnection(selected localMachineConnection, machine localMachineInspect) (int, error) {
	if machine.Name != selected.Name || machine.State != "running" || machine.Rootful == nil || *machine.Rootful ||
		machine.Created.IsZero() || machine.LastUp.IsZero() || machine.ConnectionInfo.PodmanSocket == nil {
		return 0, machineAuthorityError("the selected Podman Machine is not a running rootless machine")
	}
	uri, err := url.Parse(selected.URI)
	if err != nil || uri.Scheme != "ssh" || uri.Hostname() != "127.0.0.1" || uri.Port() != strconv.Itoa(machine.SSHConfig.Port) ||
		machine.SSHConfig.Port < 1 || machine.SSHConfig.Port > 65535 ||
		uri.User == nil || uri.User.Username() == "root" || !machineIdentifier.MatchString(uri.User.Username()) ||
		uri.User.String() != machine.SSHConfig.RemoteUsername || uri.RawPath != "" || uri.RawQuery != "" ||
		uri.ForceQuery || uri.Fragment != "" || selected.Identity != machine.SSHConfig.IdentityPath {
		return 0, machineAuthorityError("the default connection does not match the Machine's local SSH endpoint")
	}
	uid, ok := strings.CutPrefix(uri.Path, "/run/user/")
	if !ok {
		return 0, machineAuthorityError("the default connection does not point to a rootless guest socket")
	}
	uid, ok = strings.CutSuffix(uid, "/podman/podman.sock")
	numericUID, err := strconv.Atoi(uid)
	if !ok || err != nil || numericUID < 1 || uid != strconv.Itoa(numericUID) {
		return 0, machineAuthorityError("the default connection does not identify a rootless guest user")
	}
	return numericUID, nil
}

func localMachineCommand(ctx context.Context, command string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = os.Environ()
	return cmd.Output()
}

func observeLocalMachine(ctx context.Context, command string) (localMachine, error) {
	// All direct Podman operation paths must resolve the same machine. A
	// custom host/connection/config could select a different engine or make
	// Podman operate on alternate host Machine state.
	for _, name := range []string{
		"CONTAINER_HOST", "CONTAINER_CONNECTION", "CONTAINER_SSHKEY",
		"PODMAN_CONNECTIONS_CONF", "CONTAINERS_CONF", "CONTAINERS_CONF_OVERRIDE",
		"CONTAINERS_MACHINE_PROVIDER", "PODMAN_MACHINE_PROVIDER",
	} {
		if os.Getenv(name) != "" {
			return localMachine{}, machineAuthorityError("custom Podman connection settings are active")
		}
	}
	data, err := localMachineCommand(ctx, command, "system", "connection", "list", "--format", "json")
	if err != nil {
		return localMachine{}, machineAuthorityError("Podman system connections could not be observed")
	}
	selected, err := selectDefaultMachine(data)
	if err != nil {
		return localMachine{}, err
	}
	// Machine inspect emits JSON by default. Its --format flag interprets
	// the value as a Go template, including the literal string "json".
	data, err = localMachineCommand(ctx, command, "machine", "inspect", selected.Name)
	var rows []localMachineInspect
	if err != nil || len(data) > 1<<20 || json.Unmarshal(data, &rows) != nil || len(rows) != 1 {
		return localMachine{}, machineAuthorityError("the default connection has no unique local Machine")
	}
	info := rows[0]
	guestUID, err := validateLocalMachineConnection(selected, info)
	if err != nil {
		return localMachine{}, err
	}

	localUID := os.Geteuid()
	home, err := os.UserHomeDir()
	if err != nil || localUID < 1 {
		return localMachine{}, machineAuthorityError("the current unprivileged macOS user could not be verified")
	}
	socket := info.ConnectionInfo.PodmanSocket.Path
	witness, err := verifyMachineFiles(home, localUID, selected.Name, info.ConfigDir.Path, selected.Identity, socket)
	if err != nil {
		return localMachine{}, err
	}
	return localMachine{
		MachineEndpointBinding: MachineEndpointBinding{
			MachineName: selected.Name, Owner: strconv.Itoa(localUID), Endpoint: selected.URI, Socket: socket,
		},
		command: command, guestUID: guestUID, created: info.Created, lastUp: info.LastUp, witness: witness,
	}, nil
}

func (machine localMachine) verifyGuest(ctx context.Context) (localMachine, error) {
	transport := machineSSHTransport{binding: machine.MachineEndpointBinding, command: machine.command}
	out, err := transport.ssh(ctx, []string{"sh", "-c", `printf '%s\n' "$(id -u)" "$HOME"; exec podman info --format json`}, nil)
	uid, rest, ok := strings.Cut(out, "\n")
	if err != nil || !ok || uid != strconv.Itoa(machine.guestUID) {
		return localMachine{}, machineAuthorityError("the Machine's guest user does not match the selected rootless API socket")
	}
	home, guestJSON, ok := strings.Cut(rest, "\n")
	if !ok || !filepath.IsAbs(home) || filepath.Clean(home) != home || home == "/" {
		return localMachine{}, machineAuthorityError("the Machine's guest home could not be verified")
	}
	native, err := readPodmanAuthority([]byte(guestJSON), false)
	if err != nil || stripMachineUnixScheme(native.Host.RemoteSocket.Path) != "/run/user/"+uid+"/podman/podman.sock" {
		return localMachine{}, machineAuthorityError("the Machine's guest engine does not use its rootless API socket")
	}
	data, err := localMachineCommand(ctx, machine.command, "info", "--format", "json")
	if err != nil {
		return localMachine{}, machineAuthorityError("the default Podman engine could not be observed")
	}
	remote, err := readPodmanAuthority(data, true)
	if err != nil || !native.sameEngine(remote) {
		return localMachine{}, machineAuthorityError("the default Podman engine could not be bound to the local Machine guest")
	}
	data, err = localMachineCommand(ctx, machine.command, "--url", "unix://"+machine.Socket, "info", "--format", "json")
	if err != nil {
		return localMachine{}, machineAuthorityError("the Machine's local forwarded API socket could not be observed")
	}
	forwarded, err := readPodmanAuthority(data, true)
	if err != nil || !native.sameEngine(forwarded) {
		return localMachine{}, machineAuthorityError("the forwarded API socket could not be bound to the local Machine guest")
	}
	machine.guestHome = home
	return machine, nil
}

func (machine localMachine) observe(ctx context.Context) ([]MachineState, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	fresh, err := observeLocalMachine(ctx, machine.command)
	if err != nil {
		return nil, err
	}
	if fresh.MachineEndpointBinding != machine.MachineEndpointBinding || fresh.guestUID != machine.guestUID ||
		!fresh.created.Equal(machine.created) || !fresh.lastUp.Equal(machine.lastUp) {
		return nil, machineAuthorityError("the selected Machine changed during the operation")
	}
	for index, witness := range machine.witness {
		if !os.SameFile(witness, fresh.witness[index]) {
			return nil, machineAuthorityError("the selected Machine endpoint files changed during the operation")
		}
	}
	return []MachineState{{
		Name: fresh.MachineName, Running: true, Owner: fresh.Owner, Endpoint: fresh.Endpoint, Socket: fresh.Socket,
	}}, nil
}

type podmanAuthority struct {
	Host struct {
		OS, Hostname string
		Remote       *bool `json:"serviceIsRemote"`
		Security     struct{ Rootless *bool }
		RemoteSocket struct{ Path string }
	}
	Store struct{ GraphRoot string }
}

func readPodmanAuthority(data []byte, remote bool) (podmanAuthority, error) {
	var info podmanAuthority
	if len(data) > 1<<20 || json.Unmarshal(data, &info) != nil || info.Host.OS != "linux" || info.Host.Remote == nil ||
		*info.Host.Remote != remote || info.Host.Security.Rootless == nil || !*info.Host.Security.Rootless {
		return podmanAuthority{}, errors.New("Podman did not report the required rootless Linux engine authority")
	}
	return info, nil
}

func (info podmanAuthority) sameEngine(other podmanAuthority) bool {
	return info.Host.Hostname != "" && info.Host.Hostname == other.Host.Hostname &&
		info.Store.GraphRoot != "" && info.Store.GraphRoot == other.Store.GraphRoot &&
		stripMachineUnixScheme(info.Host.RemoteSocket.Path) != "" &&
		stripMachineUnixScheme(info.Host.RemoteSocket.Path) == stripMachineUnixScheme(other.Host.RemoteSocket.Path)
}

func stripMachineUnixScheme(socket string) string {
	path, _ := strings.CutPrefix(socket, "unix://")
	return path
}

func discoverLocalMachine(ctx context.Context, command string) (localMachine, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	machine, err := observeLocalMachine(ctx, command)
	if err != nil {
		return localMachine{}, err
	}
	machine, err = machine.verifyGuest(ctx)
	if err != nil {
		return localMachine{}, err
	}
	if _, err := machine.observe(ctx); err != nil {
		return localMachine{}, err
	}
	return machine, nil
}

func (machine localMachine) executor() Executor {
	return &machineExecutor{
		binding:   machine.MachineEndpointBinding,
		observer:  machine.observe,
		transport: machineSSHTransport{binding: machine.MachineEndpointBinding, command: machine.command},
		unitDir:   filepath.Join(machine.guestHome, ".config", "containers", "systemd"),
	}
}
