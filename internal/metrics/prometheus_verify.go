package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

func waitReady(ctx context.Context, client *http.Client, endpoint string) error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var last error
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/-/ready", nil)
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			last = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			if last == nil {
				last = ctx.Err()
			}
			return last
		case <-ticker.C:
		}
	}
}

func prometheusTargetDiagnostic(ctx context.Context, client *http.Client, endpoint string, app application.Manifest, source string) string {
	target := strings.TrimRight(endpoint, "/") + "/api/v1/targets?state=active"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			ActiveTargets []struct {
				Labels    map[string]string `json:"labels"`
				Health    string            `json:"health"`
				LastError string            `json:"lastError"`
			} `json:"activeTargets"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil || payload.Status != "success" {
		return ""
	}
	for _, active := range payload.Data.ActiveTargets {
		if active.Labels["baseharbor_application"] != app.Name ||
			active.Labels["baseharbor_environment"] != app.Environment ||
			active.Labels["baseharbor_source"] != source {
			continue
		}
		if strings.TrimSpace(active.LastError) != "" {
			return fmt.Sprintf("target health=%s last_error=%s", active.Health, active.LastError)
		}
		return fmt.Sprintf("target health=%s but no up=1 sample was observed", active.Health)
	}
	return "Prometheus has no active target matching the application metrics binding"
}

func VerifyProviderSources(ctx context.Context, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return VerifyProviderSourcesAt(ctx, m, dataDir, "")
}

func VerifyProviderSourcesAt(ctx context.Context, m application.Manifest, dataDir, namespace string) error {
	return verifyProviderSourcesAt(ctx, m, dataDir, namespace, queryUp)
}

// CompositionStateError is an informational result, not a hard failure. It is
// returned by verifyProviderSourcesAt when the Prometheus provider composition
// has one or more provider sources but a zero effective scrape-target count
// (every source is Verification == ObservabilityVerifyNone). It carries the
// operator-facing state string so the operator sees the null-target reason
// instead of silent nil, without turning the documented expected-zero state
// into a convergence error.
type CompositionStateError struct {
	state string
}

func (e *CompositionStateError) Error() string {
	return "metrics provider composition: " + e.state
}

// State returns the operator-facing composition state string.
func (e *CompositionStateError) State() string {
	return e.state
}

// ProviderSourcesCompositionState returns the observable state of the Prometheus
// provider composition for m (see ProviderCompositionState). It surfaces the
// effective scrape target count even when it is zero because every provider
// source is Verification=none, so the operator sees an explicit state instead
// of silence. It never fails closed on that expected zero count.
func ProviderSourcesCompositionState(ctx context.Context, m application.Manifest, dataDir, namespace string) (string, error) {
	policy, err := application.MetricsPolicy(m)
	if err != nil {
		return "", err
	}
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderPrometheus)
	if err != nil {
		return "", err
	}
	allowedApplications := []string{m.Name}
	if placement.Scope == capability.ScopeShared {
		if files, fileErr := ExistingProviderFilesAt(dataDir, namespace, m); fileErr == nil {
			if registrations, regErr := readRegistrations(files.Registrations); regErr == nil {
				allowedApplications = allowedApplications[:0]
				for _, registration := range registrations {
					allowedApplications = append(allowedApplications, registration.Application)
				}
			}
		}
	}
	sources, err := observability.ListMetrics(
		placement,
		allowedApplications,
		policy.Collect[application.MetricsSourceApplicationProvider],
		policy.Collect[application.MetricsSourcePlatformProvider],
		m.Environment,
	)
	if err != nil {
		return "", err
	}
	return ProviderCompositionState(sources), nil
}

func verifyProviderSourcesAt(ctx context.Context, m application.Manifest, dataDir, namespace string, queryProvider func(context.Context, *http.Client, string, string) (bool, error)) error {
	policy, err := application.MetricsPolicy(m)
	if err != nil {
		return err
	}
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderPrometheus)
	if err != nil {
		return err
	}
	allowedApplications := []string{m.Name}
	if placement.Scope == capability.ScopeShared {
		if files, fileErr := ExistingProviderFilesAt(dataDir, namespace, m); fileErr == nil {
			if registrations, regErr := readRegistrations(files.Registrations); regErr == nil {
				allowedApplications = allowedApplications[:0]
				for _, registration := range registrations {
					allowedApplications = append(allowedApplications, registration.Application)
				}
			}
		}
	}
	sources, err := observability.ListMetrics(
		placement,
		allowedApplications,
		policy.Collect[application.MetricsSourceApplicationProvider],
		policy.Collect[application.MetricsSourcePlatformProvider],
		m.Environment,
	)
	if err != nil {
		return err
	}
	var applicationSources []observability.MetricsSource
	if policy.Collect[application.MetricsSourceApplication] {
		applicationSources, err = observability.ListApplicationMetrics(placement, allowedApplications, m.Environment)
		if err != nil {
			return err
		}
	}
	if len(sources) == 0 && len(applicationSources) == 0 {
		return nil
	}
	// hunt-918 befund 6 counter: if there are provider sources but the
	// composition has zero effective scrape targets and there are no
	// application sources to verify, surface the explicit null-target state to
	// the operator instead of returning silent nil. The verification:none skips
	// above remain correct; this only makes the expected-zero count visible.
	if len(sources) > 0 && len(applicationSources) == 0 && EffectiveProviderTargetCount(sources) == 0 {
		return &CompositionStateError{state: ProviderCompositionState(sources)}
	}
	files, err := ExistingProviderFilesAt(dataDir, namespace, m)
	if err != nil {
		return err
	}
	endpoint, err := ProviderEndpoint(files)
	if err != nil {
		return err
	}
	client, err := providerHTTPClient(m, files)
	if err != nil {
		return err
	}
	applicationSourcePrefix := observability.ApplicationMetricsSourceID(m.Name, m.Environment, "")
	for _, source := range applicationSources {
		if source.Verification == capability.ObservabilityVerifyNone {
			continue
		}
		if !strings.HasPrefix(source.ID, applicationSourcePrefix) {
			continue
		}
		name := strings.TrimPrefix(source.ID, applicationSourcePrefix)
		query := fmt.Sprintf("up{job=\"baseharbor-applications\",baseharbor_application=%q,baseharbor_environment=%q,baseharbor_source=%q}", m.Name, m.Environment, name)
		if err := waitForMetricsSource(ctx, client, endpoint, query, source.ID, "application", queryProvider); err != nil {
			return err
		}
	}
	for _, source := range sources {
		if source.Verification == capability.ObservabilityVerifyNone {
			continue
		}
		query := fmt.Sprintf("up{baseharbor_provider=%q,baseharbor_source=%q}", string(source.Provider), source.ID)
		if err := waitForMetricsSource(ctx, client, endpoint, query, source.ID, "provider", queryProvider); err != nil {
			return err
		}
	}
	return nil
}

func waitForMetricsSource(ctx context.Context, client *http.Client, endpoint, query, sourceID, sourceKind string, queryProvider func(context.Context, *http.Client, string, string) (bool, error)) error {
	sourceCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var last error
	for {
		ok, err := queryProvider(sourceCtx, client, endpoint, query)
		if err == nil && ok {
			return nil
		}
		if err != nil {
			last = err
		} else {
			last = errors.New(sourceKind + " target has not produced an up=1 sample yet")
		}
		select {
		case <-sourceCtx.Done():
			return fmt.Errorf("verify %s metrics %s: %w", sourceKind, sourceID, last)
		case <-ticker.C:
		}
	}
}

func prometheusAccessEnvironment(m application.Manifest, registrations []sourceRegistration) string {
	managed := !isDevelopmentEnvironment(m.Environment)
	for _, registration := range registrations {
		if !isDevelopmentEnvironment(registration.Environment) {
			managed = true
			break
		}
	}
	if managed {
		return "prod"
	}
	return "dev"
}

func isDevelopmentEnvironment(environment string) bool {
	switch strings.ToLower(strings.TrimSpace(environment)) {
	case "dev", "development":
		return true
	default:
		return false
	}
}

// DevelopmentBrowserTLS delegates only the transport credential. Prometheus
// still authenticates every browser request with its native Basic Auth.
func DevelopmentBrowserTLS(m application.Manifest, files ProviderFiles, scope capability.ProviderScope) (serviceaccess.TLSMaterial, error) {
	var registrations []sourceRegistration
	if scope == capability.ScopeShared {
		var err error
		registrations, err = readRegistrations(files.Registrations)
		if err != nil {
			return serviceaccess.TLSMaterial{}, fmt.Errorf("read Prometheus browser route registrations: %w", err)
		}
	}
	if !m.Services.ObservabilityManagementUI || prometheusAccessEnvironment(m, registrations) != "dev" {
		return serviceaccess.TLSMaterial{}, errors.New("Prometheus browser client identity requires a development-only management UI")
	}
	values, err := readPrometheusEnvironment(files.Env)
	if err != nil {
		return serviceaccess.TLSMaterial{}, err
	}
	webConfig, err := os.ReadFile(files.WebConfig)
	if err != nil {
		return serviceaccess.TLSMaterial{}, err
	}
	var nativeAuth struct {
		Users map[string]string `yaml:"basic_auth_users"`
	}
	user := strings.TrimSpace(values["BASEHARBOR_PROMETHEUS_UI_USER"])
	if err := yaml.Unmarshal(webConfig, &nativeAuth); err != nil || user == "" || nativeAuth.Users[user] == "" {
		return serviceaccess.TLSMaterial{}, errors.New("Prometheus browser route requires native management authentication")
	}
	return serviceaccess.GatewayReaderTLSMaterial(filepath.Join(files.Dir, "service-access"), "prometheus", false)
}

func prometheusAccessSpec() serviceaccess.HTTPGatewaySpec {
	return serviceaccess.HTTPGatewaySpec{
		ServiceName:      "prometheus-access",
		Upstream:         "http://prometheus:9090",
		PublishedPortEnv: "BASEHARBOR_PROMETHEUS_PORT",
		ContainerPort:    8443,
		Networks:         []string{"access", "publish"},
		RequireClient:    true,
	}
}

func providerHTTPClient(m application.Manifest, files ProviderFiles) (*http.Client, error) {
	policy, err := serviceaccess.Resolve(m.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return nil, err
	}
	policy.ServerName = "prometheus"
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		return nil, fmt.Errorf("load Prometheus service access identity: %w", err)
	}
	if isDevelopmentEnvironment(m.Environment) {
		values := map[string]string{}
		if data, readErr := os.ReadFile(files.Env); readErr == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
					values[strings.TrimSpace(key)] = value
				}
			}
		}
		if values["BASEHARBOR_PROMETHEUS_UI_USER"] != "" && values["BASEHARBOR_PROMETHEUS_UI_PASSWORD"] != "" {
			username := strings.TrimSpace(values["BASEHARBOR_PROMETHEUS_UI_USER"])
			if username == "" {
				return nil, errors.New("Prometheus management authentication requires a username")
			}
			requireClient := policy.AuthenticationRequired && policy.Authentication == serviceaccess.AuthenticationMTLS
			client, err := serviceaccess.NewHTTPClient(material, requireClient)
			if err != nil {
				return nil, err
			}
			client.Transport = prometheusHostHeaderTransport{
				base: client.Transport, host: policy.ServerName,
				username: username, password: values["BASEHARBOR_PROMETHEUS_UI_PASSWORD"],
			}
			return client, nil
		}
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		return nil, err
	}
	return withPrometheusHostHeader(client, policy.ServerName), nil
}

type prometheusHostHeaderTransport struct {
	base     http.RoundTripper
	host     string
	username string
	password string
}

func (t prometheusHostHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = t.host
	if t.username != "" {
		clone.SetBasicAuth(t.username, t.password)
	}
	return t.base.RoundTrip(clone)
}

func withPrometheusHostHeader(client *http.Client, host string) *http.Client {
	if client == nil || strings.TrimSpace(host) == "" {
		return client
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	copyClient := *client
	copyClient.Transport = prometheusHostHeaderTransport{base: base, host: host}
	return &copyClient
}

func queryUp(ctx context.Context, client *http.Client, endpoint, query string) (bool, error) {
	values := url.Values{"query": []string{query}}
	target := strings.TrimRight(endpoint, "/") + "/api/v1/query?" + values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return false, fmt.Errorf("Prometheus query returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return false, err
	}
	if payload.Status != "success" {
		return false, errors.New("Prometheus query did not succeed")
	}
	for _, result := range payload.Data.Result {
		if len(result.Value) != 2 {
			continue
		}
		if value, ok := result.Value[1].(string); ok && value == "1" {
			return true, nil
		}
	}
	return false, nil
}

func allocatePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

// buildPrometheusAccessSpec constructs the HTTP gateway access specification for Prometheus.
// In managed (non-dev) mode, it denies admin-only paths to enforce strict separation.
// Runtime reconciliation uses the provider-owned process signal, not HTTP.
// Development reload is permitted only with materialized management credentials;
// stopping a managed member through the public gateway is never permitted.
func buildPrometheusAccessSpec(env, ca string, members int, values map[string]string) serviceaccess.HTTPGatewaySpec {
	spec := prometheusHAAccessSpec(ca, members)
	spec.DenyPaths = []string{"/-/quit"}
	if env == "dev" && strings.TrimSpace(values["BASEHARBOR_PROMETHEUS_UI_USER"]) != "" &&
		values["BASEHARBOR_PROMETHEUS_UI_PASSWORD"] != "" &&
		values["BASEHARBOR_PROMETHEUS_HEALTH_AUTHORIZATION"] != "" {
		spec.HealthAuthorizationEnv = "BASEHARBOR_PROMETHEUS_HEALTH_AUTHORIZATION"
	} else {
		spec.DenyPaths = append(spec.DenyPaths, "/-/reload", "/api/v1/admin/", "/flags",
			"/api/v1/status/flags", "/api/v1/status/config")
	}
	return spec
}

func clearManagedPrometheusCredentials(path string, values map[string]string) error {
	changed := false
	for _, key := range []string{"BASEHARBOR_PROMETHEUS_UI_USER", "BASEHARBOR_PROMETHEUS_UI_PASSWORD", "BASEHARBOR_PROMETHEUS_HEALTH_AUTHORIZATION"} {
		if _, ok := values[key]; ok {
			delete(values, key)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var env strings.Builder
	for _, key := range keys {
		fmt.Fprintf(&env, "%s=%s\n", key, values[key])
	}
	return os.WriteFile(path, []byte(env.String()), 0o600)
}
