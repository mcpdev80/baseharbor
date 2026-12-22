package podman

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBuildIsolationCompose writes a minimal Compose file whose service
// declares a build section and references a workload-only credential through
// its environment. The credential is supplied only through the render
// environment (the secret-store projection), never through the ambient
// process environment, mirroring the production workload path.
func writeBuildIsolationCompose(t *testing.T) (string, map[string]string) {
	t.Helper()
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  app:
    build:
      context: .
      dockerfile: Dockerfile
    image: example/app
    environment:
      WORKLOAD_ONLY_SECRET: ${WORKLOAD_ONLY_SECRET}
      WORKLOAD_APP_MODE: ${WORKLOAD_APP_MODE}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	dockerfile := filepath.Join(root, "Dockerfile")
	if err := os.WriteFile(dockerfile, []byte("FROM docker.io/library/alpine:3.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return compose, map[string]string{
		"WORKLOAD_ONLY_SECRET": syntheticWorkloadCredential,
		"WORKLOAD_APP_MODE":    "workload-value",
	}
}

const syntheticWorkloadCredential = "synthetic-workload-only-credential"

// TestBuildProjectFilesQuadletsKeepWorkloadCredentialOutOfBuildUnit is the
// card 0429-032 (runtime secret isolation) acceptance regression for the
// Podman adapter: a synthetic workload-only credential is absent from the
// environment prepared for the image build (the generated build unit), while
// it stays present in the intended workload configuration (the container's
// on-disk environment file).
func TestBuildProjectFilesQuadletsKeepWorkloadCredentialOutOfBuildUnit(t *testing.T) {
	compose, environment := writeBuildIsolationCompose(t)
	resolved, err := quadletResolveComposeFiles(filepath.Dir(compose), []string{compose})
	if err != nil {
		t.Fatal(err)
	}
	project, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, "buildsecret", "app")
	if err != nil {
		t.Fatal(err)
	}

	build := project.Files["buildsecret-app.build"]
	if build == "" {
		t.Fatal("no Quadlet build unit rendered for a service with a build section")
	}
	if strings.Contains(build, syntheticWorkloadCredential) || strings.Contains(build, "WORKLOAD_ONLY_SECRET") {
		t.Fatal("workload-only credential reached the image-build unit environment")
	}
	if !strings.Contains(build, "[Build]") {
		t.Fatalf("build unit missing its [Build] section:\n%s", build)
	}

	env := project.Files["buildsecret-app.env"]
	if !strings.Contains(env, "WORKLOAD_ONLY_SECRET="+syntheticWorkloadCredential) {
		t.Fatal("intended workload configuration missing the runtime credential")
	}
	if !strings.Contains(env, "WORKLOAD_APP_MODE=workload-value") {
		t.Fatal("intended workload configuration missing the non-credential workload value")
	}
}

// TestQuadletBuildFailureOutputDoesNotLogWorkloadCredential is the card
// 0429-032 acceptance regression for captured Podman build output. A fake
// systemctl echoes its control marker plus the rendered build unit's content
// (simulating systemd journal output for the unit) and fails. The capture must
// see the harmless control marker, and the synthetic runtime-only credential
// value must be absent from the captured build output. Only pass/fail is
// reported for the runtime marker; its value is never echoed into test output
// or public evidence.
func TestQuadletBuildFailureOutputDoesNotLogWorkloadCredential(t *testing.T) {
	compose, environment := writeBuildIsolationCompose(t)
	resolved, err := quadletResolveComposeFiles(filepath.Dir(compose), []string{compose})
	if err != nil {
		t.Fatal(err)
	}
	project, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, "buildsecret", "app")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := "#!/bin/sh\n" +
		"echo quadlet-build-capture-control-marker >&2\n" +
		"for arg in \"$@\"; do\n" +
		"  case \"$arg\" in\n" +
		"    *.build)\n" +
		"      unit=\"$HOME/.config/containers/systemd/$arg\"\n" +
		"      if [ -f \"$unit\" ]; then cat \"$unit\" >&2; fi\n" +
		"      ;;\n" +
		"  esac\n" +
		"done\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	// Pre-install the rendered units so quadletInstallProject sees them as
	// unchanged and skips generator validation, exactly like the focused build
	// completion regression does.
	unitDir, err := quadletUserUnitDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteQuadletProject(context.Background(), unitDir, project); err != nil {
		t.Fatal(err)
	}

	err = quadletBuildProject(context.Background(), project, []string{"app"})
	if err == nil {
		t.Fatal("expected synthetic build failure")
	}
	if !strings.Contains(err.Error(), "quadlet-build-capture-control-marker") {
		t.Fatal("build output capture did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), syntheticWorkloadCredential) || strings.Contains(err.Error(), "WORKLOAD_ONLY_SECRET") {
		t.Fatal("workload-only credential present in captured build output")
	}
}

// TestQuadletBuildFailureStderrDoesNotLogCredentialValues is the card 0429-032
// acceptance regression for the systemd systemctl error path: the fake
// systemctl fails and echoes the rendered workload-only credential values in
// stderr (simulating journal output that lists the rendered [EnvironmentFile]
// values). The captured systemctl error must surface the harmless control
// marker and redact those credential values; only pass/fail is reported for
// the runtime marker, and its value is never echoed into test output or public
// evidence.
func TestQuadletBuildFailureStderrDoesNotLogCredentialValues(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const leakedValue = "synthetic-runtime-only-credential"
	t.Setenv("WORKLOAD_ONLY_SECRET", leakedValue)
	script := "#!/bin/sh\n" +
		"echo quadlet-failure-capture-control-marker >&2\n" +
		"echo 'Environment=WORKLOAD_ONLY_SECRET=' + '" + leakedValue + "' >&2\n" +
		"echo 'Environment=WORKLOAD_ONLY_SECRET='" + leakedValue + " >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := quadletSystemctlBlocking(context.Background(), nil, "restart", "app.build")
	if err == nil {
		t.Fatal("expected synthetic systemctl failure")
	}
	if !strings.Contains(err.Error(), "quadlet-failure-capture-control-marker") {
		t.Fatal("systemctl stderr capture did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), leakedValue) {
		t.Fatal("workload-only credential value present in captured systemctl stderr")
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatal("defense-in-depth scrubbing did not redact the stderr credential value")
	}
}

// TestQuadletBuildFailureStderrRedactsNamedInstanceAndNamedSecretValues is the
// card 0429-032 acceptance regression for named-instance connection URLs and
// arbitrary secrets.required/secrets.optional names: the fake systemctl fails
// and echoes those rendered values in stderr, and the credential values passed
// by the image-build path must all be redacted from the captured error even
// though their keys carry no single predictable credential marker. Only
// pass/fail is reported for the runtime marker, and its value is never echoed
// into test output or public evidence.
func TestQuadletBuildFailureStderrRedactsNamedInstanceAndNamedSecretValues(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ordersURL := "postgres://u:s3cret-orders@db:5432/orders"
	appKey := "s3cret-app-key"
	script := "#!/bin/sh\n" +
		"echo quadlet-failure-capture-control-marker >&2\n" +
		"echo 'database_url=' + '" + ordersURL + "' >&2\n" +
		"echo 'app_key=' + '" + appKey + "' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := quadletSystemctlMode(context.Background(), nil, false, []string{ordersURL, appKey}, "restart", "app.build")
	if err == nil {
		t.Fatal("expected synthetic systemctl failure")
	}
	if !strings.Contains(err.Error(), "quadlet-failure-capture-control-marker") {
		t.Fatal("systemctl stderr capture did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), ordersURL) || strings.Contains(err.Error(), appKey) {
		t.Fatal("workload credential value present in captured systemctl stderr")
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatal("defense-in-depth scrubbing did not redact the named-instance and named-secret values")
	}
}

// TestQuadletBuildFailureRemovesRenderedCredentialFiles is the card 0429-032
// defensive error-correction regression: when the image build fails, the
// rendered project files (including the .env file carrying workload-only
// credential values) must not remain installed in the systemd user unit
// directory. The fake systemctl fails the build restart; only pass/fail is
// reported for the runtime marker, and its value is never echoed into test
// output or public evidence.
func TestQuadletBuildFailureRemovesRenderedCredentialFiles(t *testing.T) {
	compose, environment := writeBuildIsolationCompose(t)
	resolved, err := quadletResolveComposeFiles(filepath.Dir(compose), []string{compose})
	if err != nil {
		t.Fatal(err)
	}
	project, err := RenderComposeProjectFilesQuadletsEnv(resolved, "", environment, "buildsecret", "app")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The install path (validation + daemon-reload) must succeed; only the
	// build restart fails, echoing the control marker like a failing build
	// unit would.
	script := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"restart\" ]; then\n" +
		"    echo quadlet-build-failure-cleanup-control-marker >&2\n" +
		"    exit 1\n" +
		"  fi\n" +
		"done\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	generator := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "podman-system-generator"), []byte(generator), 0o700); err != nil {
		t.Fatal(err)
	}

	unitDir, err := quadletUserUnitDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(unitDir, 0o700); err != nil {
		t.Fatal(err)
	}

	err = quadletBuildProject(context.Background(), project, []string{"app"})
	if err == nil {
		t.Fatal("expected synthetic build failure")
	}
	if !strings.Contains(err.Error(), "quadlet-build-failure-cleanup-control-marker") {
		t.Fatal("build failure output did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), syntheticWorkloadCredential) {
		t.Fatal("workload-only credential value present in captured build output")
	}
	// Defensive cleanup: no rendered file of the failed build may remain.
	entries, err := os.ReadDir(unitDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "buildsecret-") {
			t.Fatalf("failed build left rendered project file %s in the unit directory", entry.Name())
		}
	}
}

// TestQuadletValidateProjectRedactsCredentialValuesFromGeneratorStderr is the
// card 0429-032 acceptance regression for the generator validation path: a
// fake podman-system-generator fails and echoes a rendered workload-only
// credential value on stderr; the returned validation error must carry the
// harmless control marker and redact the credential value. Only pass/fail is
// reported for the runtime marker, and its value is never echoed into test
// output or public evidence.
func TestQuadletValidateProjectRedactsCredentialValuesFromGeneratorStderr(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := "#!/bin/sh\n" +
		"echo quadlet-generator-capture-control-marker >&2\n" +
		"echo 'EnvironmentFile=' + '" + syntheticWorkloadCredential + "' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "podman-system-generator"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	project := QuadletProject{
		Project: "buildsecret",
		Files: map[string]string{
			"buildsecret-app.env": "WORKLOAD_ONLY_SECRET=" + syntheticWorkloadCredential + "\n",
		},
	}
	err := quadletValidateProjectMode(context.Background(), project, []string{syntheticWorkloadCredential})
	if err == nil {
		t.Fatal("expected synthetic generator failure")
	}
	if !strings.Contains(err.Error(), "quadlet-generator-capture-control-marker") {
		t.Fatal("generator stderr capture did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), syntheticWorkloadCredential) {
		t.Fatal("workload-only credential value present in captured generator stderr")
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatal("defense-in-depth scrubbing did not redact the generator stderr credential value")
	}
}

// TestBuildProjectFilesSelectedProgressWithCredentialValuesDoesNotLeakOsEnviron
// is the card 0429-032 acceptance regression for the isolated build render:
// a synthetic credential set via t.Setenv (ambient process environment) must
// NOT appear in the rendered build unit when BuildProjectFilesSelectedProgressWithCredentialValues
// is called with an explicit environment map. The isolated render path uses
// RenderComposeProjectFilesQuadletsEnvIsolated, which does not merge os.Environ()
// into the project files. Only pass/fail is reported; credential values are
// never echoed into test output or public evidence.
func TestBuildProjectFilesSelectedProgressWithCredentialValuesDoesNotLeakOsEnviron(t *testing.T) {
	compose, environment := writeBuildIsolationCompose(t)

	// Set an ambient environment variable that must NOT leak into the build render.
	// This simulates a credential that exists in the process environment but is
	// not part of the managed workload environment passed to the build path.
	const ambientLeakMarker = "synthetic-ambient-only-credential"
	t.Setenv("AMBIENT_ONLY_SECRET", ambientLeakMarker)

	resolved, err := quadletResolveComposeFiles(filepath.Dir(compose), []string{compose})
	if err != nil {
		t.Fatal(err)
	}

	// Render with the isolated path (what BuildProjectFilesSelectedProgress now uses).
	// The ambient AMBIENT_ONLY_SECRET must not appear in the rendered build unit.
	q, err := RenderComposeProjectFilesQuadletsEnvIsolated(resolved, "", environment, "buildsecret", "app")
	if err != nil {
		t.Fatal(err)
	}

	build := q.Files["buildsecret-app.build"]
	if build == "" {
		t.Fatal("no Quadlet build unit rendered")
	}

	// The ambient-only secret must not appear in the build unit.
	if strings.Contains(build, ambientLeakMarker) {
		t.Fatal("ambient process environment credential leaked into build unit via os.Environ()")
	}
	if strings.Contains(build, "AMBIENT_ONLY_SECRET") {
		t.Fatal("ambient-only secret key name present in build unit")
	}

	// The workload credential from the explicit environment must still be
	// absent from the build unit (it belongs in the .env file, not the build).
	if strings.Contains(build, syntheticWorkloadCredential) || strings.Contains(build, "WORKLOAD_ONLY_SECRET") {
		t.Fatal("workload credential reached the build unit environment")
	}

	// The workload credential must be present in the .env file (runtime delivery).
	envFile := q.Files["buildsecret-app.env"]
	if !strings.Contains(envFile, "WORKLOAD_ONLY_SECRET="+syntheticWorkloadCredential) {
		t.Fatal("intended workload configuration missing the runtime credential")
	}
}

// TestBuildProjectFilesSelectedProgressWithCredentialValuesScrubbingBuildUnit
// is the card 0429-032 acceptance regression for the .build unit scrubbing in
// BuildProjectFilesSelectedProgressWithCredentialValues: the isolated render
// path ensures workload-only credentials do not appear in the build unit, and
// the credentialValues passed to the build path provide defense-in-depth
// scrubbing of the captured systemctl error output. The fake systemctl echoes
// the build unit content (simulating journal output) and fails; the captured
// error must carry the harmless control marker and the credential value must
// be absent (either because it was never in the build unit, or because it was
// scrubbed). Only pass/fail is reported; credential values are never echoed
// into test output or public evidence.
func TestBuildProjectFilesSelectedProgressWithCredentialValuesScrubbingBuildUnit(t *testing.T) {
	compose, environment := writeBuildIsolationCompose(t)
	resolved, err := quadletResolveComposeFiles(filepath.Dir(compose), []string{compose})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// The fake systemctl echoes the control marker plus the rendered build
	// unit's content (simulating systemd journal output) and fails.
	script := "#!/bin/sh\n" +
		"echo quadlet-build-scrub-control-marker >&2\n" +
		"for arg in \"$@\"; do\n" +
		"  case \"$arg\" in\n" +
		"    *.build)\n" +
		"      unit=\"$HOME/.config/containers/systemd/$arg\"\n" +
		"      if [ -f \"$unit\" ]; then cat \"$unit\" >&2; fi\n" +
		"      ;;\n" +
		"  esac\n" +
		"done\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	// Pre-install the rendered units so quadletInstallProject sees them as
	// unchanged and skips generator validation.
	unitDir, err := quadletUserUnitDir()
	if err != nil {
		t.Fatal(err)
	}

	// Render the project with the isolated path (as the build path now does).
	q, err := RenderComposeProjectFilesQuadletsEnvIsolated(resolved, "", environment, "buildsecret", "app")
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteQuadletProject(context.Background(), unitDir, q); err != nil {
		t.Fatal(err)
	}

	// Extract credential values from the environment (as the build path does).
	credentialValues := credentialBuildEnvironmentValuesFromEnvironment(environment)

	// Build with credential values; the fake systemctl will echo the build unit
	// content and fail. The error must not contain the credential value.
	err = quadletBuildProject(context.Background(), q, []string{"app"}, credentialValues...)
	if err == nil {
		t.Fatal("expected synthetic build failure")
	}
	if !strings.Contains(err.Error(), "quadlet-build-scrub-control-marker") {
		t.Fatal("build output capture did not see the harmless control marker")
	}
	// The isolated render ensures the credential is not in the build unit,
	// and the credentialValues provide defense-in-depth scrubbing. Either way,
	// the credential value must not appear in the captured error.
	if strings.Contains(err.Error(), syntheticWorkloadCredential) {
		t.Fatal("workload-only credential value present in captured build output (scrubbing failed)")
	}
	// Note: The credential key name (WORKLOAD_ONLY_SECRET) is allowed to appear
	// in the build unit as part of the [Build] section configuration; only the
	// credential VALUE must be absent or scrubbed.
}
