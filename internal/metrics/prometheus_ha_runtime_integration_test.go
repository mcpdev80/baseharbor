package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestPrometheusHARuntimeFailoverAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_PROMETHEUS_HA_ACCEPTANCE") != "1" {
		t.Skip("Prometheus HA acceptance requires BASEHARBOR_PROMETHEUS_HA_ACCEPTANCE=1")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	namespace := "prometheus-ha-acceptance"
	t.Setenv(application.MetricsEnabledEnv, "true")

	app := application.New("prometheus-ha-ci", "test", false, false, false)
	app.HA = true
	app.Services.SQL = false
	app = application.WithWorkloadComponents(app, "api")
	app = application.WithMetricsSource(app, "application", "api", 8080, "/metrics")
	issuer := serviceissuer.New(t)

	driver := NewDriverAt(runtime, app, issuer, dataDir, namespace)
	resource := capability.Resource{
		Application: app.Name,
		Kind:        capability.Metrics,
		Name:        "application",
		Provider:    capability.ProviderPrometheus,
	}
	binding := capability.Binding{
		Resource: resource,
		Workload: "service/api",
		Metrics: &capability.MetricsBinding{
			Direction: "provide",
			Format:    "openmetrics",
			Service:   "api",
			Scheme:    "http",
			Port:      8080,
			Path:      "/metrics",
		},
	}
	if err := driver.Preflight(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	if err := driver.Provision(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = DestroyAllSharedProvidersAt(context.Background(), runtime, dataDir, namespace)
	}()

	containerName := "baseharbor-prometheus-ha-target"
	script := `from http.server import BaseHTTPRequestHandler, HTTPServer
import os

payload = b"""# TYPE baseharbor_ha_acceptance gauge
baseharbor_ha_acceptance 1
# EOF
"""

class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/metrics":
            self.send_response(404)
            self.end_headers()
            return
        if os.path.exists("/tmp/down"):
            self.send_response(503)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/openmetrics-text; version=1.0.0; charset=utf-8")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, format, *args):
        pass

HTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
`
	network := application.MetricsProviderNetworkNameForNamespace(app, namespace)
	// Use metricsFixtureCommand so this raw runtime call resolves the same
	// rootless Podman storage as the provider adapter and its native Quadlet
	// units. The observability gate exports application-scoped
	// XDG_CONFIG_HOME/XDG_DATA_HOME; inheriting them here would make Podman
	// look in an empty store and report the provider network as not found.
	// Docker is unaffected because the helper passes its environment through.
	cmd := metricsFixtureCommand(
		ctx,
		runtime.Kind(), "run", "-d", "--rm",
		"--name", containerName,
		"--network", network,
		"--network-alias", application.MetricsTargetAlias(app, "api"),
		"docker.io/library/python:3.13-alpine",
		"python", "-c", script,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start Prometheus HA target: %v\n%s", err, output)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_ = metricsFixtureCommand(cleanupCtx, runtime.Kind(), "rm", "-f", containerName).Run()
	}()

	if err := driver.Bind(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	waitPrometheusHAReady(t, ctx, driver, resource, binding)

	files, err := ExistingProviderFilesAt(dataDir, namespace, app)
	if err != nil {
		t.Fatal(err)
	}
	placement, err := PlacementForAt(dataDir, namespace, app)
	if err != nil {
		t.Fatal(err)
	}
	environment := readPrometheusEnvForHATest(t, files.Env)
	if err := runtime.StopProjectFilesSelected(ctx, placement.Project, files.Dir, environment, []string{"prometheus-1"}, files.Compose); err != nil {
		t.Fatalf("stop Prometheus member: %v", err)
	}
	waitPrometheusHAReady(t, ctx, driver, resource, binding)

	if err := runtime.UpProjectFilesSelected(ctx, placement.Project, files.Dir, environment, []string{"prometheus-1"}, files.Compose); err != nil {
		t.Fatalf("restart Prometheus member: %v", err)
	}
	waitPrometheusHAReady(t, ctx, driver, resource, binding)

	accessPolicy, err := serviceaccess.Resolve(app.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	accessPolicy.ServerName = "prometheus"
	accessDir := filepath.Join(files.Dir, "service-access", "pki")
	oldMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
	if err != nil {
		t.Fatal(err)
	}
	oldCA := mustReadPrometheusPKIFile(t, oldMaterial.CA)
	oldClientCert := mustReadPrometheusPKIFile(t, oldMaterial.ClientCertificate)
	oldClientKey := mustReadPrometheusPKIFile(t, oldMaterial.ClientKey)

	issuer.Rotate(t)
	if err := driver.RotatePKI(ctx); err != nil {
		t.Fatalf("rotate Prometheus PKI: %v", err)
	}
	waitPrometheusHAReady(t, ctx, driver, resource, binding)

	newMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := ProviderEndpoint(files)
	if err != nil {
		t.Fatal(err)
	}
	client, err := providerHTTPClient(app, files)
	if err != nil {
		t.Fatal(err)
	}
	waitPrometheusAlertRule(t, ctx, client, endpoint)
	members := []string{"prometheus-1", "prometheus-2"}
	preRestartSamples := make(map[string]float64, len(members))
	for _, member := range members {
		preRestartSamples[member] = waitPrometheusMemberMetric(t, ctx, string(runtime.Kind()), network, files, oldMaterial, member)
	}
	if output, err := metricsFixtureCommand(ctx, runtime.Kind(), "exec", containerName, "touch", "/tmp/down").CombinedOutput(); err != nil {
		t.Fatalf("mark test metrics target unavailable: %v\n%s", err, output)
	}
	waitPrometheusAlertFiring(t, ctx, client, endpoint)
	for _, member := range members {
		waitPrometheusMemberAlertFiring(t, ctx, string(runtime.Kind()), network, files, oldMaterial, member)
	}
	restartStartedAt := time.Now()
	if err := runtime.StopProjectFilesSelected(ctx, placement.Project, files.Dir, environment, members, files.Compose); err != nil {
		t.Fatalf("stop Prometheus members with an active alert: %v", err)
	}
	if err := runtime.UpProjectFilesSelected(ctx, placement.Project, files.Dir, environment, members, files.Compose); err != nil {
		t.Fatalf("restart Prometheus members with existing TSDB data: %v", err)
	}
	waitPrometheusRuleAndAlert(t, ctx, client, endpoint)
	for _, member := range members {
		waitPrometheusMemberAlertFiring(t, ctx, string(runtime.Kind()), network, files, oldMaterial, member)
	}
	if output, err := metricsFixtureCommand(ctx, runtime.Kind(), "exec", containerName, "rm", "-f", "/tmp/down").CombinedOutput(); err != nil {
		t.Fatalf("restore test metrics target: %v\n%s", err, output)
	}
	for _, member := range members {
		waitPrometheusMemberMetricAfter(t, ctx, string(runtime.Kind()), network, files, oldMaterial, member, restartStartedAt)
		assertPrometheusMetricSampleSurvivedRestart(t, ctx, string(runtime.Kind()), network, files, oldMaterial, member, preRestartSamples[member])
	}
	waitPrometheusHAReady(t, ctx, driver, resource, binding)

	assertPrometheusRetiredMaterialRejected(t, ctx, accessPolicy, endpoint, newMaterial, oldCA, nil, nil, "retired CA")
	assertPrometheusRetiredMaterialRejected(t, ctx, accessPolicy, endpoint, newMaterial, nil, oldClientCert, oldClientKey, "retired client certificate")
}

func mustReadPrometheusPKIFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertPrometheusRetiredMaterialRejected(t *testing.T, ctx context.Context, policy serviceaccess.Policy, endpoint string, current serviceaccess.TLSMaterial, oldCA, oldClientCert, oldClientKey []byte, label string) {
	t.Helper()
	dir := t.TempDir()
	material := current
	if oldCA != nil {
		material.CA = filepath.Join(dir, "old-ca.pem")
		if err := os.WriteFile(material.CA, oldCA, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if oldClientCert != nil {
		material.ClientCertificate = filepath.Join(dir, "old-client.pem")
		material.ClientKey = filepath.Join(dir, "old-client-key.pem")
		if err := os.WriteFile(material.ClientCertificate, oldClientCert, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(material.ClientKey, oldClientKey, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		t.Fatal(err)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/-/ready", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("%s still authenticates/validates the rotated Prometheus endpoint", label)
	}
}

func waitPrometheusAlertFiring(t *testing.T, ctx context.Context, client *http.Client, endpoint string) {
	t.Helper()
	query := `ALERTS{alertname="BaseHarborTargetUnavailable",alertstate="firing"} == 1`
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		firing, err := queryUp(ctx, client, endpoint, query)
		if err == nil && firing {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for Prometheus alert to fire: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	t.Fatal("Prometheus did not evaluate the unavailable-target alert")
}

func waitPrometheusRuleAndAlert(t *testing.T, ctx context.Context, client *http.Client, endpoint string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		ruleErr := verifyPrometheusAlertRuleAPI(ctx, client, endpoint)
		firing, alertErr := queryUp(ctx, client, endpoint, `ALERTS{alertname="BaseHarborTargetUnavailable",alertstate="firing"} == 1`)
		if ruleErr == nil && alertErr == nil && firing {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for Prometheus rule and alert after restart: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	t.Fatal("Prometheus did not reload and evaluate the persisted alert rule after restart")
}

func waitPrometheusAlertRule(t *testing.T, ctx context.Context, client *http.Client, endpoint string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		lastErr = verifyPrometheusAlertRuleAPI(ctx, client, endpoint)
		if lastErr == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for Prometheus alert rule after provider readiness: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	t.Fatalf("Prometheus did not load and evaluate the managed alert rule: %v", lastErr)
}

func waitPrometheusMemberAlertFiring(t *testing.T, ctx context.Context, runtimeBinary, network string, files ProviderFiles, material serviceaccess.TLSMaterial, member string) {
	t.Helper()
	query := `ALERTS{alertname="BaseHarborTargetUnavailable",alertstate="firing"} == 1`
	path := "/api/v1/query?" + url.Values{"query": []string{query}}.Encode()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		result := queryPrometheusMember(t, ctx, runtimeBinary, network, files, material, member, "firing", path)
		if result.Present {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for Prometheus member %s alert: %v", member, ctx.Err())
		case <-time.After(time.Second):
		}
	}
	t.Fatalf("Prometheus member %s did not independently evaluate the alert", member)
}

func waitPrometheusMemberMetric(t *testing.T, ctx context.Context, runtimeBinary, network string, files ProviderFiles, material serviceaccess.TLSMaterial, member string) float64 {
	t.Helper()
	path := "/api/v1/query?" + url.Values{"query": []string{`timestamp(baseharbor_ha_acceptance)`}}.Encode()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		result := queryPrometheusMember(t, ctx, runtimeBinary, network, files, material, member, "instant", path)
		if result.Present && result.SampleTimestamp > 0 {
			return result.SampleTimestamp
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for Prometheus member %s fixture metric: %v", member, ctx.Err())
		case <-time.After(time.Second):
		}
	}
	t.Fatalf("Prometheus member %s did not resume scraping the fixture metric", member)
	return 0
}

func waitPrometheusMemberMetricAfter(t *testing.T, ctx context.Context, runtimeBinary, network string, files ProviderFiles, material serviceaccess.TLSMaterial, member string, restartStartedAt time.Time) {
	t.Helper()
	path := "/api/v1/query?" + url.Values{"query": []string{`timestamp(baseharbor_ha_acceptance)`}}.Encode()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		result := queryPrometheusMember(t, ctx, runtimeBinary, network, files, material, member, "instant", path)
		if result.SampleTimestamp >= float64(restartStartedAt.UnixNano())/1e9 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for Prometheus member %s to scrape a post-restart fixture sample: %v", member, ctx.Err())
		case <-time.After(time.Second):
		}
	}
	t.Fatalf("Prometheus member %s did not scrape a post-restart fixture sample", member)
}

func assertPrometheusMetricSampleSurvivedRestart(t *testing.T, ctx context.Context, runtimeBinary, network string, files ProviderFiles, material serviceaccess.TLSMaterial, member string, preRestartSample float64) {
	t.Helper()
	queryTime := preRestartSample + 1
	values := url.Values{"query": []string{`timestamp(baseharbor_ha_acceptance)`}, "time": []string{fmt.Sprintf("%.6f", queryTime)}}
	path := "/api/v1/query?" + values.Encode()
	result := queryPrometheusMember(t, ctx, runtimeBinary, network, files, material, member, "instant", path)
	delta := result.SampleTimestamp - preRestartSample
	if !result.Present || delta < -0.001 || delta > 0.001 {
		t.Fatalf("Prometheus member %s historical sample at %.3f after restart: present=%v value=%.3f; want pre-restart sample %.3f", member, queryTime, result.Present, result.SampleTimestamp, preRestartSample)
	}
}

type prometheusMemberQueryResult struct {
	Present         bool    `json:"present"`
	SampleTimestamp float64 `json:"sample_timestamp"`
}

func queryPrometheusMember(t *testing.T, ctx context.Context, runtimeBinary, network string, files ProviderFiles, material serviceaccess.TLSMaterial, member, mode, path string) prometheusMemberQueryResult {
	t.Helper()
	const script = `import http.client, json, socket, ssl, sys
member, mode, path, ca_file, cert_file, key_file = sys.argv[1:7]
context = ssl.create_default_context(cafile=ca_file)
context.load_cert_chain(cert_file, key_file)
class MemberConnection(http.client.HTTPSConnection):
    def connect(self):
        raw = socket.create_connection((self.host, self.port), self.timeout)
        self.sock = context.wrap_socket(raw, server_hostname="prometheus")
connection = MemberConnection(member, 9090, context=context, timeout=10)
connection.request("GET", path)
response = connection.getresponse()
payload = json.loads(response.read())
if response.status < 200 or response.status >= 300 or payload.get("status") != "success":
    raise SystemExit("Prometheus member query failed: HTTP " + str(response.status))
result = payload.get("data", {}).get("result", [])
answer = {"present": bool(result), "sample_timestamp": 0}
if mode == "instant" and result:
    value = result[0].get("value", [])
    if len(value) == 2:
        answer["sample_timestamp"] = float(value[1])
print(json.dumps(answer, separators=(",", ":")))
`
	pkiDir := filepath.Join(files.Dir, "service-access", "pki")
	args := []string{"run", "--rm", "--network", network, "-v", pkiDir + ":/pki:ro", "docker.io/library/python:3.13-alpine", "python", "-c", script,
		member, mode, path, "/pki/" + filepath.Base(material.CA), "/pki/" + filepath.Base(material.ClientCertificate), "/pki/" + filepath.Base(material.ClientKey)}
	output, err := metricsFixtureCommand(ctx, runtimecontract.ProviderKind(runtimeBinary), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("query Prometheus member %s: %v\n%s", member, err, output)
	}
	var result prometheusMemberQueryResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode Prometheus member %s query: %v\n%s", member, err, output)
	}
	return result
}

func waitPrometheusHAReady(t *testing.T, ctx context.Context, driver *Driver, resource capability.Resource, binding capability.Binding) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		last = driver.Verify(ctx, resource, binding)
		if last == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("stable Prometheus endpoint did not preserve query/scrape continuity: %v", last)
}

func readPrometheusEnvForHATest(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("invalid provider env line %q", line)
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return values
}
