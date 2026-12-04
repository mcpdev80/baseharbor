package podman

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestPodmanExecProjectAsPlacesUserBeforeContainer(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	command := filepath.Join(bin, "podman")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$EXEC_TEST_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EXEC_TEST_LOG", log)
	if _, err := quadletExecAs(context.Background(), command, "keycloak-db-member-1", "postgres", nil, "psql", "-h", "/var/run/postgresql"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if want := "exec --user postgres keycloak-db-member-1 psql -h /var/run/postgresql\n"; string(got) != want {
		t.Fatalf("podman exec arguments = %q, want %q", got, want)
	}
	if strings.Contains(string(got), "keycloak-db-member-1 --user") {
		t.Fatal("Podman interpreted the user option as the executable")
	}
}

func TestExecVerifiedContainerAsUsesExactOwnedContainerIDAndImageIdentity(t *testing.T) {
	dir := t.TempDir()
	command := filepath.Join(dir, "podman")
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
set -eu
if [ "$1" = container ] && [ "$2" = ls ]; then
	printf '%s\n' owned-container-id
	exit 0
fi
if [ "$1" = container ] && [ "$2" = inspect ]; then
	if [ "$4" = "$LIST_FORMAT" ]; then
		printf '%s\n' 'owned-container-id|/baseharbor-openbao-member-1|baseharbor|<no value>|openbao-member-1|<no value>|{"Running":true,"Status":"running"}'
		exit 0
	fi
	if [ "$4" = "$IMAGE_FORMAT" ]; then
		printf '%s\n' '"owned-container-id"' '"docker.io/openbao/openbao:2.7.1"' '"sha256:8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5"' '"openbao"'
		exit 0
	fi
fi
if [ "$1" = image ] && [ "$2" = inspect ]; then
	printf '%s\n' 'docker.io/openbao/openbao@sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf'
	exit 0
fi
if [ "$1" = exec ]; then
	printf '%s\n' "$*" >> "$EXEC_TEST_LOG"
	exit 0
fi
printf 'unexpected runtime arguments: %s\n' "$*" >&2
exit 2
`
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EXEC_TEST_LOG", log)
	t.Setenv("LIST_FORMAT", `{{.Id}}|{{.Name}}|{{ index .Config.Labels "com.docker.compose.project" }}|{{ index .Config.Labels "io.podman.compose.project" }}|{{ index .Config.Labels "com.docker.compose.service" }}|{{ index .Config.Labels "io.podman.compose.service" }}|{{json .State}}`)
	t.Setenv("IMAGE_FORMAT", `{{json .Id}}{{"\n"}}{{json .Config.Image}}{{"\n"}}{{json .Image}}{{"\n"}}{{json .Config.User}}{{"\n"}}{{range .Mounts}}{{json .Destination}}{{"\n"}}{{end}}`)
	provider := Provider{Compose: bhruntime.NewCLIBackend(command)}
	expected := ImageIdentity{
		ContainerID:    "owned-container-id",
		Reference:      "docker.io/openbao/openbao:2.7.1",
		ImageID:        "sha256:8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5",
		Digest:         "docker.io/openbao/openbao@sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf",
		ConfiguredUser: "openbao",
		Running:        true,
	}
	if _, err := provider.ExecVerifiedContainerAs(context.Background(), "baseharbor", "openbao-member-1", expected, "100:1000", "sh", "-c", "true"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), "exec --user 100:1000 owned-container-id sh -c true\n"; got != want {
		t.Fatalf("verified execution target = %q, want %q", got, want)
	}

	wrong := expected
	wrong.ContainerID = "replacement-container-id"
	if _, err := provider.ExecVerifiedContainerAs(context.Background(), "baseharbor", "openbao-member-1", wrong, "100:1000", "sh", "-c", "true"); err == nil {
		t.Fatal("changed container ID was accepted")
	}
	raw, err = os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "exec --user") != 1 {
		t.Fatalf("mismatched container identity reached Podman exec: %q", raw)
	}
	wrong = expected
	wrong.ConfiguredUser = "root"
	if _, err := provider.ExecVerifiedContainerAs(context.Background(), "baseharbor", "openbao-member-1", wrong, "100:1000", "sh", "-c", "true"); err == nil {
		t.Fatal("changed configured user was accepted")
	}
	if _, err := provider.ExecVerifiedContainerAs(context.Background(), "baseharbor", "openbao-member-1", expected, "0:0", "sh", "-c", "true"); err == nil {
		t.Fatal("root execution user was accepted")
	}
	raw, err = os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "exec --user") != 1 {
		t.Fatalf("invalid identity or root user reached Podman exec: %q", raw)
	}
}

func TestPodmanNetworkHasActiveConsumers(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "network in use", err: errors.New("network is being used"), want: true},
		{name: "associated containers", err: errors.New("has associated containers with it"), want: true},
		{name: "active endpoints", err: errors.New("network has active endpoints"), want: true},
		{name: "permission denied", err: errors.New("permission denied"), want: false},
		{name: "nil", err: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := podmanNetworkHasActiveConsumers(tc.err); got != tc.want {
				t.Fatalf("podmanNetworkHasActiveConsumers(%v)=%v want %v", tc.err, got, tc.want)
			}
		})
	}
}
