package metrics

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestRetainedPrometheusInventoryPreservesWorkloadOnlySources(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPrometheus), "shared")
	root, target := t.TempDir(), "isolated"
	app := application.New("metrics-owner", "dev", false, false, false)
	project := bhruntime.ApplicationProjectName(target, app.Name, app.Environment)
	source := observability.MetricsSource{
		ID: "prometheus:" + project, Provider: capability.ProviderPrometheus,
		Class: observability.SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: app.Name, Network: application.MetricsProviderNetworkName(app),
		Target: observability.RuntimeTarget(project, "workload"), Path: "/metrics", Scheme: "http",
		Verification: capability.ObservabilityVerifyNone,
	}
	if err := observability.Update(source); err != nil {
		t.Fatal(err)
	}
	files, err := EnsureProviderFilesWithRuntimeCAAt(t.Context(), serviceissuer.New(t), root, target, app, "")
	if err != nil {
		t.Fatal(err)
	}
	placement := capability.ProviderPlacement{Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor}
	if err := observability.Remove(source.ID); err != nil {
		t.Fatal(err)
	}
	definition, err := os.ReadFile(files.Compose)
	if err != nil || bytes.Contains(definition, []byte(source.Network)) {
		t.Fatalf("workload snapshot unexpectedly attached a scrape network: %v", err)
	}
	for _, legacy := range []bool{false, true} {
		if legacy {
			path := filepath.Join(files.Dir, "runtime-sources.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var snapshot map[string]json.RawMessage
			if err := json.Unmarshal(data, &snapshot); err != nil {
				t.Fatal(err)
			}
			delete(snapshot, "verification")
			data, err = json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, _, err := ExistingRuntimeInventoryAt(root, target, app, placement); err != nil {
			t.Fatalf("retained workload-only source (legacy=%t): %v", legacy, err)
		}
	}
}

func TestRetainedPrometheusInventorySurvivesOtherProviderSourceWithdrawal(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPrometheus), "shared")
	root := t.TempDir()
	m := application.WithMetricsSource(application.New("retained-source", "dev", false, false, false), "api", "api", 8080, "/metrics")
	source := observability.MetricsSource{ID: "tempo:retained", Provider: capability.ProviderTempo, Class: observability.SourcePlatformProvider, Scope: capability.ScopeShared, Network: "independent-trace-network", Target: "tempo:3200", Path: "/metrics"}
	if err := observability.Update(source); err != nil {
		t.Fatal(err)
	}
	files, err := EnsureProviderFilesWithRuntimeCAAt(t.Context(), serviceissuer.New(t), root, "isolated", m, "")
	if err != nil {
		t.Fatal(err)
	}
	placement := capability.ProviderPlacement{Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor}
	_, _, before, err := ExistingRuntimeInventoryAt(root, "isolated", m, placement)
	if err != nil {
		t.Fatal("original canonical Prometheus owner failed before source withdrawal", err)
	}
	definition, _ := os.ReadFile(files.Compose)
	credentials, _ := os.ReadFile(files.Env)
	if err := observability.Remove(source.ID); err != nil {
		t.Fatal(err)
	}
	_, _, after, err := ExistingRuntimeInventoryAt(root, "isolated", m, placement)
	if err != nil || len(after) != len(before) {
		t.Fatalf("retained canonical Prometheus owner became unverifiable after an independent provider withdrew: %v", err)
	}
	currentDefinition, _ := os.ReadFile(files.Compose)
	currentCredentials, _ := os.ReadFile(files.Env)
	if !bytes.Equal(definition, currentDefinition) || !bytes.Equal(credentials, currentCredentials) {
		t.Fatal("read-only inventory changed original runtime or authentication material")
	}
	snapshotPath := filepath.Join(files.Dir, "runtime-sources.json")
	original, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"project", "scope", "duplicate-source", "foreign-verification", "invalid-verification", "permissions", "symlink", "missing"} {
		t.Run(invalid, func(t *testing.T) {
			if err := os.Remove(snapshotPath); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.Remove(snapshotPath)
				if err := os.WriteFile(snapshotPath, original, 0600); err != nil {
					t.Fatal(err)
				}
			})
			var retained runtimeSourceSnapshot
			if err := json.Unmarshal(original, &retained); err != nil {
				t.Fatal(err)
			}
			switch invalid {
			case "project":
				retained.Project = "foreign-project"
			case "scope":
				retained.Scope = capability.ScopeExternal
			case "duplicate-source":
				retained.Sources = append(retained.Sources, retained.Sources[0])
			case "foreign-verification":
				retained.Verification["foreign-source"] = capability.ObservabilityVerifyNone
			case "invalid-verification":
				retained.Verification[source.ID] = "unknown"
			}
			data, err := json.Marshal(retained)
			if err != nil {
				t.Fatal(err)
			}
			if invalid == "symlink" {
				foreign := filepath.Join(t.TempDir(), "foreign-source.json")
				if err := os.WriteFile(foreign, original, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(foreign, snapshotPath); err != nil {
					t.Fatal(err)
				}
			} else if invalid != "missing" {
				mode := os.FileMode(0600)
				if invalid == "permissions" {
					mode = 0644
				}
				if err := os.WriteFile(snapshotPath, data, mode); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, _, err := ExistingRuntimeInventoryAt(root, "isolated", m, placement); err == nil {
				t.Fatal("damaged retained authority or unverifiable legacy owner accepted")
			}
		})
	}
	if err := os.WriteFile(files.Compose, append(definition, []byte("\n# foreign definition\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ExistingRuntimeInventoryAt(root, "isolated", m, placement); err == nil {
		t.Fatal("altered runtime definition accepted after source withdrawal")
	}
}
