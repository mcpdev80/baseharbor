package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/metrics"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/telemetry"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	tracesprovider "github.com/mcpdev80/baseharbor/internal/traces"
)

func TestObservabilityFullStackAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_OBSERVABILITY_ACCEPTANCE") != "1" {
		t.Skip("full-stack observability acceptance requires BASEHARBOR_OBSERVABILITY_ACCEPTANCE=1")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
	defer cancel()

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect runtime: %v", err)
	}
	ensureRuntimeIntegrationTrustPlane(t, ctx)
	// The package bootstrap intentionally leaves an invalid target sentinel in
	// the environment so tests must opt into their real, owned Core explicitly.
	// This acceptance uses the package-owned Core with a test-scoped application.
	isolateRuntimeForTest(t, "observability-fullstack")

	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeApplication))
	t.Setenv(application.ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))
	t.Setenv(application.MetricsEnabledEnv, "true")
	t.Setenv(application.MetricsCollectSourcesEnv, "application,application-provider,platform-provider")
	t.Setenv(application.LogsEnabledEnv, "true")
	t.Setenv(application.LogsCollectSourcesEnv, "application,application-provider,platform-provider")
	t.Setenv(application.TracesEnabledEnv, "true")
	t.Setenv(application.TracesCollectSourcesEnv, "application,application-provider,platform-provider")

	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	m := application.New("observability-fullstack-ci", "dev", true, true, false)
	m = application.WithWorkloadComponents(m, "api", "trace-probe")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	m = application.WithLogsCollection(m, "application")
	m = application.WithOTLPTelemetry(m, "traces")
	m = application.WithRuntimePermission(m, "object-storage.s3/v1", []string{"api"}, "runtime.create", "runtime.get", "runtime.delete")
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := writeInitializedAuthoredManifest(t, application.RepositoryManifestName, m, 0o644); err != nil {
		t.Fatal(err)
	}

	payload := telemetry.VerificationTracePayload(m)
	oldTraceID, err := hex.DecodeString(telemetry.ProbeTraceIDHex)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(root + "\x00" + t.Name()))
	traceIDBytes := append([]byte(nil), sum[:16]...)
	traceID := hex.EncodeToString(traceIDBytes)
	payload = bytes.Replace(payload, oldTraceID, traceIDBytes, 1)
	if !bytes.Contains(payload, traceIDBytes) {
		t.Fatal("failed to create unique workload verification trace payload")
	}
	composeYAML := `services:
  api:
    image: docker.io/library/python:3.13-alpine
    command:
      - python
      - -u
      - -c
      - |
        import os
        import ssl
        import threading
        import time
        from http.server import BaseHTTPRequestHandler, HTTPServer

        body = b"baseharbor_acceptance_metric 1\n# EOF\n"

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path != "/metrics":
                    self.send_response(404)
                    self.end_headers()
                    return
                self.send_response(200)
                self.send_header("Content-Type", "application/openmetrics-text; version=1.0.0; charset=utf-8")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, format, *args):
                return

        def emit_logs():
            while True:
                print("baseharbor-observability-acceptance-api", flush=True)
                time.sleep(1)

        threading.Thread(target=emit_logs, daemon=True).start()
        server = HTTPServer(("0.0.0.0", 8080), Handler)
        cert_file = os.environ.get("TLS_CERT_FILE", "").strip()
        key_file = os.environ.get("TLS_KEY_FILE", "").strip()
        if cert_file and key_file:
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(certfile=cert_file, keyfile=key_file)
            server.socket = context.wrap_socket(server.socket, server_side=True)
        server.serve_forever()
    healthcheck:
      test: ["CMD", "python", "-c", "import socket; socket.create_connection(('127.0.0.1', 8080), 2).close()"]
      interval: 2s
      timeout: 5s
      retries: 30
  trace-probe:
    image: docker.io/curlimages/curl:8.16.0
    entrypoint: ["sh", "-c"]
    command: ["while :; do echo baseharbor-observability-acceptance-trace-probe; sleep 1; done"]
    healthcheck:
      test:
        - CMD-SHELL
        - >-
          set -- --silent --show-error --max-time 3 --cacert "$$OTEL_EXPORTER_OTLP_CERTIFICATE";
          if [ -n "$${OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE:-}" ]; then
          set -- "$$@" --cert "$$OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE" --key "$$OTEL_EXPORTER_OTLP_CLIENT_KEY";
          fi;
          code=$$(curl "$$@" -o /dev/null -w '%{http_code}' "$${OTEL_EXPORTER_OTLP_ENDPOINT%/}/") &&
          case "$$code" in 200|204|404|405) exit 0;; *) exit 1;; esac
      interval: 2s
      timeout: 5s
      retries: 30
`
	if err := os.WriteFile("compose.yaml", []byte(composeYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	defer func() {
		out.Reset()
		_ = runWithIOAsTestOperator(context.Background(), []string{"app", "setup", "destroy", "--yes"}, &out, &out)
	}()

	// The provider-change consent guard requires a plan→apply flow.
	// On first apply the impact plan is complete=false → confirmations=2,
	// so a direct "app apply" without consent fails with
	// "impact-confirmation-required". Build the impact plan, provide the
	// required two-stage consent, and carry it through with
	// withProviderChangeConsent so the apply lifecycle can honour the
	// prescribed plan→apply acknowledgement.
	resolved, err := resolveApplication(ctx, application.Store{}, nil, "apply")
	if err != nil {
		t.Fatalf("resolve application for plan build: %v", err)
	}
	plan, err := buildResolvedApplicationPlan(ctx, resolved)
	if err != nil {
		t.Fatalf("build resolved application plan: %v", err)
	}
	if plan.ProviderPlan.Impact == nil {
		t.Fatal("app apply requires a provider-impact plan")
	}
	impact := plan.ProviderPlan.Impact

	// Construct the two-stage consent required by the impact plan.
	// Complete=false or confirmations==2 both require First+Second.
	consent := &application.ProviderChangeConsent{
		PlanID:     impact.PlanID,
		First:      true,
		Second:     impact.ConfirmationsRequired == 2,
		DeleteData: false,
	}
	if err := application.ValidateProviderChangeConsent(*impact, *consent); err != nil {
		t.Fatalf("impact consent validation failed: %v", err)
	}

	applyCtx := withProviderChangeConsent(ctx, consent)
	applyArgs := []string{"--verbose", "app", "up"}
	if err := runWithIOAsTestOperator(applyCtx, applyArgs, &out, &out); err != nil {
		// Repository-owned candidates require a separate exact-source approval.
		// The first attempt fails closed before recording deployment state and
		// returns the digest this test automation must acknowledge explicitly.
		digest := candidateConsentDigestFromError(err)
		if digest == "" {
			t.Fatalf("full-stack observability apply failed: %v\n%s", err, out.String())
		}
		out.Reset()
		applyCtx = withCandidateConsentDigest(applyCtx, digest)
		applyArgs = append(applyArgs, "--confirm-candidate", digest)
		if retryErr := runWithIOAsTestOperator(applyCtx, applyArgs, &out, &out); retryErr != nil {
			t.Fatalf("full-stack observability apply failed after exact candidate consent: %v\n%s", retryErr, out.String())
		}
	}
	if !strings.Contains(out.String(), "application and requested infrastructure verified") {
		t.Fatal("apply output missing final verified-ready state")
	}
	providerEvidence := regexp.MustCompile(`(?m)^\[VERIFIED\] logs\s+[0-9]+ workload stream\(s\), [1-9][0-9]* provider stream\(s\) ingested for ` + regexp.QuoteMeta(m.Name) + `$`).FindString(out.String())
	if providerEvidence == "" {
		t.Fatal("apply did not verify ingestion of any provider log streams")
	}
	t.Log(providerEvidence)

	assertSignalProviders(t, m, observability.SignalMetrics, []capability.ProviderKind{
		capability.ProviderOTelCollector,
		capability.ProviderLoki,
		capability.ProviderTempo,
		capability.ProviderRuntimeBroker,
		capability.ProviderRuntimeExecutor,
	})
	assertSignalProviders(t, m, observability.SignalLogs, []capability.ProviderKind{
		capability.ProviderPostgreSQL,
		capability.ProviderValkey,
		capability.ProviderRuntimeBroker,
		capability.ProviderRuntimeExecutor,
	})
	assertSignalProviders(t, m, observability.SignalTraces, []capability.ProviderKind{
		capability.ProviderPostgreSQL,
		capability.ProviderValkey,
		capability.ProviderRuntimeBroker,
		capability.ProviderRuntimeExecutor,
	})

	statusResolved, err := resolveApplication(ctx, application.Store{}, nil, "status")
	if err != nil {
		t.Fatal(err)
	}
	files, err := application.ExistingRuntimeFiles(statusResolved.Store, statusResolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	workload, found, err := application.MaterializeWorkload(root, statusResolved.Manifest, files)
	if err != nil || !found {
		t.Fatalf("materialize workload: found=%v err=%v", found, err)
	}
	composeFiles := []string{workload.Compose, workload.Override}
	tracePost := `set -eu
test -n "$OTEL_EXPORTER_OTLP_ENDPOINT"
test -r "$OTEL_EXPORTER_OTLP_CERTIFICATE"
set -- --fail --silent --show-error --cacert "$OTEL_EXPORTER_OTLP_CERTIFICATE"
if [ -n "${OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE:-}" ]; then
  test -r "$OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE"
  test -r "$OTEL_EXPORTER_OTLP_CLIENT_KEY"
  set -- "$@" --cert "$OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE" --key "$OTEL_EXPORTER_OTLP_CLIENT_KEY"
fi
curl "$@" -H "Content-Type: application/x-protobuf" --data-binary @- "${OTEL_EXPORTER_OTLP_ENDPOINT%/}/v1/traces"
`
	if _, err := compose.ExecProjectFilesInput(ctx, workload.Project, root, "trace-probe", composeFiles, payload, "sh", "-ec", tracePost); err != nil {
		t.Fatalf("workload OTLP export through injected binding failed: %v", err)
	}
	if err := tracesprovider.VerifyTraceAt(ctx, statusResolved.Manifest, traceID, statusResolved.TargetStateRoot, statusResolved.Target.Name); err != nil {
		t.Fatalf("workload OTLP trace was not queryable from Tempo: %v", err)
	}

	assertPrometheusRetentionAndAbsentRouteInCI(t, ctx, compose, statusResolved, workload, files, root)
}

// assertPrometheusRetentionAndAbsentRouteInCI proves, on the exact integrated
// candidate and the isolated native runtime already under test, the three
// BaseHarbor-owned Prometheus guarantees that card 0428-087 requires:
//
//  1. the effective rendered retention is the explicit 15-day window;
//  2. a real firing alert rule has no configured notification route and emits
//     no external notification during a bounded outbound observation window;
//  3. samples written before a Prometheus restart remain queryable afterwards,
//     proving the persisted TSDB survives the restart.
//
// Notification routing and delivery stay out of scope: this only proves the
// absence of an external notification while a rule fires, never delivery.
func assertPrometheusRetentionAndAbsentRouteInCI(t *testing.T, ctx context.Context, compose runtimecontract.RuntimeProvider, resolved resolvedApplication, workload application.WorkloadFiles, runtimeFiles application.RuntimeFiles, workdir string) {
	t.Helper()

	providerFiles, err := metrics.ExistingProviderFilesAt(resolved.TargetStateRoot, resolved.Target.Name, resolved.Manifest)
	if err != nil {
		t.Fatalf("resolve managed Prometheus provider files: %v", err)
	}
	placement, err := metrics.PlacementForAt(resolved.TargetStateRoot, resolved.Target.Name, resolved.Manifest)
	if err != nil {
		t.Fatalf("resolve managed Prometheus placement: %v", err)
	}
	members, err := providertopology.ExistingMembers(providerFiles.Compose, "prometheus")
	if err != nil {
		t.Fatalf("resolve managed Prometheus member inventory: %v", err)
	}
	environment := readObservabilityProviderEnv(t, providerFiles.Env)

	// (1) Effective retention is the explicit rendered 15-day window.
	composeText, err := os.ReadFile(providerFiles.Compose)
	if err != nil {
		t.Fatalf("read managed Prometheus compose: %v", err)
	}
	if !strings.Contains(string(composeText), metrics.ProviderRetentionFlag) {
		t.Fatalf("managed Prometheus compose missing effective retention %q:\n%s", metrics.ProviderRetentionFlag, composeText)
	}
	t.Logf("effective Prometheus retention %q rendered for %d member(s)", metrics.ProviderRetentionFlag, members)

	// Build the management client over the host-published mTLS endpoint and the
	// in-container outbound/route observation probe.
	client, err := observabilityPrometheusClient(t, resolved.Manifest, providerFiles)
	if err != nil {
		t.Fatalf("build managed Prometheus management client: %v", err)
	}
	endpoint := observabilityPrometheusEndpoint(t, providerFiles)
	memberName := "prometheus-1"
	probe := observabilityPrometheusProbeScript()

	// (3a) Capture a pre-restart sample so we can prove it survives restart.
	var preRestartValue string
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		value, err := observabilityPrometheusQueryValue(ctx, client, endpoint, `timestamp(baseharbor_acceptance_metric)`, "")
		if err == nil && value != "" {
			preRestartValue = value
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for a pre-restart Prometheus sample: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	if preRestartValue == "" {
		t.Fatal("Prometheus produced no pre-restart sample to persist across restart")
	}
	t.Logf("pre-restart Prometheus sample value=%s", preRestartValue)

	// (2) Force a real firing rule: stop the scraped workload target so its
	// scrape fails and the managed availability rule evaluates to firing. The
	// workload api carries no restart policy, so the target stays unavailable
	// for the bounded observation window; the deferred app destroy removes it.
	workloadEnvironment, err := application.RuntimeEnvironment(runtimeFiles)
	if err != nil {
		t.Fatalf("read workload runtime environment: %v", err)
	}
	if err := compose.StopProjectFilesSelected(ctx, workload.Project, workdir, workloadEnvironment, []string{"api"}, workload.Compose, workload.Override); err != nil {
		t.Fatalf("stop the metrics target workload to make the rule fire: %v", err)
	}
	if !waitObservabilityPrometheusAlertFiring(t, ctx, client, endpoint) {
		t.Fatal("Prometheus did not evaluate a real firing alert rule")
	}
	t.Log("Prometheus evaluated a real firing alert rule after the scrape target went unavailable")

	// Bounded outbound observation: with no notification route configured, the
	// firing rule must emit no external notification. Inspect the effective route
	// configuration and observe outbound connections during a bounded window.
	assertNoExternalNotificationInCI(t, ctx, compose, placement, providerFiles, memberName, probe)

	// (3b) Restart Prometheus against its persisted TSDB and re-query the same
	// pre-restart sample.
	if err := compose.StopProjectFilesSelected(ctx, placement.Project, providerFiles.Dir, environment, []string{memberName}, providerFiles.Compose); err != nil {
		t.Fatalf("stop Prometheus member %s: %v", memberName, err)
	}
	if err := compose.UpProjectFilesSelected(ctx, placement.Project, providerFiles.Dir, environment, []string{memberName}, providerFiles.Compose); err != nil {
		t.Fatalf("restart Prometheus member %s: %v", memberName, err)
	}
	if !waitObservabilityPrometheusReady(t, ctx, client, endpoint) {
		t.Fatal("Prometheus did not become ready after restart")
	}
	assertObservabilitySampleSurvivedRestart(t, ctx, client, endpoint, preRestartValue)
	t.Log("pre-restart Prometheus sample remained queryable after restart against the persisted TSDB")
}

func observabilityPrometheusEndpoint(t *testing.T, files metrics.ProviderFiles) string {
	t.Helper()
	endpoint, err := metrics.ProviderEndpoint(files)
	if err != nil {
		t.Fatalf("resolve managed Prometheus endpoint: %v", err)
	}
	return endpoint
}

func observabilityPrometheusClient(t *testing.T, m application.Manifest, files metrics.ProviderFiles) (*http.Client, error) {
	t.Helper()
	policy, err := serviceaccess.Resolve(m.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return nil, err
	}
	policy.ServerName = "prometheus"
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		return nil, fmt.Errorf("load Prometheus service access identity: %w", err)
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		return nil, err
	}
	transport := client.Transport
	copyClient := *client
	copyClient.Transport = &observabilityPrometheusHostHeaderTransport{base: transport, host: policy.ServerName}
	return &copyClient, nil
}

// observabilityPrometheusHostHeaderTransport pins the TLS server name on the
// request Host header so the gateway presents the managed Prometheus identity
// the same way the production management client does.
type observabilityPrometheusHostHeaderTransport struct {
	base http.RoundTripper
	host string
}

func (t observabilityPrometheusHostHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = t.host
	return t.base.RoundTrip(clone)
}

// observabilityPrometheusProbeScript renders a POSIX-sh probe for the
// absent-route negative proof. The "routes" action reads the effective mounted
// Prometheus configuration and reports ALERTMANAGER when it contains an
// alerting section or alertmanager key; otherwise it reports NO_ROUTE. The
// "outbound" action performs one sample of established outbound TCP connections
// from the member and counts the ones that reach a public destination. Only a
// connection to a public address can be an external notification, so that count
// is what the absent-route proof asserts. Every other established connection is
// reported separately as INTERNAL, because the managed member legitimately talks
// to its own runtime: scraped workloads on the metrics networks, the service
// access gateways and the shared observability backends all live on bridge
// networks whose subnets each runtime allocates itself, so an exact list of
// internal ranges cannot stay correct across Docker and rootless Podman.
//
// The classification is deliberately conservative in the direction that keeps
// the gate fail-closed: an address that is not clearly one of the reserved
// non-public ranges is counted as EXTERNAL. Nothing is silently dropped, and a
// missing or unreadable connection table still fails with a non-zero status.
// Neither action needs network egress or client PKI inside the member container.
//
// The awk program and its /proc/net/tcp input file stay on one logical awk
// command: the program is single-quoted and the file path is its argument. A
// line break between them would end the awk command and leave the path to be
// executed as a shell command, so the observation would report EXTERNAL=0 from
// an empty read and then fail on its own.
func observabilityPrometheusProbeScript() string {
	return `case "$1" in
  routes)
    if grep -Eq '^[[:space:]]*(alerting|alertmanagers)[[:space:]]*:' /etc/prometheus/prometheus.yml; then
      echo ALERTMANAGER
    else
      echo NO_ROUTE
    fi
    ;;
  outbound)
    awk '
    # The member image is BusyBox, whose awk has no strtonum, so hexadecimal is
    # decoded digit by digit with index().
    function hexval(char) {
      return index("0123456789abcdef", tolower(char)) - 1;
    }
    function hexbyte(pair) {
      return hexval(substr(pair, 1, 1)) * 16 + hexval(substr(pair, 2, 1));
    }
    # /proc/net/tcp stores an IPv4 address as one little-endian hexadecimal word.
    function ipv4(host,   o1, o2, o3, o4) {
      o1 = hexbyte(substr(host, 7, 2));
      o2 = hexbyte(substr(host, 5, 2));
      o3 = hexbyte(substr(host, 3, 2));
      o4 = hexbyte(substr(host, 1, 2));
      return sprintf("%d.%d.%d.%d", o1, o2, o3, o4);
    }
    # Reports whether an IPv4 dotted quad is a reserved non-public destination:
    # 0.0.0.0/8, 10.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12 and
    # 192.168.0.0/16 are the ranges RFC 1918, RFC 5735 and RFC 3927 define as
    # private, loopback or link-local. Anything else, including every address a
    # public notification service would use, counts as public.
    function is_non_public(address,   octet) {
      split(address, octet, ".");
      if (octet[1] == 0) return 1;
      if (octet[1] == 10) return 1;
      if (octet[1] == 127) return 1;
      if (octet[1] == 169 && octet[2] == 254) return 1;
      if (octet[1] == 172 && octet[2] >= 16 && octet[2] <= 31) return 1;
      if (octet[1] == 192 && octet[2] == 168) return 1;
      return 0;
    }
    $4 == "01" {
      split($3, endpoint, ":");
      address = ipv4(endpoint[1]);
      if (is_non_public(address)) {
        internal++;
        print "INTERNAL " address;
        next;
      }
      external++;
      print "OUTBOUND " $3 " " address;
    }
    END { print "EXTERNAL=" external + 0; print "INTERNAL=" internal + 0 }' /proc/net/tcp
    ;;
  *)
    echo "unknown probe action" >&2
    exit 2
    ;;
esac`
}

func readObservabilityProviderEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Prometheus provider environment: %v", err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			values[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return values
}

func waitObservabilityPrometheusAlertFiring(t *testing.T, ctx context.Context, client *http.Client, endpoint string) bool {
	t.Helper()
	query := `ALERTS{alertname="BaseHarborTargetUnavailable",alertstate="firing"} == 1`
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		value, err := observabilityPrometheusQueryValue(ctx, client, endpoint, query, "")
		if err == nil && value != "" {
			return true
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for Prometheus alert to fire: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	return false
}

func waitObservabilityPrometheusReady(t *testing.T, ctx context.Context, client *http.Client, endpoint string) bool {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := observabilityPrometheusQueryValue(ctx, client, endpoint, "up", ""); err == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	return false
}

// observabilityPrometheusQueryValue runs an instant query against the managed
// Prometheus management endpoint and returns the first result value as a string
// (empty when the query has no result). An empty atTime evaluates at the current
// time; a non-empty atTime (a Unix timestamp in seconds, optionally fractional)
// evaluates the series at that exact instant, which lets the restart proof read
// back the precise pre-restart sample. It mirrors the production verify path
// over the host-published mTLS boundary.
func observabilityPrometheusQueryValue(ctx context.Context, client *http.Client, endpoint, query, atTime string) (string, error) {
	values := url.Values{"query": []string{query}}
	if strings.TrimSpace(atTime) != "" {
		values.Set("time", strings.TrimSpace(atTime))
	}
	target := strings.TrimRight(endpoint, "/") + "/api/v1/query?" + values.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("Prometheus query returned HTTP %d", response.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Status != "success" {
		return "", fmt.Errorf("Prometheus query did not succeed")
	}
	for _, result := range payload.Data.Result {
		if len(result.Value) == 2 {
			if value, ok := result.Value[1].(string); ok {
				return value, nil
			}
		}
	}
	return "", nil
}

// assertNoExternalNotificationInCI is the bounded negative proof: with the rule
// firing and no notification route configured, no external notification may be
// emitted. It inspects the effective route configuration and observes outbound
// connections from the Prometheus member during a bounded window. A missing or
// skipped observation fails closed rather than passing.
func assertNoExternalNotificationInCI(t *testing.T, ctx context.Context, compose runtimecontract.RuntimeProvider, placement metrics.Placement, files metrics.ProviderFiles, memberName, probe string) {
	t.Helper()

	// Effective route configuration must carry no Alertmanager target. This is
	// the authoritative absent-route check: a configured route would render an
	// "alerting:" section in the live Prometheus configuration.
	routeDeadline := time.Now().Add(30 * time.Second)
	routeState := ""
	for time.Now().Before(routeDeadline) && routeState == "" {
		out, err := compose.ExecProjectFiles(ctx, placement.Project, files.Dir, memberName, []string{files.Compose}, "sh", "-ec", probe, "sh", "routes")
		if err == nil {
			routeState = strings.TrimSpace(out)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for the effective Prometheus route configuration: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	if routeState != "NO_ROUTE" {
		t.Fatalf("effective Prometheus configuration reports %q; absent-route proof requires NO_ROUTE", routeState)
	}

	// Bounded outbound observation: while the rule fires, the member must open
	// no external connection. A skipped or missing observation fails closed.
	outboundDeadline := time.Now().Add(30 * time.Second)
	observed := false
	for time.Now().Before(outboundDeadline) {
		out, err := compose.ExecProjectFiles(ctx, placement.Project, files.Dir, memberName, []string{files.Compose}, "sh", "-ec", probe, "sh", "outbound")
		if err == nil && strings.TrimSpace(out) != "" {
			observed = true
			for _, line := range strings.Split(out, "\n") {
				line = strings.TrimSpace(line)
				if !strings.HasPrefix(line, "EXTERNAL=") {
					continue
				}
				if count := strings.TrimPrefix(line, "EXTERNAL="); count != "0" {
					t.Fatalf("firing rule emitted an external notification connection to a public destination: %s\n%s",
						line, observabilityProbeOutboundEndpoints(out))
				}
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for the bounded outbound observation: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	if !observed {
		t.Fatal("bounded outbound notification observation did not run; a missing observation is not a pass")
	}
	t.Log("firing rule emitted no external notification with no notification route configured")
}

// observabilityProbeOutboundEndpoints summarises what the probe actually
// observed, so a non-zero external count can be classified from evidence instead
// of a bare total. Public destinations are the ones that could carry a
// notification; the internal ones are the member's own runtime traffic.
func observabilityProbeOutboundEndpoints(output string) string {
	var public, internal []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if endpoint, found := strings.CutPrefix(line, "OUTBOUND "); found {
			public = append(public, endpoint)
			continue
		}
		if address, found := strings.CutPrefix(line, "INTERNAL "); found {
			internal = append(internal, address)
		}
	}
	var summary strings.Builder
	summary.WriteString("observed public destinations:\n")
	if len(public) == 0 {
		summary.WriteString("  (none)\n")
	}
	for _, endpoint := range public {
		fmt.Fprintf(&summary, "  %s\n", endpoint)
	}
	fmt.Fprintf(&summary, "observed internal destinations (%d):\n", len(internal))
	if len(internal) == 0 {
		summary.WriteString("  (none)\n")
	}
	for _, address := range internal {
		fmt.Fprintf(&summary, "  %s\n", address)
	}
	return strings.TrimRight(summary.String(), "\n")
}

func assertObservabilitySampleSurvivedRestart(t *testing.T, ctx context.Context, client *http.Client, endpoint, preRestartValue string) {
	t.Helper()
	// Read the exact pre-restart sample back at its original instant. The api
	// target is unavailable by this point, so no newer sample exists; a sample
	// at the recorded timestamp proves the persisted TSDB survived restart.
	// Compare with a small tolerance because timestamp() round-trips a float.
	want, err := strconv.ParseFloat(preRestartValue, 64)
	if err != nil {
		t.Fatalf("pre-restart sample %q is not a timestamp: %v", preRestartValue, err)
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		value, queryErr := observabilityPrometheusQueryValue(ctx, client, endpoint, `timestamp(baseharbor_acceptance_metric)`, preRestartValue)
		if queryErr == nil && value != "" {
			if got, parseErr := strconv.ParseFloat(value, 64); parseErr == nil && math.Abs(got-want) <= 0.001 {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for the pre-restart sample after restart: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	t.Fatalf("pre-restart Prometheus sample %s was not queryable after restart", preRestartValue)
}

func assertSignalProviders(t *testing.T, m application.Manifest, kind observability.SignalKind, want []capability.ProviderKind) {
	t.Helper()

	var placement capability.ProviderPlacement
	var err error
	switch kind {
	case observability.SignalMetrics:
		placement, err = application.ResolveProviderPlacement(m, capability.ProviderPrometheus)
	case observability.SignalLogs:
		placement, err = application.ResolveProviderPlacement(m, capability.ProviderLoki)
	case observability.SignalTraces:
		placement, err = application.ResolveProviderPlacement(m, capability.ProviderTempo)
	default:
		t.Fatalf("unsupported signal kind %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}

	sources, err := observability.List(kind, placement, []string{m.Name}, false, true, true, m.Environment)
	if err != nil {
		t.Fatal(err)
	}
	got := map[capability.ProviderKind]bool{}
	for _, source := range sources {
		got[source.Provider] = true
	}
	for _, provider := range want {
		if !got[provider] {
			t.Fatalf("%s registry missing provider %s: %#v", kind, provider, sources)
		}
	}
}
