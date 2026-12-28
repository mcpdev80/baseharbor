package logs_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/logs"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// assertActualLokiConsumerLine proves the retained Loki proxy is reachable only
// through the managed mTLS gateway. Positive and negative probes hit the very
// same verified endpoint of an already provisioned fixture:
//
//  1. positive: the scoped consumer query with the verified client identity
//     succeeds and carries the emitted workload line. This proves the endpoint
//     is reachable, the gateway certificate is trusted by the managed bundle
//     and the enrolled client identity is accepted;
//  2. negative: the identical request without a client certificate, and with a
//     foreign client identity signed by an unrelated CA, is rejected by that
//     same TLS client authentication.
//
// The positive probe is the control that makes the negative probes evidence:
// after it succeeded on this endpoint with this trust bundle, a rejection can
// no longer be explained by a network fault, an untrusted gateway certificate
// or an unrelated HTTP failure. Only a TLS handshake rejection counts as proof
// of client authentication; every other error fails the test instead of being
// counted as evidence.
func assertActualLokiConsumerLine(t *testing.T, ctx context.Context, m application.Manifest, expected string) {
	t.Helper()
	files, err := logs.ExistingProviderFiles(m)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := logs.ProviderEndpoint(files)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := serviceaccess.Resolve(m.Environment, "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	query := fmt.Sprintf(`{baseharbor_application=%q,baseharbor_environment=%q,baseharbor_service="api"} |= %q`, m.Name, m.Environment, expected)
	values := url.Values{"query": {query}, "start": {strconv.FormatInt(now.Add(-10*time.Minute).UnixNano(), 10)}, "end": {strconv.FormatInt(now.UnixNano(), 10)}, "limit": {"10"}}

	verified, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		t.Fatal(err)
	}
	assertActualLokiConsumerQuery(t, ctx, verified, endpoint, values, policy.ServerName, "verified client identity", expected)

	roots, err := trustPool(material.CA)
	if err != nil {
		t.Fatal(err)
	}
	anonymous := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{RootCAs: roots, ServerName: policy.ServerName, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout: 5 * time.Second,
		},
		Timeout: 10 * time.Second,
	}
	assertLokiEndpointRejectsClientIdentity(t, ctx, anonymous, endpoint, values, policy.ServerName, "missing client certificate")

	foreign := foreignLokiClientIdentity(t, roots, policy.ServerName)
	assertLokiEndpointRejectsClientIdentity(t, ctx, foreign, endpoint, values, policy.ServerName, "foreign client identity")

	t.Log("actual isolated workload line received through verified Loki mTLS; the same verified endpoint rejects a missing and a foreign client identity through TLS client authentication")
}

// assertActualLokiConsumerQuery runs the scoped consumer query with the given
// client and requires the emitted workload line. Every failure here invalidates
// the following negative probes, because they are evidence only when the same
// verified endpoint is known to answer this exact request.
func assertActualLokiConsumerQuery(t *testing.T, ctx context.Context, client *http.Client, endpoint string, values url.Values, serverName, label, expected string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/loki/api/v1/query_range?"+values.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = serverName
	response, err := client.Do(req)
	if err != nil {
		t.Fatalf("verified Loki consumer query with %s failed: %v", label, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("verified Loki consumer query with %s returned HTTP %d", label, response.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Values [][]string `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.Status != "success" {
		t.Fatalf("verified Loki consumer query with %s reported status %q", label, payload.Status)
	}
	for _, stream := range payload.Data.Result {
		for _, value := range stream.Values {
			if len(value) == 2 && strings.Contains(value[1], expected) {
				return
			}
		}
	}
	t.Fatal("Loki stream metadata alone does not prove the emitted consumer line")
}

// assertLokiEndpointRejectsClientIdentity requires the verified endpoint to
// reject the given client during the TLS handshake. Only a handshake rejection
// caused by the client identity is accepted as proof; network, trust and plain
// HTTP outcomes fail the test instead of silently standing in for evidence.
func assertLokiEndpointRejectsClientIdentity(t *testing.T, ctx context.Context, client *http.Client, endpoint string, values url.Values, serverName, label string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/loki/api/v1/query_range?"+values.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = serverName
	response, err := client.Do(req)
	if err == nil {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<16))
		_ = response.Body.Close()
		t.Fatalf("Loki gateway accepted %s: HTTP %d on %s\n%s", label, response.StatusCode, endpoint, strings.TrimSpace(string(body)))
	}
	if !isTLSHandshakeRejection(err) {
		t.Fatalf("Loki gateway rejection for %s was not a TLS handshake rejection and therefore proves no client authentication: %v", label, err)
	}
	t.Logf("Loki gateway rejected %s during the TLS handshake: %v", label, err)
}

func isTLSHandshakeRejection(err error) bool {
	if err == nil {
		return false
	}
	var headerErr tls.RecordHeaderError
	if errors.As(err, &headerErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && (errors.Is(opErr.Err, syscall.ECONNREFUSED) || errors.Is(opErr.Err, os.ErrNotExist)) {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"tls:", "handshake", "certificate", "bad certificate"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// foreignLokiClientIdentity builds a client that trusts the real gateway
// certificate but presents a client certificate signed by an unrelated CA, so
// the only difference to the verified probe is the client identity.
func foreignLokiClientIdentity(t *testing.T, roots *x509.CertPool, serverName string) *http.Client {
	t.Helper()
	issuer := serviceissuer.New(t)
	issued, err := issuer.Issue(context.Background(), serviceaccess.CertificateRequest{
		CommonName: "loki-access-negative-probe",
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clientCertificate := filepath.Join(dir, "foreign-client.pem")
	clientKey := filepath.Join(dir, "foreign-client-key.pem")
	if err := os.WriteFile(clientCertificate, issued.Certificate, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientKey, issued.PrivateKey, 0o600); err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:      roots,
				ServerName:   serverName,
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{pair},
			},
			TLSHandshakeTimeout: 5 * time.Second,
		},
		Timeout: 10 * time.Second,
	}
}

func trustPool(caPath string) (*x509.CertPool, error) {
	ca, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("actual receiver CA is invalid")
	}
	return roots, nil
}
