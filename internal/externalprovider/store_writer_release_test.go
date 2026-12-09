package externalprovider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestStoreWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28-rc.2")

	store := Store{Path: filepath.Join(t.TempDir(), "external-providers.json")}
	if err := store.Save(Document{Version: StoreVersion}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"written_by": "v0.4.28-rc.2"`) {
		t.Fatalf("saved registry missing the writer release: %s", raw)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.WrittenBy != "v0.4.28-rc.2" || loaded.Version != StoreVersion {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}
}

func TestStoreVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct{ name, input, writer string }{
		{"newer version", `{"version":2,"written_by":"v0.4.29"}`, "v0.4.29"},
		{"older version", `{"version":0,"written_by":"v0.4.22"}`, "v0.4.22"},
		{"unrecorded writer", `{"version":2}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "external-providers.json")
			if err := os.WriteFile(path, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := (Store{Path: path}).Load()
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}
