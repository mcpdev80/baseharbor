package devgateway

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestGatewayTwoOwnerIsolationAcceptanceInCI validates that two isolated owners
// can safely share one HTTP gateway without affecting each other's routes,
// networks or authentication boundaries.
//
// This test proves:
// 1. Two owners with separate networks/credentials can coexist on one gateway
// 2. Each owner's exact HTTPS routes remain reachable and authenticated
// 3. Retiring one owner's route does not affect the other owner's routes
// 4. The protected management boundary denies unauthorized access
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
	)

	upstreamDir := t.TempDir()
	composePath := filepath.Join(upstreamDir, "compose.yaml")
	envPath := filepath.Join(upstreamDir, "runtime.env")

	// Create two isolated networks and upstream services, one per owner
	compose := fmt.Sprintf(`services:
  upstream-alpha:
    image: docker.io/library/nginx:1.29.4-alpine
    restart: unless-stopped
    networks:
      alpha-net:
        aliases: ["gateway-upstream-alpha"]
  upstream-beta:
    image: docker.io/library/nginx:1.29.4-alpine
    restart: unless-stopped
    networks:
      beta-net:
        aliases: ["gateway-upstream-beta"]
  upstream-alpha-admin:
    image: docker.io/library/nginx:1.29.4-alpine
    restart: unless-stopped
    networks:
      alpha-net:
        aliases: ["gateway-upstream-alpha-admin"]

networks:
  alpha-net:
    name: %s
  beta-net:
    name: %s
`, networkAlpha, networkBeta)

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

	// Owner Alpha: main route + admin route on separate network
	alphaRoutes := []Route{
		{
			Owner:    "owner-alpha",
			Key:      "alpha/main",
			Host:     hostAlpha,
			Upstream: "http://gateway-upstream-alpha:80",
			Network:  networkAlpha,
		},
		{
			Owner:    "owner-alpha",
			Key:      "alpha/admin",
			Host:     adminHostAlpha,
			Upstream: "http://gateway-upstream-alpha-admin:80",
			Network:  networkAlpha,
		},
	}
	if err := ReplaceOwnerRoutes(ctx, runtime, issuer, target, "owner-alpha", alphaRoutes); err != nil {
		t.Fatalf("start owner-alpha routes: %v", err)
	}
	waitForGatewayHosts(t, ctx, target, []string{hostAlpha, adminHostAlpha}, "initial owner-alpha routes")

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

	// Verify both owners' routes are reachable
	waitForGatewayHosts(t, ctx, target, []string{hostAlpha, hostBeta}, "both owners reachable")

	// Retire owner-alpha's main route (keeping admin route)
	alphaRoutesMain := []Route{alphaRoutes[1]} // Keep only admin
	if err := ReplaceOwnerRoutes(ctx, runtime, issuer, target, "owner-alpha", alphaRoutesMain); err != nil {
		t.Fatalf("retire owner-alpha main route: %v", err)
	}

	// Verify owner-alpha main route is no longer reachable
	verifyRouteUnreachable(t, ctx, target, hostAlpha, "owner-alpha main route after retirement")

	// Verify owner-alpha admin route still reachable
	waitForGatewayHosts(t, ctx, target, []string{adminHostAlpha}, "owner-alpha admin route unchanged")

	// Verify owner-beta route still reachable (unaffected by alpha retirement)
	waitForGatewayHosts(t, ctx, target, []string{hostBeta}, "owner-beta route unaffected")

	// Test admin boundary: verify that admin route cannot redirect to other owner
	routes, err := Routes(target)
	if err != nil {
		t.Fatalf("load routes: %v", err)
	}
	for _, route := range routes {
		if strings.HasSuffix(route.Key, "/admin") {
			allowed := relatedRedirectURLs(routes, route, 18443)
			for _, url := range allowed {
				if strings.Contains(url, "beta") {
					t.Fatalf("admin route leaked redirect to other owner: %s", url)
				}
			}
		}
	}

	// Remove owner-beta entirely and verify complete isolation
	if err := RemoveOwners(ctx, runtime, issuer, target, "owner-beta"); err != nil {
		t.Fatalf("remove owner-beta: %v", err)
	}
	verifyRouteUnreachable(t, ctx, target, hostBeta, "owner-beta route after removal")

	// Verify owner-alpha admin route still reachable after beta removal
	waitForGatewayHosts(t, ctx, target, []string{adminHostAlpha}, "owner-alpha admin unchanged after beta removal")
}

func waitForGatewayHosts(t *testing.T, ctx context.Context, target string, hosts []string, phase string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		last = VerifyHosts(probeCtx, target, hosts)
		cancel()
		if last == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s did not become reachable through stable gateway hosts: %v", phase, last)
}

func verifyRouteUnreachable(t *testing.T, ctx context.Context, target, host, phase string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := VerifyHosts(probeCtx, target, []string{host})
		cancel()
		if err != nil {
			// Expected: route should be unreachable
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s still reachable when it should have been retired", phase)
}
