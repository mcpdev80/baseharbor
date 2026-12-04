package podman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"reflect"
	"strings"
)

func quadletExecAs(ctx context.Context, runtimeCommand, container, user string, input []byte, args ...string) (string, error) {
	full := []string{"exec"}
	if input != nil {
		full = append(full, "-i")
	}
	full = append(full, "--user", user, container)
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
		return stdout.String(), fmt.Errorf("podman exec %s: %s", container, message)
	}
	return stdout.String(), nil
}

const (
	openBaoFallbackImageReference = "docker.io/openbao/openbao:2.7.1"
	openBaoFallbackImageID        = "8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5"
	openBaoFallbackImageDigest    = "sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf"
)

type openBaoMemberIdentity struct {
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

const podmanOpenBaoMemberInspectTemplate = `{{json .Id}}{{"\n"}}{{json .Name}}{{"\n"}}{{json .Config.Image}}{{"\n"}}{{json .ImageName}}{{"\n"}}{{json .Image}}{{"\n"}}{{json .ImageDigest}}{{"\n"}}{{json .Config.User}}{{"\n"}}{{range .Mounts}}{{json .Destination}}{{"\n"}}{{end}}`

const openBaoMemberStatusScript = "code=0\n" +
	"BAO_ADDR=https://127.0.0.1:8200 bao status -format=json || code=$?\n" +
	"if [ \"$code\" -eq 0 ] || [ \"$code\" -eq 2 ]; then exit 0; fi\n" +
	"exit \"$code\""

func openBaoMemberStatusArgs(service string, args []string) bool {
	return isOpenBaoMemberService(service) && len(args) == 3 && args[0] == "sh" && args[1] == "-c" && args[2] == openBaoMemberStatusScript
}

func isPodmanOpenBaoUserLookupError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unable to find user openbao")
}

// inspectOpenBaoMemberIdentity observes only the fields needed by the
// OpenBao fallback. It binds the generated Quadlet name to the existing
// project/service inventory, then inspects that inventory's immutable ID.
func (p PodmanProvider) inspectOpenBaoMemberIdentity(ctx context.Context, project, composeFile, envFile, service string) (openBaoMemberIdentity, error) {
	project = strings.TrimSpace(project)
	if project == "" || !isOpenBaoMemberService(service) {
		return openBaoMemberIdentity{}, errors.New("a project and owned OpenBao member are required")
	}
	quadlets, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return openBaoMemberIdentity{}, fmt.Errorf("render OpenBao member ownership: %w", err)
	}
	expectedName, ok := quadlets.Containers[service]
	if !ok || strings.TrimSpace(expectedName) == "" {
		return openBaoMemberIdentity{}, errors.New("OpenBao member is not in the generated Quadlet project")
	}
	containers, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return openBaoMemberIdentity{}, err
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
		return openBaoMemberIdentity{}, errors.New("OpenBao member does not have one running Quadlet-owned project/service container")
	}
	out, err := p.DirectOutput(ctx, "container", "inspect", "--format", podmanOpenBaoMemberInspectTemplate, selected.ID)
	if err != nil {
		return openBaoMemberIdentity{}, fmt.Errorf("inspect Podman OpenBao member by ID: %w", err)
	}
	parts := strings.Split(strings.TrimSpace(out), "\n")
	if len(parts) < 7 {
		return openBaoMemberIdentity{}, errors.New("Podman returned an incomplete OpenBao member identity")
	}
	values := make([]string, 7)
	for i := range values {
		if err := json.Unmarshal([]byte(parts[i]), &values[i]); err != nil {
			return openBaoMemberIdentity{}, errors.New("Podman returned an invalid OpenBao member identity")
		}
	}
	containerName := strings.TrimPrefix(values[1], "/")
	if values[0] != selected.ID || containerName != expectedName {
		return openBaoMemberIdentity{}, errors.New("Podman OpenBao member identity no longer matches its owned Quadlet container")
	}
	identity := openBaoMemberIdentity{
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
			return openBaoMemberIdentity{}, errors.New("Podman returned an invalid OpenBao mount destination")
		}
		identity.MountDestinations = append(identity.MountDestinations, path.Clean(destination))
	}
	return identity, nil
}

// execOpenBaoMemberStatusFallback keeps image/owner proof and numeric-user
// execution private to the Podman adapter.
func (p PodmanProvider) execOpenBaoMemberStatusFallback(ctx context.Context, project, composeFile, envFile, service string) (output string, attempted bool, err error) {
	first, err := p.inspectOpenBaoMemberIdentity(ctx, project, composeFile, envFile, service)
	if err != nil || !p.isVerifiedOpenBaoMemberIdentity(first) {
		return "", false, nil
	}
	current, err := p.inspectOpenBaoMemberIdentity(ctx, project, composeFile, envFile, service)
	if err != nil || !reflect.DeepEqual(current, first) {
		return "", false, nil
	}
	output, err = quadletExecAs(ctx, p.CommandPath(), first.ContainerID, "100:1000", nil, "sh", "-c", openBaoMemberStatusScript)
	return output, true, err
}

// isVerifiedOpenBaoMemberIdentity centralizes the single image allowlist and
// mount boundary used by the OpenBao-only numeric-user fallback.
func (PodmanProvider) isVerifiedOpenBaoMemberIdentity(identity openBaoMemberIdentity) bool {
	if identity.ContainerID == "" || identity.ContainerName == "" || !isOpenBaoMemberService(identity.Service) || !identity.Running ||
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
