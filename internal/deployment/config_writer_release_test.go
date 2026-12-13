package deployment

import (
	"os"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestConfigWriterReleaseRoundTrip(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28-rc.2")

	config := Config{Version: ConfigVersion, WrittenBy: "v0.4.21"}
	if err := config.Save(); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if saved.WrittenBy != "v0.4.28-rc.2" || saved.Version != ConfigVersion {
		t.Fatalf("unexpected saved metadata: schema %d, writer %q", saved.Version, saved.WrittenBy)
	}

	shared.SetWriterRelease("dev")
	if err := saved.Save(); err != nil {
		t.Fatal(err)
	}
	path, err := ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "written_by") {
		t.Fatalf("unknown build inherited the previous writer: %s", raw)
	}
}

func TestConfigVersionMismatchReportsWriterRelease(t *testing.T) {
	legacy, err := decodeConfig([]byte("version: 1\n"))
	if err != nil || legacy.WrittenBy != "" {
		t.Fatalf("legacy version 1 config must load with no writer: %v", err)
	}

	for _, test := range []struct {
		name, input, writer string
	}{
		{"newer version", "version: 2\nwritten_by: v0.4.29\n", "v0.4.29"},
		{"older version", "version: 0\nwritten_by: v0.4.22\n", "v0.4.22"},
		{"unknown legacy writer", "version: 2\n", "unrecorded"},
		{"unusable writer", "version: 2\nwritten_by: invalid-build\n", "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := decodeConfig([]byte(test.input))
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			classified := machine.Classify(err)
			if classified.Code != machine.ErrorValidationFailed || classified.Next == "" {
				t.Fatalf("expected version error classification, got %+v", classified)
			}
			if !strings.Contains(classified.Message, "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", classified.Message)
			}
		})
	}
}
