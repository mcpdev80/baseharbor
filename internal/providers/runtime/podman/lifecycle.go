package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"reflect"
	"sort"
	"strings"
)

const (
	openBaoFallbackImageReference = "docker.io/openbao/openbao:2.7.1"
	openBaoFallbackImageID        = "8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5"
	openBaoFallbackImageDigest    = "sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf"
)

// PodmanProvider is the first-party Podman Runtime Provider. Repository Compose
// remains an input/source format, while realization is owned by Quadlet and the
// user systemd manager. No portable Core code needs to know that distinction.

func (p PodmanProvider) LogCollectionMode() LogCollectionMode { return LogCollectionJournald }
func (p PodmanProvider) VerifyProjectServiceLogCollection(ctx context.Context, project, service, expectedTag string) error {
	driver, err := p.ProjectServiceLogDriver(ctx, project, service)
	if err != nil {
		return err
	}
	if driver != "journald" {
		return fmt.Errorf("runtime log driver for %s/%s: got %q, want journald", project, service, driver)
	}
	return nil
}

func (p PodmanProvider) Up(ctx context.Context, composeFile, envFile string) error {
	return p.UpProject(ctx, "baseharbor", composeFile, envFile)
}

func (p PodmanProvider) Down(ctx context.Context, composeFile, envFile string) error {
	return p.DownProject(ctx, "baseharbor", composeFile, envFile)
}

func (p PodmanProvider) Status(ctx context.Context, composeFile, envFile string) (string, error) {
	return p.StatusProject(ctx, "baseharbor", composeFile, envFile)
}

func (p PodmanProvider) Config(ctx context.Context, composeFile, envFile string) error {
	return p.ConfigProject(ctx, "baseharbor", composeFile, envFile)
}

func (p PodmanProvider) UpProject(ctx context.Context, project, composeFile, envFile string) error {
	return p.UpProjectProgress(ctx, project, composeFile, envFile, nil)
}

func (p PodmanProvider) UpProjectProgress(ctx context.Context, project, composeFile, envFile string, onProgress func(string)) error {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return err
	}
	if onProgress != nil {
		onProgress("rendered Podman Quadlet runtime")
	}
	if err := quadletStartProject(ctx, q, nil); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress("started Podman Quadlet services")
	}
	return nil
}

func (p PodmanProvider) DownProject(ctx context.Context, project, composeFile, envFile string) error {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return err
	}
	return quadletRemoveProject(ctx, q, false)
}

func (p PodmanProvider) StopProject(ctx context.Context, project, composeFile, envFile string) error {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return err
	}
	return quadletStopProject(ctx, q, nil)
}

func (p PodmanProvider) DownProjectRemoveOrphans(ctx context.Context, project, composeFile, envFile string) error {
	return p.DownProject(ctx, project, composeFile, envFile)
}

func (p PodmanProvider) DestroyProject(ctx context.Context, project, composeFile, envFile string) error {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return err
	}
	return quadletRemoveProject(ctx, q, true)
}

func (p PodmanProvider) DestroyProjectRemoveOrphans(ctx context.Context, project, composeFile, envFile string) error {
	return p.DestroyProject(ctx, project, composeFile, envFile)
}

func (p PodmanProvider) StatusProject(ctx context.Context, project, composeFile, envFile string) (string, error) {
	containers, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, container := range containers {
		if container.Project == project {
			lines = append(lines, fmt.Sprintf("%s\t%s\t%t", container.Service, container.Name, container.Running))
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n"), nil
}

func (p PodmanProvider) LogsProject(ctx context.Context, project, composeFile, envFile string, services ...string) (string, error) {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return "", err
	}
	return quadletLogs(ctx, p.CommandPath(), q, services)
}

func (p PodmanProvider) LogsProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) (string, error) {
	q, err := quadletRenderProjectFiles(composeFiles, environment, project, nil)
	if err != nil {
		return "", err
	}
	return quadletLogs(ctx, p.CommandPath(), q, services)
}

func (p PodmanProvider) DiagnosticsProject(ctx context.Context, project, composeFile, envFile string) string {
	q, renderErr := quadletRenderProject(composeFile, envFile, project)
	status, statusErr := p.StatusProject(ctx, project, composeFile, envFile)
	logs, logsErr := p.LogsProject(ctx, project, composeFile, envFile)
	var b strings.Builder
	if renderErr != nil {
		fmt.Fprintf(&b, "Quadlet render failed: %v\n", renderErr)
	}
	if statusErr != nil {
		fmt.Fprintf(&b, "Quadlet status failed: %v\n", statusErr)
	} else {
		fmt.Fprintf(&b, "Quadlet status:\n%s\n", status)
	}
	if renderErr == nil {
		units := make([]string, 0, len(q.ServiceUnits))
		for _, unit := range q.ServiceUnits {
			units = append(units, unit)
		}
		sort.Strings(units)
		for _, unit := range units {
			unitStatus, _ := quadletSystemctlCombined(ctx, "status", "--no-pager", "--full", unit)
			if strings.TrimSpace(unitStatus) != "" {
				fmt.Fprintf(&b, "Quadlet unit %s:\n%s\n", unit, strings.TrimSpace(unitStatus))
			}
		}
		services := make([]string, 0, len(q.Containers))
		for service := range q.Containers {
			services = append(services, service)
		}
		sort.Strings(services)
		for _, service := range services {
			container := q.Containers[service]
			cmd := exec.CommandContext(ctx, p.CommandPath(), "inspect", "--format", "{{json .State.Health}}", container)
			cmd.Env = runtimeCommandEnv(p.CommandPath())
			if health, err := cmd.CombinedOutput(); err == nil && strings.TrimSpace(string(health)) != "" {
				fmt.Fprintf(&b, "Podman health %s:\n%s\n", service, strings.TrimSpace(string(health)))
			}
		}
	}
	if logsErr != nil {
		fmt.Fprintf(&b, "Quadlet logs failed: %v\n", logsErr)
	} else {
		fmt.Fprintf(&b, "Quadlet logs:\n%s\n", logs)
	}
	return strings.TrimSpace(b.String())
}

func (p PodmanProvider) ConfigProject(ctx context.Context, project, composeFile, envFile string) error {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return err
	}
	return quadletValidateProject(ctx, q)
}

func (p PodmanProvider) ExecProject(ctx context.Context, project, composeFile, envFile, service string, args ...string) (string, error) {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return "", err
	}
	container, ok := q.Containers[service]
	if !ok {
		return "", fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
	}
	output, execErr := quadletExec(ctx, p.CommandPath(), container, nil, args...)
	if !isPodmanOpenBaoUserLookupError(execErr) || !openBaoMemberStatusArgs(service, args) {
		return output, execErr
	}
	fallbackOutput, attempted, fallbackErr := p.execOpenBaoMemberStatusFallback(ctx, project, composeFile, envFile, service)
	if !attempted {
		return output, execErr
	}
	return fallbackOutput, fallbackErr
}

// ExecProjectAs runs a command in the generated container as a named user.
// Passing the user to podman exec avoids shell-based privilege switching.
func (p PodmanProvider) ExecProjectAs(ctx context.Context, project, composeFile, envFile, service, user string, args ...string) (string, error) {
	if strings.TrimSpace(user) == "" {
		return "", errors.New("Podman exec user is required")
	}
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return "", err
	}
	container, ok := q.Containers[service]
	if !ok {
		return "", fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
	}
	return quadletExecAs(ctx, p.CommandPath(), container, user, nil, args...)
}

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

func (p PodmanProvider) ExecProjectInput(ctx context.Context, project, composeFile, envFile string, input []byte, service string, args ...string) (string, error) {
	q, err := quadletRenderProject(composeFile, envFile, project)
	if err != nil {
		return "", err
	}
	container, ok := q.Containers[service]
	if !ok {
		return "", fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
	}
	return quadletExec(ctx, p.CommandPath(), container, input, args...)
}

func (p PodmanProvider) ConfigProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) error {
	return p.ConfigProjectFilesEnv(ctx, project, workdir, nil, composeFiles...)
}

func (p PodmanProvider) ConfigProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) error {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project)
	if err != nil {
		return err
	}
	if err := quadletValidateProject(ctx, q); err != nil {
		return err
	}
	cacheProjectEnvironment(project, environment)
	return nil
}

func (p PodmanProvider) ConfigJSONProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) (string, error) {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return "", err
	}
	return RenderComposeProjectFilesJSON(resolved, environment)
}

func (p PodmanProvider) UpProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) error {
	return p.UpProjectFilesSelected(ctx, project, workdir, nil, nil, composeFiles...)
}

func (p PodmanProvider) UpProjectFilesSelected(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error {
	return p.UpProjectFilesSelectedProgress(ctx, project, workdir, environment, services, nil, composeFiles...)
}

func (p PodmanProvider) BuildProjectFilesSelectedProgress(ctx context.Context, project, workdir string, environment map[string]string, services []string, onProgress func(string), composeFiles ...string) error {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project, services...)
	if err != nil {
		return err
	}
	if onProgress != nil {
		onProgress("rebuilding changed Podman Quadlet workload image")
	}
	if err := quadletBuildProject(ctx, q, services); err != nil {
		return err
	}
	cacheProjectEnvironment(project, environment)
	return nil
}

func (p PodmanProvider) UpProjectFilesSelectedForceRecreateNoBuild(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project, services...)
	if err != nil {
		return err
	}
	if err := quadletForceRestartProjectNoBuild(ctx, q, services); err != nil {
		return err
	}
	cacheProjectEnvironment(project, environment)
	return nil
}

func (p PodmanProvider) UpProjectFilesSelectedNoBuildProgress(ctx context.Context, project, workdir string, environment map[string]string, services []string, onProgress func(string), composeFiles ...string) error {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project, services...)
	if err != nil {
		return err
	}
	if onProgress != nil {
		onProgress("rendered Podman Quadlet workload")
	}
	if err := quadletStartProjectNoBuild(ctx, q, services); err != nil {
		return err
	}
	cacheProjectEnvironment(project, environment)
	if onProgress != nil {
		onProgress("started Podman Quadlet workload")
	}
	return nil
}

func (p PodmanProvider) UpProjectFilesSelectedProgress(ctx context.Context, project, workdir string, environment map[string]string, services []string, onProgress func(string), composeFiles ...string) error {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project, services...)
	if err != nil {
		return err
	}
	if onProgress != nil {
		onProgress("rendered Podman Quadlet workload")
	}
	if err := quadletStartProject(ctx, q, services); err != nil {
		return err
	}
	cacheProjectEnvironment(project, environment)
	if onProgress != nil {
		onProgress("started Podman Quadlet workload")
	}
	return nil
}

func (p PodmanProvider) DownProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) error {
	return p.DownProjectFilesEnv(ctx, project, workdir, takeProjectEnvironment(project), composeFiles...)
}

func (p PodmanProvider) DownProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) error {
	defer clearProjectEnvironment(project)
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project)
	if err != nil {
		return err
	}
	return quadletRemoveProject(ctx, q, false)
}

func (p PodmanProvider) StopProjectFilesSelected(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error {
	if len(services) == 0 {
		return nil
	}
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project)
	if err != nil {
		return err
	}
	return quadletStopProject(ctx, q, services)
}

func (p PodmanProvider) StatusProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) (string, error) {
	return p.StatusProject(ctx, project, "", "")
}

func (p PodmanProvider) ExecProjectFiles(ctx context.Context, project, workdir, service string, composeFiles []string, args ...string) (string, error) {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return "", err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", nil, project)
	if err != nil {
		return "", err
	}
	container, ok := q.Containers[service]
	if !ok {
		return "", fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
	}
	return quadletExec(ctx, p.CommandPath(), container, nil, args...)
}

func (p PodmanProvider) ExecProjectFilesInput(ctx context.Context, project, workdir, service string, composeFiles []string, input []byte, args ...string) (string, error) {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return "", err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", nil, project)
	if err != nil {
		return "", err
	}
	container, ok := q.Containers[service]
	if !ok {
		return "", fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
	}
	return quadletExec(ctx, p.CommandPath(), container, input, args...)
}

func (p PodmanProvider) ServicesProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) ([]string, error) {
	return p.ServicesProjectFilesEnv(ctx, project, workdir, nil, composeFiles...)
}

func (p PodmanProvider) ServicesProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) ([]string, error) {
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return nil, err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project)
	if err != nil {
		return nil, err
	}
	services := make([]string, 0, len(q.ServiceUnits))
	for service := range q.ServiceUnits {
		services = append(services, service)
	}
	sort.Strings(services)
	return services, nil
}

func (p PodmanProvider) RunningServicesProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) ([]string, error) {
	return p.RunningServicesProjectFilesEnv(ctx, project, workdir, nil, composeFiles...)
}

func (p PodmanProvider) RunningServicesProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) ([]string, error) {
	states, err := p.ServiceStatesProjectFilesEnv(ctx, project, workdir, environment, composeFiles...)
	if err != nil {
		return nil, err
	}
	services := make([]string, 0, len(states))
	for _, state := range states {
		if state.Ready() {
			services = append(services, state.Service)
		}
	}
	return services, nil
}

func (p PodmanProvider) ServiceStatesProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) ([]ServiceState, error) {
	return serviceStatesFromRuntimeLabels(ctx, p.Compose, project)
}

func (p PodmanProvider) RunProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, stdin io.Reader, stdout, stderr io.Writer, composeFiles []string, args ...string) error {
	if p.CommandPath() == "" {
		return ErrRuntimeNotFound
	}
	if strings.TrimSpace(project) == "" {
		return errors.New("project name is required")
	}
	if len(composeFiles) == 0 {
		return errors.New("at least one workload source file is required")
	}
	resolved, err := quadletResolveComposeFiles(workdir, composeFiles)
	if err != nil {
		return err
	}
	q, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, project)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("workload command is required")
	}

	switch args[0] {
	case "run":
		return p.runNativeComposeOneOff(ctx, project, resolved, environment, stdin, stdout, stderr, args[1:])
	case "logs":
		follow := false
		var services []string
		for _, arg := range args[1:] {
			switch arg {
			case "--follow", "-f":
				follow = true
			default:
				if strings.HasPrefix(arg, "-") {
					return fmt.Errorf("unsupported Podman Quadlet logs option %q", arg)
				}
				services = append(services, arg)
			}
		}
		if len(services) == 0 {
			for service := range q.Containers {
				services = append(services, service)
			}
		}
		sort.Strings(services)
		for _, service := range services {
			container, ok := q.Containers[service]
			if !ok {
				return fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
			}
			logArgs := []string{"logs"}
			if follow {
				logArgs = append(logArgs, "--follow")
			} else {
				logArgs = append(logArgs, "--tail", "120")
			}
			logArgs = append(logArgs, container)
			cmd := exec.CommandContext(ctx, p.CommandPath(), logArgs...)
			cmd.Env = runtimeCommandEnv(p.CommandPath())
			cmd.Stdin = stdin
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("podman logs %s: %w", service, err)
			}
		}
		return nil
	case "exec":
		execArgs := args[1:]
		if len(execArgs) > 0 && execArgs[0] == "-T" {
			execArgs = execArgs[1:]
		}
		if len(execArgs) < 2 {
			return errors.New("exec requires SERVICE and COMMAND")
		}
		service := execArgs[0]
		container, ok := q.Containers[service]
		if !ok {
			return fmt.Errorf("Quadlet service %q is not part of project %s", service, project)
		}
		cmdArgs := []string{"exec", "-i", container}
		cmdArgs = append(cmdArgs, execArgs[1:]...)
		cmd := exec.CommandContext(ctx, p.CommandPath(), cmdArgs...)
		cmd.Env = runtimeCommandEnv(p.CommandPath())
		cmd.Stdin = stdin
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("podman exec %s: %w", service, err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported Podman Quadlet workload command %q", args[0])
	}
}

func (p PodmanProvider) RunningServicesProject(ctx context.Context, project, composeFile, envFile string) ([]string, error) {
	if p.CommandPath() == "" {
		return nil, ErrRuntimeNotFound
	}
	project = strings.TrimSpace(project)
	if project == "" {
		return nil, errors.New("project name is required")
	}
	var moduleServices map[string]struct{}
	if consolidatedProject(project) && strings.TrimSpace(composeFile) != "" {
		moduleServices = map[string]struct{}{}
		q, err := quadletRenderProject(composeFile, envFile, project)
		if err != nil {
			return nil, err
		}
		for service := range q.ServiceUnits {
			moduleServices[service] = struct{}{}
		}
	}
	containers, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	var services []string
	for _, container := range containers {
		if container.Project != project || !container.Running {
			continue
		}
		if moduleServices != nil {
			if _, ok := moduleServices[container.Service]; !ok {
				continue
			}
		}
		if _, ok := seen[container.Service]; ok {
			continue
		}
		seen[container.Service] = struct{}{}
		services = append(services, container.Service)
	}
	sort.Strings(services)
	return services, nil
}

func composeContainerServiceFromExpectedName(project, name string) (string, bool) {
	project = strings.TrimSpace(project)
	name = strings.TrimSpace(name)
	prefix := project + "-"
	if project == "" || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, "-1") {
		return "", false
	}
	service := strings.TrimSuffix(strings.TrimPrefix(name, prefix), "-1")
	if strings.TrimSpace(service) == "" {
		return "", false
	}
	return service, true
}

func (p PodmanProvider) resolveOwnedContainerResourceName(ctx context.Context, project, requested string) (string, bool, error) {
	requested = strings.TrimSpace(requested)
	exists, err := quadletRuntimeResourceExists(ctx, "container", requested)
	if err != nil {
		return "", false, err
	}
	if exists {
		return requested, true, nil
	}
	service, ok := composeContainerServiceFromExpectedName(project, requested)
	if !ok {
		return "", false, nil
	}
	containers, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return "", false, err
	}
	var actual string
	for _, container := range containers {
		if container.Project != project || container.Service != service {
			continue
		}
		if actual != "" && actual != container.Name {
			return "", false, fmt.Errorf("multiple Podman containers match owned service %s/%s", project, service)
		}
		actual = container.Name
	}
	if actual == "" {
		return "", false, nil
	}
	return actual, true, nil
}

func (p PodmanProvider) InspectProjectResource(ctx context.Context, project string, resource ProjectResource) (bool, error) {
	existing, err := p.InspectProjectResources(ctx, project, []ProjectResource{resource})
	if err != nil {
		return false, err
	}
	return len(existing) == 1, nil
}

func (p PodmanProvider) InspectProjectResources(ctx context.Context, project string, resources []ProjectResource) ([]ProjectResource, error) {
	if p.CommandPath() == "" {
		return nil, ErrRuntimeNotFound
	}
	project = strings.TrimSpace(project)
	if project == "" {
		return nil, errors.New("project is required")
	}
	if len(resources) == 0 {
		return nil, nil
	}

	// The embedded Compose runtime already implements strict, batched ownership
	// inspection. Check requested names first: a foreign container occupying the
	// exact name must be rejected before attempting Quadlet name resolution.
	direct, err := p.Compose.InspectProjectResources(ctx, project, resources)
	if err != nil {
		return nil, err
	}
	found := make(map[string]struct{}, len(direct))
	for _, resource := range direct {
		found[resource.Kind+"\x00"+strings.TrimSpace(resource.Name)] = struct{}{}
	}

	// Quadlet may use a different real container name than the Compose-style
	// project-service-1 alias. Resolve all missing aliases from one inventory,
	// then verify the actual names with the same fail-closed batch inspector.
	var unresolved []ProjectResource
	for _, resource := range resources {
		if resource.Kind != "container" {
			continue
		}
		if _, ok := found[resource.Kind+"\x00"+strings.TrimSpace(resource.Name)]; ok {
			continue
		}
		if _, ok := composeContainerServiceFromExpectedName(project, resource.Name); ok {
			unresolved = append(unresolved, resource)
		}
	}
	if len(unresolved) > 0 {
		containers, err := p.ListRuntimeContainers(ctx)
		if err != nil {
			return nil, err
		}
		aliases := make(map[string]string, len(unresolved))
		var actual []ProjectResource
		for _, resource := range unresolved {
			service, _ := composeContainerServiceFromExpectedName(project, resource.Name)
			for _, container := range containers {
				if container.Project != project || container.Service != service {
					continue
				}
				if aliases[resource.Name] != "" && aliases[resource.Name] != container.Name {
					return nil, fmt.Errorf("multiple Podman containers match owned service %s/%s", project, service)
				}
				aliases[resource.Name] = container.Name
			}
			if actualName := aliases[resource.Name]; actualName != "" {
				actual = append(actual, ProjectResource{Kind: "container", Name: actualName})
			}
		}
		if len(actual) > 0 {
			verified, err := p.Compose.InspectProjectResources(ctx, project, actual)
			if err != nil {
				return nil, err
			}
			verifiedNames := make(map[string]struct{}, len(verified))
			for _, resource := range verified {
				verifiedNames[resource.Name] = struct{}{}
			}
			for _, resource := range unresolved {
				if actualName := aliases[resource.Name]; actualName != "" {
					if _, ok := verifiedNames[actualName]; !ok {
						return nil, fmt.Errorf("resolved Podman container %s disappeared during ownership verification", actualName)
					}
					found["container\x00"+strings.TrimSpace(resource.Name)] = struct{}{}
				}
			}
		}
	}

	result := make([]ProjectResource, 0, len(found))
	for _, resource := range resources {
		if _, ok := found[resource.Kind+"\x00"+strings.TrimSpace(resource.Name)]; ok {
			result = append(result, resource)
		}
	}
	return result, nil
}

func podmanSystemdUnitLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "<no value>" {
		return ""
	}
	return value
}

// parsePodmanContainerUnits rejects missing, duplicate and unexpected rows before
// any service is stopped. The first column is the concrete Podman container name.
func parsePodmanContainerUnits(output string, owned []RuntimeContainer) (map[string]string, error) {
	expected := make(map[string]struct{}, len(owned))
	for _, container := range owned {
		expected[container.Name] = struct{}{}
	}
	result := make(map[string]string, len(owned))
	for _, row := range strings.Split(strings.TrimSpace(output), "\n") {
		if row == "" {
			continue
		}
		parts := strings.SplitN(row, "|", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid Quadlet unit inspection row %q", row)
		}
		name := strings.TrimPrefix(strings.TrimSpace(parts[0]), "/")
		if _, ok := expected[name]; !ok {
			return nil, fmt.Errorf("unexpected Quadlet container inspection %q", name)
		}
		if _, exists := result[name]; exists {
			return nil, fmt.Errorf("duplicate Quadlet container inspection %q", name)
		}
		result[name] = podmanSystemdUnitLabel(parts[1])
	}
	if len(result) != len(expected) {
		return nil, fmt.Errorf("incomplete Quadlet unit inspection: got %d of %d containers", len(result), len(expected))
	}
	return result, nil
}

func (p PodmanProvider) StopOwnedProjectContainers(ctx context.Context, project string) error {
	project = strings.TrimSpace(project)
	if project == "" {
		return errors.New("project is required")
	}
	containers, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return err
	}

	var owned []RuntimeContainer
	for _, container := range containers {
		if container.Project == project && container.Running {
			owned = append(owned, container)
		}
	}
	var units []string
	var direct []RuntimeContainer
	seenUnits := map[string]struct{}{}
	if len(owned) > 0 {
		args := []string{"container", "inspect", "--format", `{{.Name}}|{{ index .Config.Labels "PODMAN_SYSTEMD_UNIT" }}`}
		for _, container := range owned {
			args = append(args, container.Name)
		}
		unitOutput, inspectErr := p.DirectOutput(ctx, args...)
		if inspectErr != nil {
			return fmt.Errorf("inspect Quadlet units for project %s: %w", project, inspectErr)
		}
		unitByName, parseErr := parsePodmanContainerUnits(unitOutput, owned)
		if parseErr != nil {
			return parseErr
		}
		for _, container := range owned {
			unit := unitByName[container.Name]
			if unit == "" {
				direct = append(direct, container)
				continue
			}
			if _, seen := seenUnits[unit]; seen {
				continue
			}
			seenUnits[unit] = struct{}{}
			units = append(units, unit)
		}
	}
	sort.Strings(units)

	if len(units) > 0 {
		if _, stopErr := quadletSystemctlCombined(ctx, append([]string{"stop"}, units...)...); stopErr != nil {
			return fmt.Errorf("stop owned Quadlet services for project %s: %w", project, stopErr)
		}
	}
	for _, container := range direct {
		if _, stopErr := p.DirectOutput(ctx, "container", "stop", container.Name); stopErr != nil {
			return fmt.Errorf("stop owned Podman container %s/%s (%s): %w", project, container.Service, container.Name, stopErr)
		}
	}

	remaining, err := p.ListRuntimeContainers(ctx)
	if err != nil {
		return err
	}
	for _, container := range remaining {
		if container.Project == project && container.Running {
			return fmt.Errorf("verify owned project stop: container %s/%s (%s) is still running", project, container.Service, container.Name)
		}
	}
	return nil
}
