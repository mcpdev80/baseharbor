package application

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestStateWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28")

	store := Store{Root: t.TempDir()}
	now := time.Now().UTC()

	backup := BackupMetadata{
		Version: LastBackupMetadataVersion, ApplicationID: "11111111-1111-4111-8111-111111111111",
		DeploymentID: "22222222-2222-4222-8222-422222222222", Application: "demo", Environment: "dev",
		CreatedAt: now, ArchivePath: filepath.Join(store.Root, "demo", "backup.tar"),
	}
	if err := store.RecordLastBackup(backup); err != nil {
		t.Fatal(err)
	}
	assertWrittenByRecorded(t, filepath.Join(store.Root, "demo", lastBackupMetadataName), "v0.4.28")
	savedBackup, err := store.LastBackup("demo")
	if err != nil {
		t.Fatal(err)
	}
	if savedBackup.WrittenBy != "v0.4.28" || savedBackup.Version != LastBackupMetadataVersion {
		t.Fatalf("unexpected backup metadata: schema %d, writer %q", savedBackup.Version, savedBackup.WrittenBy)
	}

	update := UpdateMetadata{
		Version: LastUpdateMetadataVersion, Application: "demo", Environment: "dev", UpdatedAt: now,
		Branch: "main", Upstream: "origin/main", FromRevision: "1111111", ToRevision: "2222222", Result: "ready",
	}
	if err := store.RecordLastUpdate(update); err != nil {
		t.Fatal(err)
	}
	assertWrittenByRecorded(t, filepath.Join(store.Root, "demo", lastUpdateMetadataName), "v0.4.28")
	savedUpdate, err := store.LastUpdate("demo")
	if err != nil {
		t.Fatal(err)
	}
	if savedUpdate.WrittenBy != "v0.4.28" || savedUpdate.Version != LastUpdateMetadataVersion {
		t.Fatalf("unexpected update metadata: schema %d, writer %q", savedUpdate.Version, savedUpdate.WrittenBy)
	}

	recovery := RecoveryMetadata{
		Version: LastRecoveryMetadataVersion, ApplicationID: "11111111-1111-4111-8111-111111111111",
		DeploymentID: "22222222-2222-4222-8222-422222222222", Application: "demo", Environment: "dev",
		RestoredAt: now, BackupCreatedAt: now, ArchivePath: backup.ArchivePath,
	}
	if err := store.RecordLastRecovery(recovery); err != nil {
		t.Fatal(err)
	}
	assertWrittenByRecorded(t, filepath.Join(store.Root, "demo", lastRecoveryMetadataName), "v0.4.28")
	savedRecovery, err := store.LastRecovery("demo")
	if err != nil {
		t.Fatal(err)
	}
	if savedRecovery.WrittenBy != "v0.4.28" || savedRecovery.Version != LastRecoveryMetadataVersion {
		t.Fatalf("unexpected recovery metadata: schema %d, writer %q", savedRecovery.Version, savedRecovery.WrittenBy)
	}
}

func TestStateVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct {
		name       string
		validate   func() error
		wantWriter string
	}{
		{
			"backup metadata",
			func() error {
				return BackupMetadata{Version: 0, WrittenBy: "v0.4.22"}.Validate()
			},
			"v0.4.22",
		},
		{
			"update metadata",
			func() error {
				return UpdateMetadata{Version: 5}.Validate()
			},
			"unrecorded",
		},
		{
			"recovery metadata",
			func() error {
				return RecoveryMetadata{Version: 0, WrittenBy: "dev"}.Validate()
			},
			"unrecorded",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := test.validate()
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.wantWriter) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}

func assertWrittenByRecorded(t *testing.T, path, writer string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recorded map[string]any
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded["written_by"] != writer {
		t.Fatalf("saved metadata missing the writer release: %s", raw)
	}
	if !strings.Contains(string(raw), `"written_by": "`+writer+`"`) {
		t.Fatalf("saved metadata writer stamp malformed: %s", raw)
	}
}
