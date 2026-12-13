package metrics

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// The tests in this file drive the PRODUCTION Valkey availability resolver end
// to end (card 0428-183): PersesValkeyDashboardRuntimeVerification ->
// queryValkeyBackendSamples -> persesPrometheusDatasourceEndpointAt ->
// providerHTTPClient -> queryPrometheusSamples, against a controlled
// Prometheus-shaped HTTPS endpoint that stands in for the materialized
// provider's management gateway. No verdict, state enum or status is injected
// into the catalog: every resolved state is the answer of the real endpoint
// binding plus the real backend-query answer for that same bound source.

// valkeyEndpointScript scripts what one controlled Prometheus endpoint answers
// for the two declared verification expressions.
type valkeyEndpointScript struct {
	scrapeUp    bool
	healthUp    bool
	stale       bool
	wrongSource bool
	fail        bool
}

// valkeyEndpointRecorder records what the controlled endpoint was asked.
type valkeyEndpointRecorder struct {
	mu    sync.Mutex
	asked []string
	value string
}

func (r *valkeyEndpointRecorder) record(query, value string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, query)
	r.value = value
}

func (r *valkeyEndpointRecorder) snapshot() ([]string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asked...), r.value
}

// valkeySourceLabelFromQuery extracts the baseharbor_source value the query
// bound, so the controlled endpoint echoes exactly the source it was asked for.
func valkeySourceLabelFromQuery(query string) (string, bool) {
	const marker = `baseharbor_source="`
	idx := strings.Index(query, marker)
	if idx < 0 {
		return "", false
	}
	rest := query[idx+len(marker):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

// valkeyEndpointHarness is the materialized provider plus the live controlled
// endpoint the production query path resolves through, and the record of what
// the endpoint was actually asked.
type valkeyEndpointHarness struct {
	sourceID string
	rec      *valkeyEndpointRecorder
}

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

// TestPersesValkeyDashboardRuntimeVerificationResolvesEveryState drives the
// production resolver and the real query path through all three card states
// with a controlled Prometheus HTTP(S) endpoint. The verified dashboard is
// realized only when that backend answers both the fresh scrape sample and the
// fresh Valkey backend health sample for the same bound source; every weaker
// answer, failure, or stale/mismatched sample stays explicitly unavailable.
func TestPersesValkeyDashboardRuntimeVerificationResolvesEveryState(t *testing.T) {
	cases := []struct {
		name      string
		script    valkeyEndpointScript
		wantState application.ValkeyVerificationState
		wantAvail string
	}{
		{name: "verified_needs_both_fresh_samples", script: valkeyEndpointScript{scrapeUp: true, healthUp: true},
			wantState: application.ValkeyVerificationVerified, wantAvail: PersesValkeyDashboardAvailable},
		{name: "scrape_only_is_not_enough", script: valkeyEndpointScript{scrapeUp: true, healthUp: false},
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable},
		{name: "health_only_is_not_enough", script: valkeyEndpointScript{scrapeUp: false, healthUp: true},
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable},
		{name: "stale_evidence_is_not_enough", script: valkeyEndpointScript{scrapeUp: true, healthUp: true, stale: true},
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable},
		{name: "mismatched_source_labels_are_not_enough", script: valkeyEndpointScript{scrapeUp: true, healthUp: true, wrongSource: true},
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable},
		{name: "backend_failure_is_not_enough", script: valkeyEndpointScript{fail: true},
			wantState: application.ValkeyVerificationConfiguredUnverified, wantAvail: PersesValkeyDashboardUnavailable},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			m := valkeyRuntimeManifest(t)
			harness := startValkeyPrometheusFixture(t, m, testCase.script)

			availability, state, err := PersesValkeyDashboardRuntimeVerification(context.Background(), m, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if state != testCase.wantState {
				t.Fatalf("state = %q, want %q", state, testCase.wantState)
			}
			entry, ok := availability[PersesValkeyDashboardCatalogKey]
			if !ok {
				t.Fatalf("availability must contain entry %q", PersesValkeyDashboardCatalogKey)
			}
			if entry.Available != testCase.wantAvail {
				t.Fatalf("availability = %q, want %q (state %q)", entry.Available, testCase.wantAvail, state)
			}

			if testCase.wantState == application.ValkeyVerificationVerified {
				// The verified result must come only from the actual query samples
				// the controlled endpoint answered, never from an injected enum: the
				// datasource is the real Prometheus source and the endpoint was
				// really asked for both declared expressions scoped to this source.
				if entry.Datasource != PersesValkeyDatasourcePrometheus {
					t.Fatalf("verified datasource = %q, want %q", entry.Datasource, PersesValkeyDatasourcePrometheus)
				}
				harness.assertVerifiedQueries(t)
				return
			}

			// An unproven outcome stays explicitly unavailable: no datasource, and
			// the reason names the resolved state.
			if entry.Datasource != "" {
				t.Fatalf("unavailable entry must report no datasource, got %q", entry.Datasource)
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

// TestPersesValkeyDashboardRuntimeVerificationMutantPredicateRevertedThroughResolver
// proves the production catalog/resolver path is not vacuous: with one complete
// binding and both fresh, matching samples the real resolver MUST report the
// verified state and realize the real dashboard. A change that reverts the
// verification predicate to always-unavailable fails here, through the actual
// query path (PersesValkeyDashboardRuntimeVerification -> queryPrometheusSamples).
func TestPersesValkeyDashboardRuntimeVerificationMutantPredicateRevertedThroughResolver(t *testing.T) {
	m := valkeyRuntimeManifest(t)
	startValkeyPrometheusFixture(t, m, valkeyEndpointScript{scrapeUp: true, healthUp: true})

	availability, state, err := PersesValkeyDashboardRuntimeVerification(context.Background(), m, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if state != application.ValkeyVerificationVerified {
		t.Fatalf("a fully proven source must report verified through the real resolver; the availability predicate was reverted (state %q)", state)
	}
	entry := availability[PersesValkeyDashboardCatalogKey]
	if entry.Available != PersesValkeyDashboardAvailable {
		t.Fatalf("availability = %q, want available", entry.Available)
	}
	if entry.Datasource != PersesValkeyDatasourcePrometheus {
		t.Fatalf("verified datasource = %q, want %q", entry.Datasource, PersesValkeyDatasourcePrometheus)
	}
}

// TestPersesValkeyDashboardRuntimeVerificationMutantAvailabilityForcedThroughResolver
// proves the reverse direction through the production resolver: forcing the
// availability branch without real evidence must not be reachable. Every
// unproven shape stays configured_unverified or not_configured, so a change
// that force-opens the availability branch fails here.
func TestPersesValkeyDashboardRuntimeVerificationMutantAvailabilityForcedThroughResolver(t *testing.T) {
	// No binding at all: nothing may be verified, even against a fully answering
	// endpoint.
	t.Run("no_binding_without_provider", func(t *testing.T) {
		t.Setenv(application.MetricsEnabledEnv, "true")
		t.Setenv(application.ValkeyMetricsEndpointEnv, "")
		t.Setenv(application.ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))
		m := application.New("demo", "dev", true, true, false)
		m = application.WithWorkloadComponents(m, "valkey-exporter")
		m = application.WithCacheInstances(m, "default")
		// A materialized provider exists, so the only thing that can stop the
		// resolver is the missing binding, never a dead query path.
		startValkeyPrometheusFixture(t, m, valkeyEndpointScript{scrapeUp: true, healthUp: true})

		availability, state, err := PersesValkeyDashboardRuntimeVerification(context.Background(), m, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if state != application.ValkeyVerificationNotConfigured {
			t.Fatalf("state = %q, want %q without a configured source", state, application.ValkeyVerificationNotConfigured)
		}
		if entry := availability[PersesValkeyDashboardCatalogKey]; entry.Available != PersesValkeyDashboardUnavailable {
			t.Fatalf("availability = %q, want unavailable without a configured source", entry.Available)
		}
	})

	// A binding whose instance this deployment does not select configures
	// nothing: an endpoint guessed from a foreign instance is never evidence,
	// even against a fully answering endpoint.
	t.Run("foreign_instance_is_not_evidence", func(t *testing.T) {
		t.Setenv(application.MetricsEnabledEnv, "true")
		t.Setenv(application.ValkeyMetricsEndpointEnv, "other=valkey-exporter:9121/metrics")
		t.Setenv(application.ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))
		m := application.New("demo", "dev", true, true, false)
		m = application.WithWorkloadComponents(m, "valkey-exporter")
		m = application.WithCacheInstances(m, "default")
		startValkeyPrometheusFixture(t, m, valkeyEndpointScript{scrapeUp: true, healthUp: true})

		availability, state, err := PersesValkeyDashboardRuntimeVerification(context.Background(), m, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if state != application.ValkeyVerificationNotConfigured {
			t.Fatalf("state = %q, want %q for an unselected instance", state, application.ValkeyVerificationNotConfigured)
		}
		if entry := availability[PersesValkeyDashboardCatalogKey]; entry.Available != PersesValkeyDashboardUnavailable {
			t.Fatalf("availability = %q, want unavailable for an unselected instance", entry.Available)
		}
	})

	// A bound source whose backend answers neither fresh sample stays
	// configured_unverified even though the query path is fully live.
	t.Run("bound_without_fresh_samples", func(t *testing.T) {
		m := valkeyRuntimeManifest(t)
		startValkeyPrometheusFixture(t, m, valkeyEndpointScript{scrapeUp: false, healthUp: false})

		availability, state, err := PersesValkeyDashboardRuntimeVerification(context.Background(), m, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if state != application.ValkeyVerificationConfiguredUnverified {
			t.Fatalf("state = %q, want %q without fresh samples", state, application.ValkeyVerificationConfiguredUnverified)
		}
		if entry := availability[PersesValkeyDashboardCatalogKey]; entry.Available != PersesValkeyDashboardUnavailable {
			t.Fatalf("availability = %q, want unavailable without fresh samples", entry.Available)
		}
	})
}

// valkeyRuntimeManifest builds the application whose runtime configuration
// binds exactly one Valkey-compatible exporter endpoint to one selected
// instance, with metrics collection enabled.
func valkeyRuntimeManifest(t *testing.T) application.Manifest {
	t.Helper()
	t.Setenv(application.MetricsEnabledEnv, "true")
	t.Setenv(application.ValkeyMetricsEndpointEnv, "default=valkey-exporter:9121/metrics")
	// An application-scoped Valkey placement is the shape a bound exporter
	// endpoint belongs to; the shared placement selects no application instance
	// endpoint (the UsesSharedValkey symmetry the resolver enforces).
	t.Setenv(application.ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))
	m := application.New("demo", "dev", true, true, false)
	m = application.WithWorkloadComponents(m, "valkey-exporter")
	m = application.WithCacheInstances(m, "default")
	return m
}

// assertVerifiedQueries proves the verified state was earned through the real
// query path: the endpoint must have been asked for both declared verification
// expressions, each bound to this exact source, and answered with fresh up=1.
func (h *valkeyEndpointHarness) assertVerifiedQueries(t *testing.T) {
	t.Helper()
	asked, pantry := h.rec.snapshot()
	if len(asked) == 0 {
		t.Fatal("the verified state must be earned through real backend queries, but the endpoint was never asked")
	}
	sawScrape, sawHealth := false, false
	for _, query := range asked {
		if !strings.Contains(query, h.sourceID) {
			t.Fatalf("verified query must be scoped to the verified source %q, got %q", h.sourceID, query)
		}
		if strings.HasPrefix(query, application.ValkeyBackendScrapeMetric+"{") {
			sawScrape = true
		}
		if strings.HasPrefix(query, application.ValkeyBackendHealthMetric+"{") {
			sawHealth = true
		}
	}
	if !sawScrape {
		t.Fatalf("the verified state must query the scrape expression, asked = %v", asked)
	}
	if !sawHealth {
		t.Fatalf("the verified state must query the backend health expression, asked = %v", asked)
	}
	if pantry != "1" {
		t.Fatalf("the verified answer must be a fresh up=1 sample, got %q", pantry)
	}
}

// startValkeyPrometheusFixture materializes a canonical Prometheus provider for
// m under an isolated state directory with a reconciled service-access
// identity, starts a controlled HTTPS endpoint carrying the gateway's server
// certificate, and pins the endpoint's published port into the provider
// runtime.env so ProviderEndpoint resolves to it. The production resolver then
// reaches queryPrometheusSamples over the real management TLS boundary.
func startValkeyPrometheusFixture(t *testing.T, m application.Manifest, script valkeyEndpointScript) *valkeyEndpointHarness {
	t.Helper()
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	project := application.RuntimeProjectName(m)
	sourceID := application.ValkeyMetricsSourceID(project, "default")

	// The real provider HTTP client needs a resolvable service-access identity
	// under the provider dir (service-access/pki). Reconcile the production
	// prometheus-access gateway for this placement.
	issuer := serviceissuer.New(t)
	policy, err := serviceaccess.Resolve(m.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatalf("resolve prometheus service-access policy: %v", err)
	}
	policy.ServerName = "prometheus"
	placement, err := PlacementFor(m)
	if err != nil {
		t.Fatalf("placement: %v", err)
	}
	gatewayFiles, err := serviceaccess.EnsureHTTPGateway(t.Context(), issuer, policy,
		placement.Dir, prometheusAccessSpec())
	if err != nil {
		t.Fatalf("reconcile prometheus-access gateway: %v", err)
	}

	// A controlled HTTPS endpoint stands in for the materialized provider's
	// management gateway. It answers the two declared verification expressions
	// with scripted samples and records every query that lands on it.
	rec := &valkeyEndpointRecorder{value: "0"}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query().Get("query")
		value := "0"
		switch {
		case script.fail:
			w.WriteHeader(http.StatusInternalServerError)
			return
		case script.scrapeUp && strings.HasPrefix(query, application.ValkeyBackendScrapeMetric+"{"):
			value = "1"
		case script.healthUp && strings.HasPrefix(query, application.ValkeyBackendHealthMetric+"{"):
			value = "1"
		}
		stamp := time.Now()
		if script.stale {
			stamp = stamp.Add(-application.ValkeyVerificationFreshness - time.Minute)
		}
		// The controlled endpoint echoes the source label the query asked for, so a
		// correct answer carries the bound source and a mismatched one carries a
		// foreign source. The freshness predicate must reject the mismatched one.
		metric := map[string]string{"instance": "valkey-exporter:9121"}
		if id, ok := valkeySourceLabelFromQuery(query); ok {
			metric["baseharbor_source"] = id
		}
		if script.wrongSource {
			metric["baseharbor_source"] = application.ValkeyMetricsSourceID(project, "other")
		}
		rec.record(query, value)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []map[string]any{{
					"metric": metric,
					"value":  []any{float64(stamp.Unix()), value},
				}},
			},
		})
	}))
	serverPair, err := tls.LoadX509KeyPair(gatewayFiles.Material.ServerCertificate, gatewayFiles.Material.ServerKey)
	if err != nil {
		t.Fatal(err)
	}
	trust, err := os.ReadFile(gatewayFiles.Material.CA)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(trust) {
		t.Fatal("provider CA rejected")
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{serverPair}, ClientCAs: pool, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)

	// Materialize the canonical provider with the listener's published port so
	// ProviderEndpoint resolves to it, then write the runtime.env the resolver
	// reads. This is the same shape the production deploy path writes.
	files, err := writePrometheusProviderFiles(t, placement)
	if err != nil {
		t.Fatal(err)
	}
	writeProviderEnv(t, files, "BASEHARBOR_PROMETHEUS_PORT="+strconv.Itoa(endpointPort(t, server.URL))+"\n")

	return &valkeyEndpointHarness{
		sourceID: sourceID,
		rec:      rec,
	}
}
