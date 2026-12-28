package devgateway

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestRenderCaddyfileUsesCanonicalHostVerifiedTLSAndPathRouting(t *testing.T) {
	routes := normalizedRoutes([]Route{
		{
			Owner:      "app/demo/dev",
			Key:        "app:demo:api:swagger",
			Host:       "demo-api.baseharbor.localhost",
			PathPrefix: "/swagger",
			Upstream:   "https://baseharbor-runtime:8081",
			Network:    "baseharbor-local-demo-dev_default",
			TrustFile:  "/tmp/runtime-ca.pem",
			ServerName: "baseharbor-runtime",
		},
		{
			Owner:      "app/demo/dev",
			Key:        "app:demo:api",
			Host:       "demo-api.baseharbor.localhost",
			Upstream:   "https://bh-dev-demo-api:8443",
			Network:    "baseharbor-local-demo-dev_default",
			TrustFile:  "/tmp/app-ca.pem",
			ServerName: "localhost",
		},
	})
	got := renderCaddyfile(routes, 18443)
	for _, want := range []string{
		":18443 {",
		"host demo-api.baseharbor.localhost",
		"path /swagger /swagger/*",
		"uri strip_prefix /swagger",
		"reverse_proxy https://baseharbor-runtime:8081",
		"tls_trust_pool file /gateway/trust/route-000.pem",
		"tls_server_name baseharbor-runtime",
		"reverse_proxy https://bh-dev-demo-api:8443",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("Caddyfile missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\n:443 {\n") || strings.Contains(got, "\n:8443 {\n") {
		t.Fatalf("Caddyfile contains hard-coded gateway listeners:\n%s", got)
	}
	if strings.Contains(got, "tls_insecure_skip_verify") {
		t.Fatalf("Caddyfile disabled upstream TLS verification:\n%s", got)
	}
}

func TestNormalizedRoutesOrdersSpecificPathBeforeHostFallback(t *testing.T) {
	routes := normalizedRoutes([]Route{
		{Key: "fallback", Host: "demo-api.baseharbor.localhost", Upstream: "http://app:8080", Network: "app"},
		{Key: "swagger", Host: "demo-api.baseharbor.localhost", PathPrefix: "/swagger", Upstream: "http://docs:8081", Network: "app"},
	})
	if len(routes) != 2 {
		t.Fatalf("normalized routes = %d, want 2", len(routes))
	}
	if routes[0].Key != "swagger" || routes[0].PathPrefix != "/swagger" {
		t.Fatalf("specific path route was not ordered first: %#v", routes)
	}
}

func TestGatewayProjectsClientIdentityOnlyOnItsOwnHTTPSRoute(t *testing.T) {
	dir := t.TempDir()
	policy, err := serviceaccess.Resolve("dev", "prometheus", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	material, err := serviceaccess.EnsureTLSMaterial(t.Context(), serviceissuer.New(t), policy, filepath.Join(dir, "pki"), "prometheus")
	if err != nil {
		t.Fatal(err)
	}
	files := Files{Caddyfile: filepath.Join(dir, "runtime", "Caddyfile")}
	route := Route{
		Key: "shared/prometheus", Host: "metrics.baha.localhost", Network: "metrics",
		ManagementKey: "metrics", DirectIPPort: 54433,
		Upstream: "https://prometheus-access:9090", ServerName: "prometheus", TrustFile: material.CA,
		ClientCertificate: material.ClientCertificate, ClientKey: material.ClientKey,
	}
	if err := validateRoute(route); err != nil {
		t.Fatal(err)
	}
	missingKey := route
	missingKey.ClientKey = ""
	if err := validateRoute(missingKey); err == nil {
		t.Fatal("partial upstream identity was accepted")
	}
	plainHTTP := route
	plainHTTP.Upstream = "http://prometheus-access:9090"
	if err := validateRoute(plainHTTP); err == nil {
		t.Fatal("client identity was accepted for a plaintext upstream")
	}
	route.projectedClientIdentity, err = projectUpstreamClientIdentity(files, route, 0)
	if err != nil {
		t.Fatal(err)
	}
	other := Route{Key: "workload", Host: "demo.baha.localhost", Upstream: "https://demo:8443", ServerName: "demo"}
	config := renderCaddyfile([]Route{route, other}, 18443, "192.0.2.10")
	name := route.projectedClientIdentity
	clientAuth := "tls_client_auth /gateway/upstream-clients/" + name + "-cert.pem /gateway/upstream-clients/" + name + "-key.pem"
	if strings.Count(config, clientAuth) != 2 || strings.Count(config, "tls_client_auth") != 2 ||
		strings.Count(config, `header_up Host "prometheus"`) != 2 || strings.Count(config, "header_up Host") != 2 ||
		strings.Contains(config, "header_up Authorization") || strings.Contains(config, "tls_insecure_skip_verify") {
		t.Fatalf("client TLS must be limited to the canonical and direct-IP metrics proxies:\n%s", config)
	}
	if err := removeUnusedUpstreamClientIdentities(files, []Route{other}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "runtime", "upstream-clients", name+"-key.pem")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a retired route retained its projected key")
	}
}

type testRuntime struct {
	engine string
}

func (r testRuntime) Engine() string { return r.engine }
func (r testRuntime) PreferredLocalHTTPSPort() int {
	if r.engine == "podman" {
		return 8443
	}
	return 443
}
func (testRuntime) ConfigProject(context.Context, string, string, string) error  { return nil }
func (testRuntime) UpProject(context.Context, string, string, string) error      { return nil }
func (testRuntime) DestroyProject(context.Context, string, string, string) error { return nil }

func TestGatewayHostPortUsesUnprivilegedPortForPodman(t *testing.T) {
	if got := gatewayHostPort(testRuntime{engine: "docker"}); got != 443 {
		t.Fatalf("docker gateway port = %d, want 443", got)
	}
	if got := gatewayHostPort(testRuntime{engine: "podman"}); got != 8443 {
		t.Fatalf("podman gateway port = %d, want 8443", got)
	}
	if got := canonicalURL("demo.baha.localhost", 443); got != "https://demo.baha.localhost" {
		t.Fatalf("docker canonical URL = %q", got)
	}
	if got := canonicalURL("demo.baha.localhost", 8443); got != "https://demo.baha.localhost:8443" {
		t.Fatalf("podman canonical URL = %q", got)
	}
}

func TestPruneUnavailableTrustRoutesDropsOnlyStaleHTTPSRoutes(t *testing.T) {
	dir := t.TempDir()
	trust := dir + "/ca.pem"
	if err := os.WriteFile(trust, []byte("ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := []Route{
		{Key: "http", Upstream: "http://app:8080"},
		{Key: "https-live", Upstream: "https://live:8443", TrustFile: trust},
		{Key: "https-stale", Upstream: "https://stale:8443", TrustFile: dir + "/missing.pem"},
	}
	got, changed, err := pruneUnavailableTrustRoutes(routes)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected stale HTTPS route to be pruned")
	}
	if len(got) != 2 || got[0].Key != "http" || got[1].Key != "https-live" {
		t.Fatalf("unexpected remaining routes: %#v", got)
	}
}

func TestURLForRuntimeUsesRuntimePortBeforeGatewayStateExists(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	target := "missing-target-" + strings.ReplaceAll(t.Name(), "/", "-")
	available := func(int) bool { return true }

	if got := urlForRuntime(target, "auth.baha.localhost", testRuntime{engine: "docker"}, available); got != "https://auth.baha.localhost" {
		t.Fatalf("docker canonical URL = %q", got)
	}
	if got := urlForRuntime(target, "auth.baha.localhost", testRuntime{engine: "podman"}, available); got != "https://auth.baha.localhost:8443" {
		t.Fatalf("podman canonical URL = %q", got)
	}
}

func TestRenderComposeUsesOnlyBindServiceCapabilityForCanonicalHTTPS(t *testing.T) {
	files := Files{
		Caddyfile: "/tmp/Caddyfile",
		Cert:      "/tmp/server.pem",
		Key:       "/tmp/server-key.pem",
	}
	routes := []Route{{
		Owner:    "shared/keycloak",
		Key:      "shared/keycloak/login",
		Host:     "auth.baha.localhost",
		Upstream: "https://identity:9443",
		Network:  "identity-consumer",
	}}
	got := renderCompose(files, routes, nil, 18443)
	for _, want := range []string{
		"cap_drop: [\"ALL\"]",
		"cap_add: [\"NET_BIND_SERVICE\"]",
		"security_opt: [\"no-new-privileges:true\"]",
		"127.0.0.1:18443:18443",
		"auth.baha.localhost",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("gateway Compose missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "privileged: true") {
		t.Fatalf("gateway Compose became privileged:\n%s", got)
	}
}

func TestProjectReadableModeKeepsGatewayPrivateKeyOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source-key.pem")
	target := filepath.Join(dir, "runtime", "server-key.pem")
	if err := os.WriteFile(source, []byte("secret-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := projectReadableMode(source, target, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("gateway private-key projection mode = %o, want 600", got)
	}
}

func TestSelectGatewayHostPortFallsBackAndPersists(t *testing.T) {
	availability := map[int]bool{443: false, 18443: false, 18444: true}
	available := func(port int) bool { return availability[port] }

	selected, err := selectGatewayHostPort(443, 0, false, available)
	if err != nil {
		t.Fatal(err)
	}
	if selected != 18444 {
		t.Fatalf("selected fallback = %d, want 18444", selected)
	}

	availability[18444] = false
	selected, err = selectGatewayHostPort(443, 18444, true, available)
	if err != nil {
		t.Fatal(err)
	}
	if selected != 18444 {
		t.Fatalf("materialized persisted port = %d, want 18444", selected)
	}
}

func TestSelectGatewayHostPortMovesFromStalePersistedPort(t *testing.T) {
	availability := map[int]bool{443: false, 18443: true, 18444: false}
	available := func(port int) bool { return availability[port] }

	selected, err := selectGatewayHostPort(443, 18444, false, available)
	if err != nil {
		t.Fatal(err)
	}
	if selected != 18443 {
		t.Fatalf("replacement fallback = %d, want 18443", selected)
	}
}

func TestURLForRuntimeIgnoresUninitializedGatewayStateAndSelectsFallback(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	target := "gateway-zero-state"
	files, err := FilesFor(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(files.State), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveState(files.State, state{Version: stateVersion, HostPort: 0}); err != nil {
		t.Fatal(err)
	}

	available := func(port int) bool {
		return port == 18443
	}
	got := urlForRuntime(target, "auth.baha.localhost", testRuntime{engine: "docker"}, available)
	if got != "https://auth.baha.localhost:18443" {
		t.Fatalf("canonical URL = %q, want persisted-selection fallback port", got)
	}
}

func TestURLForRuntimeUsesPersistedEffectiveGatewayPort(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	target := "gateway-persisted-state"
	files, err := FilesFor(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(files.State), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveState(files.State, state{Version: stateVersion, HostPort: 18443}); err != nil {
		t.Fatal(err)
	}

	got := urlForRuntime(target, "auth.baha.localhost", testRuntime{engine: "docker"}, func(int) bool { return false })
	if got != "https://auth.baha.localhost:18443" {
		t.Fatalf("canonical URL = %q, want persisted effective port", got)
	}
}

type recordingGatewayRuntime struct {
	destroyCalls int
}

func (*recordingGatewayRuntime) ConfigProject(context.Context, string, string, string) error {
	return nil
}
func (*recordingGatewayRuntime) UpProject(context.Context, string, string, string) error { return nil }
func (r *recordingGatewayRuntime) DestroyProject(context.Context, string, string, string) error {
	r.destroyCalls++
	return nil
}

func TestSaveRouteStatePreservesMaterializedGatewayWhenNetworkSetChanges(t *testing.T) {
	dir := t.TempDir()
	files := Files{
		Dir:     dir,
		State:   filepath.Join(dir, "routes.json"),
		Compose: filepath.Join(dir, "compose.yaml"),
		Env:     filepath.Join(dir, "runtime.env"),
		Project: "bh-dev-gateway",
	}
	if err := os.WriteFile(files.Compose, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingGatewayRuntime{}
	previous := state{Version: stateVersion, Routes: []Route{
		{Key: "app", Network: "app-network"},
		{Key: "shared", Network: "shared-network"},
	}}
	next := state{Version: stateVersion, Routes: []Route{
		{Key: "shared", Network: "shared-network"},
	}}
	if err := saveRouteStateForReconcile(context.Background(), runtime, files, previous, next); err != nil {
		t.Fatal(err)
	}
	if runtime.destroyCalls != 0 {
		t.Fatalf("gateway destroy calls = %d, want 0 before validated reconcile", runtime.destroyCalls)
	}
	saved, err := loadState(files.State)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Routes) != 1 || saved.Routes[0].Network != "shared-network" {
		t.Fatalf("saved routes = %#v", saved.Routes)
	}
}

func TestSaveRouteStateKeepsMaterializedGatewayWhenNetworkSetIsStable(t *testing.T) {
	dir := t.TempDir()
	files := Files{
		Dir:     dir,
		State:   filepath.Join(dir, "routes.json"),
		Compose: filepath.Join(dir, "compose.yaml"),
		Env:     filepath.Join(dir, "runtime.env"),
		Project: "bh-dev-gateway",
	}
	if err := os.WriteFile(files.Compose, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingGatewayRuntime{}
	previous := state{Version: stateVersion, Routes: []Route{
		{Key: "old", Network: "app-network"},
	}}
	next := state{Version: stateVersion, Routes: []Route{
		{Key: "new", Network: "app-network"},
	}}
	if err := saveRouteStateForReconcile(context.Background(), runtime, files, previous, next); err != nil {
		t.Fatal(err)
	}
	if runtime.destroyCalls != 0 {
		t.Fatalf("gateway destroy calls = %d, want 0 for stable network set", runtime.destroyCalls)
	}
}

func TestRelatedRedirectURLsAllowsPairedIdentityLoginOnly(t *testing.T) {
	routes := []Route{
		{Owner: "shared/keycloak", Key: "shared/keycloak/login", Host: "auth.baha.localhost"},
		{Owner: "shared/keycloak", Key: "shared/keycloak/admin", Host: "auth-admin.baha.localhost"},
		{Owner: "shared/postgresql", Key: "shared/postgresql", Host: "pgadmin.baha.localhost"},
	}
	got := relatedRedirectURLs(routes, routes[1], 18443)
	if len(got) != 1 || got[0] != "https://auth.baha.localhost:18443" {
		t.Fatalf("admin redirect authorities = %#v", got)
	}
	if got := relatedRedirectURLs(routes, routes[2], 18443); len(got) != 0 {
		t.Fatalf("non-identity route unexpectedly allows redirects: %#v", got)
	}
}

func TestRouteVerificationFailureReportsUpstreamWithoutInternalState(t *testing.T) {
	for _, status := range []string{"502", "503", "504"} {
		got := routeVerificationFailure("nexty.baseharbor.localhost", errors.New("browser surface final response is HTTP "+status)).Error()
		for _, required := range []string{"application upstream unavailable", "HTTP " + status, "exposure.http.port"} {
			if !strings.Contains(got, required) {
				t.Errorf("missing %q from %q", required, got)
			}
		}
		for _, forbidden := range []string{"state.json", "Caddyfile", "/gateway/"} {
			if strings.Contains(got, forbidden) {
				t.Errorf("leaked internal path %q", forbidden)
			}
		}
	}
	got := routeVerificationFailure("nexty.baseharbor.localhost", errors.New("browser surface redirect changed canonical authority")).Error()
	if !strings.Contains(got, "redirect changed canonical authority") || strings.Contains(got, "upstream unavailable") {
		t.Fatalf("unrelated route error was misclassified: %s", got)
	}
}

func TestRenderedGatewayBoundsRepeatedRuntimeErrors(t *testing.T) {
	text := renderCaddyfile([]Route{{
		Owner: "app/nexty/dev", Key: "nexty", Host: "nexty.baseharbor.localhost",
		Upstream: "http://nexty:8080", Network: "nexty_default",
	}}, 8443)
	for _, want := range []string{"sampling {", "interval 1m", "first 3", "thereafter 100", "reverse_proxy http://nexty:8080"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q from generated Caddyfile", want)
		}
	}
	if strings.Contains(text, "state.json") {
		t.Fatal("generated proxy configuration leaks state path")
	}
}

func TestGatewayLANBindingIsExplicitAndFailsClosed(t *testing.T) {
	routes := []Route{{Host: "auth.baha.localhost"}}
	if got, err := gatewayBindAddress(routes); err != nil || got != "127.0.0.1" {
		t.Fatalf("default listener = %q: %v", got, err)
	}
	for _, value := range []string{"0.0.0.0", "::", "localhost", "127.0.0.2", "169.254.1.2", "224.0.0.1"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("BASEHARBOR_DEV_GATEWAY_BIND_ADDRESS", value)
			if _, err := gatewayBindAddress(routes); err == nil {
				t.Fatalf("unsafe listener %q accepted", value)
			}
		})
	}
	t.Setenv("BASEHARBOR_DEV_GATEWAY_BIND_ADDRESS", "192.168.6.178")
	if _, err := gatewayBindAddress(routes); err == nil {
		t.Fatal("localhost-only issuer exposed on LAN")
	}
	routes[0].Host = "auth.baha.example.test"
	if got, err := gatewayBindAddress(routes); err != nil || got != "192.168.6.178" {
		t.Fatalf("explicit LAN listener = %q: %v", got, err)
	}
	compose := renderComposeBound(Files{}, routes, nil, 18443, "192.168.6.178")
	if !strings.Contains(compose, "192.168.6.178:18443:18443") || strings.Contains(compose, "127.0.0.1:18443:18443") {
		t.Fatalf("LAN listener was not bound to the selected interface:\n%s", compose)
	}
}

// Card 0430-018: Target gateway ownership boundary tests
// These tests validate multi-owner isolation where multiple isolated owners
// can safely share one gateway without affecting each other's routes.

func TestUpsertOwnerRoutesPreservesOtherOwners(t *testing.T) {
	// This test verifies that UpsertOwnerRoutes for one owner does not
	// affect routes owned by other owners. This is critical for the shared
	// gateway ownership boundary where isolated applications can coexist.

	// Setup: Create initial state with owner-a route
	target := "gateway-owner-isolation-" + strings.ToLower(t.Name())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	runtime := &testRuntime{}
	issuer := serviceissuer.New(t)

	ownerARoutes := []Route{
		{
			Owner:    "owner-a",
			Key:      "app-a:api",
			Host:     "app-a.baseharbor.localhost",
			Upstream: "http://app-a:8080",
			Network:  "network-a",
		},
	}
	ownerBRoutes := []Route{
		{
			Owner:    "owner-b",
			Key:      "app-b:api",
			Host:     "app-b.baseharbor.localhost",
			Upstream: "http://app-b:8080",
			Network:  "network-b",
		},
	}

	// Add owner-a routes
	if err := UpsertOwnerRoutes(context.Background(), runtime, issuer, target, "owner-a", ownerARoutes); err != nil {
		t.Fatalf("failed to add owner-a routes: %v", err)
	}

	// Verify owner-a routes exist
	files, err := FilesFor(target)
	if err != nil {
		t.Fatalf("failed to get files: %v", err)
	}
	state, err := loadState(files.State)
	if err != nil {
		t.Fatalf("failed to load state: %v", err)
	}

	if len(state.Routes) != 1 {
		t.Fatalf("expected 1 route after owner-a upsert, got %d", len(state.Routes))
	}
	if state.Routes[0].Owner != "owner-a" {
		t.Fatalf("expected owner-a route, got owner %s", state.Routes[0].Owner)
	}

	// Add owner-b routes (should not affect owner-a)
	if err := UpsertOwnerRoutes(context.Background(), runtime, issuer, target, "owner-b", ownerBRoutes); err != nil {
		t.Fatalf("failed to add owner-b routes: %v", err)
	}

	// Verify both owners have their routes
	state, err = loadState(files.State)
	if err != nil {
		t.Fatalf("failed to reload state: %v", err)
	}

	if len(state.Routes) != 2 {
		t.Fatalf("expected 2 routes after owner-b upsert, got %d", len(state.Routes))
	}

	ownerMap := make(map[string]bool)
	for _, route := range state.Routes {
		ownerMap[route.Owner] = true
	}

	if !ownerMap["owner-a"] {
		t.Fatal("owner-a routes were lost after owner-b upsert")
	}
	if !ownerMap["owner-b"] {
		t.Fatal("owner-b routes were not added")
	}
}

func TestRemoveOwnersPreservesRemainingOwners(t *testing.T) {
	// This test verifies that RemoveOwners for one owner preserves routes
	// from other owners. This is critical for safe owner retirement without
	// affecting other isolated applications sharing the gateway.

	target := "gateway-retirement-" + strings.ToLower(t.Name())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	runtime := &testRuntime{}
	issuer := serviceissuer.New(t)

	// Add routes for three owners
	owners := []string{"owner-a", "owner-b", "owner-c"}
	for _, owner := range owners {
		routes := []Route{
			{
				Owner:    owner,
				Key:      owner + ":api",
				Host:     owner + ".baseharbor.localhost",
				Upstream: "http://" + owner + ":8080",
				Network:  "network-" + owner,
			},
		}
		if err := UpsertOwnerRoutes(context.Background(), runtime, issuer, target, owner, routes); err != nil {
			t.Fatalf("failed to add routes for %s: %v", owner, err)
		}
	}

	// Verify all three owners have routes
	files, err := FilesFor(target)
	if err != nil {
		t.Fatalf("failed to get files: %v", err)
	}
	state, err := loadState(files.State)
	if err != nil {
		t.Fatalf("failed to load state: %v", err)
	}

	if len(state.Routes) != 3 {
		t.Fatalf("expected 3 routes initially, got %d", len(state.Routes))
	}

	// Remove owner-a (should preserve owner-b and owner-c)
	if err := RemoveOwners(context.Background(), runtime, issuer, target, "owner-a"); err != nil {
		t.Fatalf("failed to remove owner-a: %v", err)
	}

	// Verify owner-a is gone, owner-b and owner-c remain
	state, err = loadState(files.State)
	if err != nil {
		t.Fatalf("failed to reload state: %v", err)
	}

	if len(state.Routes) != 2 {
		t.Fatalf("expected 2 routes after removing owner-a, got %d", len(state.Routes))
	}

	ownerMap := make(map[string]bool)
	for _, route := range state.Routes {
		ownerMap[route.Owner] = true
	}

	if ownerMap["owner-a"] {
		t.Fatal("owner-a routes were not removed")
	}
	if !ownerMap["owner-b"] {
		t.Fatal("owner-b routes were incorrectly removed")
	}
	if !ownerMap["owner-c"] {
		t.Fatal("owner-c routes were incorrectly removed")
	}
}

func TestRelatedRedirectURLsDeniesAdminBypass(t *testing.T) {
	// This test verifies that admin endpoints cannot bypass the gateway's
	// security boundary through related redirect URLs. The admin endpoint
	// should only be able to redirect to its paired identity login route,
	// not to arbitrary routes or other owners' routes.

	// Setup: Create routes with admin endpoints and their paired identity routes
	routes := []Route{
		{
			Owner:    "app/demo",
			Key:      "app/demo/admin",
			Host:     "admin.demo.baseharbor.localhost",
			Upstream: "http://app-admin:8080",
			Network:  "app-network",
		},
		{
			Owner:    "app/demo",
			Key:      "app/demo/login",
			Host:     "login.demo.baseharbor.localhost",
			Upstream: "http://app-login:8080",
			Network:  "app-network",
		},
		{
			Owner:    "shared/keycloak",
			Key:      "shared/keycloak/identity-admin",
			Host:     "keycloak-admin.baha.localhost",
			Upstream: "http://keycloak-admin:8080",
			Network:  "keycloak-network",
		},
		{
			Owner:    "shared/keycloak",
			Key:      "shared/keycloak/identity",
			Host:     "keycloak.baha.localhost",
			Upstream: "http://keycloak:8080",
			Network:  "keycloak-network",
		},
		{
			Owner:    "other/app",
			Key:      "other/app/login",
			Host:     "other-login.baseharbor.localhost",
			Upstream: "http://other-login:8080",
			Network:  "other-network",
		},
	}

	// Test 1: Admin route with /admin suffix should only redirect to /login of same owner
	got := relatedRedirectURLs(routes, routes[0], 18443)
	if len(got) != 1 || got[0] != "https://login.demo.baseharbor.localhost:18443" {
		t.Fatalf("admin route should redirect only to paired login route of same owner, got %#v", got)
	}

	// Test 2: Admin route with /identity-admin suffix should only redirect to /identity of same owner
	got = relatedRedirectURLs(routes, routes[2], 18443)
	if len(got) != 1 || got[0] != "https://keycloak.baha.localhost:18443" {
		t.Fatalf("identity-admin route should redirect only to paired identity route of same owner, got %#v", got)
	}

	// Test 3: Foreign owner routes should not allow redirects (owner isolation)
	// Create an admin route for a different owner
	foreignRoutes := append(routes, Route{
		Owner:    "foreign/owner",
		Key:      "foreign/owner/admin",
		Host:     "foreign-admin.baseharbor.localhost",
		Upstream: "http://foreign-admin:8080",
		Network:  "foreign-network",
	})
	got = relatedRedirectURLs(foreignRoutes, foreignRoutes[5], 18443)
	// Should not find the foreign owner's login route
	for _, url := range got {
		if strings.Contains(url, "other-login") {
			t.Fatalf("admin route leaked redirect to different owner's login route: %s", url)
		}
	}

	// Test 4: Public route without /admin or /identity-admin suffix should have no redirects
	got = relatedRedirectURLs(routes, routes[1], 18443)
	if len(got) != 0 {
		t.Fatalf("non-admin route should not have related redirect URLs, got %#v", got)
	}

	// Test 5: Admin route with no matching identity/login route should return empty
	routesWithoutPair := []Route{
		{
			Owner:    "lonely/admin",
			Key:      "lonely/admin/admin",
			Host:     "lonely-admin.baseharbor.localhost",
			Upstream: "http://lonely-admin:8080",
			Network:  "lonely-network",
		},
	}
	got = relatedRedirectURLs(routesWithoutPair, routesWithoutPair[0], 18443)
	if len(got) != 0 {
		t.Fatalf("admin route without paired login should return empty redirects, got %#v", got)
	}
}
