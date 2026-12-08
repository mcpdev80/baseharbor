package capability

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestRegistryWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28-rc.2")

	store := RegistryStore{Path: filepath.Join(t.TempDir(), "provider-registry.json")}
	if err := store.Save(NewRegistry()); err != nil {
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
	if loaded.WrittenBy != "v0.4.28-rc.2" || loaded.Version != RegistryVersion {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}
}

func TestRegistryVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct{ name, input, writer string }{
		{"newer version", `{"version":99,"written_by":"v0.4.29"}`, "v0.4.29"},
		{"older version", `{"version":1,"written_by":"v0.4.22"}`, "v0.4.22"},
		{"unrecorded writer", `{"version":99}`, "unrecorded"},
		{"unusable writer", `{"version":99,"written_by":"dev"}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "provider-registry.json")
			if err := os.WriteFile(path, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := (RegistryStore{Path: path}).Load()
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}
