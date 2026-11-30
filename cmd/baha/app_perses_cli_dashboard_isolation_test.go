package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/deployment"
)

// TestBahaStatusDatabaseDashboardsOwnTheirTargetIsolation guards the fix for the
// cmd/baha package test-isolation defect: two dashboard probes resolve the
// target from the process-default BaseHarbor config and never isolate XDG.
// A sibling cmd/baha test that cfg.Save()s a config without an XDG_CONFIG_HOME
// override leaves a default_target on the ambient path, so a later dashboard
// run fails closed with 'target "..." is not configured'.
//
// This regression isolates a private HOME, seeds an ambient config with a
// non-local default_target (exactly the poison shape that makes ResolveTarget
// fail closed), and asserts the dashboard probe still surfaces the
// database_dashboards face because it owns its target isolation. The ambient
// config is verified reachable first, so a passing test proves the probe did
// not inherit the poisoned default_target.
func TestBahaStatusDatabaseDashboardsOwnTheirTargetIsolation(t *testing.T) {
	// Private HOME so the seeded ambient config never touches real state.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Chdir(home)

	seeded := filepath.Join(home, ".config", "baseharbor", "config.yaml")
	// Pin XDG_CONFIG_HOME to the private config root so ConfigPath() resolves to
	// our seeded ambient config (os.UserHomeDir() ignores HOME on Linux).
	// Also pin BASEHARBOR_STATE_DIR to an empty temp dir so the state-root
	// override does not redirect ConfigPath() to <state>/config/config.yaml.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	if err := os.MkdirAll(filepath.Dir(seeded), 0o700); err != nil {
		t.Fatal(err)
	}
	// A real v1 config whose default_target resolves to a registered target
	// whose Access.Reference is non-local (unreachable) — exactly the shape that
	// makes ResolveTarget fail closed with 'not configured'.
	const poisoned = `apiVersion: baseharbor.config/v1
version: 1
default_target: company-dev
access:
  company-postgres:
    provider: external
    reference: company-postgres
targets:
  company-dev:
    runtime:
      provider: docker
    access:
      reference: company-postgres
    scope: shared
`
	if err := os.WriteFile(seeded, []byte(poisoned), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(seeded) })

	// Verify the ambient config is what effectiveTarget() would read: a config
	// exists at the ambient path (the poison is reachable).
	ambientPath, perr := deployment.ConfigPath()
	if perr != nil {
		t.Fatalf("ambient ConfigPath: %v", perr)
	}
	if _, statErr := os.Stat(ambientPath); statErr != nil {
		t.Fatalf("ambient config path %q not reachable: %v", ambientPath, statErr)
	}

	ctx := t.Context()
	report := persesProbeAppReport(t, ctx, true)
	if report.DatabaseDashboards == nil {
		t.Fatal("status JSON must expose the database_dashboards face")
	}
	for _, key := range []string{"postgresql-targets", "mongodb-targets"} {
		if _, ok := report.DatabaseDashboards[key]; !ok {
			t.Fatalf("database_dashboards must expose %q explicitly", key)
		}
	}
}
