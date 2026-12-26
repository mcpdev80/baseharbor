package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
