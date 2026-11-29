package deployment

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestLoadConfigForMutationMatchesReadPathUIDs proves the mutation read seam
// observes the SAME post-migration config as the read seam, so a legacy
// configuration cannot produce a UID-collision surprise only on the write side.
//
// The parity case is a legacy config with two distinct names for one Core
// installation: both names carry an empty TargetUID but, once they would be
// resolved, a caller-supplied legacy UID would bind both to one identity — the
// poisoned legacy collision that the read path fails closed on but the mutation
// path used to silently generate away.
//
// Two invariants:
//   - every entry point refuses with the SAME collision error — target list
//     (LoadConfig) AND every LoadConfigForMutation caller refuse with the same
//     ErrTargetUIDCollision, never proceeding as if the UIDs were distinct;
//   - a NON-colliding legacy config observes identical resolved TargetUID values
//     in read and mutation paths (the migration is the same pure function).
func TestLoadConfigForMutationMatchesReadPathUIDs(t *testing.T) {
	// A legacy config root: XDG_CONFIG_HOME/<app>/config.yaml.
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	cfgPath := filepath.Join(root, "config", "baseharbor", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Shared access + runtime so a single valid config is enough for both names.
	legacyCommon := "version: 1\n" +
		"access:\n  local-docker:\n    provider: docker\n    reference: local\n" +
		"targets:\n"

	// ---- Case 1: legacy config with two names bound to one explicit UID ----
	colliding := []byte(legacyCommon +
		"  app-a:\n    target-uid: 11111111-1111-4111-8111-111111111111\n    runtime:\n      provider: docker\n    access:\n      reference: local-docker\n" +
		"  app-b:\n    target-uid: 11111111-1111-4111-8111-111111111111\n    runtime:\n      provider: docker\n    access:\n      reference: local-docker\n")
	if err := os.WriteFile(cfgPath, colliding, 0o600); err != nil {
		t.Fatal(err)
	}

	// The read seam refuses the collision with the canonical collision error.
	_, readErr := LoadConfig()
	if !errors.Is(readErr, ErrTargetUIDCollision) {
		t.Fatalf("read path (LoadConfig) must refuse a legacy UID collision with ErrTargetUIDCollision, got %v", readErr)
	}

	// The mutation read seam must refuse with the SAME collision error, never
	// resolving fresh random UIDs and proceeding as if distinct.
	_, _, mutErr := LoadConfigForMutation()
	if !errors.Is(mutErr, ErrTargetUIDCollision) {
		t.Fatalf("mutation read path (LoadConfigForMutation) must refuse a legacy UID collision with ErrTargetUIDCollision, got %v", mutErr)
	}

	// ---- Case 2: non-colliding legacy config — identical resolved UIDs ----
	// One legacy name (empty UID) plus one explicit-UID name that does not clash.
	// Both paths must resolve the legacy name to the SAME migrated UID.
	explicitUID := "22222222-2222-4222-8222-222222222222"
	nonColliding := []byte(legacyCommon +
		"  legacy-only:\n    runtime:\n      provider: docker\n    access:\n      reference: local-docker\n" +
		"  explicit:\n    target-uid: " + explicitUID + "\n    runtime:\n      provider: docker\n    access:\n      reference: local-docker\n")
	if err := os.WriteFile(cfgPath, nonColliding, 0o600); err != nil {
		t.Fatal(err)
	}

	readCfg, readCfgErr := LoadConfig()
	if readCfgErr != nil {
		t.Fatalf("non-colliding legacy config must load on the read path, got %v", readCfgErr)
	}
	mutCfg, _, mutCfgErr := LoadConfigForMutation()
	if mutCfgErr != nil {
		t.Fatalf("non-colliding legacy config must load on the mutation path, got %v", mutCfgErr)
	}

	readUID := readCfg.Targets["legacy-only"].TargetUID
	mutUID := mutCfg.Targets["legacy-only"].TargetUID
	if readUID == "" || mutUID == "" {
		t.Fatalf("migration must fill the legacy UID on both paths: read=%q mutation=%q", readUID, mutUID)
	}
	if readUID != mutUID {
		t.Fatalf("read and mutation paths must resolve the SAME migrated UID: read=%q mutation=%q", readUID, mutUID)
	}

	// The explicit UID is untouched by migration on both paths.
	if readCfg.Targets["explicit"].TargetUID != explicitUID || mutCfg.Targets["explicit"].TargetUID != explicitUID {
		t.Fatalf("explicit UID must be preserved identically on both paths")
	}
}

// TestLoadConfigForMutationRejectsCollisionWithoutPersistence proves the mutation
// read seam fails closed on a legacy UID collision, mirroring the read path, and
// writes nothing (the mutation read resolves in memory only, never persists).
func TestLoadConfigForMutationRejectsCollisionWithoutPersistence(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	cfgPath := filepath.Join(root, "config", "baseharbor", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}

	collision := []byte("version: 1\n" +
		"access:\n  local-docker:\n    provider: docker\n    reference: local\n" +
		"targets:\n" +
		"  app-a:\n    target-uid: 33333333-3333-4333-8333-333333333333\n    runtime:\n      provider: docker\n    access:\n      reference: local-docker\n" +
		"  app-b:\n    target-uid: 33333333-3333-4333-8333-333333333333\n    runtime:\n      provider: docker\n    access:\n      reference: local-docker\n")
	if err := os.WriteFile(cfgPath, collision, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := LoadConfigForMutation(); !errors.Is(err, ErrTargetUIDCollision) {
		t.Fatalf("mutation read must fail closed on a legacy UID collision, got %v", err)
	}

	// The on-disk config is unchanged: the mutation read resolves in memory only.
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(collision) {
		t.Fatalf("collision read must not mutate the config on disk:\n%s", string(after))
	}
}
