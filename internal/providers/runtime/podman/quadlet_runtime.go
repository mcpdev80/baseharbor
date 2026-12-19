package podman

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func quadletGeneratorPath() (string, error) {
	if path, err := exec.LookPath("podman-system-generator"); err == nil {
		return path, nil
	}
	for _, path := range []string{
		"/usr/lib/systemd/system-generators/podman-system-generator",
		"/usr/libexec/podman/quadlet",
	} {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path, nil
		}
	}
	return "", errors.New("Podman Quadlet generator not found")
}

// QuadletAvailable reports whether this host can run rootless Podman Quadlet units.
func QuadletAvailable(ctx context.Context) bool {
	if _, err := quadletGeneratorPath(); err != nil {
		return false
	}
	path, err := exec.LookPath("podman")
	if err != nil {
		return false
	}
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = runtimeCommandEnv(path)
	return cmd.Run() == nil
}

func quadletUserUnitDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "containers", "systemd"), nil
}

func quadletUserRuntimeEnv() []string {
	env := os.Environ()
	uid := os.Getuid()
	runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", uid)
		env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
	}
	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) == "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(runtimeDir, "bus"))
	}
	return env
}

// quadletValidateProject validates the rendered Quadlet project with the
// generator. credentialValues carries the workload-only credential values for
// the failure scrub so generator stderr never leaks a declared secret value
// (card 0429-032, runtime secret isolation).
func quadletValidateProject(ctx context.Context, project QuadletProject, credentialValues ...string) error {
	dir, err := os.MkdirTemp("", "baseharbor-quadlet-validate-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := WriteQuadletProject(dir, project); err != nil {
		return err
	}
	generator, err := quadletGeneratorPath()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, generator, "--user", "--dryrun")
	cmd.Env = append(os.Environ(), "QUADLET_UNIT_DIRS="+dir)
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("validate Quadlet project %s: %s", project.Project, scrubQuadletStderr(strings.TrimSpace(stderr.String()), credentialValues...))
	}
	return nil
}

func quadletInstalledProjectFiles(dir, project string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	prefix := sanitizeQuadletName(project) + "-"
	var result []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		switch filepath.Ext(entry.Name()) {
		case ".container", ".build", ".network", ".volume", ".env":
			result = append(result, entry.Name())
		}
	}
	sort.Strings(result)
	return result, nil
}

func quadletUnitForFile(name string) string {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	switch filepath.Ext(name) {
	case ".container":
		return base + ".service"
	case ".build":
		return base + "-build.service"
	case ".network":
		return base + "-network.service"
	case ".volume":
		return base + "-volume.service"
	default:
		return ""
	}
}

func quadletProjectServiceUnits(project QuadletProject, selected []string) ([]string, error) {
	if len(selected) == 0 {
		selected = make([]string, 0, len(project.ServiceUnits))
		for service := range project.ServiceUnits {
			selected = append(selected, service)
		}
	}
	sort.Strings(selected)
	result := make([]string, 0, len(selected))
	for _, service := range selected {
		unit, ok := project.ServiceUnits[service]
		if !ok {
			return nil, fmt.Errorf("Quadlet service %q is not part of project %s", service, project.Project)
		}
		result = append(result, unit)
	}
	return result, nil
}

func quadletPersistentServiceUnits(project QuadletProject, units []string) []string {
	completedUnits := make(map[string]struct{}, len(project.CompletedServices))
	for service := range project.CompletedServices {
		if unit, ok := project.ServiceUnits[service]; ok {
			completedUnits[unit] = struct{}{}
		}
	}
	result := make([]string, 0, len(units))
	for _, unit := range units {
		if _, completed := completedUnits[unit]; completed {
			continue
		}
		result = append(result, unit)
	}
	return result
}

func quadletRenderProject(composeFile, envFile, project string) (QuadletProject, error) {
	return RenderComposeProjectQuadlets(composeFile, envFile, project)
}

func quadletRenderProjectFiles(composeFiles []string, environment map[string]string, project string, selected []string) (QuadletProject, error) {
	return RenderComposeProjectFilesQuadletsEnv(composeFiles, "", environment, project, selected...)
}

// quadletInstallProject installs the rendered Quadlet project. credentialValues
// carries the workload-only credential values for the validation and
// daemon-reload failure scrubs (card 0429-032, runtime secret isolation).
func quadletInstallProject(ctx context.Context, project QuadletProject, credentialValues ...string) error {
	dir, err := quadletUserUnitDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	unchanged, err := quadletProjectInstalledUnchanged(dir, project)
	if err != nil {
		return err
	}
	if unchanged {
		return nil
	}

	if err := quadletValidateProject(ctx, project, credentialValues...); err != nil {
		return err
	}

	existing, err := quadletInstalledProjectFiles(dir, project.Project)
	if err != nil {
		return err
	}
	desired := make(map[string]struct{}, len(project.Files))
	for name := range project.Files {
		desired[name] = struct{}{}
	}
	// Consolidated bh-* projects contain independently rendered modules.
	// A module install must never prune sibling runtime/provider/workload units
	// merely because they are absent from the current Compose fragment.
	if !consolidatedProject(project.Project) {
		for _, name := range existing {
			if _, keep := desired[name]; keep {
				continue
			}
			if unit := quadletUnitForFile(name); unit != "" && strings.HasSuffix(name, ".container") {
				_, _ = quadletSystemctl(ctx, nil, "stop", unit)
			}
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if err := WriteQuadletProject(dir, project); err != nil {
		return err
	}
	_, err = quadletSystemctlMode(ctx, nil, true, credentialValues, "daemon-reload")
	return err
}

func quadletChangedServiceUnits(project QuadletProject) ([]string, error) {
	dir, err := quadletUserUnitDir()
	if err != nil {
		return nil, err
	}
	var units []string
	seen := map[string]struct{}{}
	for name, desired := range project.Files {
		ext := filepath.Ext(name)
		if ext != ".container" && ext != ".env" {
			continue
		}
		actual, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if string(actual) == desired {
			continue
		}
		containerFile := name
		if ext == ".env" {
			containerFile = strings.TrimSuffix(name, ".env") + ".container"
			if _, ok := project.Files[containerFile]; !ok {
				continue
			}
		}
		unit := quadletUnitForFile(containerFile)
		if unit == "" {
			continue
		}
		if _, ok := seen[unit]; ok {
			continue
		}
		seen[unit] = struct{}{}
		units = append(units, unit)
	}
	sort.Strings(units)
	return units, nil
}

func quadletProjectInstalledUnchanged(dir string, project QuadletProject) (bool, error) {
	existing, err := quadletInstalledProjectFiles(dir, project.Project)
	if err != nil {
		return false, err
	}
	if !consolidatedProject(project.Project) && len(existing) != len(project.Files) {
		return false, nil
	}

	for name, desired := range project.Files {
		actual, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if string(actual) != desired {
			return false, nil
		}
	}
	return true, nil
}

func quadletProjectBuildUnits(project QuadletProject, selected []string) []string {
	selectedSet := map[string]struct{}{}
	for _, service := range selected {
		selectedSet[service] = struct{}{}
	}
	var units []string
	for name := range project.Files {
		if filepath.Ext(name) != ".build" {
			continue
		}
		if len(selectedSet) > 0 {
			matched := false
			for service := range selectedSet {
				expected := project.Project + "-" + sanitizeQuadletName(service) + ".build"
				if name == expected {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if unit := quadletUnitForFile(name); unit != "" {
			units = append(units, unit)
		}
	}
	sort.Strings(units)
	return units
}

func quadletBuildProject(ctx context.Context, project QuadletProject, selected []string, credentialValues ...string) error {
	if err := quadletInstallProject(ctx, project, credentialValues...); err != nil {
		return err
	}
	units := quadletProjectBuildUnits(project, selected)
	if len(units) == 0 {
		return nil
	}
	restart := append([]string{"restart"}, units...)
	_, err := quadletSystemctlMode(ctx, nil, false, credentialValues, restart...)
	return err
}

func quadletStartProject(ctx context.Context, project QuadletProject, selected []string) error {
	return quadletStartProjectMode(ctx, project, selected, true)
}

func quadletStartProjectMode(ctx context.Context, project QuadletProject, selected []string, build bool) error {
	changedUnits, err := quadletChangedServiceUnits(project)
	if err != nil {
		return err
	}
	if err := quadletInstallProject(ctx, project); err != nil {
		return err
	}

	networks, volumes, builds := quadletProjectResourceUnits(project)
	if err := quadletEnsureResourceUnits(ctx, project, networks, "network", "NetworkName"); err != nil {
		return err
	}
	if err := quadletEnsureResourceUnits(ctx, project, volumes, "volume", "VolumeName"); err != nil {
		return err
	}
	if build && len(builds) > 0 {
		if _, err := quadletSystemctl(ctx, nil, append([]string{"start"}, builds...)...); err != nil {
			return err
		}
	}

	units, err := quadletProjectServiceUnits(project, selected)
	if err != nil {
		return err
	}
	if err := quadletPrepareServiceImages(ctx, project, units); err != nil {
		return err
	}
	if len(units) == 0 {
		return nil
	}
	changed := make(map[string]struct{}, len(changedUnits))
	for _, unit := range changedUnits {
		changed[unit] = struct{}{}
	}
	var restartUnits, startUnits []string
	for _, unit := range units {
		if _, ok := changed[unit]; ok {
			restartUnits = append(restartUnits, unit)
			continue
		}
		startUnits = append(startUnits, unit)
	}
	if len(restartUnits) > 0 {
		if _, err := quadletSystemctl(ctx, nil, append([]string{"restart"}, restartUnits...)...); err != nil {
			persistent := quadletPersistentServiceUnits(project, restartUnits)
			if len(persistent) == 0 {
				return quadletServiceStartError(ctx, restartUnits, err)
			}
			if waitErr := quadletWaitServiceUnitsActive(ctx, persistent, 120*time.Second); waitErr != nil {
				return quadletServiceStartError(ctx, restartUnits, err)
			}
		}
	}
	if len(startUnits) > 0 {
		if _, err := quadletSystemctl(ctx, nil, append([]string{"start"}, startUnits...)...); err != nil {
			persistent := quadletPersistentServiceUnits(project, startUnits)
			if len(persistent) == 0 {
				return quadletServiceStartError(ctx, startUnits, err)
			}
			if waitErr := quadletWaitServiceUnitsActive(ctx, persistent, 120*time.Second); waitErr != nil {
				return quadletServiceStartError(ctx, startUnits, err)
			}
		}
	}
	if err := quadletWaitServiceUnitsActive(ctx, quadletPersistentServiceUnits(project, units), 120*time.Second); err != nil {
		return err
	}
	return quadletEnsureServiceContainersExist(ctx, project, selected)
}

func quadletServiceStartError(ctx context.Context, units []string, startErr error) error {
	var diagnostics []string
	for _, unit := range units {
		if diagnostic := quadletServiceDiagnostic(ctx, unit); diagnostic != "" {
			diagnostics = append(diagnostics, unit+": "+diagnostic)
		}
	}
	if len(diagnostics) == 0 {
		return startErr
	}
	return fmt.Errorf("%w; Quadlet unit diagnostics: %s", startErr, strings.Join(diagnostics, "\n"))
}

func quadletEnsureServiceUnitsActive(ctx context.Context, units []string) error {
	return quadletWaitServiceUnitsActive(ctx, units, 0)
}

func quadletWaitServiceUnitsActive(ctx context.Context, units []string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		allActive := true
		for _, unit := range units {
			if _, err := quadletSystemctl(ctx, nil, "is-active", "--quiet", unit); err != nil {
				allActive = false
				break
			}
		}
		if allActive {
			return nil
		}
		if timeout <= 0 || time.Now().After(deadline) {
			for _, unit := range units {
				if _, err := quadletSystemctl(ctx, nil, "is-active", "--quiet", unit); err == nil {
					continue
				}
				diagnostic := quadletServiceDiagnostic(ctx, unit)
				return fmt.Errorf("Quadlet service unit %s did not remain active: %s", unit, diagnostic)
			}
			return errors.New("Quadlet service units did not become active")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func quadletEnsureServiceContainersExist(ctx context.Context, project QuadletProject, selected []string) error {
	services := selected
	if len(services) == 0 {
		services = make([]string, 0, len(project.Containers))
		for service := range project.Containers {
			services = append(services, service)
		}
	}
	sort.Strings(services)

	podman, err := exec.LookPath("podman")
	if err != nil {
		return err
	}
	for _, service := range services {
		if project.CompletedServices[service] {
			continue
		}
		container, ok := project.Containers[service]
		if !ok {
			return fmt.Errorf("Quadlet service %q has no expected container name", service)
		}
		cmd := exec.CommandContext(ctx, podman, "container", "exists", container)
		cmd.Env = runtimeCommandEnv(podman)
		if err := cmd.Run(); err == nil {
			continue
		}
		unit := project.ServiceUnits[service]
		return fmt.Errorf("Quadlet service %s did not materialize expected container %s: %s", unit, container, quadletServiceDiagnostic(ctx, unit))
	}
	return nil
}

func quadletSystemctlCombined(ctx context.Context, args ...string) (string, error) {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return "", err
	}
	full := append([]string{"--user"}, args...)
	cmd := exec.CommandContext(ctx, path, full...)
	cmd.Env = quadletUserRuntimeEnv()
	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("systemctl --user %s: %w", strings.Join(args, " "), err)
	}
	return string(output), nil
}

func quadletServiceDiagnostic(ctx context.Context, unit string) string {
	status, statusErr := quadletSystemctlCombined(ctx, "status", "--no-pager", "--full", unit)
	status = strings.TrimSpace(status)
	if status == "" && statusErr != nil {
		status = statusErr.Error()
	}

	journal, _ := quadletJournalctlCombined(ctx, "--user", "--unit", unit, "--no-pager", "--lines", "80", "--output", "cat")
	journal = strings.TrimSpace(journal)

	switch {
	case status != "" && journal != "":
		return status + "\nJournal:\n" + journal
	case status != "":
		return status
	default:
		return journal
	}
}

func quadletJournalctlCombined(ctx context.Context, args ...string) (string, error) {
	path, err := exec.LookPath("journalctl")
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = quadletUserRuntimeEnv()
	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("journalctl %s: %w", strings.Join(args, " "), err)
	}
	return string(output), nil
}

func quadletEnsureResourceUnits(ctx context.Context, project QuadletProject, units []string, kind, directive string) error {
	if len(units) == 0 {
		return nil
	}
	for _, unit := range units {
		file := quadletFileForUnit(project, unit, kind)
		if file == "" {
			return fmt.Errorf("Quadlet %s unit %s has no matching project file", kind, unit)
		}
		resource := quadletDirectiveValue(project.Files[file], directive)
		if resource == "" {
			return fmt.Errorf("Quadlet %s file %s has no %s directive", kind, file, directive)
		}
		exists, err := quadletRuntimeResourceExists(ctx, kind, resource)
		if err != nil {
			return err
		}
		if exists {
			if _, err := quadletSystemctlBlocking(ctx, nil, "start", unit); err != nil {
				return err
			}
			continue
		}
		_, _ = quadletSystemctl(ctx, nil, "reset-failed", unit)
		if _, err := quadletSystemctlBlocking(ctx, nil, "restart", unit); err != nil {
			return err
		}
		if kind == "network" {
			// A .network Quadlet unit is the authority for a rootless network.
			// The user-systemd generator may run with a storage/runtime context
			// that is not visible to a sibling podman CLI probe. A successful
			// blocking unit restart proves the network resource reconcile; the
			// dependent container unit will fail with the native Quadlet error if
			// that network is genuinely unavailable.
			continue
		}
		if err := quadletWaitRuntimeResource(ctx, kind, resource, 10*time.Second); err != nil {
			diagnostic := quadletServiceDiagnostic(ctx, unit)
			if strings.TrimSpace(diagnostic) != "" {
				return fmt.Errorf("Quadlet %s resource %s is missing after restarting %s: %w\n%s", kind, resource, unit, err, diagnostic)
			}
			return fmt.Errorf("Quadlet %s resource %s is missing after restarting %s: %w", kind, resource, unit, err)
		}
	}
	return nil
}

func quadletFileForUnit(project QuadletProject, unit, kind string) string {
	var suffix string
	switch kind {
	case "network":
		suffix = ".network"
	case "volume":
		suffix = ".volume"
	default:
		return ""
	}
	for name := range project.Files {
		if filepath.Ext(name) != suffix {
			continue
		}
		if quadletUnitForFile(name) == unit {
			return name
		}
	}
	return ""
}

func quadletRuntimeResourceExists(ctx context.Context, kind, name string) (bool, error) {
	path, err := exec.LookPath("podman")
	if err != nil {
		return false, err
	}
	cmd := exec.CommandContext(ctx, path, kind, "exists", name)
	cmd.Env = runtimeCommandEnv(path)
	if err := cmd.Run(); err == nil {
		return true, nil
	} else if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
		return false, nil
	} else {
		return false, fmt.Errorf("check Podman %s resource %s: %w", kind, name, err)
	}
}

func quadletProjectResourceUnits(project QuadletProject) (networks, volumes, builds []string) {
	for name := range project.Files {
		unit := quadletUnitForFile(name)
		if unit == "" {
			continue
		}
		switch filepath.Ext(name) {
		case ".network":
			networks = append(networks, unit)
		case ".volume":
			volumes = append(volumes, unit)
		case ".build":
			builds = append(builds, unit)
		}
	}
	sort.Strings(networks)
	sort.Strings(volumes)
	sort.Strings(builds)
	return networks, volumes, builds
}

func quadletStopProject(ctx context.Context, project QuadletProject, selected []string) error {
	units, err := quadletProjectServiceUnits(project, selected)
	if err != nil {
		return err
	}
	if len(units) == 0 {
		return nil
	}
	_, err = quadletSystemctl(ctx, nil, append([]string{"stop"}, units...)...)
	return err
}

func quadletRemoveProject(ctx context.Context, project QuadletProject, destroyVolumes bool) error {
	_ = quadletStopProject(ctx, project, nil)

	containerNames := make([]string, 0, len(project.Containers))
	for _, name := range project.Containers {
		if name = strings.TrimSpace(name); name != "" {
			containerNames = append(containerNames, name)
		}
	}
	if err := quadletRemoveRuntimeResources(ctx, "container", containerNames); err != nil {
		return err
	}

	dir, err := quadletUserUnitDir()
	if err != nil {
		return err
	}
	files, err := quadletInstalledProjectFiles(dir, project.Project)
	if err != nil {
		return err
	}
	if consolidatedProject(project.Project) {
		moduleFiles := make([]string, 0, len(project.Files))
		for _, name := range files {
			if _, owned := project.Files[name]; owned {
				moduleFiles = append(moduleFiles, name)
			}
		}
		files = moduleFiles
	}

	var networkUnits, volumeUnits []string
	var networkNames, volumeNames []string
	for _, name := range files {
		content := project.Files[name]
		switch filepath.Ext(name) {
		case ".network":
			if unit := quadletUnitForFile(name); unit != "" {
				networkUnits = append(networkUnits, unit)
			}
			if resource := quadletDirectiveValue(content, "NetworkName"); resource != "" {
				networkNames = append(networkNames, resource)
			}
		case ".volume":
			if destroyVolumes {
				if unit := quadletUnitForFile(name); unit != "" {
					volumeUnits = append(volumeUnits, unit)
				}
				if resource := quadletDirectiveValue(content, "VolumeName"); resource != "" {
					volumeNames = append(volumeNames, resource)
				}
			}
		}
	}
	if len(networkUnits) > 0 {
		_, _ = quadletSystemctl(ctx, nil, append([]string{"stop"}, networkUnits...)...)
	}
	if err := quadletRemoveRuntimeResources(ctx, "network", networkNames); err != nil {
		return err
	}
	if len(volumeUnits) > 0 {
		_, _ = quadletSystemctl(ctx, nil, append([]string{"stop"}, volumeUnits...)...)
	}
	if destroyVolumes {
		if err := quadletRemoveRuntimeResources(ctx, "volume", volumeNames); err != nil {
			return err
		}
	}

	for _, name := range files {
		if !destroyVolumes && strings.HasSuffix(name, ".volume") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err = quadletSystemctl(ctx, nil, "daemon-reload")
	return err
}

func quadletDirectiveValue(content, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func quadletResolveComposeFiles(workdir string, composeFiles []string) ([]string, error) {
	result := make([]string, 0, len(composeFiles))
	for _, file := range composeFiles {
		file = strings.TrimSpace(file)
		if file == "" {
			return nil, errors.New("Compose file path is empty")
		}
		if !filepath.IsAbs(file) && strings.TrimSpace(workdir) != "" {
			file = filepath.Join(workdir, file)
		}
		absolute, err := filepath.Abs(file)
		if err != nil {
			return nil, err
		}
		result = append(result, absolute)
	}
	return result, nil
}

// credentialBuildEnvironmentValuesFromEnvironment extracts workload-only credential
// values from the given environment map using the same credential vocabulary the
// Podman scrubber applies (card 0429-032, runtime secret isolation). It covers
// credential keys with no detectable marker (APP_KEY, JWT_KEY, SIGNING_KEY, DB_DSN)
// and named-instance connection URLs (DATABASE_<INSTANCE>_URL, REDIS_<INSTANCE>_URL,
// VALKEY_<INSTANCE>_URL). These values are passed to the build-error scrub as defense
// in depth, redacting any value echoed from a failed build. Scrubbing strictly the
// declared credential values avoids mangling benign values such as port numbers in
// failure text.
func credentialBuildEnvironmentValuesFromEnvironment(environment map[string]string) []string {
	values := make([]string, 0, len(environment))
	for key, value := range environment {
		if value == "" {
			continue
		}
		if credentialsReferenceValue(key) {
			values = append(values, value)
		}
	}
	return values
}
