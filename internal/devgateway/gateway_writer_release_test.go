package devgateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestRouteStateWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28")

	path := filepath.Join(t.TempDir(), "routes.json")
	if err := saveState(path, state{Version: stateVersion, HostPort: 18443}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"written_by": "v0.4.28"`) {
		t.Fatalf("saved route state missing the writer release: %s", raw)
	}
	loaded, err := loadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.WrittenBy != "v0.4.28" || loaded.Version != stateVersion {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}
}

func TestRouteStateVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct{ name, input, writer string }{
		{"older state", `{"version":0,"routes":[],"written_by":"v0.4.22"}`, "v0.4.22"},
		{"newer state", `{"version":2,"routes":[],"written_by":"v0.4.29"}`, "v0.4.29"},
		{"unrecorded writer", `{"version":2,"routes":[]}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "routes.json")
			if err := os.WriteFile(path, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := loadState(path)
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}
