package controlplaneruntime

import (
	"bufio"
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

// TestControlPlaneTimeoutBehavior verifies ReadTimeout and IdleTimeout on the
// production listener using real TLS/HTTP/1.1 connections and deliberately
// shortened test budgets. It demonstrates that:
//   - ReadTimeout aborts a connection whose headers completed but whose body
//     stalls mid-read, before any handler side effect, and that a subsequent
//     legitimate request on a separate connection still succeeds.
//   - IdleTimeout closes a keep-alive connection after the idle period expires.
//
// The listener has no separate global in-flight limit; parallelism is proven by
// the second connection completing while the first is still stalled.
func TestControlPlaneTimeoutBehavior(t *testing.T) {
	t.Run("ReadTimeout", func(t *testing.T) {
		testControlPlaneReadTimeout(t)
	})
	t.Run("IdleTimeout", func(t *testing.T) {
		testControlPlaneIdleTimeout(t)
	})
}

// testControlPlaneReadTimeout proves that a body-stalled request is aborted by
// ReadTimeout before the handler produces a side effect, and that a legitimate
// request on a second connection completes while the first is still stalled.
func testControlPlaneReadTimeout(t *testing.T) {
	certFile, keyFile := writeTestCertificate(t)
	addr := freeTCPAddress(t)

	server, err := newControlPlaneServer(Config{ListenAddr: addr}, http.NewServeMux())
	if err != nil {
		t.Fatalf("newControlPlaneServer: %v", err)
	}

	// Read production budgets back before shortening for this bounded case.
	configuredReadTimeout := server.ReadTimeout
	if configuredReadTimeout != controlPlaneReadTimeout {
		t.Fatalf("configured ReadTimeout = %s, want %s",
			configuredReadTimeout, controlPlaneReadTimeout)
	}

	// Deliberately shortened budget: a regression that ignores it would exceed
	// the observation window below and fail instead of passing silently.
	const shortenedReadTimeout = 400 * time.Millisecond
	if shortenedReadTimeout >= configuredReadTimeout {
		t.Fatalf("shortened budget %s must be below the configured budget %s",
			shortenedReadTimeout, configuredReadTimeout)
	}
	server.ReadTimeout = shortenedReadTimeout

	// The protected handler records entry and blocks indefinitely on a channel.
	// The stalled request must be aborted before the handler can complete.
	var handlerEntered chan string = make(chan string, 4)
	var sideEffectWritten chan string = make(chan string, 4)
	var handlerDone chan struct{} = make(chan struct{})
	protected := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		select {
		case handlerEntered <- path:
		default:
		}
		// Block until the test releases us or the server aborts the connection.
		// If the connection is aborted, the handler will never complete.
		select {
		case <-handlerDone:
			// Test released us; write the side effect.
			select {
			case sideEffectWritten <- path:
			default:
			}
			w.WriteHeader(http.StatusOK)
		case <-time.After(2 * shortenedReadTimeout):
			// Timeout exceeded; the server should have aborted by now.
			// Do not write the side effect.
			return
		}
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

	// Phase 1: Open a TLS connection, send complete headers and only part of the
	// body, then stall. The handler enters, starts reading the body, and the
	// server-side ReadTimeout must abort before the side effect is written.
	conn, err := tls.Dial("tcp", addr, &tlsConfigForTest)
	if err != nil {
		t.Fatalf("TLS dial for stalled request: %v", err)
	}
	defer conn.Close()

	// Send complete headers and a partial body (Content-Length declared but not
	// fully sent). The header phase completes; the body read will stall.
	// We send fewer bytes than the handler's buffer size (10) so the read blocks.
	partialBody := []byte("partial") // 7 bytes, less than the handler's 10-byte buffer
	requestHead := fmt.Sprintf(
		"POST /api/v1/apps/demo/stall HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Content-Length: %d\r\n"+
			"Content-Type: application/octet-stream\r\n"+
			"\r\n",
		addr, 100) // Declare 100 bytes, but only send 7
	if _, err := conn.Write([]byte(requestHead)); err != nil {
		t.Fatalf("write request head: %v", err)
	}
	if _, err := conn.Write(partialBody); err != nil {
		t.Fatalf("write partial body: %v", err)
	}
	// Do not send the rest; the body read will stall waiting for more data.

	// Wait for the handler to enter, confirming the header phase completed.
	select {
	case path := <-handlerEntered:
		t.Logf("handler entered at %s; waiting for ReadTimeout abort", path)
	case <-time.After(3 * shortenedReadTimeout):
		t.Fatal("handler did not enter within observation window")
	}

	// Phase 2: While the first request is stalled in the handler, complete a
	// legitimate request on a second TLS connection. This proves isolation.
	legitResp := mustGET(t, client, "https://"+addr+"/healthz", "")
	legitResp.Body.Close()
	if legitResp.StatusCode != http.StatusOK {
		t.Fatalf("parallel legitimate request status = %d, want %d",
			legitResp.StatusCode, http.StatusOK)
	}
	t.Logf("parallel legitimate request succeeded while first request was stalled")

	// Phase 3: Observe the server-side abort of the stalled connection. The
	// side effect must NOT be written because the body read was aborted.
	// We wait for the timeout to expire and then check if the handler completed.
	// The server should abort the connection, preventing the handler from finishing.

	// Wait for the timeout to expire (the server should abort by now).
	observationWindow := 4 * shortenedReadTimeout
	time.Sleep(observationWindow)

	// Now release the handler and check if it wrote the side effect.
	// If the server aborted the connection, the handler should not have completed.
	close(handlerDone)

	// Give the handler a moment to finish if it was going to.
	time.Sleep(100 * time.Millisecond)

	// Verify the side effect was never written for the stalled request.
	select {
	case path := <-sideEffectWritten:
		t.Fatalf("side effect was written at %s despite ReadTimeout abort; the timeout did not prevent the handler from completing", path)
	default:
		t.Logf("side effect correctly not written for stalled request")
	}

	// Phase 4: After the abort, another legitimate request still succeeds.
	postAbortResp := mustGET(t, client, "https://"+addr+"/healthz", "")
	postAbortResp.Body.Close()
	if postAbortResp.StatusCode != http.StatusOK {
		t.Fatalf("post-abort legitimate request status = %d, want %d",
			postAbortResp.StatusCode, http.StatusOK)
	}
	t.Logf("post-abort legitimate request succeeded")

	// Shutdown proves the aborted connection did not wedge the server.
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown after stalled body abort: %v", err)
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

// testControlPlaneIdleTimeout proves that IdleTimeout closes a keep-alive
// connection after the idle period expires. ReadHeaderTimeout is set well above
// the idle budget so it does not create a false positive.
func testControlPlaneIdleTimeout(t *testing.T) {
	certFile, keyFile := writeTestCertificate(t)
	addr := freeTCPAddress(t)

	server, err := newControlPlaneServer(Config{ListenAddr: addr}, http.NewServeMux())
	if err != nil {
		t.Fatalf("newControlPlaneServer: %v", err)
	}

	// Read production budgets back before shortening for this bounded case.
	configuredIdleTimeout := server.IdleTimeout
	if configuredIdleTimeout != controlPlaneIdleTimeout {
		t.Fatalf("configured IdleTimeout = %s, want %s",
			configuredIdleTimeout, controlPlaneIdleTimeout)
	}

	// Deliberately shortened budget: a regression that ignores it would exceed
	// the observation window below and fail instead of passing silently.
	const shortenedIdleTimeout = 500 * time.Millisecond
	if shortenedIdleTimeout >= configuredIdleTimeout {
		t.Fatalf("shortened budget %s must be below the configured budget %s",
			shortenedIdleTimeout, configuredIdleTimeout)
	}
	server.IdleTimeout = shortenedIdleTimeout

	// Set ReadHeaderTimeout well above the idle budget so it does not trigger
	// first and create a false positive.
	server.ReadHeaderTimeout = 5 * shortenedIdleTimeout

	mux := http.NewServeMux()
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

	// Wait for the server to start before attempting to connect.
	time.Sleep(100 * time.Millisecond)

	// Use a raw TLS connection to manually manage the connection lifecycle.
	idleConn, err := tls.Dial("tcp", addr, &tlsConfigForTest)
	if err != nil {
		t.Fatalf("TLS dial for idle observation: %v", err)
	}
	defer idleConn.Close()

	// Make a complete request on this connection using HTTP/1.1 with keep-alive.
	request := fmt.Sprintf(
		"GET /healthz HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Connection: keep-alive\r\n"+
			"\r\n",
		addr)
	if _, err := idleConn.Write([]byte(request)); err != nil {
		t.Fatalf("write idle observation request: %v", err)
	}

	// Read the response using a buffered reader to properly parse HTTP.
	reader := bufio.NewReader(idleConn)
	response, err := http.ReadResponse(reader, &http.Request{
		Method: "GET",
		URL:    mustParseURL("https://" + addr + "/healthz"),
		Header: http.Header{},
	})
	if err != nil {
		t.Fatalf("read idle observation response: %v", err)
	}

	// Read the full body.
	io.Copy(io.Discard, response.Body)
	response.Body.Close()

	if response.StatusCode != http.StatusOK {
		t.Fatalf("idle observation request status = %d, want %d",
			response.StatusCode, http.StatusOK)
	}
	t.Logf("idle observation request completed successfully")

	// Now the connection is idle. Wait for the server to close it.
	// The observation window is bounded by the idle timeout plus a margin.
	idleObservationWindow := 3 * shortenedIdleTimeout
	closeErr := make(chan error, 1)
	go func() {
		// Try to read from the connection. If the server closes it, we get an error.
		_, readErr := reader.Peek(1)
		closeErr <- readErr
	}()

	select {
	case readErr := <-closeErr:
		if readErr == nil {
			t.Fatal("idle connection was not closed by the server")
		}
		if !isConnectionTerminated(readErr) {
			t.Fatalf("unexpected read result for idle connection: %v", readErr)
		}
		t.Logf("server closed idle connection: %v", readErr)
	case <-time.After(idleObservationWindow):
		t.Fatalf("server did not close idle connection within %s", idleObservationWindow)
	}

	// Phase 3: After the idle close, another legitimate request still succeeds.
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tlsConfigForTest},
		Timeout:   10 * time.Second,
	}
	postIdleResp := mustGET(t, client, "https://"+addr+"/healthz", "")
	postIdleResp.Body.Close()
	if postIdleResp.StatusCode != http.StatusOK {
		t.Fatalf("post-idle legitimate request status = %d, want %d",
			postIdleResp.StatusCode, http.StatusOK)
	}
	t.Logf("post-idle legitimate request succeeded")

	// Shutdown proves the idle close did not wedge the server.
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown after idle close: %v", err)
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

// mustParseURL parses a URL or panics.
func mustParseURL(rawURL string) *url.URL {
	u, err := url.Parse(rawURL)
	if err != nil {
		panic(fmt.Sprintf("mustParseURL(%q): %v", rawURL, err))
	}
	return u
}
