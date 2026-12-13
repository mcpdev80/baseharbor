package exposure

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestExposureStateWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28-rc.2")

	m := application.New("owned", "dev", false, false, false)
	m.Workload.Components = []string{"web"}
	m = application.WithHTTPExposure(m, "public", "web", 8080, "http")
	runtime := application.RuntimeFilesFor(application.Store{Root: t.TempDir()}, m)
	deployment := Deployment{Hostname: "example.test", TLSMode: "existing", TLSDir: t.TempDir()}

	driver := NewDriver(structCompose{}, m, runtime, deployment)
	binding := capability.Binding{Workload: "service/web"}
	binding.HTTPExposure = &capability.HTTPExposureBinding{Service: "web", TargetPort: 8080, Protocol: "http", Visibility: "public"}
	resource := capability.Resource{Kind: capability.ExposureHTTP, Name: "public"}
	if err := driver.Preflight(context.Background(), resource, binding); err != nil {
		t.Fatal(err)
	}
	if _, _, err := driver.ensureFiles(); err != nil {
		t.Fatal(err)
	}

	statePath := FilesFor(runtime).State
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"written_by": "v0.4.28-rc.2"`) {
		t.Fatalf("saved exposure state missing the writer release: %s", raw)
	}
	loaded, _, err := Load(runtime)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.WrittenBy != "v0.4.28-rc.2" || loaded.Version != stateVersion {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}
}

func TestExposureVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct{ name, input, writer string }{
		{"older state", `{"version":0,"project":"p","network":"n","host":"h","routes":[],"written_by":"v0.4.22"}`, "v0.4.22"},
		{"newer state", `{"version":2,"project":"p","network":"n","host":"h","routes":[],"written_by":"v0.4.29"}`, "v0.4.29"},
		{"unrecorded writer", `{"version":2,"project":"p","network":"n","host":"h","routes":[]}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime := application.RuntimeFilesFor(application.Store{Root: t.TempDir()}, application.New("owned", "dev", false, false, false))
			statePath := FilesFor(runtime).State
			if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(statePath, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := Load(runtime)
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}
