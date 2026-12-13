package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
)

// Production Valkey backend verification (card 0428-183).
//
// This file is the production half of the Valkey availability path: it resolves
// the deployment's explicitly configured Valkey-compatible exporter endpoint
// from the normal runtime configuration, asks the configured Prometheus backend
// for the two required samples, and hands the real verdict to the Perses Valkey
// catalog. Nothing here fabricates a status: the catalog's verified branch runs
// only on this resolved evidence.
//
// The shipped ValkeyIntegration descriptor stays ObservabilityUnsupported /
// ObservabilityVerifyNone (0428-182), because no native Valkey exporter exists.
// ObservabilityVerifyBackend names the REQUIRED check mode of a bound endpoint,
// never a passed check, so the descriptor is not production proof and is no
// longer treated as one here.

// PersesValkeyDashboardRuntimeVerification is the production Valkey
// availability resolver. It resolves the explicitly configured Valkey metrics
// source of m's runtime configuration, queries the materialized Prometheus
// datasource for the fresh scrape and backend health samples of that same
// source, and returns the catalog verdict plus the resolved state.
//
// not_configured and configured_unverified both return the explicitly
// unavailable entry with a concrete reason and no panel; only verified
// returns the real dashboard with a runnable query scoped to the verified
// source and target.
func PersesValkeyDashboardRuntimeVerification(ctx context.Context, m application.Manifest, dataDir, namespace string) (map[string]PersesValkeyDashboardAvailabilityEntry, application.ValkeyVerificationState, error) {
	outcome, err := application.VerifyValkeyMetricsBackend(ctx, m, application.RuntimeProjectName(m), application.ValkeyMetricsEndpointBindingsForExport(m), queryValkeyBackendSamples(m, dataDir, namespace))
	if err != nil {
		return nil, "", err
	}
	catalog := persesValkeyDashboardCatalogForVerification(outcome)
	availability := make(map[string]PersesValkeyDashboardAvailabilityEntry, len(catalog))
	for key, entry := range catalog {
		avail := PersesValkeyDashboardAvailable
		if entry.Unavailable {
			avail = PersesValkeyDashboardUnavailable
		}
		availability[key] = PersesValkeyDashboardAvailabilityEntry{
			Key:        key,
			Backend:    entry.Backend,
			Available:  avail,
			Datasource: entry.Datasource,
			Reason:     entry.Reason,
		}
	}
	return availability, outcome.State, nil
}

// persesValkeyDashboardCatalogForVerification builds the shipped Valkey catalog
// from the resolved backend-verification outcome. Only the verified outcome
// realizes the real dashboard; every other state keeps the explicit unavailable
// reason document and names its concrete state.
func persesValkeyDashboardCatalogForVerification(outcome application.ValkeyVerificationOutcome) map[string]PersesValkeyPanelCatalogEntry {
	if outcome.State != application.ValkeyVerificationVerified {
		return map[string]PersesValkeyPanelCatalogEntry{
			PersesValkeyDashboardCatalogKey: {
				Key:         PersesValkeyDashboardCatalogKey,
				Backend:     "valkey",
				Unavailable: true,
				Reason:      persesValkeyUnavailableReasonForState(outcome),
			},
		}
	}
	return map[string]PersesValkeyPanelCatalogEntry{
		PersesValkeyDashboardCatalogKey: {
			Key:            PersesValkeyDashboardCatalogKey,
			Backend:        "valkey",
			Datasource:     PersesValkeyDatasourcePrometheus,
			DatasourceName: "valkey",
			Dashboard:      persesValkeyDashboardForSource(outcome.SourceID),
		},
	}
}

// persesValkeyUnavailableReasonForState names the resolved state and its
// concrete reason, so an operator sees whether nothing is configured or a
// configured source lacks fresh, matching evidence.
func persesValkeyUnavailableReasonForState(outcome application.ValkeyVerificationOutcome) string {
	state := string(outcome.State)
	if state == "" {
		state = string(application.ValkeyVerificationNotConfigured)
	}
	reason := strings.TrimSpace(outcome.Reason)
	if reason == "" {
		reason = "no backend-query evidence for the bound Valkey metrics source"
	}
	return fmt.Sprintf("Valkey dashboard state %s: %s (no exporter is installed by BaseHarbor)", state, reason)
}

// queryValkeyBackendSamples builds the real Prometheus query path for one
// deployment's materialized datasource. It resolves the provider endpoint and
// its authenticated client exactly like the status probe path, then answers each
// expression through the configured backend.
func queryValkeyBackendSamples(m application.Manifest, dataDir, namespace string) application.ValkeyMetricsSourceQuery {
	return func(ctx context.Context, query string) ([]application.ValkeyVerificationSample, error) {
		files, endpoint, err := persesPrometheusDatasourceEndpointAt(m, dataDir, namespace)
		if err != nil {
			return nil, err
		}
		client, err := providerHTTPClient(m, files)
		if err != nil {
			return nil, err
		}
		return queryPrometheusSamples(ctx, client, endpoint, query)
	}
}

// queryPrometheusSamples answers one instant query against the configured
// Prometheus backend and returns its vector samples with their own timestamps.
func queryPrometheusSamples(ctx context.Context, client *http.Client, endpoint, query string) ([]application.ValkeyVerificationSample, error) {
	values := url.Values{"query": []string{query}}
	target := strings.TrimRight(endpoint, "/") + "/api/v1/query?" + values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("Prometheus query returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	if payload.Status != "success" {
		return nil, errors.New("Prometheus query did not succeed")
	}
	out := make([]application.ValkeyVerificationSample, 0, len(payload.Data.Result))
	for _, result := range payload.Data.Result {
		if len(result.Value) != 2 {
			continue
		}
		value, ok := result.Value[1].(string)
		if !ok {
			continue
		}
		seconds, ok := result.Value[0].(float64)
		if !ok {
			continue
		}
		out = append(out, application.ValkeyVerificationSample{
			Value:     value,
			Timestamp: time.Unix(int64(seconds), 0),
			Metric:    result.Metric,
		})
	}
	return out, nil
}

// persesValkeyDashboardForSource realizes the verified dashboard resource for
// one verified source. Its panel carries a runnable Prometheus query scoped to
// that exact source, so the dashboard can only render the data of the source
// whose evidence promoted it.
func persesValkeyDashboardForSource(sourceID string) PersesValkeyDashboard {
	dashboard := persesValkeyDashboard()
	panel := dashboard.Spec.Panels["valkey-up"]
	if len(panel.Spec.Queries) == 1 {
		query := &panel.Spec.Queries[0].Spec
		if query.Datasource != nil {
			query.Spec = mustJSONPersesValkey(map[string]string{"query": persesValkeyVerifiedQueryForSource(sourceID)})
		}
	}
	dashboard.Spec.Panels["valkey-up"] = panel
	return dashboard
}

// persesValkeyVerifiedQueryForSource is the verified panel's PromQL expression:
// the Valkey provider up-signal of exactly this verified source. It keys on the
// labels the runtime emits for a provider-class target (job,
// baseharbor_provider, baseharbor_source) and never on a `backend` label.
func persesValkeyVerifiedQueryForSource(sourceID string) string {
	return fmt.Sprintf(`up{job="baseharbor-providers",baseharbor_provider=%q,baseharbor_source=%q}`,
		string(capability.ProviderValkey), strings.TrimSpace(sourceID))
}
