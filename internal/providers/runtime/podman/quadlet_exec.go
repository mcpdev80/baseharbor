package podman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"strings"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func (p PodmanProvider) execQuadletProject(ctx context.Context, project, composeFile, envFile, service string, input []byte, args ...string) (string, error) {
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
	cmd := exec.CommandContext(ctx, runtimeCommand, full...)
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
