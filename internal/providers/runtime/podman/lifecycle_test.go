package podman

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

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

func TestOpenBaoMemberInspectTemplateUsesNativePodmanFields(t *testing.T) {
	// Podman's lowercase Id alias applies only to a standalone action.
	// The native data exposes uppercase ID inside the json function.
	inspection := struct {
		ID, Name, ImageName, Image, ImageDigest string
		Config                                  struct{ Image, User string }
		Mounts                                  []struct{ Destination string }
	}{ID: "owned-container-id"}
	format, err := template.New("inspect").Funcs(template.FuncMap{
		"json": func(value any) (string, error) {
			data, err := json.Marshal(value)
			return string(data), err
		},
	}).Parse(podmanOpenBaoInspectTemplate)
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if err := format.Execute(&output, inspection); err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(output.String(), "\n")
	if line != `"owned-container-id"` {
		t.Fatalf("first inspect field = %q", line)
	}
}

func TestExecProjectOpenBaoUserLookupFallbackIsExactAndOwnerBound(t *testing.T) {
	for _, tc := range []struct {
		name          string
		args          []string
		imageDigest   string
		ownerProject  string
		ownerService  string
		swapContainer bool
		admin         bool
		canonical     bool
		exitCode      string
		wantFallback  bool
	}{
		{name: "owned image and exact TLS status call", wantFallback: true},
		{name: "other command preserves named-user error", args: []string{"sh", "-c", "echo unrelated"}},
		{name: "different image preserves named-user error", imageDigest: "sha256:wrong"},
		{name: "foreign owner preserves named-user error", ownerProject: "foreign"},
		{name: "replacement container ID preserves named-user error", swapContainer: true},
		{name: "canonical admin forwards the same stdin", admin: true, canonical: true, exitCode: "255", wantFallback: true},
		{name: "noncanonical admin preserves named-user error", admin: true},
		{name: "admin command failure is not retried", admin: true, canonical: true, exitCode: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			command := filepath.Join(dir, "podman")
			compose := filepath.Join(dir, "compose.yaml")
			log := filepath.Join(dir, "calls")
			counter := filepath.Join(dir, "list-count")
			service, envFile := "openbao-member-1", ""
			var input []byte
			args := tc.args
			if args == nil {
				args = []string{"sh", "-c", openBaoMemberStatusScript}
			}
			if tc.admin {
				service = openBaoAdminService
				input = []byte("synthetic-manager-input")
				args = []string{"bao", "write", "-format=json", "auth/approle/login", "-"}
			}
			if tc.canonical {
				files, err := bhruntime.EnsureFiles(filepath.Join(dir, "runtime"))
				if err != nil {
					t.Fatal(err)
				}
				compose, envFile = files.Compose, files.Env
				if !hasCanonicalOpenBaoAdminOwner("baseharbor", compose, envFile) {
					t.Fatal("canonical fixture does not establish admin ownership")
				}
			} else if err := os.WriteFile(compose, []byte("services:\n  "+service+":\n    image: docker.io/openbao/openbao:2.7.1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
set -eu
if [ "$1" = container ] && [ "$2" = ls ]; then
	count=0
	if [ -f "$COUNT_FILE" ]; then count=$(cat "$COUNT_FILE"); fi
	count=$((count + 1))
	printf '%s' "$count" > "$COUNT_FILE"
	if [ "$SWAP_CONTAINER" = 1 ] && [ "$count" -ge 2 ]; then printf '%s\n' replacement-container-id; else printf '%s\n' owned-container-id; fi
	exit 0
fi
if [ "$1" = container ] && [ "$2" = inspect ]; then
	if [ "$4" = "$LIST_FORMAT" ]; then
		printf '%s|/%s|%s|<no value>|%s|<no value>|{"Running":true,"Status":"running"}\n' "$5" "$CONTAINER_NAME" "$OWNER_PROJECT" "$OWNER_SERVICE"
		exit 0
	fi
	if [ "$4" = "$IDENTITY_FORMAT" ]; then
		printf '"%s"\n' "$5"
		printf '"%s"\n' "/$CONTAINER_NAME"
		printf '"%s"\n' docker.io/openbao/openbao:2.7.1
		printf '"%s"\n' docker.io/openbao/openbao:2.7.1
		printf '"%s"\n' sha256:8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5
		printf '"%s"\n' "$IMAGE_DIGEST"
		printf '"%s"\n' openbao
		printf '"%s"\n' /run/secrets/openbao
		exit 0
	fi
fi
if [ "$1" = exec ]; then
	shift
	if [ "$1" = -i ]; then
		shift
		test "$(cat)" = synthetic-manager-input
	fi
	if [ "$1" = --user ]; then
		printf 'exec %s %s %s %s %s\n' "$1" "$2" "$3" "$4" "$5" >> "$EXEC_TEST_LOG"
		if [ "$4" = bao ]; then
			test "$TEST_SERVICE" = openbao-admin
			test "$7" = auth/approle/login
		fi
		printf '%s\n' '{"initialized":true,"sealed":false,"version":"test"}'
		exit 0
	fi
	printf 'exec %s\n' "$1" >> "$EXEC_TEST_LOG"
	printf '%s\n' 'Error: unable to find user openbao: no matching entries in passwd file' >&2
	exit "$EXIT_CODE"
fi
printf 'unexpected runtime arguments: %s\n' "$*" >&2
exit 2
`
			if err := os.WriteFile(command, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("EXEC_TEST_LOG", log)
			t.Setenv("COUNT_FILE", counter)
			t.Setenv("SWAP_CONTAINER", "0")
			if tc.swapContainer {
				t.Setenv("SWAP_CONTAINER", "1")
			}
			digest := "sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf"
			if tc.imageDigest != "" {
				digest = tc.imageDigest
			}
			project := "baseharbor"
			if tc.ownerProject != "" {
				project = tc.ownerProject
			}
			ownerService := service
			if tc.ownerService != "" {
				ownerService = tc.ownerService
			}
			exitCode := tc.exitCode
			if exitCode == "" {
				exitCode = "125"
			}
			t.Setenv("EXIT_CODE", exitCode)
			t.Setenv("TEST_SERVICE", service)
			t.Setenv("CONTAINER_NAME", "baseharbor-"+service)
			t.Setenv("IMAGE_DIGEST", digest)
			t.Setenv("OWNER_PROJECT", project)
			t.Setenv("OWNER_SERVICE", ownerService)
			t.Setenv("LIST_FORMAT", `{{.Id}}|{{.Name}}|{{ index .Config.Labels "com.docker.compose.project" }}|{{ index .Config.Labels "io.podman.compose.project" }}|{{ index .Config.Labels "com.docker.compose.service" }}|{{ index .Config.Labels "io.podman.compose.service" }}|{{json .State}}`)
			t.Setenv("IDENTITY_FORMAT", podmanOpenBaoInspectTemplate)
			provider := Provider{Compose: bhruntime.NewCLIBackend(command)}
			var output string
			var err error
			if tc.admin {
				output, err = provider.ExecProjectInput(context.Background(), "baseharbor", compose, envFile, input, service, args...)
			} else {
				output, err = provider.ExecProject(context.Background(), "baseharbor", compose, envFile, service, args...)
			}
			if tc.wantFallback {
				if err != nil || !strings.Contains(output, `"initialized":true`) {
					t.Fatalf("fallback output=%q err=%v", output, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unable to find user openbao") {
				t.Fatalf("fallback rejection did not preserve original named-user error: output=%q err=%v", output, err)
			}
			raw, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			wantExecs := 1
			if tc.wantFallback {
				wantExecs = 2
				if !strings.Contains(string(raw), "exec --user 100:1000 owned-container-id "+strings.Join(args[:2], " ")) {
					t.Fatalf("fallback did not use verified ID/non-root user: %q", raw)
				}
			}
			if got := strings.Count(strings.TrimSpace(string(raw)), "\n") + 1; got != wantExecs {
				t.Fatalf("Podman exec count = %d, want %d; calls=%q", got, wantExecs, raw)
			}
		})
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
