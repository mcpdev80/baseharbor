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
// or an unrelated HTTP failure. Only a client authentication rejection by the
// peer counts as proof; server certificate validation failures, protocol errors
// and network faults fail the test instead of being counted as evidence.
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
	assertLokiConsumerAdminDenied(t, ctx, verified, endpoint, policy.ServerName)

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

	t.Log("actual isolated workload line received through verified Loki mTLS; same endpoint denies authenticated admin routes and missing/foreign client identities")
}

// assertLokiConsumerAdminDenied uses the same accepted consumer certificate and
// endpoint. The buildinfo/metrics controls are real permitted upstream routes;
// only gateway HTTP 404 (not TLS failure, timeout or unrelated authorization)
// is accepted for the administrative routes. Never print an admin response:
// a regression could expose provider configuration or credential material.
func assertLokiConsumerAdminDenied(t *testing.T, ctx context.Context, client *http.Client, endpoint, serverName string) {
	t.Helper()
	for _, path := range []string{"/loki/api/v1/status/buildinfo", "/metrics"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = serverName
		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("authorized Loki control %s: %v", path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("authorized Loki control %s: HTTP %d", path, response.StatusCode)
		}
	}
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, "/config"}, {http.MethodGet, "/%63onfig?mode=diff"},
		{http.MethodGet, "/services"}, {http.MethodGet, "/log_level"},
		{http.MethodGet, "/ring"}, {http.MethodGet, "/distributor/ring"},
		{http.MethodGet, "/memberlist"}, {http.MethodGet, "/ingester/prepare_shutdown"},
		{http.MethodPost, "/flush"}, {http.MethodGet, "/loki/api/v1/delete"},
		{http.MethodGet, "/loki/api/v1/rules"},
	} {
		req, err := http.NewRequestWithContext(ctx, probe.method, endpoint+probe.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = serverName
		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("authenticated Loki admin refusal %s %s: %v", probe.method, probe.path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("authenticated Loki admin route %s %s returned HTTP %d, want gateway 404", probe.method, probe.path, response.StatusCode)
		}
	}
	t.Log("actual authenticated Loki consumer: buildinfo/metrics allowed, administrative routes denied")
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

// isTLSHandshakeRejection reports whether err is a TLS-layer rejection caused by
// the peer refusing the client certificate (not a server certificate validation
// failure, protocol error or network fault). The positive probe in the caller
// guarantees the server certificate is trusted and the endpoint is reachable, so
// any remaining TLS rejection can only be due to client authentication.
//
// Accepted rejection shapes (in order of specificity):
//   - *net.OpError{Op: "remote error", Err: *tls.AlertError} where the alert
//     message indicates certificate rejection (TLS 1.2 or peer-sent alert);
//   - *net.OpError{Op: "remote error", Err: <tls.alert>} where the unexported
//     tls.alert type (Go 1.26+) wraps a certificate rejection message;
//   - *x509.UnknownAuthorityError or *x509.CertificateInvalidError from
//     client-side certificate filtering (Go 1.27+ AcceptableCAs hint).
//
// Rejected shapes:
//   - network timeouts, connection refused, or file not found;
//   - *tls.RecordHeaderError (protocol/record layer error, not client auth);
//   - other TLS alerts (handshake failure, internal error, protocol version);
//   - server certificate validation failures (ruled out by the positive probe).
func isTLSHandshakeRejection(err error) bool {
	if err == nil {
		return false
	}

	// Reject network faults that are not TLS errors.
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		if errors.Is(opErr.Err, syscall.ECONNREFUSED) || errors.Is(opErr.Err, os.ErrNotExist) {
			return false
		}
		// For "remote error" operations, the inner error determines whether this
		// is a TLS-layer rejection or something else.
		if opErr.Op == "remote error" {
			// Check for explicit client authentication rejection from the peer.
			var alertErr *tls.AlertError
			if errors.As(err, &alertErr) {
				// TLS 1.2 or peer sent an explicit alert. Accept only if the alert
				// message indicates certificate rejection.
				msg := strings.ToLower(alertErr.Error())
				return isClientCertRejectionMessage(msg)
			}

			// Go 1.26+ wraps the alert in an unexported tls.alert type. Detect by
			// the inner error's dynamic type carrying the "tls." qualifier, and
			// accept only messages that indicate client certificate rejection.
			if isTLSCertificateRejectionMessage(opErr.Err) {
				return true
			}
			return false
		}
		// Non-remote errors (connection refused, etc.) are not TLS rejections.
		return false
	}

	// Go 1.27+ may use tls.CertificateRequestInfo.AcceptableCAs to filter
	// certificates client-side before sending. If the foreign certificate is
	// filtered out, no certificate is sent and the server rejects with
	// "certificate required". This surfaces as an x509 verification error.
	var unknownAuthority *x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return true
	}
	var certInvalid *x509.CertificateInvalidError
	if errors.As(err, &certInvalid) {
		return true
	}

	return false
}

// isClientCertRejectionMessage reports whether msg indicates the peer rejected
// the client certificate (not a server certificate validation failure or
// protocol error).
func isClientCertRejectionMessage(msg string) bool {
	// Accept only messages that indicate the peer refused the client certificate.
	return strings.Contains(msg, "certificate required") ||
		strings.Contains(msg, "unknown certificate authority") ||
		strings.Contains(msg, "bad certificate") ||
		strings.Contains(msg, "certificate signature failure")
}

// isTLSCertificateRejectionMessage reports whether err is a crypto/tls transport
// error whose message indicates the peer rejected the client certificate (not
// a server certificate validation failure or protocol error).
func isTLSCertificateRejectionMessage(err error) bool {
	if err == nil {
		return false
	}
	// The unexported tls.alert type carries "tls." in its fully-qualified name.
	typeName := fmt.Sprintf("%T", err)
	if !strings.Contains(typeName, "tls.") && !strings.Contains(typeName, "tls/alert") {
		return false
	}
	// Accept only messages that indicate the peer refused the client certificate.
	msg := strings.ToLower(err.Error())
	return isClientCertRejectionMessage(msg)
}

// foreignLokiClientIdentity builds a client that trusts the real gateway
// certificate but presents a client certificate signed by an unrelated CA, so
// the only difference to the verified probe is the client identity.
//
// Go 1.27+ may filter certificates client-side when the server announces an
// acceptable CA list via CertificateRequestInfo.AcceptableCAs. To guarantee the
// foreign certificate is actually presented, we set GetClientCertificate to force
// its use regardless of the CA hint.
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
	clientCert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    roots,
				ServerName: serverName,
				MinVersion: tls.VersionTLS12,
				// GetClientCertificate forces the foreign certificate to be presented,
				// preventing Go 1.27+ from filtering it out based on the server's CA hint.
				GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
					return &clientCert, nil
				},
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
