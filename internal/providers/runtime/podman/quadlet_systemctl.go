package podman

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/apierror"
	"go.yaml.in/yaml/v3"
)

// Build-isolation error paths (card 0429-032, runtime secret isolation).
//
// The primary control keeps workload-only credentials out of the image-build
// child environment; these helpers are the defense-in-depth layer for the
// error paths around the Quadlet install and build: the podman system
// generator and systemd may echo rendered unit content — including rendered
// credential values from [EnvironmentFile] or [Environment] entries — back on
// stderr, and a failed build must not leave rendered credential files behind
// in the systemd user unit directory. The intended runtime delivery is
// unchanged: control paths that do not run a build pass no credential values
// and behave exactly as before.

func quadletSystemctl(ctx context.Context, input []byte, args ...string) (string, error) {
	return quadletSystemctlMode(ctx, input, true, nil, args...)
}

func quadletSystemctlBlocking(ctx context.Context, input []byte, args ...string) (string, error) {
	return quadletSystemctlMode(ctx, input, false, nil, args...)
}

func quadletSystemctlMode(ctx context.Context, input []byte, noBlock bool, credentialValues []string, args ...string) (string, error) {
	full := append([]string{"--user"}, args...)
	if noBlock && len(args) > 0 && (args[0] == "start" || args[0] == "restart") {
		full = append([]string{"--user", "--no-block"}, args...)
	}
	env, err := quadletExecutor(ctx).RuntimeEnv()
	if err != nil {
		return "", err
	}
	output, err := quadletExecutor(ctx).RunCommand(ctx, "systemctl", full, env, input)
	if err != nil {
		message := strings.TrimSpace(scrubQuadletStderr(err.Error(), credentialValues...))
		if message == "" {
			message = err.Error()
		}
		return output, fmt.Errorf("systemctl --user %s: %s", strings.Join(args, " "), message)
	}
	return output, nil
}

// scrubQuadletStderr redacts rendered workload-only credential values that a
// systemd journal or unit diagnostic may echo back verbatim in stderr (for
// example the [Environment] or [EnvironmentFile] of a leaked build unit). The
// build unit itself never receives the workload-only credentials (card
// 0429-032), so this only guards the error path against defense-in-depth
// leakage; it does not change the intended runtime delivery. The ambient user
// runtime environment is always scrubbed, and callers may pass additional
// workload-only credential values (for example the image-build environment)
// so the redaction covers named-instance connection URLs and arbitrary
// secrets.required/secrets.optional names whose keys carry no detectable
// credential marker.
func scrubQuadletStderr(message string, credentialValues ...string) string {
	secrets := make([]string, 0)
	for _, entry := range quadletUserRuntimeEnv() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && value != "" && credentialsReferenceValue(key) {
			secrets = append(secrets, value)
		}
	}
	secrets = append(secrets, credentialValues...)
	return apierror.ScrubSecrets(message, secrets...)
}

// credentialsReferenceValue reports whether a runtime environment key names a
// workload-only credential whose rendered value must not appear in captured
// systemd output. It matches the same vocabulary the build scrubber applies so
// the primary control and the defense-in-depth scrub stay in step (card
// 0429-032).
func credentialsReferenceValue(key string) bool {
	upper := strings.ToUpper(key)
	for _, marker := range []string{
		"PASSWORD", "PASSWD", "SECRET", "SECRET_KEY", "TOKEN", "CREDENTIAL",
		"AUTHORIZATION", "API_KEY", "ACCESS_KEY", "PRIVATE_KEY",
		"DATABASE_URL", "REDIS_URL", "VALKEY_URL",
		"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_AUTH_HEADERS",
	} {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	// Named-instance connection URLs project the same workload credential as the
	// bare DATABASE_URL/REDIS_URL/VALKEY_URL keys, for example
	// DATABASE_ORDERS_URL or VALKEY_HISTORY_URL.
	for _, prefix := range []string{"DATABASE_", "REDIS_", "VALKEY_"} {
		if !strings.HasPrefix(upper, prefix) {
			continue
		}
		rest := strings.TrimPrefix(upper, prefix)
		if strings.HasSuffix(rest, "_URL") {
			return true
		}
	}
	return false
}

// WriteQuadletProject writes the rendered project files through the Executor
// seam, in sorted file order: the local executor realizes them on the host,
// the machine executor inside the verified machine VM. No direct
// os.WriteFile/os.MkdirAll path remains between the install and validate
// paths and their unit directory.
func WriteQuadletProject(ctx context.Context, dir string, project QuadletProject) error {
	if err := quadletExecutor(ctx).EnsureUnitDir(ctx, dir, 0o700); err != nil {
		return err
	}
	names := make([]string, 0, len(project.Files))
	for name := range project.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		mode := os.FileMode(0o600)
		if strings.HasSuffix(name, ".network") || strings.HasSuffix(name, ".volume") || strings.HasSuffix(name, ".container") || strings.HasSuffix(name, ".build") {
			mode = 0o644
		}
		if err := quadletExecutor(ctx).WriteUnitFile(ctx, dir, name, []byte(project.Files[name]), mode); err != nil {
			return err
		}
	}
	return nil
}

// quadletValidateProjectMode extends quadletValidateProject with additional
// credential values for defense-in-depth scrubbing of the generator's stderr.
// Passing the credential values ensures they are redacted from the error
// message, even though the primary control keeps them out of the build child
// environment.
func quadletValidateProjectMode(ctx context.Context, project QuadletProject, credentialValues []string) error {
	// The generator validation staging directory is created and removed
	// through the Executor seam: the local executor stages it on the host,
	// the machine executor inside the verified machine VM. No host temporary
	// directory is created and no VM staging directory is left behind.
	dir, err := quadletExecutor(ctx).MakeTempUnitDir(ctx)
	if err != nil {
		return err
	}
	defer quadletExecutor(ctx).RemoveUnitDir(context.WithoutCancel(ctx), dir)
	if err := WriteQuadletProject(ctx, dir, project); err != nil {
		return err
	}
	generator, err := quadletExecutor(ctx).QuadletGeneratorPath(ctx)
	if err != nil {
		return err
	}
	// Only the executor's runtime environment plus the staging directory
	// reaches the generator: the host ambient environment must not leak into
	// a machine VM session (machineExecutor.RuntimeEnv reports none).
	env, err := quadletExecutor(ctx).RuntimeEnv()
	if err != nil {
		return err
	}
	env = append(env, "QUADLET_UNIT_DIRS="+dir)
	_, err = quadletExecutor(ctx).RunCommand(ctx, generator, []string{"--user", "--dryrun"}, env, nil)
	if err != nil {
		return fmt.Errorf("validate Quadlet project %s: %s", project.Project, scrubQuadletStderr(strings.TrimSpace(err.Error()), credentialValues...))
	}
	return nil
}

// quadletInstallProjectMode extends quadletInstallProject with additional
// credential values for defense-in-depth scrubbing of the generator and
// daemon-reload error paths.
func quadletInstallProjectMode(ctx context.Context, project QuadletProject, credentialValues []string) error {
	dir, err := quadletExecutor(ctx).UnitDir()
	if err != nil {
		return err
	}
	if err := quadletExecutor(ctx).EnsureUnitDir(ctx, dir, 0o700); err != nil {
		return err
	}

	unchanged, err := quadletProjectInstalledUnchanged(ctx, dir, project)
	if err != nil {
		return err
	}
	if unchanged {
		return nil
	}

	if err := quadletValidateProjectMode(ctx, project, credentialValues); err != nil {
		return err
	}

	existing, err := quadletInstalledProjectFiles(ctx, dir, project.Project)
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
			if err := quadletExecutor(ctx).RemoveUnitFile(ctx, dir, name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if err := WriteQuadletProject(ctx, dir, project); err != nil {
		return err
	}
	_, err = quadletSystemctlScrubbed(ctx, nil, credentialValues, "daemon-reload")
	return err
}

// quadletSystemctlScrubbed runs systemctl with the given credential values
// scrubbed from any captured stderr. Control paths that do not run a build
// pass no credential values and behave exactly like quadletSystemctl.
func quadletSystemctlScrubbed(ctx context.Context, input []byte, credentialValues []string, args ...string) (string, error) {
	if len(credentialValues) == 0 {
		return quadletSystemctl(ctx, input, args...)
	}
	return quadletSystemctlMode(ctx, input, true, credentialValues, args...)
}

// quadletRemoveInstalledProjectFiles removes the rendered project files from
// the systemd user unit directory and reloads systemd so a failed build leaves
// no stale unit definitions behind. It is best-effort and returns no error:
// callers keep their original outcome.
func quadletRemoveInstalledProjectFiles(ctx context.Context, project QuadletProject, credentialValues []string) {
	dir, err := quadletExecutor(ctx).UnitDir()
	if err != nil {
		return
	}
	units := make([]string, 0, len(project.Files))
	for name := range project.Files {
		if unit := quadletUnitForFile(name); unit != "" {
			units = append(units, unit)
		}
	}
	if len(units) > 0 {
		stop := append([]string{"stop"}, units...)
		_, _ = quadletSystemctlScrubbed(ctx, nil, credentialValues, stop...)
	}
	for name := range project.Files {
		if err := quadletExecutor(ctx).RemoveUnitFile(ctx, dir, name); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
	}
	_, _ = quadletSystemctlScrubbed(ctx, nil, credentialValues, "daemon-reload")
}

// RenderComposeProjectFilesQuadletsEnvIsolated renders a Quadlet project
// without loading the ambient process environment (os.Environ()).
// This is the isolated build path for card 0429-032: workload-only credentials
// that were removed from the build environment must not leak back in through
// os.Environ(). The caller supplies the complete managed environment; ambient
// keys are not merged.
func RenderComposeProjectFilesQuadletsEnvIsolated(composePaths []string, envFile string, environment map[string]string, project string, selectedServices ...string) (QuadletProject, error) {
	project = sanitizeQuadletName(project)
	if project == "" {
		return QuadletProject{}, errors.New("Quadlet project name is empty")
	}
	if len(composePaths) == 0 {
		return QuadletProject{}, errors.New("at least one Compose file is required")
	}

	model, composePath, err := quadletLoadComposeModelIsolated(composePaths, envFile, environment)
	if err != nil {
		return QuadletProject{}, err
	}
	if len(model.Services) == 0 {
		return emptyQuadletProject(project), nil
	}

	selected, err := quadletSelectComposeServices(model, selectedServices)
	if err != nil {
		return QuadletProject{}, err
	}
	quadletEnsureDefaultNetwork(&model, selected)

	result := emptyQuadletProject(project)
	quadletRenderProjectResources(&result, model, project)

	for _, serviceName := range quadletEnabledServiceNames(model, selected) {
		if err := quadletRenderProjectService(&result, composePath, project, model, serviceName, selected); err != nil {
			return QuadletProject{}, err
		}
	}
	for service := range result.CompletedServices {
		file := strings.TrimSuffix(result.ServiceUnits[service], ".service") + ".container"
		if content, ok := result.Files[file]; ok {
			result.Files[file] = content + "\n[Service]\nRemainAfterExit=yes\n"
		}
	}

	return result, nil
}

// quadletLoadComposeModelIsolated loads a Compose model WITHOUT merging os.Environ().
// This is the isolated build path for card 0429-032: removed workload-only credentials
// must not leak back in. Only envFile and the provided environment are used.
func quadletLoadComposeModelIsolated(composePaths []string, envFile string, environment map[string]string) (quadletComposeProject, string, error) {
	env := make(map[string]string)
	ambientKeys := make(map[string]struct{})
	if strings.TrimSpace(envFile) != "" {
		data, err := os.ReadFile(envFile)
		if err != nil {
			return quadletComposeProject{}, "", err
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(key) == "" {
				return quadletComposeProject{}, "", fmt.Errorf("invalid environment line in %s", envFile)
			}
			env[strings.TrimSpace(key)] = value
		}
	}
	for key, value := range environment {
		if strings.TrimSpace(key) == "" || strings.ContainsRune(key, '=') || strings.ContainsRune(value, 0) {
			return quadletComposeProject{}, "", errors.New("invalid Compose process environment")
		}
		env[key] = value
		delete(ambientKeys, key)
	}
	return quadletLoadComposeModelWithEnv(composePaths, env, ambientKeys)
}

// quadletLoadComposeModelWithEnv loads a Compose model with the given environment maps.
// This is the shared core for both the standard and isolated load paths.
func quadletLoadComposeModelWithEnv(composePaths []string, env map[string]string, ambientKeys map[string]struct{}) (quadletComposeProject, string, error) {
	var document yaml.Node
	var provenance map[string]map[string]quadletEnvProvenance
	for index, composePath := range composePaths {
		data, err := os.ReadFile(composePath)
		if err != nil {
			return quadletComposeProject{}, "", err
		}
		var current yaml.Node
		if err := yaml.Unmarshal(data, &current); err != nil {
			return quadletComposeProject{}, "", fmt.Errorf("decode Compose YAML %s: %w", composePath, err)
		}
		provenance = quadletCaptureEnvironmentProvenance(&current, ambientKeys, provenance)
		expandQuadletComposeNode(&current, env)
		if index == 0 {
			document = current
			continue
		}
		if err := mergeQuadletComposeDocuments(&document, &current); err != nil {
			return quadletComposeProject{}, "", fmt.Errorf("merge Compose YAML %s: %w", composePath, err)
		}
	}

	var model quadletComposeProject
	if err := document.Decode(&model); err != nil {
		return quadletComposeProject{}, "", fmt.Errorf("decode rendered Compose model: %w", err)
	}
	model.EnvironmentProvenance = provenance
	return model, composePaths[0], nil
}
