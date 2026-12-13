package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func rotationWriterReleaseCredentials() ControlPlaneCredentials {
	return ControlPlaneCredentials{
		PostgresUser: "admin", PostgresPassword: "admin-pass",
		PostgresInternalUser: "postgres", PostgresInternalPassword: "internal-pass",
		PostgresReplicationUser: "repl", PostgresReplicationPass: "repl-pass",
		OpenBaoDBUser: "openbao", OpenBaoDBPassword: "openbao-pass",
	}
}

func TestControlPlaneRotationWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28-rc.1")

	dir := t.TempDir()
	files := Files{Env: filepath.Join(dir, "runtime.env"), Compose: filepath.Join(dir, "compose.yaml")}
	credentials := rotationWriterReleaseCredentials()
	if err := SaveControlPlaneCredentialRotation(files, ControlPlaneCredentialRotationState{
		Version: 1, Phase: ControlPlaneRotationPrepared, Previous: credentials, Next: credentials,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, controlPlaneCredentialRotationStateName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"written_by": "v0.4.28-rc.1"`) {
		t.Fatalf("saved rotation state missing the writer release: %s", raw)
	}
	loaded, found, err := LoadControlPlaneCredentialRotation(files)
	if err != nil || !found {
		t.Fatalf("load rotation state: found=%v err=%v", found, err)
	}
	if loaded.WrittenBy != "v0.4.28-rc.1" || loaded.Version != 1 {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}
}

func TestControlPlaneRotationVersionMismatchReportsWriterRelease(t *testing.T) {
	dir := t.TempDir()
	files := Files{Env: filepath.Join(dir, "runtime.env"), Compose: filepath.Join(dir, "compose.yaml")}
	path := filepath.Join(dir, controlPlaneCredentialRotationStateName)

	for _, test := range []struct{ name, input, writer string }{
		{"newer version", `{"version":2,"written_by":"v0.4.29"}`, "v0.4.29"},
		{"older version", `{"version":0,"written_by":"v0.4.22"}`, "v0.4.22"},
		{"unrecorded writer", `{"version":2}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := LoadControlPlaneCredentialRotation(files)
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}

func TestControlPlaneRotationSaveRejectsForeignVersionWithWriter(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28")

	files := Files{Env: filepath.Join(t.TempDir(), "runtime.env")}
	credentials := rotationWriterReleaseCredentials()
	err := SaveControlPlaneCredentialRotation(files, ControlPlaneCredentialRotationState{
		Version: 9, WrittenBy: "v0.4.29", Phase: ControlPlaneRotationPrepared, Previous: credentials, Next: credentials,
	})
	if !shared.IsVersionMismatch(err) {
		t.Fatalf("expected typed version mismatch, got %v", err)
	}
	if !strings.Contains(err.Error(), "writer release: v0.4.29") {
		t.Fatalf("missing release in %q", err.Error())
	}
}
