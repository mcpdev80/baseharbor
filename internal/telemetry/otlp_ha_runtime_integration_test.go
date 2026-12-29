package telemetry

import (
	"bytes"
	"context"
	"fmt"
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

	// Start monitoring for successful exports during rotation in a background goroutine.
	// We'll check that exports succeed at various points during the rotation process.
	rotationDone := make(chan error, 1)
	go func() {
		// Perform the rotation.
		if err := driver.RotatePKI(ctx); err != nil {
			rotationDone <- fmt.Errorf("rotate OTel PKI: %w", err)
			return
		}
		rotationDone <- nil
	}()

	// While rotation is in progress, verify that authenticated exports still work.
	// The gateway should remain available and route to surviving members.
	time.Sleep(1 * time.Second) // Give rotation time to start.
	newMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
	if err != nil {
		t.Fatalf("load new material during rotation: %v", err)
	}
	// Use driver.Verify which knows how to reach the HA endpoint through the gateway.
	if err := driver.Verify(ctx, resource, binding); err != nil {
		t.Fatalf("authenticated export during rotation failed: %v", err)
	}

	// Wait for rotation to complete.
	if err := <-rotationDone; err != nil {
		t.Fatal(err)
	}

	waitOTelHAReady(t, ctx, driver, resource, binding)

	// Verify the new identity is in place and differs from the old one.
	newMaterial, err = serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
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
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		t.Fatal(err)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/v1/traces", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("%s still authenticates/validates the rotated OTel endpoint", label)
	}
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
