package hosttrust

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestHostTrustStateWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28")

	dir := t.TempDir()
	if err := saveState(dir, State{Version: stateVersion}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "host-trust.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"written_by": "v0.4.28"`) {
		t.Fatalf("saved state missing the writer release: %s", raw)
	}
	loaded, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.WrittenBy != "v0.4.28" || loaded.Version != stateVersion {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}
}

func TestHostTrustVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct{ name, input, writer string }{
		{"older state", `{"version":0,"written_by":"v0.4.22"}`, "v0.4.22"},
		{"newer state", `{"version":2,"written_by":"v0.4.29"}`, "v0.4.29"},
		{"unrecorded writer", `{"version":2}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "host-trust.json"), []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := loadState(dir)
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}
