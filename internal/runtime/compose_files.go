package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

var projectEnvironmentCache = struct {
	sync.Mutex
	items map[string]map[string]string
}{items: map[string]map[string]string{}}

func CacheProjectEnvironment(project string, environment map[string]string) {
	if len(environment) == 0 {
		return
	}
	copy := make(map[string]string, len(environment))
	for key, value := range environment {
		copy[key] = value
	}
	projectEnvironmentCache.Lock()
	projectEnvironmentCache.items[project] = copy
	projectEnvironmentCache.Unlock()
}

func TakeProjectEnvironment(project string) map[string]string {
	projectEnvironmentCache.Lock()
	defer projectEnvironmentCache.Unlock()
	environment := projectEnvironmentCache.items[project]
	delete(projectEnvironmentCache.items, project)
	return environment
}

func ClearProjectEnvironment(project string) {
	projectEnvironmentCache.Lock()
	delete(projectEnvironmentCache.items, project)
	projectEnvironmentCache.Unlock()
}

func (c Compose) ConfigProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) error {
	return c.ConfigProjectFilesEnv(ctx, project, workdir, nil, composeFiles...)
}

func (c Compose) ConfigProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) error {

	_, quietErr := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "config", "--quiet")
	if quietErr != nil {
		if _, err := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "config"); err != nil {
			return fmt.Errorf("%v; plain config fallback: %w", quietErr, err)
		}
	}
	CacheProjectEnvironment(project, environment)
	return nil
}

func (c Compose) ConfigJSONProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) (string, error) {

	rendered, jsonErr := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "config", "--format", "json")
	if jsonErr == nil {
		return rendered, nil
	}

	renderedYAML, yamlErr := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "config")
	if yamlErr != nil {
		return "", fmt.Errorf("%v; YAML fallback: %w", jsonErr, yamlErr)
	}

	var model any
	if err := yaml.Unmarshal([]byte(renderedYAML), &model); err != nil {
		return "", fmt.Errorf("decode Compose YAML fallback after %v: %w", jsonErr, err)
	}
	normalized, err := json.Marshal(model)
	if err != nil {
		return "", fmt.Errorf("encode Compose YAML fallback as JSON after %v: %w", jsonErr, err)
	}
	return string(normalized), nil
}

func (c Compose) UpProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) error {
	return c.UpProjectFilesSelected(ctx, project, workdir, nil, nil, composeFiles...)
}

func (c Compose) UpProjectFilesSelected(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error {
	return c.UpProjectFilesSelectedProgress(ctx, project, workdir, environment, services, nil, composeFiles...)
}

func composeUpArgs(services []string) []string {
	args := []string{"up", "-d"}
	if len(services) > 0 {
		args = append(args, "--no-deps")
		args = append(args, services...)
	}
	return args
}

func composeUpArgsNoBuild(services []string) []string {
	args := []string{"up", "-d"}
	if len(services) > 0 {
		args = append(args, "--no-deps")
		args = append(args, services...)
	}
	return args
}

func (c Compose) BuildProjectFilesSelectedProgress(ctx context.Context, project, workdir string, environment map[string]string, services []string, onProgress func(string), composeFiles ...string) error {
	args := composeBuildArgs(services)

	// Use build-specific environment that filters credential-named keys
	buildEnv, err := c.composeBuildChildEnvironment(environment)
	if err != nil {
		return err
	}

	// Call the underlying function with the filtered environment
	output, err := c.outputProjectFilesEnvProgressWithEnv(ctx, project, workdir, buildEnv, environment, nil, composeFiles, onProgress, args...)
	if err != nil {
		// Scrub the output using the full credential vocabulary
		if strings.TrimSpace(output) != "" {
			output = scrubRuntimeStderr(output, credentialValuesFromEnv(mustComposeChildEnvironment(c, environment))...)
			return fmt.Errorf("%w\n%s", err, strings.TrimSpace(output))
		}
		return err
	}
	return err
}
func composeBuildArgs(services []string) []string {
	// Force deterministic non-interactive BuildKit progress. The default
	// renderer can switch behavior when BaseHarbor itself is attached to a TTY,
	// while lifecycle execution needs the same build behavior in TTY and CI.
	args := []string{"build", "--progress", "plain"}
	return append(args, services...)
}

func (c Compose) UpProjectFilesSelectedForceRecreateNoBuild(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error {

	args := []string{"up", "-d", "--force-recreate", "--no-build"}
	if len(services) > 0 {
		args = append(args, "--no-deps")
		args = append(args, services...)
	}
	_, err := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, args...)
	return err
}

func (c Compose) UpProjectFilesSelectedNoBuildProgress(ctx context.Context, project, workdir string, environment map[string]string, services []string, onProgress func(string), composeFiles ...string) error {

	args := composeUpArgsNoBuild(services)
	_, err := c.outputProjectFilesEnvProgress(ctx, project, workdir, environment, composeFiles, onProgress, args...)
	return err
}

func (c Compose) UpProjectFilesSelectedProgress(ctx context.Context, project, workdir string, environment map[string]string, services []string, onProgress func(string), composeFiles ...string) error {

	args := composeUpArgs(services)
	_, err := c.outputProjectFilesEnvProgress(ctx, project, workdir, environment, composeFiles, onProgress, args...)
	return err
}

func (c Compose) DownProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) error {
	return c.DownProjectFilesEnv(ctx, project, workdir, TakeProjectEnvironment(project), composeFiles...)
}

func (c Compose) DownProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) error {
	defer ClearProjectEnvironment(project)

	_, err := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "down")
	return err
}

func (c Compose) StopProjectFilesSelected(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error {
	if len(services) == 0 {
		return nil
	}

	selected := make(map[string]struct{}, len(services))
	for _, service := range services {
		selected[service] = struct{}{}
	}

	args := []string{"stop"}
	args = append(args, services...)
	if _, err := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, args...); err != nil {
		containers, listErr := c.ListRuntimeContainers(ctx)
		if listErr != nil {
			return fmt.Errorf("%v; engine-level selected-service fallback: %w", err, listErr)
		}
		for _, container := range containers {
			if container.Project != project {
				continue
			}
			if _, ok := selected[container.Service]; !ok {
				continue
			}
			if _, stopErr := c.directOutput(ctx, "container", "stop", container.Name); stopErr != nil {
				return fmt.Errorf("%v; stop selected service %s via runtime engine: %w", err, container.Service, stopErr)
			}
		}
	}

	containers, err := c.ListRuntimeContainers(ctx)
	if err != nil {
		return fmt.Errorf("list selected workload containers after stop: %w", err)
	}
	for _, container := range containers {
		if container.Project != project {
			continue
		}
		if _, ok := selected[container.Service]; !ok {
			continue
		}
		if _, removeErr := c.directOutput(ctx, "container", "rm", container.Name); removeErr != nil {
			return fmt.Errorf("remove stopped selected service %s via runtime engine: %w", container.Service, removeErr)
		}
	}
	return nil
}

func (c Compose) StatusProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) (string, error) {

	return c.outputProjectFilesEnv(ctx, project, workdir, nil, composeFiles, "ps")
}

func (c Compose) ExecProjectFiles(ctx context.Context, project, workdir, service string, composeFiles []string, args ...string) (string, error) {

	cmdArgs := append([]string{"exec", "-T", service}, args...)
	return c.outputProjectFilesEnv(ctx, project, workdir, nil, composeFiles, cmdArgs...)
}

func (c Compose) ExecProjectFilesInput(ctx context.Context, project, workdir, service string, composeFiles []string, input []byte, args ...string) (string, error) {

	cmdArgs := append([]string{"exec", "-T", service}, args...)
	return c.outputProjectFilesInputEnv(ctx, project, workdir, nil, composeFiles, input, cmdArgs...)
}

func (c Compose) ServicesProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) ([]string, error) {
	return c.ServicesProjectFilesEnv(ctx, project, workdir, nil, composeFiles...)
}

func (c Compose) ServicesProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) ([]string, error) {

	out, err := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "config", "--services")
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

func (c Compose) RunningServicesProjectFiles(ctx context.Context, project, workdir string, composeFiles ...string) ([]string, error) {
	return c.RunningServicesProjectFilesEnv(ctx, project, workdir, nil, composeFiles...)
}

func (c Compose) RunningServicesProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) ([]string, error) {
	states, err := c.ServiceStatesProjectFilesEnv(ctx, project, workdir, environment, composeFiles...)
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

func nonEmptyLines(out string) []string {
	var values []string
	for _, line := range strings.Split(out, "\n") {
		if value := strings.TrimSpace(line); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func mergeProcessEnvironment(overrides map[string]string, composePath bool) ([]string, error) {
	if len(overrides) == 0 {
		if composePath {
			return composeRuntimeCommandEnv(""), nil
		}
		return runtimeCommandEnv(""), nil
	}
	for key, value := range overrides {
		if key == "" || strings.ContainsRune(key, '=') || strings.ContainsRune(value, 0) {
			return nil, errors.New("invalid compose process environment")
		}
	}
	base := composeRuntimeCommandEnv("")
	env := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := overrides[key]; replaced {
				continue
			}
		}
		env = append(env, entry)
	}
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return env, nil
}

func (c Compose) outputProjectFilesEnvProgress(ctx context.Context, project, workdir string, environment map[string]string, composeFiles []string, onProgress func(string), args ...string) (string, error) {

	if c.command == "" {
		return "", ErrRuntimeNotFound
	}
	if strings.TrimSpace(project) == "" {
		return "", errors.New("compose project name is required")
	}
	if len(composeFiles) == 0 {
		return "", errors.New("at least one compose file is required")
	}

	fullArgs := append([]string{}, c.prefix...)
	fullArgs = append(fullArgs, "--project-name", project)
	for _, file := range composeFiles {
		if strings.TrimSpace(file) == "" {
			return "", errors.New("compose file path is empty")
		}
		fullArgs = append(fullArgs, "--file", file)
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, c.command, fullArgs...)
	if strings.TrimSpace(workdir) != "" {
		cmd.Dir = workdir
	}
	var err error
	cmd.Env, err = c.composeChildEnvironment(environment)
	if err != nil {
		return "", err
	}

	var stdout bytes.Buffer
	progress := newComposeProgressCapture(onProgress)
	cmd.Stdout = &stdout
	cmd.Stderr = progress
	err = cmd.Run()
	progress.Flush()
	if err != nil {
		message := scrubRuntimeStderr(strings.TrimSpace(progress.String()), append(credentialValuesFromEnv(cmd.Env), credentialValuesFromEnv(mustComposeChildEnvironment(c, environment))...)...)
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("compose %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

func (c Compose) outputProjectFilesInputEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles []string, input []byte, args ...string) (string, error) {

	if c.command == "" {
		return "", ErrRuntimeNotFound
	}
	if strings.TrimSpace(project) == "" {
		return "", errors.New("compose project name is required")
	}
	if len(composeFiles) == 0 {
		return "", errors.New("at least one compose file is required")
	}

	fullArgs := append([]string{}, c.prefix...)
	fullArgs = append(fullArgs, "--project-name", project)
	for _, file := range composeFiles {
		if strings.TrimSpace(file) == "" {
			return "", errors.New("compose file path is empty")
		}
		fullArgs = append(fullArgs, "--file", file)
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, c.command, fullArgs...)
	if strings.TrimSpace(workdir) != "" {
		cmd.Dir = workdir
	}
	var err error
	cmd.Env, err = c.composeChildEnvironment(environment)
	if err != nil {
		return "", err
	}
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := scrubRuntimeStderr(strings.TrimSpace(stderr.String()), append(credentialValuesFromEnv(cmd.Env), credentialValuesFromEnv(mustComposeChildEnvironment(c, environment))...)...)
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("compose %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

func (c Compose) outputProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles []string, args ...string) (string, error) {
	return c.outputProjectFilesInputEnv(ctx, project, workdir, environment, composeFiles, nil, args...)
}

func (c Compose) LogsProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) (string, error) {
	args := []string{"logs", "--no-color", "--tail", "120"}
	args = append(args, services...)
	return c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, args...)
}

// DiagnosticsProjectFilesEnv is the multi-file / workload-environment
// counterpart of DiagnosticsProject: it captures container state and recent
// logs from several compose files and an explicit workload environment.
// The workload readiness failure path (card 0429-052) uses it before a
// fail-closed rollback removes provider resources, so a readiness timeout
// reports observed state instead of failing without diagnosis.
func (c Compose) DiagnosticsProjectFilesEnv(ctx context.Context, project, workdir string, environment map[string]string, composeFiles ...string) string {
	status, statusErr := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "ps", "-a")
	logs, logsErr := c.outputProjectFilesEnv(ctx, project, workdir, environment, composeFiles, "logs", "--no-color", "--tail", "1000")
	var b strings.Builder
	if statusErr != nil {
		fmt.Fprintf(&b, "compose ps -a failed: %v\n", statusErr)
	} else {
		fmt.Fprintf(&b, "compose ps -a:\n%s", status)
		if status != "" && !strings.HasSuffix(status, "\n") {
			b.WriteByte('\n')
		}
	}
	if logsErr != nil {
		fmt.Fprintf(&b, "compose logs failed: %v\n", logsErr)
	} else {
		fmt.Fprintf(&b, "compose logs:\n%s", logs)
		if logs != "" && !strings.HasSuffix(logs, "\n") {
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}

// outputProjectFilesEnvProgressWithEnv is like outputProjectFilesEnvProgress but
// takes a pre-built environment slice instead of a map. Used by the build path
// to pass the filtered build environment. credentialValues carries the
// workload-only credential values the caller wants redacted from the captured
// output as defense in depth (card 0429-032, runtime secret isolation); the
// error scrub redacts them alongside the ambient and workload credential
// values so echoed values never reach the reported error.
func (c Compose) outputProjectFilesEnvProgressWithEnv(ctx context.Context, project, workdir string, env []string, environment map[string]string, credentialValues []string, composeFiles []string, onProgress func(string), args ...string) (string, error) {
	if c.command == "" {
		return "", ErrRuntimeNotFound
	}
	if strings.TrimSpace(project) == "" {
		return "", errors.New("compose project name is required")
	}
	if len(composeFiles) == 0 {
		return "", errors.New("at least one compose file is required")
	}

	fullArgs := append([]string{}, c.prefix...)
	fullArgs = append(fullArgs, "--project-name", project)
	for _, file := range composeFiles {
		if strings.TrimSpace(file) == "" {
			return "", errors.New("compose file path is empty")
		}
		fullArgs = append(fullArgs, "--file", file)
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, c.command, fullArgs...)
	if strings.TrimSpace(workdir) != "" {
		cmd.Dir = workdir
	}

	cmd.Env = env

	var stdout bytes.Buffer
	progress := newComposeProgressCapture(onProgress)
	cmd.Stdout = &stdout
	cmd.Stderr = progress
	err := cmd.Run()
	progress.Flush()
	if err != nil {
		scrubValues := append(append(credentialValuesFromEnv(cmd.Env), credentialValuesFromEnv(mustComposeChildEnvironment(c, environment))...), credentialValues...)
		message := scrubRuntimeStderr(strings.TrimSpace(progress.String()), scrubValues...)
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("compose %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

// BuildProjectFilesSelectedProgressWithCredentialValues extends
// BuildProjectFilesSelectedProgress to accept additional credential values for
// build-error scrubbing (card 0429-032, runtime secret isolation). These values
// are redacted from build failure output as defense-in-depth, covering
// secrets.required/secrets.optional names that carry no detectable credential
// marker.
func (c Compose) BuildProjectFilesSelectedProgressWithCredentialValues(
	ctx context.Context,
	project, workdir string,
	environment map[string]string,
	services []string,
	onProgress func(string),
	credentialValues []string,
	composeFiles ...string,
) error {
	args := composeBuildArgs(services)

	// Use build-specific environment that filters credential-named keys
	buildEnv, err := c.composeBuildChildEnvironment(environment)
	if err != nil {
		return err
	}

	// Call the underlying function with the filtered environment. The caller's
	// additional credential values are passed through so the Stderr/error
	// scrub inside the capture redacts them as defense in depth too (card
	// 0429-032, runtime secret isolation).
	output, err := c.outputProjectFilesEnvProgressWithEnv(ctx, project, workdir, buildEnv, environment, credentialValues, composeFiles, onProgress, args...)
	if err != nil {
		// Scrub the output using both the credential vocabulary and additional values
		if strings.TrimSpace(output) != "" {
			scrubValues := append(append([]string{}, credentialValues...), credentialValuesFromEnv(mustComposeChildEnvironment(c, environment))...)
			output = scrubRuntimeStderr(output, scrubValues...)
			return fmt.Errorf("%w\n%s", err, strings.TrimSpace(output))
		}
		return err
	}
	return err
}
