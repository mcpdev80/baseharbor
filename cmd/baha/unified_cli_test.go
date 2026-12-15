package main

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/cli"
)

func TestUnifiedCLIRoutesPreserveLegacyAuthority(t *testing.T) {
	root := rootCommand()
	var groups []string
	for _, child := range root.Children {
		groups = append(groups, child.Name)
	}
	slices.Sort(groups)
	if want := []string{"access", "app", "context", "env", "platform", "system", "target"}; !slices.Equal(groups, want) {
		t.Fatalf("public command groups = %v, want %v", groups, want)
	}
	for _, route := range unifiedCLIRoutes {
		t.Run(route.path, func(t *testing.T) {
			path := strings.Fields(route.path)
			command := registeredCLICommand(root, path)
			if command == nil || !strings.Contains(command.Usage, "baha "+route.path) {
				t.Fatalf("canonical route has no matching help: %+v", command)
			}
			original := strings.Fields(route.legacy)
			if old := registeredCLICommand(root, original); old != nil {
				t.Fatalf("obsolete route %s remains registered", route.legacy)
			}
			oldJSONArgs := append(slices.Clone(original), "-o", "json")
			if err := root.Execute(t.Context(), oldJSONArgs, io.Discard, io.Discard); cli.ExitCode(err) != 2 {
				t.Fatalf("obsolete JSON invocation %s did not fail as usage: %v", route.legacy, err)
			}
			args := append(slices.Clone(path), "--", "preserve this argument")
			want := append(original, "--", "preserve this argument")
			if normalized := legacyCLIArguments(root, args); !slices.Equal(normalized, want) {
				t.Fatalf("authority invocation = %v, want %v", normalized, want)
			}
		})
	}
	for _, obsolete := range [][]string{
		{"target", "new", "unused", "--provider", "docker"},
		{"access", "--assign", "unused"},
		{"platform", "destroy", "--all"},
		{"platform", "local", "up", "--control-plane-only"},
		{"app", "workspace", "init"},
		{"app", "source", "show"},
		{"app", "source", "paths"},
		{"app", "setup", "destroy", "--full-reset"},
	} {
		if err := root.Execute(t.Context(), obsolete, io.Discard, io.Discard); cli.ExitCode(err) != 2 {
			t.Fatalf("retired option was accepted: %v: %v", obsolete, err)
		}
	}
	if operation := cliLocalWorkloadOperation(legacyCLIArguments(root, []string{"app", "setup", "init", "--quick"})); operation != "app.adopt" {
		t.Fatalf("canonical quick adoption lost its local authorization identity: %q", operation)
	}
	t.Setenv(providerChangeConsentEnv, `{"plan_id":"fixture","first":true,"second":true,"delete_data":true}`)
	for _, args := range [][]string{{"system", "mcp", "serve"}, {"platform", "local", "serve"}} {
		ctx := localCLIProviderConsentContext(t.Context(), legacyCLIArguments(root, args))
		consent, err := invocationProviderChangeConsent(ctx)
		if err != nil || consent != nil {
			t.Fatalf("canonical server path %v inherited ambient CLI consent: %v", args, err)
		}
	}
	invite := []string{"access", "user", "invite"}
	if got := legacyCLIArguments(root, invite); !slices.Equal(got, invite) {
		t.Fatalf("dedicated user invitation inherited an unrelated legacy path: %v", got)
	}
}
