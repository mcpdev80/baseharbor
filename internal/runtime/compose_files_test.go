package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeProcessEnvironmentOverridesInheritedValue(t *testing.T) {
	t.Setenv("SECRET_KEY", "shell-value")
	env, err := mergeProcessEnvironment(map[string]string{"SECRET_KEY": "openbao-value"}, true)
	if err != nil {
		t.Fatal(err)
	}
	matches := 0
	for _, entry := range env {
		if strings.HasPrefix(entry, "SECRET_KEY=") {
			matches++
			if entry != "SECRET_KEY=openbao-value" {
				t.Fatalf("unexpected SECRET_KEY entry %q", entry)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("SECRET_KEY entries=%d want 1", matches)
	}
	if got := os.Getenv("SECRET_KEY"); got != "shell-value" {
		t.Fatalf("merge mutated process environment: %q", got)
	}
}

func TestMergeProcessEnvironmentRejectsNUL(t *testing.T) {
	if _, err := mergeProcessEnvironment(map[string]string{"SECRET_KEY": "bad\x00value"}, true); err == nil {
		t.Fatal("expected NUL-containing environment value to be rejected")
	}
}

func TestComposeUpArgsNeverRebuildForRuntimeDelivery(t *testing.T) {
	got := strings.Join(composeUpArgs(nil), " ")
	if got != "up -d" {
		t.Fatalf("compose up args=%q want %q", got, "up -d")
	}

	got = strings.Join(composeUpArgs([]string{"api", "worker"}), " ")
	if got != "up -d --no-deps api worker" {
		t.Fatalf("selected compose up args=%q want %q", got, "up -d --no-deps api worker")
	}
}

func TestComposeBuildArgsForcePlainProgress(t *testing.T) {
	got := strings.Join(composeBuildArgs([]string{"api"}), " ")
	if got != "build --progress plain api" {
		t.Fatalf("compose build args=%q want %q", got, "build --progress plain api")
	}
}

func TestComposeUpProjectFilesUsesResolvedWorkloadPortEnvironment(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n    ports:\n      - \"${HTTP_PORT:-8080}:8080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\nif [ \"$HTTP_PORT\" != \"8082\" ]; then echo \"HTTP_PORT=$HTTP_PORT\" >&2; exit 42; fi\nexit 0\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := NewCLIBackend(command, "compose")
	if err := backend.UpProjectFilesSelected(context.Background(), "demo", root, map[string]string{"HTTP_PORT": "8082"}, nil, compose); err != nil {
		t.Fatal(err)
	}
}

func TestComposeBuildFailureRetainsConcreteStdoutDiagnostic(t *testing.T) {
	root := t.TempDir()
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\necho 'go: example.org/module: proxy lookup failed'\necho 'Dockerfile:4: go mod download failed' >&2\nexit 1\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := NewCLIBackend(command, "compose")
	err := backend.BuildProjectFilesSelectedProgress(context.Background(), "demo", root, nil, []string{"demo-app"}, nil, filepath.Join(root, "compose.yaml"))
	if err == nil || !strings.Contains(err.Error(), "proxy lookup failed") || !strings.Contains(err.Error(), "Dockerfile:4") {
		t.Fatalf("lost concrete build failure: %v", err)
	}
}

// TestComposeFilesEnvChildDropsUnapprovedAmbientSecret is the card 0428-316
// (hunt H-V43 FUND-B) Docker regression guard through the actual compose
// expansion sink (outputProjectFilesEnv): a mock compose child must not inherit
// an unapproved ambient secret, while a documented BASEHARBOR_RUNTIME_IMAGE
// override keeps its value. The child reports the keys it received.
func TestComposeFilesEnvChildDropsUnapprovedAmbientSecret(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(root, "env-report")
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\n" +
		"if [ -n \"${UNRELATED_AMBIENT_SECRET-}\" ]; then echo \"leak:UNRELATED_AMBIENT_SECRET\" >> \"" + report + "\"; fi\n" +
		"if [ -n \"${BASEHARBOR_RUNTIME_IMAGE-}\" ]; then echo \"keep:BASEHARBOR_RUNTIME_IMAGE=$BASEHARBOR_RUNTIME_IMAGE\" >> \"" + report + "\"; fi\n" +
		"echo config-ok\nexit 0\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UNRELATED_AMBIENT_SECRET", "shh-should-not-escape")
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "docker.io/library/nginx:1.27")
	backend := NewCLIBackend(command)
	if _, err := backend.outputProjectFilesEnv(context.Background(), "demo", root, nil, []string{compose}, "config"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "leak:") {
		t.Fatalf("unapproved ambient secret reached the compose child:\n%s", data)
	}
	if !strings.Contains(string(data), "keep:BASEHARBOR_RUNTIME_IMAGE=docker.io/library/nginx:1.27") {
		t.Fatalf("documented runtime input missing from compose child:\n%s", data)
	}
}

// TestBuildProjectFilesSelectedProgressKeepsWorkloadCredentialOutOfBuildChild
// is the card 0429-032 (runtime secret isolation) acceptance regression for
// the Docker adapter: a synthetic workload-only credential is absent from the
// environment prepared for the image build, while the non-credential workload
// configuration still reaches the build child. The fake compose child reports
// what its own process environment contains; its "ran" line proves the report
// is genuine.
func TestBuildProjectFilesSelectedProgressKeepsWorkloadCredentialOutOfBuildChild(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(root, "build-env-report")
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\n" +
		"echo ran >> \"" + report + "\"\n" +
		"if [ -n \"${WORKLOAD_ONLY_SECRET-}\" ]; then echo \"leak:WORKLOAD_ONLY_SECRET\" >> \"" + report + "\"; fi\n" +
		"if [ -n \"${WORKLOAD_APP_MODE-}\" ]; then echo \"keep:WORKLOAD_APP_MODE=$WORKLOAD_APP_MODE\" >> \"" + report + "\"; fi\n" +
		"if [ -n \"${UNRELATED_AMBIENT_SECRET-}\" ]; then echo \"leak:UNRELATED_AMBIENT_SECRET\" >> \"" + report + "\"; fi\n" +
		"echo build-ok\nexit 0\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UNRELATED_AMBIENT_SECRET", "shh-should-not-escape")
	backend := NewCLIBackend(command)
	err := backend.BuildProjectFilesSelectedProgress(context.Background(), "demo", root, map[string]string{
		"WORKLOAD_ONLY_SECRET": "synthetic-workload-only-credential",
		"WORKLOAD_APP_MODE":    "workload-value",
	}, []string{"app"}, nil, compose)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal("build child did not run; environment report missing")
	}
	if strings.Contains(string(data), "leak:") {
		t.Fatal("workload-only credential or unapproved ambient secret reached the image-build child environment")
	}
	if !strings.Contains(string(data), "keep:WORKLOAD_APP_MODE=workload-value") {
		t.Fatal("non-credential workload configuration missing from the image-build child environment")
	}
}

// TestBuildProjectFilesSelectedProgressScrubsRuntimeOnlyMarkerEcho is the
// card 0429-032 acceptance regression for captured build output: the capture
// must see a harmless control marker, while the synthetic runtime-only
// credential value is absent from the captured build output. The failing
// child both echoes the literal value (a credential reaching output from
// another source, e.g. a build argument the Dockerfile prints) and attempts
// to expand the credential from its environment (the primary control keeps it
// out). Only pass/fail is reported for the runtime marker; its value is never
// echoed into test output or public evidence.
func TestBuildProjectFilesSelectedProgressScrubsRuntimeOnlyMarkerEcho(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const runtimeOnlyMarker = "synthetic-runtime-only-marker-not-a-real-credential"
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\n" +
		"echo build-capture-control-marker >&2\n" +
		"printf 'echoed %s\\n' \"" + runtimeOnlyMarker + "\" >&2\n" +
		"printf 'expanded <%s>\\n' \"${WORKLOAD_ONLY_SECRET-" + runtimeOnlyMarker + "}\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := NewCLIBackend(command)
	err := backend.BuildProjectFilesSelectedProgress(context.Background(), "demo", root, map[string]string{
		"WORKLOAD_ONLY_SECRET": runtimeOnlyMarker,
	}, []string{"app"}, nil, compose)
	if err == nil {
		t.Fatal("expected synthetic build failure")
	}
	if !strings.Contains(err.Error(), "build-capture-control-marker") {
		t.Fatal("build output capture did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), runtimeOnlyMarker) {
		t.Fatal("runtime-only credential value present in captured build output")
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatal("defense-in-depth scrubbing did not redact the echoed credential value")
	}
}

// TestBuildProjectFilesSelectedProgressScubsConcreteStdout is the card 0429-032
// acceptance regression for captured build stdout: Compose may write BuildKit's
// concrete step failure to stdout while stderr holds only the Dockerfile
// location. The stdout is scrubbed against the intended workload credential
// values so any echoed value is redacted as defense in depth, while a harmless
// control marker is still surfaced.
func TestBuildProjectFilesSelectedProgressScubsConcreteStdout(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const runtimeCredential = "synthetic-runtime-only-credential"
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\n" +
		"echo build-capture-control-marker\n" +
		"printf 'leaked %s\\n' \"" + runtimeCredential + "\"\n" +
		"exit 1\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := NewCLIBackend(command)
	err := backend.BuildProjectFilesSelectedProgress(context.Background(), "demo", root, map[string]string{
		"WORKLOAD_ONLY_SECRET": runtimeCredential,
	}, []string{"app"}, nil, compose)
	if err == nil {
		t.Fatal("expected synthetic build failure")
	}
	if !strings.Contains(err.Error(), "build-capture-control-marker") {
		t.Fatal("build stdout capture did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), runtimeCredential) {
		t.Fatal("workload-only credential value present in captured build stdout")
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatal("defense-in-depth scrubbing did not redact the stdout credential value")
	}
}

// TestUpProjectFilesSelectedProgressNeverRebuilds pins that the runtime
// up/start progress path uses no-build args so it cannot rebuild images and
// re-inject the full workload credential environment into a build child
// (card 0429-032). The intended runtime delivery keeps the full workload
// environment for the running container; only the build child is excluded.
func TestUpProjectFilesSelectedProgressNeverRebuilds(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(root, "up-args-report")
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> \"" + report + "\"\n" +
		"echo up-ok\nexit 0\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := NewCLIBackend(command)
	err := backend.UpProjectFilesSelectedProgress(context.Background(), "demo", root, map[string]string{
		"WORKLOAD_ONLY_SECRET": "synthetic-runtime-only-credential",
	}, []string{"app"}, nil, compose)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal("runtime child did not run; args report missing")
	}
	if strings.Contains(string(data), "--build") {
		t.Fatalf("runtime up path triggered a rebuild, which would inherit the workload credential environment: %s", data)
	}
}

// TestBuildProjectFilesSelectedProgressWithCredentialValuesScubsUnmarkedEcho is
// the card 0429-032 acceptance regression for the extended credential-value
// path: a synthetic workload-only credential whose key carries no detectable
// credential marker is kept out of the build child environment, and its value
// is redacted from the captured failure output as defense in depth. The
// extended scrub covers values the ambient and workload credential vocabularies
// cannot see on their own.
func TestBuildProjectFilesSelectedProgressWithCredentialValuesScubsUnmarkedEcho(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(root, "build-env-report")
	const unmarkedCredential = "synthetic-unmarked-credential-value"
	command := filepath.Join(root, "docker")
	script := "#!/bin/sh\n" +
		"echo ran >> \"" + report + "\"\n" +
		"if [ -n \"${WORKLOAD_ONLY_SECRET-}\" ]; then echo \"leak:WORKLOAD_ONLY_SECRET\" >> \"" + report + "\"; fi\n" +
		"if [ -n \"${WORKLOAD_APP_MODE-}\" ]; then echo \"keep:WORKLOAD_APP_MODE=$WORKLOAD_APP_MODE\" >> \"" + report + "\"; fi\n" +
		"echo build-capture-control-marker >&2\n" +
		"printf 'leaked %s\n' \"" + unmarkedCredential + "\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := NewCLIBackend(command)
	err := backend.BuildProjectFilesSelectedProgressWithCredentialValues(context.Background(), "demo", root, map[string]string{
		"WORKLOAD_ONLY_SECRET": unmarkedCredential,
		"WORKLOAD_APP_MODE":    "workload-value",
	}, []string{"app"}, nil, []string{unmarkedCredential}, compose)
	if err == nil {
		t.Fatal("expected synthetic build failure")
	}
	data, readErr := os.ReadFile(report)
	if readErr != nil {
		t.Fatal("build child did not run; environment report missing")
	}
	if strings.Contains(string(data), "leak:") {
		t.Fatal("workload-only credential reached the image-build child environment")
	}
	if !strings.Contains(string(data), "keep:WORKLOAD_APP_MODE=workload-value") {
		t.Fatal("non-credential workload configuration missing from the image-build child environment")
	}
	if !strings.Contains(err.Error(), "build-capture-control-marker") {
		t.Fatal("build output capture did not see the harmless control marker")
	}
	if strings.Contains(err.Error(), unmarkedCredential) {
		t.Fatal("workload-only credential value present in captured build output")
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatal("defense-in-depth scrubbing did not redact the unmarked credential value")
	}
}

// TestUpProjectFilesRuntimeDeliveryKeepsIntendedWorkloadCredential is the
// card 0429-032 acceptance regression for the Docker adapter's intended
// runtime delivery: the start and recreate children keep the full workload
// configuration, including the intended runtime credential. A failing child
// proves the delivered value is never logged: the capture sees the harmless
// control marker and the scrubbed error replaces the credential value.
func TestUpProjectFilesRuntimeDeliveryKeepsIntendedWorkloadCredential(t *testing.T) {
	const runtimeCredential = "synthetic-intended-runtime-credential"
	environment := map[string]string{
		"WORKLOAD_ONLY_SECRET": runtimeCredential,
		"WORKLOAD_APP_MODE":    "workload-value",
	}
	newBackend := func(t *testing.T, report string) (Compose, string) {
		t.Helper()
		root := t.TempDir()
		compose := filepath.Join(root, "compose.yaml")
		if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		command := filepath.Join(root, "docker")
		script := "#!/bin/sh\n"
		if report != "" {
			script += "echo ran >> \"" + report + "\"\n" +
				"if [ -n \"${WORKLOAD_ONLY_SECRET-}\" ]; then echo \"keep:WORKLOAD_ONLY_SECRET\" >> \"" + report + "\"; fi\n" +
				"if [ -n \"${WORKLOAD_APP_MODE-}\" ]; then echo \"keep:WORKLOAD_APP_MODE\" >> \"" + report + "\"; fi\n"
		}
		script += "echo up-ok\nexit 0\n"
		if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return NewCLIBackend(command), compose
	}

	t.Run("no-build start keeps the intended runtime credential", func(t *testing.T) {
		report := filepath.Join(t.TempDir(), "runtime-env-report")
		backend, compose := newBackend(t, report)
		err := backend.UpProjectFilesSelectedNoBuildProgress(context.Background(), "demo", "", environment, []string{"app"}, nil, compose)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(report)
		if err != nil {
			t.Fatal("runtime child did not run; environment report missing")
		}
		if !strings.Contains(string(data), "keep:WORKLOAD_ONLY_SECRET") || !strings.Contains(string(data), "keep:WORKLOAD_APP_MODE") {
			t.Fatal("intended runtime credential or workload configuration missing from the runtime child environment")
		}
	})

	t.Run("force-recreate keeps the intended runtime credential", func(t *testing.T) {
		report := filepath.Join(t.TempDir(), "runtime-env-report")
		backend, compose := newBackend(t, report)
		err := backend.UpProjectFilesSelectedForceRecreateNoBuild(context.Background(), "demo", "", environment, []string{"app"}, compose)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(report)
		if err != nil {
			t.Fatal("runtime child did not run; environment report missing")
		}
		if !strings.Contains(string(data), "keep:WORKLOAD_ONLY_SECRET") || !strings.Contains(string(data), "keep:WORKLOAD_APP_MODE") {
			t.Fatal("intended runtime credential or workload configuration missing from the runtime child environment")
		}
	})

	t.Run("runtime failure does not log the credential value", func(t *testing.T) {
		root := t.TempDir()
		compose := filepath.Join(root, "compose.yaml")
		if err := os.WriteFile(compose, []byte("services:\n  app:\n    image: example/app\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		command := filepath.Join(root, "docker")
		script := "#!/bin/sh\n" +
			"echo runtime-capture-control-marker >&2\n" +
			"printf 'expanded <%s>\\n' \"${WORKLOAD_ONLY_SECRET-<unset>}\" >&2\n" +
			"exit 1\n"
		if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		backend := NewCLIBackend(command)
		err := backend.UpProjectFilesSelectedForceRecreateNoBuild(context.Background(), "demo", "", environment, []string{"app"}, compose)
		if err == nil {
			t.Fatal("expected synthetic runtime failure")
		}
		if !strings.Contains(err.Error(), "runtime-capture-control-marker") {
			t.Fatal("runtime output capture did not see the harmless control marker")
		}
		if strings.Contains(err.Error(), runtimeCredential) {
			t.Fatal("intended runtime credential value present in captured runtime output")
		}
		if !strings.Contains(err.Error(), "***") {
			t.Fatal("runtime failure output did not redact the credential value")
		}
	})
}
