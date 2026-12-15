package main

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
)

func TestCompletionEnvironmentValues(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	definition := deployment.TargetDefinition{
		Runtime: deployment.RuntimeDefinition{Provider: "docker"},
		Access:  deployment.TargetAccess{Reference: "local"},
	}
	cfg := deployment.Config{
		Version:       deployment.ConfigVersion,
		DefaultTarget: "primary",
		Access: map[string]deployment.AccessDefinition{
			"local": {Provider: "local", Reference: "local"},
		},
		Targets: map[string]deployment.TargetDefinition{"primary": definition, "secondary": definition},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for target, environments := range map[string][]string{
		"primary":   {"review-blue", "review-green"},
		"secondary": {"staging"},
	} {
		for _, environment := range environments {
			if _, err := deployment.CreateEnvironment(target, environment); err != nil {
				t.Fatal(err)
			}
		}
	}
	configPath, err := deployment.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}

	root := rootCommand()
	if got := completeCommandLine(t.Context(), root, []string{"app", "up", "-e", ""}); len(got) != 0 {
		t.Fatalf("an ambiguous state root yielded environment candidates: %v", got)
	}
	if err := writePersistedTarget("primary"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		words []string
		want  []string
	}{
		{words: []string{"app", "up", "-e", ""}, want: []string{"review-blue", "review-green"}},
		{words: []string{"app", "up", "-e", "review-g"}, want: []string{"review-green"}},
		{words: []string{"app", "up", "-t", "secondary", "-e", ""}, want: []string{"staging"}},
		{words: []string{"app", "up", "--target=unknown", "--environment", ""}},
	} {
		var got []string
		for _, candidate := range completeCommandLine(t.Context(), root, tc.words) {
			got = append(got, candidate.Value)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("completion for %v = %v, want %v", tc.words, got, tc.want)
		}
	}
	after, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("completion changed the Target configuration: %v", err)
	}
}

func TestCompletionHidesInternalCommand(t *testing.T) {
	root := rootCommand()
	candidates := completeCommandLine(t.Context(), root, []string{""})
	for _, candidate := range candidates {
		if candidate.Value == "__complete" {
			t.Fatal("internal completion command leaked into user completion")
		}
	}
}

func TestCompletionCommandGeneratesSupportedShells(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		var out bytes.Buffer
		command := completionCommand(rootCommand())
		if err := command.Run(context.Background(), []string{shell}, &out, &out); err != nil {
			t.Fatalf("%s completion: %v", shell, err)
		}
		if !strings.Contains(out.String(), "baha") {
			t.Fatalf("%s completion output does not reference baha: %q", shell, out.String())
		}
	}
}

func TestGlobalOutputOptions(t *testing.T) {
	filtered, opts, _, err := extractGlobalOutputOptions([]string{"--quiet", "--no-color", "app", "status"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.Quiet || !opts.NoColor || opts.Verbose {
		t.Fatalf("unexpected options: %+v", opts)
	}
	if strings.Join(filtered, " ") != "app status" {
		t.Fatalf("unexpected forwarded args: %v", filtered)
	}

	if _, _, _, err := extractGlobalOutputOptions([]string{"--quiet", "--verbose", "app", "status"}); err == nil {
		t.Fatal("quiet + verbose must fail")
	}
}

func TestCompletionIncludesConfiguredApplicationsReadOnly(t *testing.T) {
	store := application.Store{Root: t.TempDir()}
	if _, err := store.Create(application.New("mailflow", "dev", true, false, false)); err != nil {
		t.Fatal(err)
	}
	candidates := completeCommandLine(t.Context(), rootCommand(), []string{"app", "status", "mail"}, store)
	found := false
	for _, candidate := range candidates {
		if candidate.Value == "mailflow" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("configured application missing from completion: %#v", candidates)
	}
}

func TestGlobalOutputOptionsPreserveCommandVersionOption(t *testing.T) {
	filtered, opts, _, err := extractGlobalOutputOptions([]string{"--plain", "--no-input", "system", "update", "--version", "0.4.28"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(filtered, " ") != "system update --version 0.4.28" || !opts.Plain || !opts.NonInteractive {
		t.Fatalf("filtered=%v opts=%+v", filtered, opts)
	}
}

func TestBashCompletionUsesCurrentCursorWord(t *testing.T) {
	script := bashCompletionScript()
	for _, wanted := range []string{
		"COMP_CWORD",
		"COMP_WORDS[@]:1:COMP_CWORD-1",
		"COMP_WORDS[COMP_CWORD]",
		"command baha system shell __complete",
	} {
		if !strings.Contains(script, wanted) {
			t.Fatalf("bash completion script missing %q:\n%s", wanted, script)
		}
	}
}

func TestCompletionAfterSubcommandSpaceReturnsChildren(t *testing.T) {
	root := rootCommand()
	candidates := completeCommandLine(t.Context(), root, []string{"app", ""}, application.Store{Root: t.TempDir()})
	values := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		values[candidate.Value] = true
	}
	for _, wanted := range []string{"setup", "data", "source", "status", "doctor", "up"} {
		if !values[wanted] {
			t.Fatalf("completion after 'baha app ' missing %q: %#v", wanted, candidates)
		}
	}
}
