//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/mcpdev80/baseharbor/internal/deployment"
)

func TestEnvWizardTerminalCreateAndRenameConsent(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "local")
	t.Setenv("BASEHARBOR_ENVIRONMENT", "")
	terminal := func(t *testing.T, input string) context.Context {
		t.Helper()
		master, slave, err := pty.Open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = slave.Close()
			_ = master.Close()
		})
		if _, err := master.WriteString(input); err != nil {
			t.Fatal(err)
		}
		return withApplicationInput(testOperatorContext(t.Context()), slave)
	}
	var output, diagnostics bytes.Buffer
	if err := envWizardNew(terminal(t, "preview\n"), nil, &output, &diagnostics); err != nil {
		t.Fatalf("guided create: %v", err)
	}
	if !strings.Contains(output.String(), "Environment name") {
		t.Fatal("guided create skipped the name prompt")
	}
	before, err := deployment.ReadEnvironment("local", "preview")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("empty confirmation keeps the current environment", func(t *testing.T) {
		output.Reset()
		if err := envWizardEdit(terminal(t, "next\n\n"), []string{"preview"}, &output, &diagnostics); err == nil {
			t.Fatal("rename accepted an empty confirmation")
		}
		if _, err := deployment.ReadEnvironment("local", "next"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cancelled rename changed its destination: %v", err)
		}
		if current, err := deployment.ReadEnvironment("local", "preview"); err != nil || current.Identity != before.Identity {
			t.Fatalf("cancelled rename changed its source: %v", err)
		}
	})
	t.Run("affirmative confirmation preserves the identity", func(t *testing.T) {
		output.Reset()
		if err := envWizardEdit(terminal(t, "next\nyes\n"), []string{"preview"}, &output, &diagnostics); err != nil {
			t.Fatalf("guided rename: %v", err)
		}
		if current, err := deployment.ReadEnvironment("local", "next"); err != nil || current.Identity != before.Identity {
			t.Fatalf("confirmed rename did not preserve the source identity: %v", err)
		}
		if _, err := deployment.ReadEnvironment("local", "preview"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("confirmed rename left the old name resolvable: %v", err)
		}
	})
}
