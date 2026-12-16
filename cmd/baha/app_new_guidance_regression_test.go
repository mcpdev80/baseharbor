package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

func TestAppNewNameNormalizationIsVisibleAndRejectsNavigationWords(t *testing.T) {
	var output bytes.Buffer
	name, err := normalizeAppNewWizardName("My App!!", &output)
	if err != nil {
		t.Fatal(err)
	}
	if name != "my-app" {
		t.Fatalf("normalized name = %q, want my-app", name)
	}
	if !strings.Contains(output.String(), "Application name normalized:") ||
		!strings.Contains(output.String(), "\"My App!!\"") ||
		!strings.Contains(output.String(), "\"my-app\"") {
		t.Fatalf("normalization was silent: %q", output.String())
	}
	for _, reserved := range []string{"cancel", "CANCEL", "back", "exit", "quit"} {
		output.Reset()
		if _, err := normalizeAppNewWizardName(reserved, &output); err == nil {
			t.Fatalf("reserved wizard name %q accepted", reserved)
		}
		if output.Len() != 0 {
			t.Fatalf("rejected name %q emitted success output: %s", reserved, output.String())
		}
	}
}

func TestAppNewGeneratedProfileCanBeReused(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	newApp := func(name string, stackArgs ...string) (development.StackProfile, error) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		args := append([]string{"app", "setup", "new", name, "--directory", root, "-o", "json"}, stackArgs...)
		err := runWithIO(t.Context(), args, &out, &diagnostics)
		if err != nil {
			return development.StackProfile{}, err
		}
		var result struct {
			Profile development.StackProfile `json:"profile"`
		}
		err = json.Unmarshal(out.Bytes(), &result)
		return result.Profile, err
	}
	first, err := newApp("first", "--stack", "go")
	if err != nil {
		t.Fatal(err)
	}
	second, err := newApp("second", "--stack-profile", first.Metadata.Name)
	if err != nil || second.Metadata.Name != "generated/go" || len(second.Components) != 1 || second.Components[0].Adapter != "development/go" {
		t.Fatalf("reported profile %q produced %+v with error %v", first.Metadata.Name, second, err)
	}

	for _, tt := range []struct {
		name string
		args []string
		next string
	}{
		{name: "unknown", args: []string{"--stack-profile", "missing-profile"}, next: "baha platform stack list"},
		{name: "invalid-stack", args: []string{"--stack", "made-up"}, next: "baha platform stack list"},
		{name: "first", args: []string{"--stack", "go"}, next: "empty directory"},
	} {
		before, readErr := os.ReadFile(filepath.Join(root, "first", "baseharbor.yaml"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		_, err := newApp(tt.name, tt.args...)
		problem := machine.Classify(classifyMachineCLIError(err))
		if problem == nil || problem.Code != machine.ErrorValidationFailed || !strings.Contains(problem.Next, tt.next) {
			t.Errorf("scaffolding %q returned %v, classified as %+v", tt.name, err, problem)
		}
		after, readErr := os.ReadFile(filepath.Join(root, "first", "baseharbor.yaml"))
		if readErr != nil || !bytes.Equal(before, after) {
			t.Fatalf("failed scaffold changed the existing project: %v", readErr)
		}
	}
}

func TestAppNewCreateOnlyShowsExplicitInitAndUpSteps(t *testing.T) {
	var output bytes.Buffer
	printAppNewNextSteps(&output, "/tmp/example-project")
	s := output.String()
	for _, expected := range []string{
		"Next: cd /tmp/example-project",
		"Next: baha app setup init --quick",
		"Next: baha app up",
	} {
		if !strings.Contains(s, expected) {
			t.Fatalf("missing create-only step %q in %q", expected, s)
		}
	}
	if strings.Index(s, "baha app setup init --quick") > strings.Index(s, "Next: baha app up") {
		t.Fatalf("up suggested before init: %q", s)
	}
}
