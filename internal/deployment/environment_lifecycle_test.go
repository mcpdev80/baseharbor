package deployment

import (
	"errors"
	"os"
	"testing"
)

// TestCreateEnvironmentAllocatesIdentity verifies CreateEnvironment allocates
// a stable UUIDv4 identity for a new environment.
func TestCreateEnvironmentAllocatesIdentity(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := "test-target"
	envName := "dev"

	record, err := CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}
	if record.Identity == "" {
		t.Error("expected non-empty identity")
	}
	if record.Name != envName {
		t.Errorf("expected name %q, got %q", envName, record.Name)
	}
	if record.Target != target {
		t.Errorf("expected target %q, got %q", target, record.Target)
	}
}

// TestCreateEnvironmentBrownfieldReusesIdentity verifies CreateEnvironment is
// idempotent and reuses the existing identity on brownfield open.
func TestCreateEnvironmentBrownfieldReusesIdentity(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := "test-target"
	envName := "dev"

	record1, err := CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("first CreateEnvironment failed: %v", err)
	}

	record2, err := CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("second CreateEnvironment failed: %v", err)
	}

	if record1.Identity != record2.Identity {
		t.Errorf("expected same identity on brownfield open, got %q then %q", record1.Identity, record2.Identity)
	}
}

// TestEditEnvironmentPreservesIdentity verifies EditEnvironment renames the
// environment while preserving the stable identity.
func TestEditEnvironmentPreservesIdentity(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := "test-target"
	envName := "dev"
	newName := "staging"

	original, err := CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}

	renamed, err := EditEnvironment(target, envName, newName)
	if err != nil {
		t.Fatalf("EditEnvironment failed: %v", err)
	}

	if renamed.Identity != original.Identity {
		t.Errorf("expected identity preserved, got %q -> %q", original.Identity, renamed.Identity)
	}
	if renamed.Name != newName {
		t.Errorf("expected name %q, got %q", newName, renamed.Name)
	}
}

// TestEditEnvironmentEmptyNameReturnsCurrent verifies EditEnvironment with an
// empty new name returns the current record unchanged.
func TestEditEnvironmentEmptyNameReturnsCurrent(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := "test-target"
	envName := "dev"

	original, err := CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}

	unchanged, err := EditEnvironment(target, envName, "")
	if err != nil {
		t.Fatalf("EditEnvironment failed: %v", err)
	}

	if unchanged.Identity != original.Identity {
		t.Errorf("expected identity unchanged, got %q -> %q", original.Identity, unchanged.Identity)
	}
	if unchanged.Name != envName {
		t.Errorf("expected name unchanged %q, got %q", envName, unchanged.Name)
	}
}

// TestEditEnvironmentSameNameReturnsCurrent verifies EditEnvironment with the
// same name returns the current record unchanged.
func TestEditEnvironmentSameNameReturnsCurrent(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := "test-target"
	envName := "dev"

	original, err := CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}

	unchanged, err := EditEnvironment(target, envName, envName)
	if err != nil {
		t.Fatalf("EditEnvironment failed: %v", err)
	}

	if unchanged.Identity != original.Identity {
		t.Errorf("expected identity unchanged, got %q -> %q", original.Identity, unchanged.Identity)
	}
}

// TestEnvironmentExists verifies EnvironmentExists reports presence correctly.
func TestEnvironmentExists(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := "test-target"
	envName := "dev"

	// Before creation: should not exist.
	exists, err := EnvironmentExists(target, envName)
	if err != nil {
		t.Fatalf("EnvironmentExists failed: %v", err)
	}
	if exists {
		t.Error("expected environment to not exist before creation")
	}

	// After creation: should exist.
	_, err = CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}

	exists, err = EnvironmentExists(target, envName)
	if err != nil {
		t.Fatalf("EnvironmentExists failed: %v", err)
	}
	if !exists {
		t.Error("expected environment to exist after creation")
	}
}

// TestEditEnvironmentInvalidNameFails verifies EditEnvironment fails on an
// invalid new name.
func TestEditEnvironmentInvalidNameFails(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := "test-target"
	envName := "dev"
	invalidName := "INVALID NAME WITH SPACES"

	_, err := CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}

	_, err = EditEnvironment(target, envName, invalidName)
	if err == nil {
		t.Fatal("expected error for invalid new name")
	}
}

func TestEditEnvironmentMissingIdentityDoesNotCreateSourceOrDestination(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, err := EditEnvironment("test-target", "missing", "new-name"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("editing a missing environment should fail without allocation: %v", err)
	}
	for _, name := range []string{"missing", "new-name"} {
		exists, err := EnvironmentStateExists("test-target", name)
		if err != nil || exists {
			t.Fatalf("missing edit wrote %q: exists=%t err=%v", name, exists, err)
		}
	}
}

func TestEditEnvironmentRejectsAReplacementIdentity(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const target = "test-target"
	current, err := CreateEnvironment(target, "source")
	if err != nil {
		t.Fatal(err)
	}
	_, path, err := environmentStateRoot(target, "source")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	replacement, err := CreateEnvironment(target, "source")
	if err != nil || replacement.Identity == current.Identity {
		t.Fatalf("could not create fixture replacement: err=%v", err)
	}
	if _, err := renameEnvironment(target, "source", "new-name", current.Identity); !errors.Is(err, ErrEnvironmentBindingMismatch) {
		t.Fatalf("rename accepted a different source identity: %v", err)
	}
	retained, err := ReadEnvironment(target, "source")
	if err != nil || retained.Identity != replacement.Identity {
		t.Fatalf("rejected rename changed the replacement identity: err=%v", err)
	}
}
