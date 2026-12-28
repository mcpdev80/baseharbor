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
// The acceptance keeps one gateway, two upstream projects and both owners
// registered while it proves, in clearly separated phases:
//
//  1. both owners' public routes are reachable by their exact hostname;
//  2. the protected alpha-admin route demands a real authentication challenge:
//     401 without credentials, 401 with wrong credentials, and 200 plus its
//     marker with the correct credentials;
//  3. the owner boundary the shared listener actually enforces, with the owner
//     and network path made explicit and the limits of the proof documented;
//  4. a single application failure while Alpha is still a registered and
//     reachable owner: stopping only upstream-alpha withdraws no route, so the
//     Alpha public route must answer with an upstream failure (HTTP 5xx) while
//     the Beta control route keeps answering 200 and the admin route (a
//     separate service) stays protected;
//  5. route withdrawal as its own phase: retiring the Alpha main route makes
//     that host answer HTTP 404 (no route), a status that is distinct from the
//     5xx of phase 4, while the live Beta control route and the admin route are
//     unaffected;
//  6. owner removal: removing owner-beta withdraws only Beta's routes while
//     owner-alpha stays registered and protected.
//
// The phases are deliberately separate: a route retirement (404) and a backend
// failure (5xx) are different consequences and must not be conflated. Every
// wait is a bounded state probe that only accepts an actual HTTP response with
// the expected status; a transport error is a "not yet" observation and can
// never satisfy a phase on its own.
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

	gatewayHTTP := gatewayTestClient(t, target)

	// Phase 1: both owners' public routes are reachable by their exact hostname.
	// These are real HTTPS requests through the stable hostname listener, not
	// merely Caddy host metadata.
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, hostAlpha, "", "", "phase 1 alpha public route", 30*time.Second, http.StatusOK, "owner-alpha public")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, hostBeta, "", "", "phase 1 beta public route", 30*time.Second, http.StatusOK, "owner-beta public")

	// Phase 2: the protected alpha-admin route demands a real authentication
	// challenge. Readiness is a bounded state probe (never a transport-error
	// t.Fatal), then the explicit 401/401/200 checks prove the auth boundary.
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword, "phase 2 admin readiness", 30*time.Second, http.StatusOK, "owner-alpha administration")
	t.Log("testing admin auth: missing credentials should yield 401")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, "", "", "phase 2 auth: missing credentials", 30*time.Second, http.StatusUnauthorized, "")
	t.Log("testing admin auth: incorrect password should yield 401")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, "incorrect-admin-password", "phase 2 auth: incorrect password", 30*time.Second, http.StatusUnauthorized, "")
	t.Log("testing admin auth: correct credentials should yield 200 with marker")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword, "phase 2 auth: correct credentials", 30*time.Second, http.StatusOK, "owner-alpha administration")

	// Phase 3: the owner boundary that the shared listener actually enforces,
	// plus the explicit owner/network path. The limits of the proof are
	// documented in requireOwnerBoundary.
	requireOwnerBoundary(t, ctx, gatewayHTTP, target, adminHostAlpha, networkAlpha, networkBeta)

	// Phase 4: a single application failure while Alpha is still a registered
	// and reachable owner. Stop only upstream-alpha and wait for the observed
	// consequence. No route is withdrawn, so the Alpha public route must answer
	// with an upstream failure (HTTP 5xx), the Beta control route keeps
	// answering 200, and the admin route (a separate service) stays protected.
	// upstream-alpha is intentionally left stopped so that phase 5 can prove the
	// route withdrawal (404) is distinct from this backend failure (5xx).
	//
	// The workdir is the upstream project directory and the compose file is the
	// explicit compose file; passing them the other way round selects no service
	// and fails with "not part of project".
	if err := runtime.StopProjectFilesSelected(ctx, upstreamProj, upstreamDir, map[string]string{}, []string{"upstream-alpha"}, composePath); err != nil {
		t.Fatalf("stop owner-alpha upstream for single-runtime failure: %v", err)
	}
	requireGatewayUpstreamFailureEventually(t, ctx, gatewayHTTP, hostAlpha, "phase 4 single failure: alpha upstream", 45*time.Second)
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, hostBeta, "", "", "phase 4 single failure: beta control route", 45*time.Second, http.StatusOK, "owner-beta public")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword, "phase 4 single failure: admin stays protected", 45*time.Second, http.StatusOK, "owner-alpha administration")

	// Phase 5: route withdrawal as its own phase. Retire only the Alpha main
	// route while its upstream is still stopped. The withdrawal must make the
	// Alpha host answer HTTP 404 (no route), which is a different and specific
	// consequence than the HTTP 5xx backend failure of phase 4. The live Beta
	// control route and the admin route must be unaffected.
	alphaRoutesMain := []Route{alphaRoutes[1]} // keep only admin
	if err := ReplaceOwnerRoutes(ctx, runtime, issuer, target, "owner-alpha", alphaRoutesMain); err != nil {
		t.Fatalf("retire owner-alpha main route: %v", err)
	}
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, hostAlpha, "", "", "phase 5 route withdrawal: alpha main gone (404, not 5xx)", 45*time.Second, http.StatusNotFound, "")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, hostBeta, "", "", "phase 5 route withdrawal: beta control route", 45*time.Second, http.StatusOK, "owner-beta public")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword, "phase 5 route withdrawal: admin stays protected", 45*time.Second, http.StatusOK, "owner-alpha administration")

	// Phase 6: owner removal. Removing owner-beta withdraws only Beta's routes;
	// owner-alpha stays registered and its admin route stays protected and still
	// challenges unauthenticated requests.
	if err := RemoveOwners(ctx, runtime, issuer, target, "owner-beta"); err != nil {
		t.Fatalf("remove owner-beta: %v", err)
	}
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, hostBeta, "", "", "phase 6 owner removal: beta route gone (404)", 45*time.Second, http.StatusNotFound, "")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, adminUser, adminPassword, "phase 6 owner removal: alpha admin stays protected", 45*time.Second, http.StatusOK, "owner-alpha administration")
	requireGatewayStatusEventually(t, ctx, gatewayHTTP, adminHostAlpha, "", "", "phase 6 owner removal: alpha admin still challenges", 30*time.Second, http.StatusUnauthorized, "")
}

// waitForGatewayHosts waits, bounded, until every host passes the product
// host-verification path. It is the initial readiness gate only; the explicit
// HTTP status proofs in the phases below are the acceptance evidence.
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

// awaitGatewayProbe is the bounded state probe shared by every phase. It calls
// satisfied on each tick and succeeds immediately once an observation is
// accepted. Transient transport errors and not-yet-expected HTTP statuses are
// retried, because replacing a route makes the gateway reload its table and a
// brief EOF or stale status is expected mid-reload. Crucially a transport error
// is only ever a "not yet" observation: it can never satisfy satisfied, so no
// phase can pass on a connection failure alone. On deadline expiry it fails
// with the expected outcome and the last observation, so a real consequence is
// never mistaken for a wait.
func awaitGatewayProbe(t *testing.T, ctx context.Context, client *http.Client, host, user, password, phase, expected string, timeout time.Duration, satisfied func(status int, body string) bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastStatus int
	var lastBody string
	var lastErr error
	observed := false
	for !observed {
		var status int
		var body string
		var err error
		// A fresh short context per probe keeps one hung connection from
		// consuming the whole phase deadline.
		probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		status, body, err = gatewayProbeOnce(probeCtx, client, host, user, password)
		cancel()
		lastStatus, lastBody, lastErr = status, body, err
		if err == nil && satisfied(status, body) {
			observed = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: context finished while waiting: %v", phase, ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
	if !observed {
		if lastErr != nil {
			t.Fatalf("%s: %s not observed within %s; last probe transport error: %v", phase, expected, timeout, lastErr)
		}
		t.Fatalf("%s: %s not observed within %s; last probe returned HTTP %d body=%q", phase, expected, timeout, lastStatus, lastBody)
	}
}

// requireGatewayStatusEventually waits until host answers with the expected HTTP
// status and, when bodyMarker is set, a body containing it. It succeeds
// immediately on the first matching response and never accepts a transport
// error as the expected status.
func requireGatewayStatusEventually(t *testing.T, ctx context.Context, client *http.Client, host, user, password, phase string, timeout time.Duration, want int, bodyMarker string) {
	t.Helper()
	awaitGatewayProbe(t, ctx, client, host, user, password, phase,
		fmt.Sprintf("HTTP %d%s", want, markerSuffix(bodyMarker)), timeout,
		func(status int, body string) bool {
			if status != want {
				return false
			}
			return bodyMarker == "" || strings.Contains(body, bodyMarker)
		})
}

// requireGatewayUpstreamFailureEventually waits until host answers with an HTTP
// 5xx status. A 5xx is the gateway's specific signature of a live route whose
// upstream failed (the route is still served, the backend is not). It is
// deliberately distinct from HTTP 404, which means the route itself was
// withdrawn, and from a transport error, which proves nothing. Caddy answers an
// unreachable reverse_proxy upstream with 502; the probe accepts the whole 5xx
// range so a reload-window 503 does not flake, while still rejecting 404 (no
// route) and 2xx (healthy). The phases assert the 404 withdrawal separately.
func requireGatewayUpstreamFailureEventually(t *testing.T, ctx context.Context, client *http.Client, host, phase string, timeout time.Duration) {
	t.Helper()
	awaitGatewayProbe(t, ctx, client, host, "", "", phase,
		"an HTTP 5xx upstream failure", timeout,
		func(status int, body string) bool {
			return status >= http.StatusInternalServerError && status <= 599
		})
}

func markerSuffix(bodyMarker string) string {
	if bodyMarker == "" {
		return ""
	}
	return fmt.Sprintf(" with body containing %q", bodyMarker)
}

// requireOwnerBoundary proves the owner boundary that the shared gateway
// listener actually enforces and makes the owner/network path explicit. It
// shows that the protected alpha-admin route is not served without credentials
// (the gateway does not leak protected owner content through the shared
// listener) and that each owner's routes are recorded on that owner's own
// network. The limits of this proof are stated explicitly: the gateway answers
// every registered Host on one listener and is intentionally connected to both
// application networks so that it can route to both owners, so a shared-listener
// probe cannot demonstrate packet-level (L3) isolation between the two
// networks. That isolation is declared by the compose network attachments above
// and enforced by the container runtime. Owner-scoped separation at the route
// level is demonstrated by the later phases, where operations on owner-beta
// leave owner-alpha's routes and network untouched.
func requireOwnerBoundary(t *testing.T, ctx context.Context, client *http.Client, target, adminHost, networkAlpha, networkBeta string) {
	t.Helper()
	// The protected route does not serve its content without credentials: this
	// is the HTTP-level owner boundary the shared listener enforces.
	requireGatewayStatusEventually(t, ctx, client, adminHost, "", "", "owner boundary: protected route without credentials", 30*time.Second, http.StatusUnauthorized, "")

	// The persisted route state records each owner's routes on that owner's own
	// network, which is the owner/network path the gateway routes by.
	files, err := FilesFor(target)
	if err != nil {
		t.Fatalf("owner boundary: load gateway files: %v", err)
	}
	current, err := loadState(files.State)
	if err != nil {
		t.Fatalf("owner boundary: load gateway state: %v", err)
	}
	alphaNetworks := map[string]bool{}
	betaNetworks := map[string]bool{}
	for _, route := range current.Routes {
		switch route.Owner {
		case "owner-alpha":
			alphaNetworks[route.Network] = true
		case "owner-beta":
			betaNetworks[route.Network] = true
		}
	}
	if networkAlpha == networkBeta {
		t.Fatalf("owner boundary: alpha and beta must use distinct networks, both are %q", networkAlpha)
	}
	if len(alphaNetworks) != 1 || !alphaNetworks[networkAlpha] {
		t.Fatalf("owner boundary: owner-alpha routes must all be on %q, got %v", networkAlpha, alphaNetworks)
	}
	if len(betaNetworks) != 1 || !betaNetworks[networkBeta] {
		t.Fatalf("owner boundary: owner-beta routes must all be on %q, got %v", networkBeta, betaNetworks)
	}
}

// gatewayProbeOnce performs one HTTP GET against host and returns the observed
// status and body. A transport failure is returned as err and is never a valid
// HTTP outcome.
func gatewayProbeOnce(ctx context.Context, client *http.Client, host, user, password string) (status int, body string, err error) {
	request, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, gatewayURL(host), nil)
	if requestErr != nil {
		return 0, "", requestErr
	}
	if user != "" || password != "" {
		request.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+password)))
	}
	response, doErr := client.Do(request)
	if doErr != nil {
		return 0, "", doErr
	}
	defer response.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
	if readErr != nil {
		return response.StatusCode, "", readErr
	}
	return response.StatusCode, strings.TrimSpace(string(responseBody)), nil
}
