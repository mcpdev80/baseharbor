package main

import (
	"reflect"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestDestroySelectsOnlyExclusivelyOwnedApplicationDataVolumes(t *testing.T) {
	volumes := []bhruntime.RepositoryVolume{
		{Name: "app-data", Project: "demo-workload"},
		{Name: "shared-data", Project: "demo-workload", Shared: true, Reason: "shared consumer"},
		{Name: "foreign-data", Project: "other-workload"},
		{Name: "unknown-data", Reason: "mounted volume without verified ownership"},
		{Name: "", Project: "demo-workload"},
	}
	want := []bhruntime.ProjectResource{{Kind: "volume", Name: "app-data"}}
	if got := exclusivelyOwnedRepositoryVolumes(volumes, "demo-workload"); !reflect.DeepEqual(got, want) {
		t.Fatalf("destroy selected unsafe or missed owned data volumes: got=%+v want=%+v", got, want)
	}
}

// TestDestroyFullSelectsOwnedRecoveryAndBackupVolumes proves the card 0428-329
// full-destroy contract: owned recovery/backup volumes are selected for deletion
// under full destroy (Shared=false, project matches) with no label-based
// preservation exception, while a foreign volume with a misleading recovery/backup
// substring is never selected.
func TestDestroyFullSelectsOwnedRecoveryAndBackupVolumes(t *testing.T) {
	volumes := []bhruntime.RepositoryVolume{
		{Name: "owned-state", Project: "demo-workload"},
		{Name: "owned-backup", Project: "demo-workload", Reason: "owned recovery/backup data"},
		{Name: "owned-recovery", Project: "demo-workload", Reason: "owned recovery/backup data"},
		{Name: "foreign-backup", Project: "other-workload", Reason: "foreign or conflicting Compose ownership"},
	}
	got := exclusivelyOwnedRepositoryVolumes(volumes, "demo-workload")
	want := []bhruntime.ProjectResource{
		{Kind: "volume", Name: "owned-state"},
		{Kind: "volume", Name: "owned-backup"},
		{Kind: "volume", Name: "owned-recovery"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("full destroy must delete every owned volume incl. recovery/backup: got=%+v want=%+v", got, want)
	}
}

// TestDestroyNeverSelectsForeignRecoverySubstring proves a foreign volume with a
// misleading recovery/backup substring is never adopted into the destroy scope.
func TestDestroyNeverSelectsForeignRecoverySubstring(t *testing.T) {
	volumes := []bhruntime.RepositoryVolume{
		{Name: "foreign-backup", Project: "other-workload", Shared: true, Reason: "foreign or conflicting Compose ownership"},
	}
	if got := exclusivelyOwnedRepositoryVolumes(volumes, "demo-workload"); len(got) != 0 {
		t.Fatalf("foreign recovery/backup-substring volume must never be selected for destroy: got=%+v", got)
	}
}
