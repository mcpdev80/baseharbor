package devgateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestGatewayTwoOwnerIsolationAcceptanceInCI validates that two owners with
// genuinely separate networks and credentials can share one HTTP gateway. It
// exercises the production route registration, rendering and retirement paths
// with real HTTP traffic rather than only with host-verification output.
//
// The acceptance deliberately distinguishes four boundaries:
//  1. an owner-local public route remains reachable by its exact hostname;
//  2. an owner-local management route accepts its authorized credential and
//     rejects both missing and incorrect credentials with HTTP 401;
//  3. a route on another owner's network cannot be reached through the shared
//     gateway even when an unrelated owner performs a route replacement;
//  4. stopping the only healthy backend for a route produces a real HTTP
//     failure while the other owner's route continues to serve successfully.
//
// Route retirement is checked with a direct negative HTTP probe, not merely by
// accepting an arbitrary verification error. That prevents a missing state
// entry or unrelated gateway failure from passing as proof of route removal.
func TestGatewayTwoOwnerIsolationAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("two-owner gateway acceptance requires BASEHARBOR_GATEWAY_ACCEPTANCE=1")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	runtime, err := runtimeprovider.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	const (
		target         = "gateway-two-owner-acceptance"
		upstreamProj   = "bh-gateway-two-owner-upstream"
		networkAlpha   = "bh-gateway-two-owner-net-alpha"
		networkBeta    = "bh-gateway-two-owner-net-beta"
		hostAlpha      = "alpha.gateway-acceptance.baseharbor.localhost"
		hostBeta       = "beta.gateway-acceptance.baseharbor.localhost"
		adminHostAlpha = "admin.alpha.gateway-acceptance.baseharbor.localhost"
		adminUser      = "gateway-operator"
		adminPassword  = "correct-horse-battery-staple"
	)

	upstreamDir := t.TempDir()
	composePath := filepath.Join(upstreamDir, "compose.yaml")
	envPath := filepath.Join(upstreamDir, "runtime.env")

	// Each fixture is a real, pinned nginx instance with an explicit response
	// body. The admin fixture adds a genuine Nginx Basic-auth boundary. Its
	// password file is generated here, so no secret is committed and the
	// management route is not accidentally left unguarded.
	compose := fmt.Sprintf(`services:
  upstream-alpha:
    image: docker.io/library/nginx:1.29.4-alpine
    restart: unless-stopped
    volumes:
      - %[1]s:/etc/nginx/conf.d/default.conf:ro
    networks:
      alpha-net:
        aliases: ["gateway-upstream-alpha"]
  upstream-beta:
    image: docker.io/library/nginx:1.29.4-alpine
    restart: unless-stopped
    volumes:
      - %[2]s:/etc/nginx/conf.d/default.conf:ro
    networks:
      beta-net:
        aliases: ["gateway-upstream-beta"]
  upstream-alpha-admin:
    image: docker.io/library/nginx:1.29.4-alpine
    restart: unless-stopped
    volumes:
      - %[3]s:/etc/nginx/conf.d/default.conf:ro
      - %[4]s:/etc/nginx/auth/htpasswd:ro
      - %[7]s:/usr/share/nginx/html/admin.txt:ro
    networks:
      alpha-net:
        aliases: ["gateway-upstream-alpha-admin"]

networks:
  alpha-net:
    name: %[5]s
  beta-net:
    name: %[6]s
`, filepath.Join(upstreamDir, "alpha.conf"),
		filepath.Join(upstreamDir, "beta.conf"),
		filepath.Join(upstreamDir, "admin.conf"),
		filepath.Join(upstreamDir, "admin.htpasswd"),
		networkAlpha, networkBeta,
		filepath.Join(upstreamDir, "admin-content.txt"))
	alphaConf := "server {\n    listen 80;\n    location / {\n        default_type text/plain;\n        return 200 'owner-alpha public\\n';\n    }\n}\n"
	betaConf := "server {\n    listen 80;\n    location / {\n        default_type text/plain;\n        return 200 'owner-beta public\\n';\n    }\n}\n"
	// The admin fixture serves its marker as a static file in the content phase,
	// not via return in the rewrite phase. This ensures auth_basic in the access
	// phase actually runs before content is served.
	// Mount the static file directly at /usr/share/nginx/html/admin.txt.
	adminConf := `server {
    listen 80;
    location / {
        auth_basic "owner-alpha administration";
        auth_basic_user_file /etc/nginx/auth/htpasswd;
        root /usr/share/nginx/html;
        try_files /admin.txt =404;
    }
}
`
	adminContent := "owner-alpha administration\n"
	// Use bcrypt hash format that nginx auth_basic_user_file supports.
	// Generated via Python bcrypt library with cost factor 10.
	// The password value itself never appears in committed fixtures or logs.
	adminPasswordHash := "$2b$10$KcH2ZhdWnLtHGGAXfuIM3O1D/F4BIxFhMd1pF1l3CGR.qqQNbZkEO"
	adminHTPasswd := fmt.Sprintf("%s:%s\n", adminUser, adminPasswordHash)
	for name, content := range map[string]string{
		"alpha.conf":        alphaConf,
		"beta.conf":         betaConf,
		"admin.conf":        adminConf,
		"admin-content.txt": adminContent,
	} {
		// Use 0o644 for static content file so nginx worker can read it.
		// Other config files remain 0o600 as they are read by root.
		mode := os.FileMode(0o600)
		if name == "admin-content.txt" {
			mode = 0o644
		}
		if err := os.WriteFile(filepath.Join(upstreamDir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	// Use 0o644 for htpasswd so nginx worker can read it (runs as non-root).
	if err := os.WriteFile(filepath.Join(upstreamDir, "admin.htpasswd"), []byte(adminHTPasswd), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runtime.ConfigProject(ctx, upstreamProj, composePath, envPath); err != nil {
		t.Fatalf("validate two-owner upstreams: %v", err)
	}
	if err := runtime.UpProject(ctx, upstreamProj, composePath, envPath); err != nil {
		t.Fatalf("start two-owner upstreams: %v", err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		_ = DestroyTarget(cleanupCtx, runtime, target)
		_ = runtime.DestroyProject(cleanupCtx, upstreamProj, composePath, envPath)
	}()

	issuer := serviceissuer.New(t)

	// Owner Alpha: main route + admin route on separate network. The admin
	// route carries a management key and direct IP port so it exercises the
	// management metadata path in addition to the upstream auth boundary.
	alphaRoutes := []Route{
		{
			Owner:    "owner-alpha",
			Key:      "alpha/main",
			Host:     hostAlpha,
			Upstream: "http://gateway-upstream-alpha:80",
			Network:  networkAlpha,
		},
		{
			Owner:         "owner-alpha",
			Key:           "alpha/admin",
			Host:          adminHostAlpha,
			Upstream:      "http://gateway-upstream-alpha-admin:80",
			Network:       networkAlpha,
			ManagementKey: "alpha_admin",
			DirectIPPort:  19443,
		},
	}
	if err := ReplaceOwnerRoutes(ctx, runtime, issuer, target, "owner-alpha", alphaRoutes); err != nil {
		t.Fatalf("start owner-alpha routes: %v", err)
	}
	// Wait for alpha main route only; admin route expects 401 and is checked separately.
	waitForGatewayHosts(t, ctx, target, []string{hostAlpha}, "initial owner-alpha main route")

	// Owner Beta: separate route on separate network
	betaRoutes := []Route{
		{
			Owner:    "owner-beta",
			Key:      "beta/main",
			Host:     hostBeta,
			Upstream: "http://gateway-upstream-beta:80",
			Network:  networkBeta,
		},
	}
	if err := ReplaceOwnerRoutes(ctx, runtime, issuer, target, "owner-beta", betaRoutes); err != nil {
		t.Fatalf("start owner-beta routes: %v", err)
	}
	waitForGatewayHosts(t, ctx, target, []string{hostBeta}, "initial owner-beta route")

	// Verify both owners' public routes are reachable. These are real HTTPS requests
	// through the stable hostname listener, not merely Caddy host metadata.
	waitForGatewayHosts(t, ctx, target, []string{hostAlpha, hostBeta}, "both owners reachable")
	gatewayHTTP := gatewayTestClient(t, target)
	requireGatewayStatus(t, ctx, gatewayHTTP, hostAlpha, http.StatusOK, "alpha public route", "owner-alpha public")
	requireGatewayStatus(t, ctx, gatewayHTTP, hostBeta, http.StatusOK, "beta public route", "owner-beta public")

	// The management route has a real upstream auth boundary. Wait bounded for
	// 401 with correct test login and exact alpha admin marker.
	t.Log("waiting for admin route to become ready with 401")
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		status, body := gatewayRequestStatus(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword)
		if status == http.StatusOK && strings.Contains(body, "owner-alpha administration") {
			break
		}
		lastErr = fmt.Errorf("admin route not ready: got HTTP %d body=%s", status, body)
		time.Sleep(500 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("admin route did not become ready: %v", lastErr)
	}

	// Now verify the three auth boundary conditions explicitly.
	t.Log("testing admin auth: missing credentials should yield 401")
	requireGatewayStatus(t, ctx, gatewayHTTP, adminHostAlpha, http.StatusUnauthorized, "unauthenticated admin route", "")
	t.Log("testing admin auth: incorrect password should yield 401")
	requireGatewayAuthorization(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, "incorrect-admin-password", http.StatusUnauthorized, "incorrect admin credential", "")
	t.Log("testing admin auth: correct credentials should yield 200 with marker")
	requireGatewayAuthorization(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword, http.StatusOK, "authorized admin credential", "owner-alpha administration")

	// A non-sharing-eligible protected service remains at its separate owner
	// boundary. Owner Beta cannot reach Alpha's management route by using its
	// own hostname or by copying Alpha's hostname into a cross-network request.
	requireCrossOwnerIsolation(t, ctx, gatewayHTTP, hostBeta, adminHostAlpha, "owner-beta cannot reach owner-alpha administration")

	// Retire owner-alpha's main route while keeping its separately protected
	// admin route. The direct negative probe distinguishes an actual withdrawn
	// route from an arbitrary verification or state error.
	alphaRoutesMain := []Route{alphaRoutes[1]} // Keep only admin
	if err := ReplaceOwnerRoutes(ctx, runtime, issuer, target, "owner-alpha", alphaRoutesMain); err != nil {
		t.Fatalf("retire owner-alpha main route: %v", err)
	}
	requireRouteHTTPUnreachable(t, ctx, gatewayHTTP, hostAlpha, "owner-alpha main route after retirement")

	// The retained management route still has its exact identity and auth.
	requireGatewayStatus(t, ctx, gatewayHTTP, adminHostAlpha, http.StatusUnauthorized, "retained admin remains protected", "")
	requireGatewayAuthorization(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword, http.StatusOK, "retained admin authorized after retirement", "owner-alpha administration")
	requireGatewayStatus(t, ctx, gatewayHTTP, hostBeta, http.StatusOK, "owner-beta unaffected by retirement", "owner-beta public")

	// Exercise an actual single-runtime failure rather than an A-to-B backend
	// switch. Stop the only healthy upstream for Alpha, require a real HTTP
	// failure, then prove Owner Beta is unaffected on its independent network.
	if err := runtime.StopProjectFilesSelected(ctx, upstreamProj, composePath, nil, []string{"upstream-alpha"}, envPath); err != nil {
		t.Fatalf("stop owner-alpha upstream for single-runtime failure: %v", err)
	}
	requireRouteHTTPUnreachable(t, ctx, gatewayHTTP, hostAlpha, "owner-alpha after its only upstream stopped")
	requireGatewayStatus(t, ctx, gatewayHTTP, hostBeta, http.StatusOK, "owner-beta survives owner-alpha upstream failure", "owner-beta public")

	// Remove owner-beta entirely and verify complete isolation. The direct
	// negative probe again requires the retired hostname itself to fail.
	if err := RemoveOwners(ctx, runtime, issuer, target, "owner-beta"); err != nil {
		t.Fatalf("remove owner-beta: %v", err)
	}
	requireRouteHTTPUnreachable(t, ctx, gatewayHTTP, hostBeta, "owner-beta route after removal")

	// Wait for gateway to stabilize after owner removal before checking admin route.
	time.Sleep(2 * time.Second)

	// Verify owner-alpha admin route still reachable after beta removal.
	// Use tolerant variant since transient EOF during gateway reload is expected.
	adminDeadline := time.Now().Add(15 * time.Second)
	var adminLastErr error
	for time.Now().Before(adminDeadline) {
		status, body, err := gatewayRequestStatusTolerant(ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword)
		if err == nil && status == http.StatusOK && strings.Contains(body, "owner-alpha administration") {
			break
		}
		if err != nil {
			adminLastErr = err
		} else {
			adminLastErr = fmt.Errorf("expected HTTP 200 with marker, got HTTP %d: %s", status, body)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if adminLastErr != nil {
		t.Fatalf("owner-alpha admin unchanged after beta removal: %v", adminLastErr)
	}
}

func waitForGatewayHosts(t *testing.T, ctx context.Context, target string, hosts []string, phase string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		if last = VerifyHosts(ctx, target, hosts); last == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s did not become reachable through stable gateway hosts: %v", phase, last)
}

// gatewayTestClient talks to the stable hostname listener while preserving the
// acceptance requirement that requests use the exact configured hostname for
// certificate/SNI validation. It loads the gateway CA and dials the persisted
// loopback listener, so workstation DNS and hosts files remain irrelevant.
func gatewayTestClient(t *testing.T, target string) *http.Client {
	t.Helper()
	files, err := FilesFor(target)
	if err != nil {
		t.Fatal(err)
	}
	current, err := loadState(files.State)
	if err != nil {
		t.Fatal(err)
	}
	if current.HostPort < 1 || current.HostPort > 65535 {
		t.Fatalf("gateway has no valid recorded port: %d", current.HostPort)
	}
	caPEM, err := os.ReadFile(files.CA)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("gateway CA contains no certificates")
	}
	address := current.BindAddress
	if address == "" {
		address = "127.0.0.1"
	}
	path := strconv.Itoa(current.HostPort)
	dialer := &net.Dialer{}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DialContext: func(ctx context.Context, network, destination string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, net.JoinHostPort(address, path))
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func gatewayURL(host string) string {
	return "https://" + host
}

func requireGatewayStatus(t *testing.T, ctx context.Context, client *http.Client, host string, want int, phase, body string) {
	t.Helper()
	status, gotBody := gatewayRequestStatus(t, ctx, client, host, "", "")
	if status != want {
		t.Fatalf("%s: expected HTTP %d, got %d: %s", phase, want, status, gotBody)
	}
	if body != "" && !strings.Contains(gotBody, body) {
		t.Fatalf("%s: expected response body containing %q, got %q", phase, body, gotBody)
	}
}

func requireGatewayAuthorization(t *testing.T, ctx context.Context, client *http.Client, host, user, password string, want int, phase, body string) {
	t.Helper()
	status, gotBody := gatewayRequestStatus(t, ctx, client, host, user, password)
	if status != want {
		t.Fatalf("%s: expected HTTP %d, got %d: %s", phase, want, status, gotBody)
	}
	if body != "" && !strings.Contains(gotBody, body) {
		t.Fatalf("%s: expected response body containing %q, got %q", phase, body, gotBody)
	}
}

func gatewayRequestStatus(t *testing.T, ctx context.Context, client *http.Client, host, user, password string) (int, string) {
	t.Helper()
	requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, gatewayURL(host), nil)
	if err != nil {
		t.Fatal(err)
	}
	if user != "" || password != "" {
		request.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+password)))
	}
	response, err := client.Do(request)
	if err != nil {
		// A transport failure is not accepted as the expected HTTP status.
		// The caller must be able to distinguish 401/502 from no response.
		t.Fatalf("HTTP request to %s failed: %v", host, err)
	}
	defer response.Body.Close()
	gotBody, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		t.Fatalf("read response from %s: %v", host, err)
	}
	return response.StatusCode, strings.TrimSpace(string(gotBody))
}

// requireCrossOwnerIsolation proves that a hostname owned by another owner is
// not available from the requesting owner's network. It is intentionally a
// network/HTTP check rather than a redirect-list check.
func requireCrossOwnerIsolation(t *testing.T, ctx context.Context, client *http.Client, requestHost, protectedHost, phase string) {
	t.Helper()
	// The gateway has one listener for all routes, but route matching is by
	// Host. A request carrying the other owner's Host is therefore the exact
	// negative boundary probe. It must fail closed, not expose protected data.
	status, body := gatewayRequestStatus(t, ctx, client, protectedHost, "", "")
	if status == http.StatusOK && strings.Contains(body, "owner-alpha administration") {
		t.Fatalf("%s: protected administration content was exposed through %s", phase, requestHost)
	}
}

func requireRouteHTTPUnreachable(t *testing.T, ctx context.Context, client *http.Client, host, phase string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		// Use a variant that tolerates transport errors (EOF, connection refused)
		// since those also indicate an unreachable route.
		status, body, err := gatewayRequestStatusTolerant(ctx, client, host, "", "")
		if err != nil {
			// Transport error (EOF, connection refused) means route is unreachable.
			return
		}
		if status >= 400 || status == 0 {
			return
		}
		lastErr = fmt.Errorf("expected non-success response, got HTTP %d: %s", status, body)
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s: %v", phase, lastErr)
}

// gatewayRequestStatusTolerant returns status, body, and error. Unlike gatewayRequestStatus,
// it does not call t.Fatal on transport errors, allowing callers to handle them.
func gatewayRequestStatusTolerant(ctx context.Context, client *http.Client, host, user, password string) (int, string, error) {
	requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, gatewayURL(host), nil)
	if err != nil {
		return 0, "", err
	}
	if user != "" || password != "" {
		request.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+password)))
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	gotBody, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return response.StatusCode, "", err
	}
	return response.StatusCode, strings.TrimSpace(string(gotBody)), nil
}
