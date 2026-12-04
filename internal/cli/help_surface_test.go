package cli

import (
	"bytes"
	"strings"
	"sync"
	"testing"
)

// TestCLIHelpSurfaceWalksTheRealCommandTree locks the shared golden helper
// itself: the visible tree, hidden nodes, duplicate registrations, both help
// routes and stable ordering must behave as the cmd/baha golden guard expects.
func TestCLIHelpSurfaceWalksTheRealCommandTree(t *testing.T) {
	hidden := &Command{Name: "secret", Hidden: true, Summary: "hidden surface"}
	app := &Command{Name: "app", Summary: "Manage apps", Children: []*Command{
		{Name: "status", Summary: "Show application status"},
		{Name: "create", Summary: "Create an application", Aliases: []string{"add"}},
		hidden,
	}}
	root := &Command{Name: "baha", Usage: "baha <command>", Children: []*Command{app, {Name: "status", Summary: "Show status"}}}
	surface := root.HelpSurface()
	var got []string
	for _, entry := range surface {
		got = append(got, entry.Path)
	}
	want := []string{"baha", "baha app", "baha app create", "baha app status", "baha status"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("unexpected help surface paths: %v", got)
	}
	for _, entry := range surface {
		if entry.Text == "" {
			t.Fatalf("empty rendering for %s", entry.Path)
		}
	}
	if !strings.Contains(surface[1].Text, "Show application status") {
		t.Fatalf("child listing must render the real application status summary: %s", surface[1].Text)
	}
	for _, entry := range surface {
		if strings.Contains(entry.Text, hidden.Summary) {
			t.Fatalf("hidden command summary must not appear in any rendering: %s", entry.Text)
		}
	}
	// Every route reported by the shared surface must print the exact rendering.
	for _, entry := range surface {
		for _, route := range entry.Invocations {
			var out bytes.Buffer
			if err := root.Execute(t.Context(), route, &out, &out); err != nil {
				t.Fatalf("help route %v failed: %v", route, err)
			}
			if out.String() != entry.Text {
				t.Fatalf("help route %v differs from the rendered surface:\n--- got ---\n%s\n--- want ---\n%s",
					route, out.String(), entry.Text)
			}
		}
	}
	// An alias invocation is the canonical command, not a second golden entry.
	var aliased bytes.Buffer
	if err := root.Execute(t.Context(), []string{"app", "add", "--help"}, &aliased, &aliased); err != nil {
		t.Fatalf("alias help failed: %v", err)
	}
	if aliased.String() != surface[2].Text {
		t.Fatalf("alias help must print the canonical rendering:\n--- got ---\n%s\n--- want ---\n%s", aliased.String(), surface[2].Text)
	}
}

func TestCLIHelpSurfaceIsStableUnderRepeatedWalks(t *testing.T) {
	root := &Command{Name: "baha", Children: []*Command{{Name: "app", Children: []*Command{{Name: "status", Summary: "s"}}}}}
	first := root.HelpSurface()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			again := root.HelpSurface()
			if len(again) != len(first) {
				t.Errorf("surface size changed: %d vs %d", len(again), len(first))
			}
			for index := range again {
				if again[index].Path != first[index].Path || again[index].Text != first[index].Text {
					t.Errorf("surface entry %s differs between walks", first[index].Path)
				}
			}
		}()
	}
	wg.Wait()
}

func TestCLIHelpSurfaceSkipsChildShadowedByEarlierAlias(t *testing.T) {
	first := &Command{Name: "first", Aliases: []string{"shadow"}, Summary: "first command"}
	helpCommand := &Command{Name: "help", Summary: "reserved command name"}
	shadowed := &Command{Name: "shadow", Summary: "unreachable command",
		Children: []*Command{{Name: "nested", Summary: "also unreachable"}}}
	root := &Command{Name: "baha", Children: []*Command{first, shadowed, helpCommand}}
	surface := root.HelpSurface()
	paths := make(map[string]HelpSurfaceEntry, len(surface))
	for _, entry := range surface {
		paths[entry.Path] = entry
	}
	if _, ok := paths["baha shadow"]; ok {
		t.Fatal("shadowed child must not create a help page under the alias route")
	}
	if _, ok := paths["baha shadow nested"]; ok {
		t.Fatal("children of a shadowed command must not create reachable help pages")
	}
	reservedHelpEntry, ok := paths["baha help"]
	if !ok || len(reservedHelpEntry.Invocations) != 1 ||
		strings.Join(reservedHelpEntry.Invocations[0], " ") != "help help" {
		t.Fatal("reserved help command must expose only its actual help-path route")
	}
	firstEntry, ok := paths["baha first"]
	if !ok {
		t.Fatal("first command must remain in the help surface")
	}
	var out bytes.Buffer
	if err := root.Execute(t.Context(), []string{"shadow", "--help"}, &out, &out); err != nil {
		t.Fatalf("first-match alias route failed: %v", err)
	}
	if out.String() != firstEntry.Text {
		t.Fatalf("alias route must render the first matching command:\n--- got ---\n%s\n--- want ---\n%s",
			out.String(), firstEntry.Text)
	}
}
