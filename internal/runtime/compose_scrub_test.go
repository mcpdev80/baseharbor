package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestComposeStderrScrubRedactsPoisonedSecret verifies the failing compose path
// scrubs a leaked management secret from the user-facing error message while
// keeping the command/args context. No container runs: the fake runtime command
// writes the poisoned secret to stderr and exits non-zero.
func TestComposeStderrScrubRedactsPoisonedSecret(t *testing.T) {
	const secret = "poisoned-dev-password"
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "fake-docker")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"error: invalid password \" \"$secret\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(runtimePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	compose := Compose{command: runtimePath}
	_, err := compose.outputProjectInput(context.Background(), "demo", "docker-compose.yml", "", nil, "up", "-d")
	if err == nil {
		t.Fatal("expected error from failing compose, got nil")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("compose error leaked the poisoned secret: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "compose up -d") {
		t.Fatalf("compose error lost command/args context: %q", err.Error())
	}
}

// TestComposeDirectOutputScrubRedactsPoisonedSecret covers the directOutput
// stderr site.
func TestComposeDirectOutputScrubRedactsPoisonedSecret(t *testing.T) {
	const secret = "poisoned-dev-password"
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "fake-docker")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"auth failed: \" \"$secret\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(runtimePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	compose := Compose{command: runtimePath}
	_, err := compose.directOutput(context.Background(), "version")
	if err == nil {
		t.Fatal("expected error from failing compose, got nil")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("directOutput leaked the poisoned secret: %q", err.Error())
	}
}

// TestComposeProgressScrubRedactsPoisonedSecret covers the progress-capture
// stderr site (outputProjectInputProgress / outputProjectFilesEnvProgress).
func TestComposeProgressScrubRedactsPoisonedSecret(t *testing.T) {
	const secret = "poisoned-dev-password"
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "fake-docker")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"seal error \" \"$secret\" >&2\n" +
		"exit 3\n"
	if err := os.WriteFile(runtimePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	compose := Compose{command: runtimePath}
	_, err := compose.outputProjectInputProgress(context.Background(), "demo", "docker-compose.yml", "", nil, func(string) {}, "up")
	if err == nil {
		t.Fatal("expected error from failing compose, got nil")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("progress stderr leaked the poisoned secret: %q", err.Error())
	}
}

// TestComposeFilesStderrScrubRedactsPoisonedSecret covers the compose_files.go
// stderr sites (outputProjectFilesInputEnv / outputProjectFilesEnvProgress).
func TestComposeFilesStderrScrubRedactsPoisonedSecret(t *testing.T) {
	const secret = "poisoned-dev-password"
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "fake-docker")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"config error \" \"$secret\" >&2\n" +
		"exit 2\n"
	if err := os.WriteFile(runtimePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	compose := Compose{command: runtimePath}
	_, err := compose.outputProjectFilesInputEnv(context.Background(), "demo", "", map[string]string{}, []string{"docker-compose.yml"}, nil, "config")
	if err == nil {
		t.Fatal("expected error from failing compose, got nil")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("compose_files stderr leaked the poisoned secret: %q", err.Error())
	}
}

// TestComposeScrubNoOpWhenSecretEmpty is the positive control: a podman-style
// command with no docker context carries no secret, so ScrubSecret is a no-op
// and the original message (minus any leaked value) is preserved verbatim.
func TestComposeScrubNoOpWhenSecretEmpty(t *testing.T) {
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "fake-podman")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"no secret here\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(runtimePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	compose := Compose{command: runtimePath}
	_, err := compose.directOutput(context.Background(), "version")
	if err == nil {
		t.Fatal("expected error from failing compose, got nil")
	}
	if !strings.Contains(err.Error(), "no secret here") {
		t.Fatalf("expected original message preserved for secret-less command: %q", err.Error())
	}
}
