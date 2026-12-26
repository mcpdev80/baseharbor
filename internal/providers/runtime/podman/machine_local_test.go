package podman

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestSelectDefaultMachine(t *testing.T) {
	const local = `{"Name":"baseharbor-qa","URI":"ssh://core@127.0.0.1:49189/run/user/501/podman/podman.sock","Identity":"/Users/qa/.local/share/containers/podman/machine/machine","IsMachine":true,"Default":true,"ReadWrite":true}`
	const root = `{"Name":"baseharbor-qa-root","URI":"ssh://root@127.0.0.1:49189/run/podman/podman.sock","IsMachine":true,"Default":false,"ReadWrite":true}`
	for _, test := range []struct {
		name, input string
		valid       bool
	}{
		{"default Machine and non-default root connection", "[" + local + "," + root + "]", true},
		{"duplicate default", "[" + local + "," + local + "]", false},
		{"foreign default", "[" + strings.Replace(local, `"IsMachine":true`, `"IsMachine":false`, 1) + "]", false},
		{"connection from arbitrary config", "[" + strings.Replace(local, `"ReadWrite":true`, `"ReadWrite":false`, 1) + "]", false},
		{"no default", "[" + root + "]", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			machine, err := selectDefaultMachine([]byte(test.input))
			if (err == nil) != test.valid || test.valid && machine.Name != "baseharbor-qa" {
				t.Fatalf("selectDefaultMachine = %+v, %v", machine, err)
			}
		})
	}
}

func TestValidateLocalMachineConnection(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*localMachineConnection, *localMachineInspect)
		valid  bool
	}{
		{name: "rootless guest", valid: true},
		{name: "rootful machine", change: func(_ *localMachineConnection, m *localMachineInspect) { *m.Rootful = true }},
		{name: "unknown rootful setting", change: func(_ *localMachineConnection, m *localMachineInspect) { m.Rootful = nil }},
		{name: "stopped Machine", change: func(_ *localMachineConnection, m *localMachineInspect) { m.State = "stopped" }},
		{name: "different Machine", change: func(_ *localMachineConnection, m *localMachineInspect) { m.Name = "foreign" }},
		{name: "foreign SSH host", change: func(c *localMachineConnection, _ *localMachineInspect) {
			c.URI = strings.Replace(c.URI, "127.0.0.1", "example.invalid", 1)
		}},
		{name: "mismatched SSH port", change: func(_ *localMachineConnection, m *localMachineInspect) { m.SSHConfig.Port++ }},
		{name: "wrong guest user", change: func(_ *localMachineConnection, m *localMachineInspect) { m.SSHConfig.RemoteUsername = "foreign" }},
		{name: "root guest socket", change: func(c *localMachineConnection, _ *localMachineInspect) {
			c.URI = strings.Replace(c.URI, "/run/user/501", "/run", 1)
		}},
		{name: "wrong connection identity", change: func(c *localMachineConnection, _ *localMachineInspect) { c.Identity += ".foreign" }},
		{name: "missing API socket", change: func(_ *localMachineConnection, m *localMachineInspect) { m.ConnectionInfo.PodmanSocket = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			rootful := false
			identity := "/Users/qa/.local/share/containers/podman/machine/machine"
			connection := localMachineConnection{Name: "baseharbor-qa", URI: "ssh://core@127.0.0.1:49189/run/user/501/podman/podman.sock", Identity: identity}
			machine := localMachineInspect{Name: connection.Name, State: "running", Rootful: &rootful, Created: time.Now(), LastUp: time.Now()}
			machine.SSHConfig.IdentityPath = identity
			machine.SSHConfig.Port = 49189
			machine.SSHConfig.RemoteUsername = "core"
			machine.ConnectionInfo.PodmanSocket = &struct{ Path string }{Path: "/var/folders/qa/T/podman/baseharbor-qa-api.sock"}
			if test.change != nil {
				test.change(&connection, &machine)
			}
			uid, err := validateLocalMachineConnection(connection, machine)
			if (err == nil) != test.valid || test.valid && uid != 501 {
				t.Fatalf("validateLocalMachineConnection = %d, %v", uid, err)
			}
		})
	}
}

func TestMachineEngineBindingMatchesGuestSocket(t *testing.T) {
	data := func(remote bool, socket, graphRoot string) []byte {
		return fmt.Appendf(nil, `{"host":{"os":"linux","hostname":"localhost.localdomain","serviceIsRemote":%t,"security":{"rootless":true},"remoteSocket":{"path":%q}},"store":{"graphRoot":%q}}`, remote, socket, graphRoot)
	}
	socket := "/run/user/501/podman/podman.sock"
	graphRoot := "/var/home/core/.local/share/containers/storage"
	native, err := readPodmanAuthority(data(false, socket, graphRoot), false)
	if err != nil {
		t.Fatal(err)
	}
	forwarded, err := readPodmanAuthority(data(true, "unix://"+socket, graphRoot), true)
	if err != nil || !native.sameEngine(forwarded) {
		t.Fatalf("forwarded engine did not match guest: %+v, %v", forwarded, err)
	}
	foreign, err := readPodmanAuthority(data(true, "unix://"+socket, "/foreign/storage"), true)
	if err != nil || native.sameEngine(foreign) {
		t.Fatalf("foreign engine matched guest: %+v, %v", foreign, err)
	}
	if _, err := readPodmanAuthority(data(true, socket, graphRoot), false); err == nil {
		t.Fatal("remote engine accepted by native authority")
	}
}

func TestMachineProviderPinsDirectCommandArguments(t *testing.T) {
	p := Provider{machine: &localMachine{MachineEndpointBinding: MachineEndpointBinding{Socket: "/owned/machine.sock"}}}
	ctx := p.quadletContext(context.Background())
	cmd := podmanRuntimeCommand(ctx, "other-podman", "volume", "ls")
	if got := strings.Join(cmd.Args[1:], " "); got != "--url unix:///owned/machine.sock volume ls" {
		t.Fatalf("direct arguments = %q", got)
	}
}

func TestObserveLocalMachineUsesDefaultInspectJSON(t *testing.T) {
	for _, name := range []string{
		"CONTAINER_HOST", "CONTAINER_CONNECTION", "CONTAINER_SSHKEY",
		"PODMAN_CONNECTIONS_CONF", "CONTAINERS_CONF", "CONTAINERS_CONF_OVERRIDE",
		"CONTAINERS_MACHINE_PROVIDER", "PODMAN_MACHINE_PROVIDER",
	} {
		t.Setenv(name, "")
	}
	const fakePodman = `case "$*" in
	"system connection list --format json")
		printf '%s\n' '[{"Name":"baseharbor-qa","Default":true,"IsMachine":true,"ReadWrite":true}]'
		;;
	"machine inspect baseharbor-qa")
		printf '%s\n' '[{"Name":"baseharbor-qa","State":"stopped","Rootful":false}]'
		;;
	"machine inspect --format json baseharbor-qa")
		printf '%s\n' json
		;;
	*) exit 12 ;;
esac`
	writeFakeCommand(t, "podman", fakePodman)
	command, err := exec.LookPath("podman")
	if err != nil {
		t.Fatal(err)
	}
	_, err = observeLocalMachine(context.Background(), command)
	if err == nil || !strings.Contains(err.Error(), "not a running rootless machine") {
		t.Fatalf("default JSON should reach stopped-Machine validation, got %v", err)
	}
}
