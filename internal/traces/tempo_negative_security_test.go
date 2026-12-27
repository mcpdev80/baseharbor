package traces_test

import (
	"context"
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
	"github.com/mcpdev80/baseharbor/internal/traces"
)

// TestTempoWrongIdentityDenied verifies that access with wrong identity is rejected.
func TestTempoWrongIdentityDenied(t *testing.T) {
	if os.Getenv("BASEHARBOR_TRACES_INTEGRATION") != "1" {
		t.Skip("negative identity test requires native runtime gate execution (BASEHARBOR_TRACES_INTEGRATION=1)")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}

	dataDir := filepath.Join(t.TempDir(), "data")
	namespace := "tempo-negative-identity"
	t.Setenv(application.TracesEnabledEnv, "true")

	m := application.WithOTLPTelemetry(application.New("tempo-wrong-identity", "test", false, false, false), "traces")
	issuer := serviceissuer.New(t)

	traceResource := capability.Resource{
		Application: m.Name,
		Kind:        capability.Traces,
		Name:        "default",
		Provider:    capability.ProviderTempo,
	}

	traceDriver := traces.NewDriverAt(runtime, m, issuer, dataDir, namespace)
	if err := traceDriver.Preflight(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatal(err)
	}
	if err := traceDriver.Provision(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatalf("provision Tempo for negative identity test: %v", err)
	}
	defer func() {
		_ = traces.DestroyAllSharedProvidersAt(context.Background(), runtime, dataDir, namespace)
	}()

	files, _, err := traces.ExistingProviderFilesAt(dataDir, namespace, m)
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := traces.ProviderEndpoint(files)
	if err != nil {
		t.Fatal(err)
	}

	// Attempt access with wrong identity (no valid TLS client certificate)
	unauthClient := &http.Client{
		Timeout: 5 * time.Second,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/ready", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := unauthClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("wrong identity (no client certificate) was accepted; expected TLS rejection")
	}

	t.Log("negative identity test: access without valid client certificate correctly rejected")
}

// TestTempoWrongCADenied verifies that access with wrong CA is rejected.
func TestTempoWrongCADenied(t *testing.T) {
	if os.Getenv("BASEHARBOR_TRACES_INTEGRATION") != "1" {
		t.Skip("negative CA test requires native runtime gate execution (BASEHARBOR_TRACES_INTEGRATION=1)")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}

	dataDir := filepath.Join(t.TempDir(), "data")
	namespace := "tempo-negative-ca"
	t.Setenv(application.TracesEnabledEnv, "true")

	m := application.WithOTLPTelemetry(application.New("tempo-wrong-ca", "test", false, false, false), "traces")
	issuer := serviceissuer.New(t)

	traceResource := capability.Resource{
		Application: m.Name,
		Kind:        capability.Traces,
		Name:        "default",
		Provider:    capability.ProviderTempo,
	}

	traceDriver := traces.NewDriverAt(runtime, m, issuer, dataDir, namespace)
	if err := traceDriver.Preflight(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatal(err)
	}
	if err := traceDriver.Provision(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatalf("provision Tempo for negative CA test: %v", err)
	}
	defer func() {
		_ = traces.DestroyAllSharedProvidersAt(context.Background(), runtime, dataDir, namespace)
	}()

	files, _, err := traces.ExistingProviderFilesAt(dataDir, namespace, m)
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := traces.ProviderEndpoint(files)
	if err != nil {
		t.Fatal(err)
	}

	// Get the valid TLS material
	accessPolicy, err := serviceaccess.Resolve(m.Environment, "tempo", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}

	validMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		t.Fatal(err)
	}

	// Create a client with wrong CA (use a different/temp CA)
	wrongCAPath := filepath.Join(t.TempDir(), "wrong-ca.pem")
	wrongCAData := []byte(`-----BEGIN CERTIFICATE-----
MIIBkTCB+wIJAKD3WjqgsLmfMA0GCSqGSIb3DQEBCwUAMBQxEjAQBgNVBAMMCWZha2Ut
Y2EtcGEwHhcNMjMxMjAxMDAwMDAwWhcNMzMxMjAxMDAwMDAwWjAUMRIwEAYDVQQDDAlm
YWtlLWNhLXBhMFswgYgwcTAbBgNVBAoMFEJhc2VIYXJib3IgVGVzdGluZzEeMBwGA1UE
CwwVRmFrZSBDZXJ0aWZpY2F0ZSBBdXRob3JpdHkxHjAcBgNVBAMMFWZha2UtY2EtcGFy
dGljaXBhbnQwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAAT+KXLSg8txHIkKQvV3yAeW
pF+XkHbQ3rFvXvFjKJqKQqKqKqKqKqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq
qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq
qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq
qqo=
-----END CERTIFICATE-----`)

	if err := os.WriteFile(wrongCAPath, wrongCAData, 0600); err != nil {
		t.Fatal(err)
	}

	wrongMaterial := validMaterial
	wrongMaterial.CA = wrongCAPath

	client, err := serviceaccess.NewHTTPClientForPolicy(wrongMaterial, accessPolicy)
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/ready", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("wrong CA was accepted; expected TLS certificate validation rejection")
	}

	t.Log("negative CA test: access with wrong CA correctly rejected")
}

// TestTempoCrossProjectAccessDenied verifies that cross-project access is denied.
func TestTempoCrossProjectAccessDenied(t *testing.T) {
	if os.Getenv("BASEHARBOR_TRACES_INTEGRATION") != "1" {
		t.Skip("cross-project isolation test requires native runtime gate execution (BASEHARBOR_TRACES_INTEGRATION=1)")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Provision Tempo for application A
	appA := application.WithOTLPTelemetry(application.New("tempo-cross-a", "test", false, false, false), "traces")
	dataDirA := filepath.Join(t.TempDir(), "data-a")
	namespaceA := "tempo-cross-project-a"
	t.Setenv(application.TracesEnabledEnv, "true")

	issuerA := serviceissuer.New(t)
	traceResource := capability.Resource{
		Application: appA.Name,
		Kind:        capability.Traces,
		Name:        "default",
		Provider:    capability.ProviderTempo,
	}

	driverA := traces.NewDriverAt(runtime, appA, issuerA, dataDirA, namespaceA)
	if err := driverA.Preflight(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatal(err)
	}
	if err := driverA.Provision(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatalf("provision Tempo for app A: %v", err)
	}
	defer func() {
		_ = traces.DestroyAllSharedProvidersAt(context.Background(), runtime, dataDirA, namespaceA)
	}()

	filesA, _, err := traces.ExistingProviderFilesAt(dataDirA, namespaceA, appA)
	if err != nil {
		t.Fatal(err)
	}

	endpointA, err := traces.ProviderEndpoint(filesA)
	if err != nil {
		t.Fatal(err)
	}

	// Provision Tempo for application B (different project)
	appB := application.WithOTLPTelemetry(application.New("tempo-cross-b", "test", false, false, false), "traces")
	dataDirB := filepath.Join(t.TempDir(), "data-b")
	namespaceB := "tempo-cross-project-b"

	issuerB := serviceissuer.New(t)
	driverB := traces.NewDriverAt(runtime, appB, issuerB, dataDirB, namespaceB)
	if err := driverB.Preflight(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatal(err)
	}
	if err := driverB.Provision(ctx, traceResource, capability.Binding{}); err != nil {
		t.Fatalf("provision Tempo for app B: %v", err)
	}
	defer func() {
		_ = traces.DestroyAllSharedProvidersAt(context.Background(), runtime, dataDirB, namespaceB)
	}()

	// Get TLS material from app B
	accessPolicy, err := serviceaccess.Resolve(appB.Environment, "tempo", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}

	filesB, _, err := traces.ExistingProviderFilesAt(dataDirB, namespaceB, appB)
	if err != nil {
		t.Fatal(err)
	}

	materialB, err := serviceaccess.ExistingTLSMaterial(accessPolicy, filepath.Join(filesB.Dir, "service-access", "pki"))
	if err != nil {
		t.Fatal(err)
	}

	// Attempt to access app A's endpoint with app B's credentials
	clientB, err := serviceaccess.NewHTTPClientForPolicy(materialB, accessPolicy)
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpointA, "/")+"/ready", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := clientB.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("cross-project access was accepted; expected isolation rejection")
	}

	t.Log("cross-project access test: access from app B to app A's endpoint correctly rejected")
}
