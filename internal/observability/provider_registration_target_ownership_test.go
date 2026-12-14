package observability

import (
	"os"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

func TestRegisterProviderSignalsRequiresOwnershipOfTheSelectedRuntimeProject(t *testing.T) {
	tests := []struct {
		name      string
		owner     ProviderSignalRuntimeOwner
		target    string
		wantError string
	}{
		{
			name:   "same verified project",
			owner:  ProviderSignalRuntimeOwner{Application: "app-a", Project: "team-core"},
			target: RuntimeTarget("team-core", "postgres"),
		},
		{
			name:      "missing proof",
			target:    RuntimeTarget("team-core", "postgres"),
			wantError: "ownership evidence",
		},
		{
			name:      "different project",
			owner:     ProviderSignalRuntimeOwner{Application: "app-a", Project: "team-core"},
			target:    RuntimeTarget("another-core", "postgres"),
			wantError: "does not match",
		},
		{
			name:      "different owner",
			owner:     ProviderSignalRuntimeOwner{Application: "app-b", Project: "team-core"},
			target:    RuntimeTarget("team-core", "postgres"),
			wantError: "does not match",
		},
		{
			name:      "malformed target",
			owner:     ProviderSignalRuntimeOwner{Application: "app-a", Project: "team-core"},
			target:    "runtime://team-core",
			wantError: "malformed",
		},
		{
			name:      "empty target",
			owner:     ProviderSignalRuntimeOwner{Application: "app-a", Project: "team-core"},
			wantError: "requires target",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
			err := RegisterProviderSignals(ProviderSignalRegistration{
				ID:               "postgres:app-a",
				Descriptor:       capability.PostgreSQLIntegration,
				Class:            SourceApplicationProvider,
				Scope:            capability.ScopeApplication,
				OwnerApplication: "app-a",
				Enabled:          map[SignalKind]bool{SignalLogs: true},
				Signals:          map[string]ProviderSignalRuntime{"logs": {Target: tt.target}},
				RuntimeOwner:     tt.owner,
			})
			if tt.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
				path, err := registryPath()
				if err != nil {
					t.Fatal(err)
				}
				sources, err := read(path)
				if err != nil || len(sources) != 1 || sources[0].Target != tt.target {
					t.Fatalf("verified target was not stored: %+v, %v", sources, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("want error containing %q, got %v", tt.wantError, err)
			}
			path, err := registryPath()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("rejected registration touched the signal registry: %v", err)
			}
		})
	}
}
