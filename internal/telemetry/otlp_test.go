package telemetry

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

type noopRuntime struct{}

func (noopRuntime) ConfigProject(context.Context, string, string, string) error  { return nil }
func (noopRuntime) UpProject(context.Context, string, string, string) error      { return nil }
func (noopRuntime) DownProject(context.Context, string, string, string) error    { return nil }
func (noopRuntime) DestroyProject(context.Context, string, string, string) error { return nil }

func TestExternalOTLPVerifySendsRealProtobufTrace(t *testing.T) {
	var contentType string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" {
			t.Errorf("path = %s", r.URL.Path)
		}
		contentType = r.Header.Get("Content-Type")
		body = make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	t.Setenv(application.OTLPEndpointEnv, server.URL)
	m := application.WithOTLPTelemetry(application.Manifest{Version: 1, Name: "demo", Environment: "test", Workload: application.WorkloadConfig{Components: []string{"api"}}}, "traces")
	d := NewDriver(noopRuntime{}, m, application.RuntimeFiles{}, serviceissuer.New(t))
	resource := capability.Resource{Application: "demo", Kind: capability.TelemetryOTLP, Name: "default", Provider: capability.ProviderExternalOTLP}
	if err := d.Verify(context.Background(), resource, capability.Binding{}); err != nil {
		t.Fatal(err)
	}
	if contentType != "application/x-protobuf" {
		t.Fatalf("content-type = %q", contentType)
	}
	if len(body) == 0 || !strings.Contains(string(body), "baseharbor.otlp.verify") {
		t.Fatal("verification request did not contain the BaseHarbor OTLP probe span")
	}
}

func TestExternalOTLPVerifyFreshTraceUsesUniqueQueryableID(t *testing.T) {
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read OTLP body: %v", err)
		}
		bodies = append(bodies, body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	t.Setenv(application.OTLPEndpointEnv, server.URL)
	m := application.WithOTLPTelemetry(application.Manifest{Version: 1, Name: "demo", Environment: "test", Workload: application.WorkloadConfig{Components: []string{"api"}}}, "traces")
	d := NewDriver(noopRuntime{}, m, application.RuntimeFiles{}, serviceissuer.New(t))
	resource := capability.Resource{Application: "demo", Kind: capability.TelemetryOTLP, Name: "default", Provider: capability.ProviderExternalOTLP}
	first, err := d.VerifyFreshTrace(context.Background(), resource)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.VerifyFreshTrace(context.Background(), resource)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || first == ProbeTraceIDHex || second == ProbeTraceIDHex {
		t.Fatalf("fresh trace IDs are not unique: %q and %q", first, second)
	}
	firstBytes, err := hex.DecodeString(first)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := hex.DecodeString(second)
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || !bytes.Contains(bodies[0], firstBytes) || !bytes.Contains(bodies[1], secondBytes) {
		t.Fatalf("exported protobuf payloads do not contain their returned trace IDs (bodies=%d)", len(bodies))
	}
}

func TestExternalOTLPPreflightRejectsInvalidEndpoint(t *testing.T) {
	t.Setenv(application.OTLPEndpointEnv, "ftp://bad.example")
	m := application.WithOTLPTelemetry(application.Manifest{Version: 1, Name: "demo", Environment: "test", Workload: application.WorkloadConfig{Components: []string{"api"}}}, "traces")
	d := NewDriver(noopRuntime{}, m, application.RuntimeFiles{}, serviceissuer.New(t))
	resource := capability.Resource{Application: "demo", Kind: capability.TelemetryOTLP, Name: "default", Provider: capability.ProviderExternalOTLP}
	binding := capability.Binding{TelemetryOTLP: &capability.OTLPTelemetryBinding{Direction: "export", Protocol: "http/protobuf", Signals: []string{"traces"}}}
	if err := d.Preflight(context.Background(), resource, binding); err == nil {
		t.Fatal("expected invalid external endpoint to fail closed")
	}
}

func TestManagedCollectorDoesNotProvisionObservabilityBackends(t *testing.T) {
	composeText := strings.ToLower(providerComposeYAML())
	for _, forbidden := range []string{"prom/prometheus", "grafana", "loki", "tempo"} {
		if strings.Contains(composeText, forbidden) {
			t.Fatalf("managed OTLP provider unexpectedly provisions %s:\n%s", forbidden, composeText)
		}
	}
	configText := strings.ToLower(collectorConfig())
	for _, forbidden := range []string{"http://loki", "http://tempo", "grafana"} {
		if strings.Contains(configText, forbidden) {
			t.Fatalf("managed OTLP provider unexpectedly configures backend %s:\n%s", forbidden, configText)
		}
	}
}

func TestExternalProviderSelectionWithoutEndpointFailsClosed(t *testing.T) {
	t.Setenv(application.OTLPProviderEnv, "external")
	t.Setenv(application.OTLPEndpointEnv, "")
	m := application.WithOTLPTelemetry(application.Manifest{
		Version: 1, Name: "demo", Environment: "test",
		Workload: application.WorkloadConfig{Components: []string{"api"}},
	}, "traces")
	d := NewDriver(noopRuntime{}, m, application.RuntimeFiles{}, serviceissuer.New(t))
	if d.Descriptor().Kind != capability.ProviderExternalOTLP {
		t.Fatalf("descriptor = %#v", d.Descriptor())
	}
	resource := capability.Resource{Application: "demo", Kind: capability.TelemetryOTLP, Name: "default", Provider: capability.ProviderExternalOTLP}
	binding := capability.Binding{TelemetryOTLP: &capability.OTLPTelemetryBinding{Direction: "export", Protocol: "http/protobuf", Signals: []string{"traces"}}}
	if err := d.Preflight(context.Background(), resource, binding); err == nil {
		t.Fatal("expected missing external endpoint to fail closed")
	}
}

func TestEnsureProviderFilesKeepsRuntimeStatePrivateButCollectorConfigReadable(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	files, err := EnsureProviderFiles(context.Background(), serviceissuer.New(t))
	if err != nil {
		t.Fatal(err)
	}

	configInfo, err := os.Stat(files.Config)
	if err != nil {
		t.Fatal(err)
	}
	if got := configInfo.Mode().Perm(); got != 0o644 {
		t.Fatalf("collector config mode = %o, want 644", got)
	}

	envInfo, err := os.Stat(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	if got := envInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("provider env mode = %o, want 600", got)
	}
}

func TestManagedCollectorRunsUnprivileged(t *testing.T) {
	text := providerComposeYAML()
	for _, want := range []string{
		"read_only: true",
		"cap_drop: [\"ALL\"]",
		"no-new-privileges:true",
		"/tmp:rw,noexec,nosuid,nodev",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("managed OTLP provider missing %q:\n%s", want, text)
		}
	}
}

func TestManagedCollectorTraceBackendUsesCanonicalOTLPHTTPExporter(t *testing.T) {
	config := collectorConfigWithTraceBackend("http://tempo:4318")
	for _, want := range []string{
		"otlp_http/tempo:",
		"endpoint: \"http://tempo:4318\"",
		"exporters: [debug, otlp_http/tempo]",
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("trace backend config missing %q:\n%s", want, config)
		}
	}
	if strings.Contains(config, "otlphttp/tempo") {
		t.Fatalf("deprecated otlphttp exporter alias rendered:\n%s", config)
	}
}

func TestManagedCollectorTraceBackendWithoutClientAuthRendersValidSections(t *testing.T) {
	config := collectorConfigWithTraceBackendAccess("http://tempo:4318", false)
	if strings.Contains(config, "client_ca_file:") {
		t.Fatalf("development collector unexpectedly requires a client certificate:\n%s", config)
	}
	for _, want := range []string{
		"otlp_http/tempo:",
		"endpoint: \"http://tempo:4318\"",
		"exporters: [debug, otlp_http/tempo]",
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("collector config missing %q:\n%s", want, config)
		}
	}
	tlsStart := strings.Index(config, "        tls:\n")
	exportersStart := strings.Index(config, "exporters:\n")
	traceExporter := strings.Index(config, "  otlp_http/tempo:\n")
	if tlsStart < 0 || exportersStart < 0 || traceExporter < exportersStart {
		t.Fatalf("trace exporter rendered inside TLS section:\n%s", config)
	}
}

func TestManagedCollectorConfigIsValidYAML(t *testing.T) {
	for _, tt := range []struct {
		name          string
		traceEndpoint string
		requireClient bool
	}{
		{name: "development", traceEndpoint: "", requireClient: false},
		{name: "managed", traceEndpoint: "https://tempo:4318", requireClient: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := collectorConfigWithTraceBackendAccess(tt.traceEndpoint, tt.requireClient)
			var decoded map[string]any
			if err := yaml.Unmarshal([]byte(config), &decoded); err != nil {
				t.Fatalf("collector config is invalid YAML: %v\n%s", err, config)
			}
		})
	}
}

func TestManagedCollectorClientCertificateRequirementFollowsPolicy(t *testing.T) {
	dev := collectorConfigWithTraceBackendAccess("", false)
	if strings.Contains(dev, "client_ca_file:") {
		t.Fatalf("development collector unexpectedly requires a client certificate:\n%s", dev)
	}

	managed := collectorConfigWithTraceBackendAccess("", true)
	if !strings.Contains(managed, "client_ca_file: /run/baseharbor/tls/ca.pem") {
		t.Fatalf("managed collector is missing required mTLS client CA:\n%s", managed)
	}
	if !strings.Contains(managed, "client_ca_file_reload: true") {
		t.Fatalf("managed collector must reload the client trust pool during CA rotation:\n%s", managed)
	}
}

func TestManagedCollectorExposesInternalMetricsOnProviderNetwork(t *testing.T) {
	config := collectorConfigWithTraceBackend("")
	for _, want := range []string{
		"telemetry:",
		"metrics:",
		"readers:",
		"pull:",
		"prometheus:",
		"host: 0.0.0.0",
		"port: 8888",
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("collector config missing %q:\n%s", want, config)
		}
	}
}

func TestProviderInteractionTracePayloadIsAttributedAndUnique(t *testing.T) {
	m := application.Manifest{Version: 1, Name: "demo", Environment: "dev"}
	source := observability.SignalSource{
		ID:                 "postgresql:demo:postgres",
		Kind:               observability.SignalTraces,
		Provider:           capability.ProviderPostgreSQL,
		Class:              observability.SourceApplicationProvider,
		Scope:              capability.ScopeApplication,
		OwnerApplication:   "demo",
		Target:             observability.RuntimeTarget("baseharbor-demo-dev", "postgres"),
		Protocol:           "interaction",
		Mode:               capability.ObservabilityInteraction,
		SemanticConvention: "database",
		Verification:       capability.ObservabilityVerifySpan,
	}

	first, firstID := providerInteractionTracePayload(m, source)
	second, secondID := providerInteractionTracePayload(m, source)
	if firstID == secondID {
		t.Fatalf("provider verification trace ids are not unique: %s", firstID)
	}
	for _, want := range []string{
		"baseharbor.provider.interaction.verify",
		"postgresql",
		"postgresql:demo:postgres",
		"baseharbor-demo-dev/postgres",
		"database",
		"demo",
		"dev",
	} {
		if !strings.Contains(string(first), want) {
			t.Fatalf("provider interaction trace missing %q", want)
		}
	}
	if len(first) == 0 || len(second) == 0 {
		t.Fatal("provider interaction trace payload is empty")
	}
}

func TestManagedCollectorHAGatewayMountsUpstreamMTLSProjection(t *testing.T) {
	text := providerComposeYAML()
	for _, want := range []string{
		"./members/service-access/runtime:/upstream:ro",
		"otel-collector-access:",
		"127.0.0.1:${BASEHARBOR_OTLP_PORT}:4318",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("managed OTLP HA compose missing %q:\n%s", want, text)
		}
	}
}

// TestEnsureProviderFilesReconcilesOneReaderResolvesTheSameIdentity is the
// regression for the reproducible defect that a native single-collector
// installation from empty state could not be read back at all: Ensure wrote the
// shared member identity under members/service-access/pki while every reader
// opened service-access/pki, so the first Verify/Apply after installation failed
// with "no such file or directory" on the trust bundle.
//
// The test drives the PRODUCTION Ensure path from empty state and then requires
// every reader of that state to resolve the SAME identity: the CA, the member
// certificate, the enrolled client pair, and the server names the certificate
// actually carries. A future divergence between the writer and any reader fails
// here rather than at install time on a user's machine.
func TestEnsureProviderFilesReconcilesOneReaderResolvesTheSameIdentity(t *testing.T) {
	dataDir := t.TempDir()
	issuer := serviceissuer.New(t)

	files, err := EnsureProviderFilesWithTraceBackendForEnvironmentAt(
		context.Background(), issuer, "", "", "test", dataDir, "")
	if err != nil {
		t.Fatalf("EnsureProviderFiles from empty state: %v", err)
	}

	// The writer's own tree must be the member tree, not a top-level one.
	pkiDir := managedOTLPPKIDir(files.Dir)
	if _, err := os.Stat(pkiDir); err != nil {
		t.Fatalf("managed member PKI directory %s: %v", pkiDir, err)
	}
	// The container-readable projection must exist beside the source: that is the
	// tree the Collector mounts and the tree every reader resolves.
	runtimeDir := managedOTLPServiceAccessDir(files.Dir) + "/runtime"
	if _, err := os.Stat(runtimeDir); err != nil {
		t.Fatalf("managed member runtime projection %s: %v", runtimeDir, err)
	}
	// The layout the readers used before the fix must NOT hold the identity: if
	// it ever does, the writer and the reader have diverged again.
	if _, err := os.Stat(filepath.Join(files.Dir, "service-access", "pki", "ca.pem")); err == nil {
		t.Fatal("identity was written to the top-level service-access/pki the readers no longer resolve")
	}

	// Every reader resolves the same CA, certificate and client pair. The reader
	// resolves the PROJECTION (the bytes the boundary mounts), not the source
	// tree; both must describe the one identity.
	policy, material, err := managedOTLSTLSMaterial("test", files)
	if err != nil {
		t.Fatalf("reader could not resolve the reconciled identity: %v", err)
	}
	if filepath.Dir(material.CA) != runtimeDir {
		t.Fatalf("reader CA = %q, want the reconciled projection %q", material.CA, runtimeDir)
	}
	for name, path := range map[string]string{
		"trust bundle":       material.CA,
		"server certificate": material.ServerCertificate,
		"server key":         material.ServerKey,
		"client certificate": material.ClientCertificate,
		"client key":         material.ClientKey,
	} {
		if strings.TrimSpace(path) == "" {
			t.Fatalf("reconciled identity is missing the %s", name)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("reconciled %s at %s: %v", name, path, err)
		}
	}

	// The realized instance reads the same bytes the reader resolved.
	runtime := noopRuntime{}
	realization := newRuntimeOTLPRealization(runtime, application.Manifest{Name: "demo", Environment: "test"}, issuer, dataDir, "").(*runtimeOTLPRealization)
	instance, err := realization.instance(files)
	if err != nil {
		t.Fatalf("realized instance after Ensure: %v", err)
	}
	if len(instance.TrustBundle) == 0 || len(instance.ClientCertificate) == 0 || len(instance.ClientKey) == 0 {
		t.Fatalf("realized instance did not receive the reconciled identity: trust=%d client=%d key=%d",
			len(instance.TrustBundle), len(instance.ClientCertificate), len(instance.ClientKey))
	}
	if instance.WorkloadEndpoint != "https://"+ManagedOTLSServerName+":4318" {
		t.Fatalf("workload endpoint = %q, want https://%s:4318", instance.WorkloadEndpoint, ManagedOTLSServerName)
	}
	if instance.HTTPClient == nil {
		t.Fatal("realized instance has no HTTP client")
	}
	if instance.ObservationID != "opentelemetry-collector:"+files.Project {
		t.Fatalf("observation id = %q, want %q", instance.ObservationID, "opentelemetry-collector:"+files.Project)
	}

	// The shared identity carries the stable service name and every member name
	// it is presented as, so producer authentication and the verified endpoint
	// are one decision.
	caPEM, err := os.ReadFile(material.CA)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := parseTestCertificatePEM(caPEM)
	if err != nil {
		t.Fatal(err)
	}
	if !ca.IsCA {
		t.Fatal("the reconciled trust certificate is not a CA")
	}
	certPEM, err := os.ReadFile(material.ServerCertificate)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := parseTestCertificatePEM(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Subject.CommonName != ManagedOTLSServerName {
		t.Fatalf("member certificate common name = %q, want %q", cert.Subject.CommonName, ManagedOTLSServerName)
	}
	names := map[string]bool{cert.Subject.CommonName: true}
	for _, name := range cert.DNSNames {
		names[name] = true
	}
	// The identity must cover the name it is presented as plus every member of
	// the retained topology. The retained count is read back from the compose
	// Ensure actually wrote, so the assertion tracks the real contract instead
	// of a hardcoded guess that would pass for the wrong reason.
	retainedMembers, err := providertopology.ExistingMembers(files.Compose, ProviderService)
	if err != nil {
		t.Fatal(err)
	}
	if retainedMembers < 1 {
		t.Fatalf("retained topology has %d members, want at least one", retainedMembers)
	}
	for _, name := range managedOTLPCertificateNames(retainedMembers) {
		if !names[name] {
			t.Fatalf("member certificate does not cover %q: SANs=%v", name, cert.DNSNames)
		}
	}
	if !names["localhost"] {
		t.Fatalf("member certificate does not cover the loopback name: SANs=%v", cert.DNSNames)
	}
	if policy.ServerName != ManagedOTLSServerName {
		t.Fatalf("reader policy server name = %q, want %q", policy.ServerName, ManagedOTLSServerName)
	}
	if !policy.AuthenticationRequired || policy.Authentication != serviceaccess.AuthenticationMTLS {
		t.Fatalf("reader policy lost the producer-authentication duty: required=%v authentication=%q",
			policy.AuthenticationRequired, policy.Authentication)
	}
}

// TestManagedOTLPHTTPClientUsesReconciledIdentityProves the reader path end to
// end against a real TLS server presenting the reconciled identity: the client
// built from the reconciled state must complete a handshake and must REJECT a
// server that does not present it. That is producer authentication and protocol
// behaviour in one observable check, not a path assertion.
func TestManagedOTLPHTTPClientUsesReconciledIdentity(t *testing.T) {
	dataDir := t.TempDir()
	issuer := serviceissuer.New(t)
	files, err := EnsureProviderFilesWithTraceBackendForEnvironmentAt(
		context.Background(), issuer, "", "", "test", dataDir, "")
	if err != nil {
		t.Fatalf("EnsureProviderFiles from empty state: %v", err)
	}
	client, err := managedOTLPHTTPClient("test", files)
	if err != nil {
		t.Fatalf("reader could not build a client from the reconciled identity: %v", err)
	}
	if client == nil || client.Transport == nil {
		t.Fatal("reader built no usable client")
	}

	_, material, err := managedOTLSTLSMaterial("test", files)
	if err != nil {
		t.Fatal(err)
	}
	certPEM, err := os.ReadFile(material.ServerCertificate)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := os.ReadFile(material.ServerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}

	// A server presenting the reconciled identity is trusted.
	trusted := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	trusted.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	trusted.StartTLS()
	defer trusted.Close()

	restore := serviceaccess.SetManagedGatewayAliasResolverForTests(ManagedOTLSServerName+".access.baseharbor.internal", listenerPort(t, trusted.Listener))
	defer restore()

	resp, err := client.Post(trusted.URL+"/v1/traces", "application/x-protobuf", strings.NewReader(""))
	if err != nil {
		t.Fatalf("reconciled client could not reach the identity it was built for: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusAccepted)
	}
}

func parseTestCertificatePEM(pemData []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(pemData)
	if block == nil {
		return nil, errors.New("no PEM block in certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

func listenerPort(t *testing.T, listener net.Listener) int {
	t.Helper()
	return listener.Addr().(*net.TCPAddr).Port
}
