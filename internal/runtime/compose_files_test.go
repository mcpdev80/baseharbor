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

func TestComposeUpArgsAlwaysBuildCurrentRepositorySource(t *testing.T) {
	got := strings.Join(composeUpArgs(nil), " ")
	if got != "up -d --build" {
		t.Fatalf("compose up args=%q want %q", got, "up -d --build")
	}

	got = strings.Join(composeUpArgs([]string{"api", "worker"}), " ")
	if got != "up -d --build --no-deps api worker" {
		t.Fatalf("selected compose up args=%q want %q", got, "up -d --build --no-deps api worker")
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
