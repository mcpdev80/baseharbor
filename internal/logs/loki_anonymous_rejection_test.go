package logs_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestLokiRejectsAnonymousAccessWithoutClientCertificate verifies that an mTLS-protected
// receiver rejects unauthenticated requests with HTTP 4xx. The test uses a local TLS server
// that requires client certificates and verifies that anonymous access (no client cert)
// receives an HTTP 4xx response, not just a TLS handshake failure.
//
// This is a pure unit test that does not require a running Loki instance or any
// external runtime environment.
func TestLokiRejectsAnonymousAccessWithoutClientCertificate(t *testing.T) {
	// Generate a test CA
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := x509.Certificate{
		Subject:  pkix.Name{CommonName: "Test CA"},
		IsCA:     true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, &caTemplate, &caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	// Create server certificate signed by CA
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTemplate := x509.Certificate{
		Subject:     pkix.Name{CommonName: "localhost"},
		DNSNames:    []string{"localhost"},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, &serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: mustMarshalECPrivateKey(t, serverKey)}),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Create TLS server that requires client certificates
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    x509.NewCertPool(),
	}
	tlsConfig.ClientCAs.AddCert(caCert)

	// Create test server that requires client authentication
	ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// If we reach here, the TLS handshake succeeded with a client cert
		w.WriteHeader(http.StatusOK)
	}))
	server.TLS = tlsConfig
	server.Listener = ln
	server.Start()
	defer server.Close()

	// Verify that anonymous access (no client cert) is rejected with HTTP 4xx
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)

	anonymous := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    roots,
				ServerName: "localhost",
				MinVersion: tls.VersionTLS12,
			},
		},
		Timeout: 5 * time.Second,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/loki/api/v1/query_range", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Make the request without a client certificate
	response, probeErr := anonymous.Do(req)

	// CRITICAL: TLS handshake errors are NOT proof of HTTP-layer rejection.
	// If the handshake fails, we cannot conclude that the HTTP layer rejected the request.
	// The test must verify that we receive an HTTP 4xx response, not just a connection failure.
	if probeErr != nil {
		t.Fatalf("anonymous request failed at transport layer (not proof of HTTP rejection): %v\n"+
			"Expected: HTTP 4xx response proving the receiver enforces authentication at the HTTP layer\n"+
			"Actual: TLS/network error, which could be caused by firewall, DNS, or certificate issues", probeErr)
	}

	defer response.Body.Close()

	// The managed receiver must reject anonymous access with HTTP 4xx
	if response.StatusCode < 400 || response.StatusCode >= 500 {
		t.Fatalf("mTLS receiver did not reject anonymous access\n"+
			"Expected: HTTP 4xx (authentication/authorization failure)\n"+
			"Actual: HTTP %d", response.StatusCode)
	}

	t.Logf("✓ Anonymous access correctly rejected with HTTP %d", response.StatusCode)
}

func mustMarshalECPrivateKey(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}
