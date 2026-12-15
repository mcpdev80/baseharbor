package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConfigVersionTwoStatusSurfacesVersionErrorNotSizeLimit is the 0428-351
// hard-case. With a `version: 2` config.yaml in the resolved config root,
// `baha status` must surface the state-version error itself — the direction and
// next-action — and never the unrelated repository-inspection budget error
// ("size limit exceeded"), which the config wall would otherwise degrade into.
func TestConfigVersionTwoStatusSurfacesVersionErrorNotSizeLimit(t *testing.T) {
	configRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configRoot, "baseharbor"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configRoot, "baseharbor", "config.yaml")
	if err := os.WriteFile(configPath, []byte("version: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	t.Setenv("BASEHARBOR_TARGET", "")

	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	err := rootCommand().Execute(context.Background(), []string{"app", "status"}, out, errOut)

	// The command seam returns the error; the CLI boundary formats it the same
	// way as main, so render it before asserting on the visible text.
	if err != nil {
		formatCLIErrorVerbose(errOut, err, false)
	}

	if err == nil {
		t.Fatal("baha status with version:2 config must fail closed on the version gate")
	}
	combined := strings.Join([]string{out.String(), errOut.String()}, "\n")

	// The version problem itself must be visible.
	if !strings.Contains(combined, "version 2") {
		t.Fatalf("status must surface the version problem, got:\n%s", combined)
	}
	// The misleading repository-inspection verdict must NOT leak through.
	if strings.Contains(strings.ToLower(combined), "size limit exceeded") {
		t.Fatalf("status must not surface the repository-inspection size-limit error, got:\n%s", combined)
	}
	// The direction must be stated so the operator knows what to do next.
	if !strings.Contains(combined, "newer BaseHarbor") {
		t.Fatalf("status must state the mismatch direction, got:\n%s", combined)
	}
}
