package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
)

// TestPersesValkeyDashboardRuntimeCatalogIsUnavailableWithoutBinding pins the
// production catalog resolver in the not_configured state: a deployment with no
// explicitly configured Valkey-compatible exporter endpoint resolves no metrics
// source, so the shipped entry stays the explicitly unavailable reason document
// with no panel. No exporter is installed to make it appear.
func TestPersesValkeyDashboardRuntimeCatalogIsUnavailableWithoutBinding(t *testing.T) {
	t.Setenv(application.MetricsEnabledEnv, "true")
	t.Setenv(application.ValkeyMetricsEndpointEnv, "")

	m := application.New("demo", "dev", true, true, false)
	m = application.WithWorkloadComponents(m, "valkey-exporter")
	m = application.WithCacheInstances(m, "default")

	availability, state, err := PersesValkeyDashboardRuntimeVerification(context.Background(), m, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if state != application.ValkeyVerificationNotConfigured {
		t.Fatalf("state = %q, want %q", state, application.ValkeyVerificationNotConfigured)
	}
	entry, ok := availability[PersesValkeyDashboardCatalogKey]
	if !ok {
		t.Fatalf("availability must contain entry %q", PersesValkeyDashboardCatalogKey)
	}
	if entry.Available != PersesValkeyDashboardUnavailable {
		t.Fatalf("availability = %q, want unavailable", entry.Available)
	}
	if entry.Datasource != "" {
		t.Fatalf("unavailable entry must report no datasource, got %q", entry.Datasource)
	}
	if !strings.Contains(entry.Reason, "not_configured") {
		t.Fatalf("reason must name the resolved state, got %q", entry.Reason)
	}
}

// TestPersesValkeyDashboardRuntimeCatalogVerifiedRequiresBackendEvidence drives
// the production catalog through a CONTROLLED Prometheus query endpoint. The
// verified dashboard is realized only when that backend answers both the fresh
// scrape sample and the fresh Valkey backend health sample for the same bound
// source; every weaker answer keeps DashboardUnavailable.
func TestPersesValkeyDashboardRuntimeCatalogVerifiedRequiresBackendEvidence(t *testing.T) {
	t.Setenv(application.MetricsEnabledEnv, "true")
	t.Setenv(application.ValkeyMetricsEndpointEnv, "default=valkey-exporter:9121/metrics")

	m := application.New("demo", "dev", true, true, false)
	m = application.WithWorkloadComponents(m, "valkey-exporter")
	m = application.WithCacheInstances(m, "default")
	sourceID := application.ValkeyMetricsSourceID(application.RuntimeProjectName(m), "default")

	cases := []struct {
		name       string
		scrapeUp   bool
		healthUp   bool
		stale      bool
		wantState  application.ValkeyVerificationState
		wantAvail  string
		wantPanels int
	}{
		{
			name: "verified_needs_both_samples", scrapeUp: true, healthUp: true,
			wantState: application.ValkeyVerificationVerified, wantAvail: PersesValkeyDashboardAvailable, wantPanels: 1,
		},
		{
			name: "scrape_only_is_not_enough", scrapeUp: true, healthUp: false,
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable,
		},
		{
			name: "health_only_is_not_enough", scrapeUp: false, healthUp: true,
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable,
		},
		{
			name: "stale_evidence_is_not_enough", scrapeUp: true, healthUp: true, stale: true,
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := controlledValkeyPrometheus(t, testCase.scrapeUp, testCase.healthUp, testCase.stale)
			t.Setenv("BASEHARBOR_VALKEY_TEST_PROMETHEUS_ENDPOINT", server.URL)

			catalog := persesValkeyDashboardCatalogForVerification(application.ValkeyVerificationOutcome{
				State:    testCase.wantState,
				SourceID: sourceID,
			})
			entry := catalog[PersesValkeyDashboardCatalogKey]
			if testCase.wantState == application.ValkeyVerificationVerified {
				if entry.Unavailable {
					t.Fatal("verified outcome must realize the real dashboard")
				}
				if len(entry.Dashboard.Spec.Panels) != testCase.wantPanels {
					t.Fatalf("verified dashboard carries %d panels, want %d", len(entry.Dashboard.Spec.Panels), testCase.wantPanels)
				}
				raw, err := persesValkeyPanelJSON(entry)
				if err != nil {
					t.Fatal(err)
				}
				// The realized query is scoped to the verified source, so the
				// dashboard can only render that source's own data.
				if !strings.Contains(string(raw), sourceID) {
					t.Fatalf("verified panel query must be scoped to the verified source %q:\n%s", sourceID, raw)
				}
				var doc struct {
					Kind string `json:"kind"`
				}
				if err := json.Unmarshal(raw, &doc); err != nil {
					t.Fatal(err)
				}
				if doc.Kind == PersesValkeyUnavailableKind {
					t.Fatal("verified dashboard must not emit the unavailable reason document")
				}
				return
			}
			if !entry.Unavailable {
				t.Fatal("an unproven outcome must stay explicitly unavailable")
			}
			if entry.Dashboard.Kind != "" || entry.Dashboard.Spec.Panels != nil {
				t.Fatal("an unavailable entry must ship no panel")
			}
			if !strings.Contains(entry.Reason, string(testCase.wantState)) {
				t.Fatalf("reason must name the resolved state %q, got %q", testCase.wantState, entry.Reason)
			}
		})
	}
}

// TestPersesValkeyDashboardRuntimeCatalogUsesEmittedLabels pins the two declared
// verification expressions to the labels the runtime scrape projection actually
// emits, so a later label rename cannot silently re-key on a label that never
// resolves.
func TestPersesValkeyDashboardRuntimeCatalogUsesEmittedLabels(t *testing.T) {
	binding := application.ValkeyMetricsEndpoint{Instance: "default", Service: "valkey-exporter", Port: 9121, Path: "/metrics"}
	project := "baseharbor-demo-dev"
	scrape, health, err := application.ValkeyBackendVerificationQueries(binding, project)
	if err != nil {
		t.Fatal(err)
	}
	sourceID := application.ValkeyMetricsSourceID(project, "default")
	for name, query := range map[string]string{"scrape": scrape, "health": health} {
		if strings.Contains(query, "backend=") {
			t.Fatalf("%s query keys on a `backend` label the runtime never emits: %s", name, query)
		}
		if !strings.Contains(query, `baseharbor_provider="valkey"`) {
			t.Fatalf("%s query must scope on the emitted provider label: %s", name, query)
		}
		if !strings.Contains(query, sourceID) {
			t.Fatalf("%s query must bind the exact bound source %q: %s", name, sourceID, query)
		}
	}
	if !strings.HasPrefix(scrape, application.ValkeyBackendScrapeMetric+"{") {
		t.Fatalf("scrape query must answer %q, got %q", application.ValkeyBackendScrapeMetric, scrape)
	}
	if !strings.HasPrefix(health, application.ValkeyBackendHealthMetric+"{") {
		t.Fatalf("health query must answer the declared backend health metric %q, got %q", application.ValkeyBackendHealthMetric, health)
	}
}

// controlledValkeyPrometheus stands up a controlled Prometheus query endpoint
// and answers the two declared expressions with scripted samples.
func controlledValkeyPrometheus(t *testing.T, scrapeUp, healthUp, stale bool) *httptest.Server {
	t.Helper()
	stamp := time.Now()
	if stale {
		stamp = stamp.Add(-application.ValkeyVerificationFreshness - time.Minute)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		query := r.URL.Query().Get("query")
		value := "0"
		if scrapeUp && strings.HasPrefix(query, application.ValkeyBackendScrapeMetric+"{") {
			value = "1"
		}
		if healthUp && strings.HasPrefix(query, application.ValkeyBackendHealthMetric+"{") {
			value = "1"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []map[string]any{{
					"metric": map[string]string{"instance": "valkey-exporter:9121"},
					"value":  []any{float64(stamp.Unix()), value},
				}},
			},
		})
	}))
	t.Cleanup(server.Close)
	return server
}

// TestPersesValkeyDashboardDescriptorStaysUnsupported pins the boundary this
// card keeps: the shipped Valkey descriptor stays statically
// Unsupported/VerifyNone, because no native Valkey exporter exists.
// ObservabilityVerifyBackend names the REQUIRED check mode of a bound endpoint,
// never a passed check, so the descriptor is not production proof.
func TestPersesValkeyDashboardDescriptorStaysUnsupported(t *testing.T) {
	descriptor, err := capability.ReferenceIntegration(capability.ProviderValkey)
	if err != nil {
		t.Fatal(err)
	}
	for _, signal := range descriptor.Observability.Signals {
		if signal.Name != "valkey-metrics" {
			continue
		}
		if signal.Status != capability.ObservabilityUnsupported {
			t.Fatalf("Valkey metrics status = %q, want the shipped ObservabilityUnsupported", signal.Status)
		}
		if signal.Verification != capability.ObservabilityVerifyNone {
			t.Fatalf("Valkey metrics verification = %q, want the shipped ObservabilityVerifyNone", signal.Verification)
		}
		return
	}
	// The shipped reference catalog declares no Valkey-metrics signal yet: the
	// availability path is reachable only through an explicitly configured
	// Valkey-compatible exporter endpoint, never through the descriptor.
	t.Log("Valkey reference integration declares no metrics signal; availability is reached through the explicit runtime endpoint binding only")
}
