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
	if err := WriteQuadletProject(unitDir, project); err != nil {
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
// arbitrary secrets.required/secrets.optional names: the image-build path
// passes those declared credential values — whose keys carry no single
// predictable credential marker and are absent from the stripped render
// environment — to PodmanProvider.BuildProjectFilesSelectedProgress. The fake
// systemctl fails and echoes the rendered values in stderr; the captured error
// must redact every passed credential value while surfacing the harmless
// control marker. Only pass/fail is reported for the runtime marker, and its
// value is never echoed into test output or public evidence.
func TestQuadletBuildFailureStderrRedactsNamedInstanceAndNamedSecretValues(t *testing.T) {
	compose, environment := writeBuildIsolationCompose(t)
	ordersURL := "postgres://u:s3cret-orders@db:5432/orders"
	appKey := "s3cret-app-key"
	credentialValues := []string{ordersURL, appKey}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := "#!/bin/sh\n" +
		"case \"${2-}\" in\n" +
		"  daemon-reload) exit 0 ;;\n" +
		"esac\n" +
		"echo quadlet-failure-capture-control-marker >&2\n" +
		"echo 'database_url=" + ordersURL + "' >&2\n" +
		"echo 'app_key=" + appKey + "' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// A passing generator keeps quadletInstallProject on the install path; the
	// synthetic failure surfaces from the build restart below.
	generator := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "podman-system-generator"), []byte(generator), 0o700); err != nil {
		t.Fatal(err)
	}

	provider := PodmanProvider{}
	err := provider.BuildProjectFilesSelectedProgress(context.Background(), "buildsecret", filepath.Dir(compose), environment, credentialValues, []string{"app"}, nil, compose)
	if err == nil {
		t.Fatal("expected synthetic build failure")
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
