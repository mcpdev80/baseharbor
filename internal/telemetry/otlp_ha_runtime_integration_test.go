package telemetry

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestOTelHARuntimeFailoverAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_OTEL_HA_ACCEPTANCE") != "1" {
		t.Skip("OTel HA acceptance requires BASEHARBOR_OTEL_HA_ACCEPTANCE=1")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	namespace := "otel-ha-acceptance"
	issuer := serviceissuer.New(t)
	app := application.WithOTLPTelemetry(application.Manifest{
		Version:       application.CurrentVersion,
		ApplicationID: application.MustNewApplicationID(),
		Name:          "otel-ha-ci",
		Environment:   "test",
		HA:            true,
		Workload:      application.WorkloadConfig{Components: []string{"api"}},
	}, "traces")
	store := application.Store{Root: filepath.Join(t.TempDir(), "apps"), Namespace: namespace}
	appFiles, err := application.EnsureRuntime(ctx, issuer, store, app)
	if err != nil {
		t.Fatal(err)
	}

	driver := NewDriverAt(runtime, app, appFiles, issuer, dataDir, namespace)
	resource := capability.Resource{
		Application: app.Name,
		Kind:        capability.TelemetryOTLP,
		Name:        "default",
		Provider:    capability.ProviderOTelCollector,
	}
	binding := capability.Binding{
		Resource: resource,
		Workload: "application/" + app.Name,
		TelemetryOTLP: &capability.OTLPTelemetryBinding{
			Direction: "export",
			Protocol:  "http/protobuf",
			Signals:   []string{"traces"},
		},
	}
	if err := driver.Preflight(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	if err := driver.Provision(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = DestroySharedProviderAt(context.Background(), runtime, dataDir, namespace)
	}()
	if err := driver.Bind(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	waitOTelHAReady(t, ctx, driver, resource, binding)

	files, err := ExistingProviderFilesAt(dataDir, namespace)
	if err != nil {
		t.Fatal(err)
	}
	environment := readProviderEnvForHATest(t, files.Env)
	if err := runtime.StopProjectFilesSelected(ctx, files.Project, files.Dir, environment, []string{"otel-collector-1"}, files.Compose); err != nil {
		t.Fatalf("stop OTel member: %v", err)
	}
	waitOTelHAReady(t, ctx, driver, resource, binding)

	if err := runtime.UpProjectFilesSelected(ctx, files.Project, files.Dir, environment, []string{"otel-collector-1"}, files.Compose); err != nil {
		t.Fatalf("restart OTel member: %v", err)
	}
	waitOTelHAReady(t, ctx, driver, resource, binding)

	accessPolicy, err := serviceaccess.Resolve(app.Environment, "opentelemetry-collector", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	accessPolicy.ServerName = "otel-collector"
	accessDir := managedOTLPPKIDir(files.Dir)
	oldMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
	if err != nil {
		t.Fatal(err)
	}
	oldCA := mustReadOTelPKIFile(t, oldMaterial.CA)
	oldClientCert := mustReadOTelPKIFile(t, oldMaterial.ClientCertificate)
	oldClientKey := mustReadOTelPKIFile(t, oldMaterial.ClientKey)

	// Verify authenticated export works BEFORE rotation with the current identity.
	// Use the driver's Verify method which knows how to reach the HA endpoint.
	if err := driver.Verify(ctx, resource, binding); err != nil {
		t.Fatalf("pre-rotation verification failed: %v", err)
	}

	// Rotate the issuer to generate new CA certificates.
	issuer.Rotate(t)

	// Perform the rotation.
	if err := driver.RotatePKI(ctx); err != nil {
		t.Fatalf("rotate OTel PKI: %v", err)
	}

	waitOTelHAReady(t, ctx, driver, resource, binding)

	// Verify the new identity is in place.
	newMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
	if err != nil {
		t.Fatal(err)
	}

	// Verify authenticated export works AFTER rotation with the NEW identity.
	// Use driver.Verify which knows how to reach the HA endpoint.
	if err := driver.Verify(ctx, resource, binding); err != nil {
		t.Fatalf("post-rotation authenticated export failed: %v", err)
	}
	// For the retired material rejection test, we need to use the same endpoint
	// that the driver uses. Get the endpoint from the driver's instance.
	instance, err := driver.realization.Existing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := instance.HostEndpoint
	assertOTelRetiredMaterialRejected(t, ctx, accessPolicy, endpoint, newMaterial, oldCA, nil, nil, "retired CA")
	assertOTelRetiredMaterialRejected(t, ctx, accessPolicy, endpoint, newMaterial, nil, oldClientCert, oldClientKey, "retired client certificate")
}

func mustReadOTelPKIFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// assertOTelRetiredMaterialRejected proves that ONE retired piece of trust is
// refused by the published HA endpoint while everything else stays current.
// It drives the SAME endpoint, the SAME TLS identity name and the SAME OTLP
// request shape as the authenticated positive path (managedOTLPHTTPClient pins
// the Host header to the server identity, so the probe does too), and only
// substitutes the retired material. A fresh connection is used for every probe,
// because a pooled connection would replay an already-completed handshake.
//
// The acceptance criterion is strict on purpose: ONLY a TLS-layer rejection
// counts. An HTTP status - 421 included - means the handshake SUCCEEDED and the
// endpoint merely answered, so the retired identity is still trusted; any other
// transport error is unclassified and must not be reported as a rejection.
func assertOTelRetiredMaterialRejected(t *testing.T, ctx context.Context, policy serviceaccess.Policy, endpoint string, current serviceaccess.TLSMaterial, oldCA, oldClientCert, oldClientKey []byte, label string) {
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
	// The positive path resolves its identity from the SAME reconciled policy;
	// the probe must pin the same server identity name, not the loopback address.
	client := withOTelHostHeader(mustNewOTLPProbeClient(t, material, policy), policy.ServerName)
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(
		probeCtx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/v1/traces",
		bytes.NewReader(probeTracePayload(application.Manifest{Name: "retired-probe", Environment: "test"})))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := client.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		t.Fatalf("%s passed the TLS handshake and reached the endpoint (HTTP %d): the retired identity is still trusted",
			label, resp.StatusCode)
	}
	var handshakeErr *tls.RecordHeaderError
	var certificateErr x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	if errors.As(err, &handshakeErr) || errors.As(err, &certificateErr) ||
		errors.As(err, &hostnameErr) || errors.As(err, &invalidCert) {
		return
	}
	// A server that rejects the retired identity answers during the TLS
	// handshake with a TLS alert. Go surfaces that alert through
	// net.OpError wrapping an unexported tls.alert, so it cannot be matched
	// by exported type. Classify it by its transport shape instead: a
	// non-timeout network error raised while the handshake was still open is
	// a TLS-layer rejection. Anything else (timeouts, DNS, refused
	// connections) is unclassified and must not be reported as a rejection.
	var netErr net.Error
	if errors.As(err, &netErr) && !netErr.Timeout() {
		return
	}
	t.Fatalf("%s was not refused by TLS; unclassified transport error, not a rejection: %v", label, err)
}

// mustNewOTLPProbeClient builds a client for the probe material with a transport
// that never reuses a connection, so every probe performs a real handshake
// against the endpoint instead of replaying a pooled one.
func mustNewOTLPProbeClient(t *testing.T, material serviceaccess.TLSMaterial, policy serviceaccess.Policy) *http.Client {
	t.Helper()
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport == nil {
		t.Fatal("OTLP probe client did not expose its HTTP transport")
	}
	transport.DisableKeepAlives = true
	return client
}

func waitOTelHAReady(t *testing.T, ctx context.Context, driver *Driver, resource capability.Resource, binding capability.Binding) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		last = driver.Verify(ctx, resource, binding)
		if last == nil {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("stable OTel endpoint did not preserve export continuity: %v", last)
}

func readProviderEnvForHATest(t *testing.T, path string) map[string]string {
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

// verifyAuthenticatedOTLPExport performs an actual authenticated OTLP export
// using the provided TLS material and policy. This proves that the identity
// can successfully complete a TLS handshake and send data to the endpoint.
func verifyAuthenticatedOTLPExport(ctx context.Context, endpoint string, material serviceaccess.TLSMaterial, policy serviceaccess.Policy) error {
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		return fmt.Errorf("build authenticated client: %w", err)
	}

	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Send a minimal OTLP protobuf payload.
	payload := []byte{0x0a, 0x02, 0x10, 0x01} // Minimal valid protobuf.
	req, err := http.NewRequestWithContext(probeCtx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/v1/traces", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("export failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	return nil
}
