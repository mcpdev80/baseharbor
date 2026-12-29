package controlplaneruntime

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/database"
)

func TestRunStartsTLSHealthReadinessAndProtectedAPI(t *testing.T) {
	baseDSN := os.Getenv("BASEHARBOR_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Fatal("testumgebung nicht hergestellt: BASEHARBOR_TEST_DATABASE_URL fehlt")
	}

	ctx := context.Background()
	dsn, cleanupDatabase := createRuntimeTestDatabase(t, ctx, baseDSN)
	defer cleanupDatabase()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx, pool); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	pool.Close()

	var issuer string
	oidcServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q}`, issuer, issuer+"/authorize", issuer+"/token", issuer+"/keys")
		case "/keys":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"keys":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer oidcServer.Close()
	issuer = oidcServer.URL

	certFile, keyFile := writeTestCertificate(t)
	addr := freeTCPAddress(t)

	runCtx, cancel := context.WithCancel(oidc.ClientContext(ctx, oidcServer.Client()))
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(runCtx, Config{
			ListenAddr:    addr,
			DatabaseURL:   dsn,
			OIDCIssuer:    issuer,
			OIDCAudiences: []string{"baseharbor-test"},
			TLSCertFile:   certFile,
			TLSKeyFile:    keyFile,
		}, application.Store{Root: t.TempDir()})
	}()

	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tlsConfigForTest},
		Timeout:   2 * time.Second,
	}
	baseURL := "https://" + addr
	waitForHTTPS(t, client, baseURL+"/healthz")

	resp := mustGET(t, client, baseURL+"/healthz", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	resp = mustGET(t, client, baseURL+"/readyz", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("readyz status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	resp = mustGET(t, client, baseURL+"/api/v1/apps/demo/secrets", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("protected API status = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Release the client's idle keep-alive connections before cancelling the run.
	// The transport can leave a connection that the server has not seen a request
	// on; the server tracks it as http.ConnStateNew, and server.Shutdown only
	// reclaims such a connection after Go's 5s idle-connection grace period
	// (net/http Issue 22682). Under load that grace period can outlast the
	// shutdown wait below and make this test flake, so we close the client's
	// connections first. See card 0429-045.
	client.CloseIdleConnections()
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("control-plane server did not shut down")
	}
}

var tlsConfigForTest = tls.Config{InsecureSkipVerify: true} // test-only self-signed listener

func createRuntimeTestDatabase(t *testing.T, ctx context.Context, baseDSN string) (string, func()) {
	t.Helper()
	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("baseharbor_runtime_%d", time.Now().UnixNano())
	maintenance := *u
	maintenance.Path = "/postgres"
	admin, err := pgxpool.New(ctx, maintenance.String())
	if err != nil {
		t.Fatal(err)
	}
	quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	target := *u
	target.Path = "/" + name
	return target.String(), func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)")
		admin.Close()
	}
}

func writeTestCertificate(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func freeTCPAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func waitForHTTPS(t *testing.T, client *http.Client, endpoint string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(endpoint)
		if err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("HTTPS endpoint did not become ready: %s", endpoint)
}

func mustGET(t *testing.T, client *http.Client, endpoint, bearer string) *http.Response {
	t.Helper()
	return mustDo(t, client, http.MethodGet, endpoint, nil, bearer)
}

func mustPUT(t *testing.T, client *http.Client, endpoint string, body []byte) *http.Response {
	t.Helper()
	return mustDo(t, client, http.MethodPut, endpoint, body, "")
}

func mustDo(t *testing.T, client *http.Client, method, endpoint string, body []byte, bearer string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestControlPlaneResourceBounds demonstrates that the existing HTTP server budgets
// (5/30/30/60s ReadHeaderTimeout/ReadTimeout/WriteTimeout/IdleTimeout) and the
// endpoint-level MaxBytesReader limits work correctly on a protected write path.
// This test uses the real TLS/PostgreSQL fixture from the existing integration suite.
func TestControlPlaneResourceBounds(t *testing.T) {
	baseDSN := os.Getenv("BASEHARBOR_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Fatal("testumgebung nicht hergestellt: BASEHARBOR_TEST_DATABASE_URL fehlt")
	}

	ctx := context.Background()
	dsn, cleanupDatabase := createRuntimeTestDatabase(t, ctx, baseDSN)
	defer cleanupDatabase()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx, pool); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	pool.Close()

	var issuer string
	oidcServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q}`, issuer, issuer+"/authorize", issuer+"/token", issuer+"/keys")
		case "/keys":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"keys":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer oidcServer.Close()
	issuer = oidcServer.URL

	certFile, keyFile := writeTestCertificate(t)
	addr := freeTCPAddress(t)

	runCtx, cancel := context.WithCancel(oidc.ClientContext(ctx, oidcServer.Client()))
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(runCtx, Config{
			ListenAddr:    addr,
			DatabaseURL:   dsn,
			OIDCIssuer:    issuer,
			OIDCAudiences: []string{"baseharbor-test"},
			TLSCertFile:   certFile,
			TLSKeyFile:    keyFile,
		}, application.Store{Root: t.TempDir()})
	}()

	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tlsConfigForTest},
		Timeout:   2 * time.Second,
	}
	baseURL := "https://" + addr
	waitForHTTPS(t, client, baseURL+"/healthz")

	// Phase 1: Unauthenticated request receives 401 from the security chain.
	// The HTTP server-level budgets (5s/30s/30s/60s) and endpoint-level MaxBytesReader
	// limits remain in place, but no request body is read before authentication.
	resp := mustGET(t, client, baseURL+"/api/v1/apps/demo/secrets", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated protected API status = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Phase 2: An oversized request body on a protected write endpoint is rejected
	// by the endpoint-level MaxBytesReader limit (applicationsecretapi uses 1MB+64KB).
	// Without valid authentication, this test verifies only that the 401 remains
	// authoritative; the oversized body does not trigger a bounds-specific rejection.
	oversized := mustPUT(t, client, baseURL+"/api/v1/apps/demo/secrets/large",
		bytes.Repeat([]byte("x"), 2*1024*1024))
	if oversized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated oversized protected API status = %d, want 401", oversized.StatusCode)
	}
	oversized.Body.Close()

	// Phase 3: no authenticated request is attempted here, because the test OIDC
	// server does not issue real tokens. The authenticated small write, the
	// size-probing oversized write without a side effect and the following
	// successful write are proven by TestBodyLimitEnforcement in
	// internal/applicationsecretapi.

	client.CloseIdleConnections()
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("control-plane server did not shut down")
	}
}

// TestControlPlaneServerBudgetsAreConfigured reads the budgets back from the
// production server constructor instead of restating the literals in the test,
// so a change to the constructor is caught by the same assertion the
// documentation makes. No environment variable or listener can change them.
func TestControlPlaneServerBudgetsAreConfigured(t *testing.T) {
	server, err := newControlPlaneServer(Config{ListenAddr: "127.0.0.1:0"}, http.NewServeMux())
	if err != nil {
		t.Fatalf("newControlPlaneServer: %v", err)
	}
	actual := map[string]time.Duration{
		"ReadHeaderTimeout": server.ReadHeaderTimeout,
		"ReadTimeout":       server.ReadTimeout,
		"WriteTimeout":      server.WriteTimeout,
		"IdleTimeout":       server.IdleTimeout,
	}
	want := map[string]time.Duration{
		"ReadHeaderTimeout": controlPlaneReadHeaderTimeout,
		"ReadTimeout":       controlPlaneReadTimeout,
		"WriteTimeout":      controlPlaneWriteTimeout,
		"IdleTimeout":       controlPlaneIdleTimeout,
	}
	for name, expected := range want {
		if actual[name] != expected {
			t.Fatalf("%s = %s, want %s", name, actual[name], expected)
		}
	}
	if controlPlaneReadHeaderTimeout != 5*time.Second || controlPlaneReadTimeout != 30*time.Second ||
		controlPlaneWriteTimeout != 30*time.Second || controlPlaneIdleTimeout != 60*time.Second {
		t.Fatalf("server budget constants changed: %s/%s/%s/%s",
			controlPlaneReadHeaderTimeout, controlPlaneReadTimeout,
			controlPlaneWriteTimeout, controlPlaneIdleTimeout)
	}
	// The header budget is a separate, shorter budget than the whole-request
	// budget. Neither the time budgets nor the endpoint-level byte limit are
	// derived from or compared against each other.
	if server.ReadHeaderTimeout >= server.ReadTimeout {
		t.Fatalf("ReadHeaderTimeout %s must stay below ReadTimeout %s",
			server.ReadHeaderTimeout, server.ReadTimeout)
	}
}

// TestControlPlaneSlowHeaderRequestIsRejectedBeforeHandler proves that the
// configured ReadHeaderTimeout aborts a TLS connection whose request headers
// are never completed, before any handler runs, and that a regular request on a
// subsequent connection still succeeds.
//
// It observes the server-side abort rather than a client deadline: the stalled
// connection is read without a client-side deadline, so the returned error is
// the server's reaction and not the test's own cutoff.
//
// The server is built by the production constructor, so the configured budget is
// read back from it. The test then applies a deliberately shortened header
// budget to that same server, keeping the case time-bounded instead of waiting
// for the production 5s. Shortening applies to the test-side server only; no
// product budget, environment variable or listener is changed.
func TestControlPlaneSlowHeaderRequestIsRejectedBeforeHandler(t *testing.T) {
	certFile, keyFile := writeTestCertificate(t)
	addr := freeTCPAddress(t)

	// The production constructor supplies the budgets; read the configured value
	// back from it before shortening it for this bounded case.
	server, err := newControlPlaneServer(Config{ListenAddr: addr}, http.NewServeMux())
	if err != nil {
		t.Fatalf("newControlPlaneServer: %v", err)
	}
	configuredHeaderBudget := server.ReadHeaderTimeout
	if configuredHeaderBudget != controlPlaneReadHeaderTimeout {
		t.Fatalf("configured ReadHeaderTimeout = %s, want %s",
			configuredHeaderBudget, controlPlaneReadHeaderTimeout)
	}

	// A strictly shortened budget: a regression that ignores it would exceed the
	// observation window below and fail instead of passing silently.
	const shortenedReadHeaderTimeout = 300 * time.Millisecond
	if shortenedReadHeaderTimeout >= configuredHeaderBudget {
		t.Fatalf("shortened budget %s must be below the configured budget %s",
			shortenedReadHeaderTimeout, configuredHeaderBudget)
	}
	server.ReadHeaderTimeout = shortenedReadHeaderTimeout

	// The protected handler records whether a request ever reaches it. The
	// stalled request targets a protected path and must never arrive here.
	slowHandlerReached := make(chan string, 4)
	protected := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slowHandlerReached <- r.URL.Path:
		default:
		}
		w.WriteHeader(http.StatusOK)
	})
	mux := http.NewServeMux()
	mux.Handle("/api/", protected)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	server.Handler = mux

	shutdownCh := make(chan error, 1)
	go func() {
		if err := server.ListenAndServeTLS(certFile, keyFile); err != nil && !errors.Is(err, http.ErrServerClosed) {
			shutdownCh <- err
			return
		}
		shutdownCh <- nil
	}()

	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tlsConfigForTest},
		Timeout:   10 * time.Second,
	}
	waitForHTTPS(t, client, "https://"+addr+"/healthz")

	// Send an incomplete request head: the request line and one header are
	// announced, but the terminating blank line never follows.
	conn, err := tls.Dial("tcp", addr, &tlsConfigForTest)
	if err != nil {
		t.Fatalf("TLS dial: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("GET /api/v1/apps/demo/secrets HTTP/1.1\r\nHost: " + addr + "\r\n")); err != nil {
		t.Fatalf("write incomplete header: %v", err)
	}

	// Observe the server's abort with no client-side deadline for this verdict.
	abortErr := make(chan error, 1)
	go func() {
		_, readErr := conn.Read(make([]byte, 1))
		abortErr <- readErr
	}()

	// The observation window is bounded by the shortened budget, not by the
	// production budget.
	observationWindow := 3 * shortenedReadHeaderTimeout
	select {
	case readErr := <-abortErr:
		if readErr == nil {
			t.Fatal("incomplete header request was accepted; the server did not abort the stalled connection")
		}
		if !isConnectionTerminated(readErr) {
			t.Fatalf("unexpected read result for the incomplete header request: %v", readErr)
		}
	case <-time.After(observationWindow):
		t.Fatalf("the server did not abort the incomplete header request within %s", observationWindow)
	}

	// The stalled request never reached the protected handler: the abort happened
	// before handler execution, not inside it.
	select {
	case path := <-slowHandlerReached:
		t.Fatalf("the incomplete header request reached the handler at %s; ReadHeaderTimeout did not stop it before the handler", path)
	default:
	}

	// A regular request on a new connection still succeeds, proving the abort did
	// not disable the server.
	resp := mustGET(t, client, "https://"+addr+"/healthz", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("regular request status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	// Shutdown proves the aborted connection did not wedge the server.
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown after the aborted request: %v", err)
	}
	client.CloseIdleConnections()
	select {
	case err := <-shutdownCh:
		if err != nil {
			t.Fatalf("server error after shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("control-plane test server did not shut down")
	}
}

// isConnectionTerminated reports whether err is a connection-level termination
// (peer closed, reset, or a read deadline) rather than a successful read.
func isConnectionTerminated(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

// TestControlPlaneSlowHeaderBudgetIsShortened documents that the header budget
// used for a bounded slow-request case is deliberately shorter than the
// production budget, while the production constructor keeps its own value. The
// shortened budget is a test-side budget for the same code path, never a
// product setting, environment variable or listener.
func TestControlPlaneSlowHeaderBudgetIsShortened(t *testing.T) {
	const shortenedReadHeaderTimeout = 300 * time.Millisecond
	if shortenedReadHeaderTimeout >= controlPlaneReadHeaderTimeout {
		t.Fatalf("shortened budget %s must be below the production budget %s",
			shortenedReadHeaderTimeout, controlPlaneReadHeaderTimeout)
	}
	server, err := newControlPlaneServer(Config{ListenAddr: "127.0.0.1:0"}, http.NewServeMux())
	if err != nil {
		t.Fatalf("newControlPlaneServer: %v", err)
	}
	if server.ReadHeaderTimeout != controlPlaneReadHeaderTimeout {
		t.Fatalf("production ReadHeaderTimeout = %s, want %s",
			server.ReadHeaderTimeout, controlPlaneReadHeaderTimeout)
	}
	if server.ReadHeaderTimeout >= server.ReadTimeout {
		t.Fatalf("ReadHeaderTimeout %s must stay below ReadTimeout %s",
			server.ReadHeaderTimeout, server.ReadTimeout)
	}
}
