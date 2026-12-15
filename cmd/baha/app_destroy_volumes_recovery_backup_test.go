package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
	runtimeresolver "github.com/mcpdev80/baseharbor/internal/runtime/resolver"
	"reflect"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestDestroySelectsOwnedRecoveryBackupVolumes verifies that recovery/backup volumes
// with authoritative labels are deleted when they belong to the installation scope.
// Full destroy removes all installation-owned volumes including recovery/backup data.
func TestDestroySelectsOwnedRecoveryBackupVolumes(t *testing.T) {
	volumes := []bhruntime.RepositoryVolume{
		{Name: "app-data", Project: "demo-workload"},
		// These volumes have authoritative recovery/backup labels and are owned.
		// They should be deleted during full destroy (not marked as Shared).
		{Name: "app-recovery-data", Project: "demo-workload", Owner: "demo-workload", Reason: "persistent repository data; destroy consent does not authorize data-volume deletion"},
		{Name: "app-backup-data", Project: "demo-workload", Owner: "demo-workload", Reason: "persistent repository data; destroy consent does not authorize data-volume deletion"},
	}

	// Full destroy should select all installation-owned volumes, including recovery/backup.
	// The Shared flag should only be set for volumes outside the scope or with preservation labels.
	want := []bhruntime.ProjectResource{
		{Kind: "volume", Name: "app-data"},
		{Kind: "volume", Name: "app-recovery-data"},
		{Kind: "volume", Name: "app-backup-data"},
	}

	if got := exclusivelyOwnedRepositoryVolumes(volumes, "demo-workload"); !reflect.DeepEqual(got, want) {
		t.Fatalf("destroy did not select all owned volumes including recovery/backup: got=%+v want=%+v", got, want)
	}
}

// TestDestroyPreservesForeignVolumesWithRecoveryLabels verifies that foreign volumes
// with authoritative recovery/backup labels are preserved and not deleted.
// Foreign volumes are those with different Compose project ownership.
func TestDestroyPreservesForeignVolumesWithRecoveryLabels(t *testing.T) {
	volumes := []bhruntime.RepositoryVolume{
		{Name: "app-data", Project: "demo-workload"},
		// Foreign volume with authoritative recovery label.
		// Should not be selected for deletion (marked as Shared with preservation reason).
		{Name: "foreign-recovery", Project: "other-workload", Shared: true, Reason: "foreign recovery/backup data; preserved"},
		{Name: "foreign-backup", Project: "other-workload", Shared: true, Reason: "foreign recovery/backup data; preserved"},
	}

	// Only app-data should be selected; foreign volumes must be preserved.
	want := []bhruntime.ProjectResource{
		{Kind: "volume", Name: "app-data"},
	}

	if got := exclusivelyOwnedRepositoryVolumes(volumes, "demo-workload"); !reflect.DeepEqual(got, want) {
		t.Fatalf("destroy incorrectly selected foreign volumes: got=%+v want=%+v", got, want)
	}
}

// TestDestroyHandlesUnlabeledVolumes verifies that volumes without authoritative
// ownership metadata are handled correctly based on their project association.
func TestDestroyHandlesUnlabeledVolumes(t *testing.T) {
	volumes := []bhruntime.RepositoryVolume{
		{Name: "app-data", Project: "demo-workload"},
		{Name: "orphan-data", Reason: "mounted volume without verified Compose ownership"},
		// Volume with empty project but owned by demo-workload (edge case).
		{Name: "empty-project", Project: "", Owner: "demo-workload", Reason: "persistent repository data; destroy consent does not authorize data-volume deletion"},
	}

	// Only app-data should be selected (explicit project match).
	want := []bhruntime.ProjectResource{
		{Kind: "volume", Name: "app-data"},
	}

	if got := exclusivelyOwnedRepositoryVolumes(volumes, "demo-workload"); !reflect.DeepEqual(got, want) {
		t.Fatalf("destroy selected volumes without explicit project ownership: got=%+v want=%+v", got, want)
	}
}

// TestDestroyRealRecoveryVolumes checks the real runtime resource path using
// uniquely named disposable volumes. Run once with each runtime explicitly.
func TestDestroyRealRecoveryVolumes(t *testing.T) {
	engine := os.Getenv("BASEHARBOR_REAL_VOLUME_REGRESSION")
	if engine == "" {
		t.Skip("set BASEHARBOR_REAL_VOLUME_REGRESSION to docker or podman")
	}
	if engine != "docker" && engine != "podman" {
		t.Fatal("unsupported runtime")
	}
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	project := "bh-regression-" + hex.EncodeToString(id[:])
	ownedRecovery, ownedBackup, foreign := project+"-recovery", project+"-backup", project+"-foreign"
	foreignWithRecoveryLabel := project + "-foreign-recovery-labeled"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	provider, err := runtimeresolver.RuntimeProvider(ctx, runtimecontract.ProviderKind(engine))
	if err != nil {
		t.Fatal(err)
	}
	backend := bhruntime.NewCLIBackend(engine)
	if selected := bhruntime.DockerEngineForProvider(provider); selected != nil {
		backend = bhruntime.NewDockerCLIBackend(engine, *selected)
	}
	created := []string{}
	t.Cleanup(func() {
		for _, name := range created {
			if exists, err := backend.ContainerVolumeExists(context.Background(), name); err != nil {
				t.Errorf("inspect cleanup %s: %v", name, err)
			} else if exists {
				if _, err := backend.DirectOutput(context.Background(), "volume", "rm", name); err != nil {
					t.Errorf("cleanup %s: %v", name, err)
				}
			}
		}
	})
	for _, item := range []struct{ name, owner, label string }{
		{ownedRecovery, project, "io.baseharbor.recovery=true"},
		{ownedBackup, project, "io.baseharbor.backup=true"},
		{foreign, project + "-other", "example.note=recovery-backup"},
		{foreignWithRecoveryLabel, project + "-other", "io.baseharbor.recovery=true"},
	} {
		args := []string{"volume", "create", "--label", "com.docker.compose.project=" + item.owner, "--label", "io.podman.compose.project=" + item.owner, "--label", item.label, item.name}
		if _, err := backend.DirectOutput(ctx, args...); err != nil {
			t.Fatalf("create disposable volume: %v", err)
		}
		created = append(created, item.name)
	}
	volumes, err := backend.InventoryRepositoryVolumes(ctx, project, foreign, foreignWithRecoveryLabel)
	if err != nil {
		t.Fatal(err)
	}
	// Verify inventory values for owned recovery/backup volumes (should NOT be Shared).
	for _, name := range []string{ownedRecovery, ownedBackup} {
		found := false
		for _, v := range volumes {
			if v.Name == name {
				found = true
				if v.Shared {
					t.Errorf("owned volume %s should not be Shared, but is: %+v", name, v)
				}
			}
		}
		if !found {
			t.Errorf("owned volume %s not found in inventory", name)
		}
	}
	// Verify inventory values for foreign volumes (should be Shared with preservation reason).
	for _, tc := range []struct {
		name           string
		expectedReason string
	}{
		{foreign, "foreign or conflicting Compose ownership"},
		{foreignWithRecoveryLabel, "foreign recovery/backup data; preserved"},
	} {
		found := false
		for _, v := range volumes {
			if v.Name == tc.name {
				found = true
				if !v.Shared {
					t.Errorf("foreign volume %s should be Shared, but is not: %+v", tc.name, v)
				}
				if v.Reason != tc.expectedReason {
					t.Errorf("foreign volume %s has wrong reason: got=%q want=%q", tc.name, v.Reason, tc.expectedReason)
				}
			}
		}
		if !found {
			t.Errorf("foreign volume %s not found in inventory", tc.name)
		}
	}
	execution := applicationDestroyExecution{files: application.RuntimeFiles{Project: project}, compose: provider, repositoryVolumes: volumes}
	if err := execution.destroyRepositoryDataVolumes(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ownedRecovery, ownedBackup} {
		if exists, err := backend.ContainerVolumeExists(ctx, name); err != nil || exists {
			t.Fatalf("owned volume %s still exists=%v: %v", name, exists, err)
		}
	}
	if exists, err := backend.ContainerVolumeExists(ctx, foreign); err != nil || !exists {
		t.Fatalf("foreign volume preserved=%v: %v", exists, err)
	}
	// Verify foreign volume with exact io.baseharbor.recovery label is preserved
	// through the recovery/backup label detection path in InventoryRepositoryVolumes.
	if exists, err := backend.ContainerVolumeExists(ctx, foreignWithRecoveryLabel); err != nil || !exists {
		t.Fatalf("foreign recovery-labeled volume preserved=%v: %v", exists, err)
	}
}
