package deployment

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/shared"
)

// TestDeploymentRecordWriterReleaseRoundTrip proves the deployment record is a
// versioned state writer that stamps the release that wrote it (0428-347): a
// saved record carries written_by, loads it back unchanged, and an unknown
// build omits the stamp instead of inheriting the previous writer.
func TestDeploymentRecordWriterReleaseRoundTrip(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	id := testDeploymentIdentity(t, "local", "app-writer", "dev")
	seedManagedTargetOwner(t, id.Target)
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28-rc.2")

	record := DeploymentRecord{
		Version:  DeploymentRecordVersion,
		Identity: id,
		Source:   DeploymentSource{Kind: "repository"},
		Applied:  AppliedDeployment{RuntimeProvider: "docker", Delivery: delivery.Direct()},
	}
	if err := SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	root, err := DeploymentRoot(id)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "deployment.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"written_by": "v0.4.28-rc.2"`) {
		t.Fatalf("saved record missing the writer release: %s", raw)
	}
	loaded, err := LoadDeploymentRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.WrittenBy != "v0.4.28-rc.2" || loaded.Version != DeploymentRecordVersion {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}

	// An unknown build omits the stamp instead of inheriting the previous one.
	shared.SetWriterRelease("dev")
	if err := SaveDeploymentRecord(loaded); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "written_by") {
		t.Fatalf("unknown build inherited the previous writer: %s", raw)
	}
}

// TestDeploymentRecordVersionMismatchReportsWriterRelease proves the record's
// version gate names the release that wrote an incompatible record, while the
// two leading version integers stay first so the CLI's parse is unchanged. Old
// or unusable stamps read as "unrecorded" and never turn the gate into a
// rejection.
func TestDeploymentRecordVersionMismatchReportsWriterRelease(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	id := testDeploymentIdentity(t, "local", "app-mismatch", "dev")
	seedManagedTargetOwner(t, id.Target)

	for _, test := range []struct {
		name    string
		version int
		writer  string
		want    string
	}{
		{"newer version", 3, "v0.4.29", "v0.4.29"},
		{"older version", 1, "v0.4.22", "v0.4.22"},
		{"unrecorded writer", 1, "", "unrecorded"},
		{"unusable writer", 3, "dev", "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, err := DeploymentRoot(id)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			record := DeploymentRecord{
				Version:   test.version,
				WrittenBy: test.writer,
				Identity:  id,
				Source:    DeploymentSource{Kind: "repository"},
				Applied:   AppliedDeployment{RuntimeProvider: "docker"},
			}
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "deployment.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = LoadDeploymentRecord(id)
			stateErr, ok := DeploymentRecordState(err)
			if !ok || stateErr.Kind != "deployable_version_mismatch" {
				t.Fatalf("expected deployable version mismatch, got %v", err)
			}
			if !strings.Contains(stateErr.Err.Error(), "writer release: "+test.want) {
				t.Fatalf("mismatch does not name the writer release: %v", stateErr.Err)
			}
			found, expected := DeploymentRecordVersionMismatchVersions(stateErr.Err)
			if found != test.version || expected != DeploymentRecordVersion {
				t.Fatalf("version parse broke: found %d, expected %d", found, expected)
			}
		})
	}
}
