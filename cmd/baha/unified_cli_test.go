package main

import (
	"slices"
	"strings"
	"testing"
)

func TestUnifiedCLIRoutesPreserveLegacyAuthority(t *testing.T) {
	root := rootCommand()
	for _, route := range unifiedCLIRoutes {
		t.Run(route.path, func(t *testing.T) {
			path := strings.Fields(route.path)
			command := registeredCLICommand(root, path)
			if command == nil || !strings.Contains(command.Usage, "baha "+route.path) {
				t.Fatalf("canonical route has no matching help: %+v", command)
			}
			original := strings.Fields(route.legacy)
			args := append(slices.Clone(path), "--", "preserve this argument")
			want := append(original, "--", "preserve this argument")
			if normalized := legacyCLIArguments(root, args); !slices.Equal(normalized, want) {
				t.Fatalf("authority invocation = %v, want %v", normalized, want)
			}
		})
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
