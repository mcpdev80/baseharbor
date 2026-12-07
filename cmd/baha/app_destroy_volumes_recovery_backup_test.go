package main

import (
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
