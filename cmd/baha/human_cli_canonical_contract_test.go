package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestCanonicalHumanCommandsAreDiscoverable(t *testing.T) {
	root := rootCommand()
	want := map[string]bool{
		"app": true, "env": true, "target": true, "context": true,
		"platform": true, "access": true, "system": true,
	}
	for _, cmd := range root.Children {
		if cmd == nil {
			continue
		}
		if !want[cmd.Name] {
			t.Errorf("unexpected or repeated top-level command %q", cmd.Name)
		}
		delete(want, cmd.Name)
	}
	for name := range want {
		t.Errorf("missing top-level command %q", name)
	}

	for _, path := range []string{
		"app setup new", "app setup init", "app setup register", "app setup destroy",
		"app up", "app down", "app status", "app open", "app setup inspect", "app list",
		"app plan", "app doctor", "app update", "app data backup", "app data restore",
		"app source", "app source init", "platform provider list", "platform stack list",
		"platform remote connect", "access tenant init", "system mcp serve",
	} {
		cmd := registeredCLICommand(root, strings.Fields(path))
		if cmd == nil || cmd.Run == nil {
			t.Errorf("public task %q has no callable command", path)
		}
	}
}

func TestCanonicalLogsCommandIsDiscoverable(t *testing.T) {
	root := rootCommand()
	if registeredCLICommand(root, []string{"logs"}) != nil {
		t.Fatal("retired root logs is still registered")
	}
	logs := registeredCLICommand(root, []string{"app", "logs"})
	if logs == nil || logs.Run == nil || logs.Summary == "" {
		t.Fatal("baha app logs must be callable and have a public purpose")
	}
	err := logs.Run(context.Background(), nil, io.Discard, io.Discard)
	if err == nil || strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("baha app logs did not report a resolution error: %v", err)
	}
}

func TestHumanCommandHelpAdvertisesSafeAlternatives(t *testing.T) {
	root := rootCommand()
	newApp := registeredCLICommand(root, []string{"app", "setup", "new"})
	if newApp == nil || !strings.Contains(newApp.Long, "guided setup requires an interactive terminal") {
		t.Fatal("creation wizard not explained")
	}
	doctor := registeredCLICommand(root, []string{"app", "doctor"})
	if doctor == nil || !strings.Contains(doctor.Usage, "--fix --yes") {
		t.Fatal("doctor repair not explicitly approved")
	}
}
