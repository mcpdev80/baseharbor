package serviceaccess

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestManagedPKIStateWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.27")

	dir := t.TempDir()
	policy, err := Resolve("dev", "test-http-client", AuthenticationNative)
	if err != nil {
		t.Fatal(err)
	}
	issuer := newTestIssuer(t)
	if _, err := EnsureTLSMaterial(context.Background(), issuer, policy, dir, "localhost", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	issued, err := readManagedPKIState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if issued.WrittenBy != "v0.4.27" || issued.Version != 2 {
		t.Fatalf("unexpected issued metadata: schema %d, writer %q", issued.Version, issued.WrittenBy)
	}

	// A retained trust overlap is retired by the release that performs it,
	// and that rewrite re-stamps the state file.
	shared.SetWriterRelease("0.4.28")
	issued.TrustOverlap = true
	data, err := json.MarshalIndent(issued, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RetireTLSOverlap(context.Background(), issuer, policy, dir); err != nil {
		t.Fatal(err)
	}
	retired, err := readManagedPKIState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if retired.WrittenBy != "v0.4.28" || retired.TrustOverlap {
		t.Fatalf("retirement did not re-stamp the state: writer %q, overlap %v", retired.WrittenBy, retired.TrustOverlap)
	}
}

func TestManagedPKIStateVersionMismatchReportsWriterRelease(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	for _, test := range []struct{ name, input, writer string }{
		{"older state", `{"version":1,"written_by":"v0.4.22"}`, "v0.4.22"},
		{"newer state", `{"version":3,"written_by":"v0.4.29"}`, "v0.4.29"},
		{"unrecorded writer", `{"version":3}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(statePath, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := readManagedPKIState(statePath)
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
			if _, err := InspectLifecycle(dir); !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch from lifecycle, got %v", err)
			} else if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in lifecycle %q", err.Error())
			}
		})
	}
}
