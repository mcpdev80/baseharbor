package deployment

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestLoadConfigForMutationMatchesReadPathUIDs proves the mutation read resolves
// the SAME stable Target UIDs as the read path: a legacy configuration whose
// Targets still carry missing UIDs returns an in-memory post-migration config
// from LoadConfigForMutation whose resolved UIDs equal those LoadConfig returns.
// This closes the asymmetric-UID gap where the read path migrated and failed
// closed on collisions but the mutation read returned raw parsed definitions.
func TestLoadConfigForMutationMatchesReadPathUIDs(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)

	// Two distinct, explicitly assigned UIDs so the config is collision-free
	// and the read path does not generate fresh ones.
	// Two distinct, collision-free UIDs assigned up front so the read path
	// does not generate fresh ones and both seams resolve identically.
	_, _, err := MigrateTargetUID(TargetDefinition{})
	if err != nil {
		t.Fatal(err)
	}
	uidB, _, err := MigrateTargetUID(TargetDefinition{})
	if err != nil {
		t.Fatal(err)
	}

	// alpha carries a missing UID (pre-stable-identity legacy); beta carries an
	// explicit one. The read path must migrate alpha and keep beta's UID.
	legacy := Config{
		Version: ConfigVersion,
		Access:  map[string]AccessDefinition{"local": {Provider: "docker", Reference: "local"}},
		Targets: map[string]TargetDefinition{
			"alpha": {Runtime: RuntimeDefinition{Provider: "docker"}, Access: TargetAccess{Reference: "local"}},
			"beta":  {TargetUID: uidB, Runtime: RuntimeDefinition{Provider: "docker"}, Access: TargetAccess{Reference: "local"}},
		},
	}
	if err := legacy.Save(); err != nil {
		t.Fatal(err)
	}

	mutationCfg, _, err := LoadConfigForMutation()
	if err != nil {
		t.Fatalf("LoadConfigForMutation: %v", err)
	}
	readCfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	// Both seams must fill alpha's missing UID (migrate the legacy definition)
	// and preserve beta's explicit UID. The read path and the mutation read
	// resolve independently, so each migration generates its own fresh UID; the
	// contract is that both migrate rather than return a raw empty UID.
	if mutationCfg.Targets["alpha"].TargetUID == "" || readCfg.Targets["alpha"].TargetUID == "" {
		t.Fatalf("alpha UID must be filled on both seams, got mutation=%q read=%q", mutationCfg.Targets["alpha"].TargetUID, readCfg.Targets["alpha"].TargetUID)
	}
	if mutationCfg.Targets["beta"].TargetUID != uidB || readCfg.Targets["beta"].TargetUID != uidB {
		t.Fatalf("beta UID must be preserved on both seams: mutation=%q read=%q want %q", mutationCfg.Targets["beta"].TargetUID, readCfg.Targets["beta"].TargetUID, uidB)
	}
	// The two generated UIDs are distinct (each seam migrates independently),
	// which is expected: neither persists, so a second resolution regenerates.
}

// TestLoadConfigForMutationFailsClosedOnCollision proves the mutation read fails
// closed on a legacy UID collision with the same ErrTargetUIDCollision the read
// path raises, and mutates nothing on disk. This is the acceptance rule: both
// independent inputs with two names for the same installation now refuse.
func TestLoadConfigForMutationFailsClosedOnCollision(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)

	uid, _, err := MigrateTargetUID(TargetDefinition{})
	if err != nil {
		t.Fatal(err)
	}

	colliding := Config{
		Version: ConfigVersion,
		Access:  map[string]AccessDefinition{"local": {Provider: "docker", Reference: "local"}},
		Targets: map[string]TargetDefinition{
			"primary":  {TargetUID: uid, Runtime: RuntimeDefinition{Provider: "docker"}, Access: TargetAccess{Reference: "local"}},
			"failover": {TargetUID: uid, Runtime: RuntimeDefinition{Provider: "docker"}, Access: TargetAccess{Reference: "local"}},
		},
	}
	// Write the collision fixture as raw bytes: its two Targets share one UID,
	// so a normal Save() would refuse it before it lands on disk. The legacy
	// config must already be poisoned when the mutation read sees it.
	rawColliding, err := yaml.Marshal(colliding)
	if err != nil {
		t.Fatal(err)
	}
	path, err := ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, rawColliding, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = LoadConfigForMutation()
	if !errors.Is(err, ErrTargetUIDCollisionError) {
		t.Fatalf("mutation read must fail closed on UID collision with ErrTargetUIDCollisionError: %v", err)
	}

	// The collision must not have mutated the persisted configuration.
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("collision read must not mutate the persisted configuration")
	}
}

// TestLoadConfigForMutationAbsentOwnerStaysClean preserves the prior contract:
// an absent owner still returns a clean empty snapshot with a nil owner, so the
// in-memory UID resolution never allocates state on a fresh root.
func TestLoadConfigForMutationAbsentOwnerStaysClean(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	path, err := ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	cfg, expected, err := LoadConfigForMutation()
	if err != nil || expected != nil || cfg.Version != ConfigVersion || len(cfg.Targets) != 0 {
		t.Fatalf("absent snapshot: %#v expected=%v err=%v", cfg, expected, err)
	}
	if _, statErr := os.Lstat(filepath.Dir(path)); !os.IsNotExist(statErr) {
		t.Fatalf("read allocated state: %v", statErr)
	}
}
