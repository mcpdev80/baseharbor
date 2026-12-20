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
	"strings"

	"github.com/mcpdev80/baseharbor/internal/apierror"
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
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return "", err
	}
	full := append([]string{"--user"}, args...)
	if noBlock && len(args) > 0 && (args[0] == "start" || args[0] == "restart") {
		full = append([]string{"--user", "--no-block"}, args...)
	}
	cmd := exec.CommandContext(ctx, path, full...)
	cmd.Env = quadletUserRuntimeEnv()
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(scrubQuadletStderr(stderr.String(), credentialValues...))
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("systemctl --user %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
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

// quadletValidateProjectMode extends quadletValidateProject with additional
// credential values for defense-in-depth scrubbing of the generator's stderr.
// Passing the credential values ensures they are redacted from the error
// message, even though the primary control keeps them out of the build child
// environment.
func quadletValidateProjectMode(ctx context.Context, project QuadletProject, credentialValues []string) error {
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

// quadletInstallProjectMode extends quadletInstallProject with additional
// credential values for defense-in-depth scrubbing of the generator and
// daemon-reload error paths.
func quadletInstallProjectMode(ctx context.Context, project QuadletProject, credentialValues []string) error {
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

	if err := quadletValidateProjectMode(ctx, project, credentialValues); err != nil {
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
	dir, err := quadletUserUnitDir()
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
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
	}
	_, _ = quadletSystemctlScrubbed(ctx, nil, credentialValues, "daemon-reload")
}
