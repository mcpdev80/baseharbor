package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDockerDesktopMemoryPullEnvironmentUsesOnlyVettedHelper(t *testing.T) {
	const endpoint = "unix:///Users/dev/.docker/run/docker.sock"
	const bin = "/Applications/Docker.app/Contents/Resources/bin"
	ambient := []string{
		"HOME=/Users/dev", "DOCKER_CONFIG=/Users/dev/.docker-config", "PATH=/ambient/bin",
		"DOCKER_HOST=tcp://unexpected", "DOCKER_CONTEXT=unexpected", "DOCKER_AUTH_CONFIG=private", "TOKEN=private",
	}
	engine := DockerEngineObservation{Endpoint: endpoint, macOSDesktopEndpoint: endpoint, macOSDesktopBin: bin}
	want := []string{"HOME=/Users/dev", "DOCKER_CONFIG=/Users/dev/.docker-config", "DOCKER_HOST=" + endpoint, "PATH=" + bin}
	if got := dockerMemoryPullEnvironment(ambient, engine); !slices.Equal(got, want) {
		t.Fatalf("Docker pull environment = %v, want %v", got, want)
	}
	engine.macOSDesktopBin = ""
	if got := dockerMemoryPullEnvironment(ambient, engine); !slices.Equal(got, want[:3]) {
		t.Fatalf("unvetted helper environment = %v, want %v", got, want[:3])
	}
}

func TestDockerDesktopVettedHelperPathKeepsWorkloadCredentialsOut(t *testing.T) {
	const endpoint = "unix:///Users/dev/.docker/run/docker.sock"
	const bin = "/Applications/Docker.app/Contents/Resources/bin"
	t.Setenv("PATH", "/ambient/bin")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "ambient")
	t.Setenv("DOCKER_CONTEXT", "foreign")
	t.Setenv("DOCKER_CONFIG", "/ambient/docker")
	backend := NewDockerCLIBackend("/Applications/Docker.app/Contents/Resources/bin/docker", DockerEngineObservation{
		Endpoint: endpoint, macOSDesktopEndpoint: endpoint, macOSDesktopBin: bin,
	})
	direct, err := backend.commandEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	build, err := backend.composeBuildChildEnvironment(map[string]string{"PATH": "/application/bin", "AWS_SECRET_ACCESS_KEY": "explicit"})
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range [][]string{direct, build} {
		if !slices.Contains(env, "PATH="+bin) || !slices.Contains(env, "DOCKER_HOST="+endpoint) {
			t.Fatalf("missing vetted path or bound socket: %v", env)
		}
		for _, invalid := range []string{"PATH=/ambient/bin", "PATH=/application/bin", "AWS_SECRET_ACCESS_KEY=ambient", "AWS_SECRET_ACCESS_KEY=explicit", "DOCKER_CONTEXT=foreign", "DOCKER_CONFIG=/ambient/docker"} {
			if slices.Contains(env, invalid) {
				t.Fatalf("unapproved environment reached Docker child: %v", env)
			}
		}
	}
}

func TestDockerDesktopMemoryProbeCleanupRetainsForeignResources(t *testing.T) {
	dir := t.TempDir()
	const name = "baha-memory-aaaaaaaa"
	ownedID := strings.Repeat("a", 64)
	docker := filepath.Join(dir, "docker")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
case "$*" in
  'info --format {{.ID}}')
    printf '%%s\n' "$(cat '%s')"
    ;;
  'container ls --all --no-trunc --filter name=^/%s$ --filter label=%s=%s --format {{.ID}}')
    if [ -f '%s' ]; then printf '%%s\n' '%s'; fi
    ;;
  'container rm --force %s')
    rm '%s'
    ;;
  *)
    exit 97
    ;;
esac
`, filepath.Join(dir, "daemon"), name, dockerMemoryProbeLabel, name, filepath.Join(dir, "owned"), ownedID,
		ownedID, filepath.Join(dir, "owned"))
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{"daemon": "replacement", "owned": "", "foreign": ""} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backend := NewCLIBackend(docker)
	if err := backend.removeMemoryProbe(t.Context(), "expected", name); err == nil {
		t.Fatal("Docker daemon drift should prevent cleanup")
	}
	if _, err := os.Stat(filepath.Join(dir, "owned")); err != nil {
		t.Fatalf("probe was removed from a different daemon: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "daemon"), []byte("expected"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backend.removeMemoryProbe(t.Context(), "expected", name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "owned")); !os.IsNotExist(err) {
		t.Fatalf("probe should be gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "foreign")); err != nil {
		t.Fatalf("foreign resource changed: %v", err)
	}
}
