package devgateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRenderedGatewayCaddyfileAdaptsWithPinnedCaddy verifies the actually
// rendered Caddyfile of the pinned Caddy 2.11.4 image against the real
// `caddy adapt --adapter caddyfile` binary. It proves the rendered standard
// listener, the direct-IP management listener and the HTTPS upstream TLS
// transport all adapt without unrecognized directives.
//
// The test skips unless GATEWAY_CADDY_BIN points at the pinned Caddy binary;
// CI and local qualification runs set it explicitly.
func TestRenderedGatewayCaddyfileAdaptsWithPinnedCaddy(t *testing.T) {
	binary := strings.TrimSpace(os.Getenv("GATEWAY_CADDY_BIN"))
	requireCaddy := os.Getenv("REQUIRE_GATEWAY_CADDY") == "1"
	if binary == "" {
		if requireCaddy {
			// Fail-closed in continuity jobs: the pinned Caddy binary is required.
			t.Fatal("GATEWAY_CADDY_BIN not set; rendered Caddyfile adapt proof requires the pinned Caddy binary. Run scripts/ci-install-caddy-pinned.sh and set GATEWAY_CADDY_BIN.")
		}
		// Skip in regular unit tests: this test requires the actual Caddy binary.
		t.Skip("GATEWAY_CADDY_BIN not set; rendered Caddyfile adapt proof requires the pinned Caddy binary")
	}
	routes := normalizedRoutes([]Route{
		{
			Owner: "app/test/dev", Key: "app:test:api",
			Host: "api.test.baha.localhost", PathPrefix: "/api",
			Upstream:   "https://api-upstream:8443",
			Network:    "test-network",
			TrustFile:  "/gateway/trust/route-000.pem",
			ServerName: "api-upstream",
		},
		{
			Owner: "app/test/dev", Key: "app:test:mgmt",
			Host:     "mgmt.test.baha.localhost",
			Upstream: "https://mgmt-upstream:8443", Network: "test-network",
			TrustFile: "/gateway/trust/route-001.pem", ServerName: "mgmt-upstream",
			ManagementKey: "mgmt-key", DirectIPPort: 19443,
		},
	})

	variants := map[string]string{
		"standard":  renderCaddyfile(routes, 18443),
		"direct_ip": renderCaddyfile(routes, 18443, "192.0.2.10"),
	}
	for name, config := range variants {
		if !strings.Contains(config, "servers {") ||
			!strings.Contains(config, "max_header_size "+gatewayMaxHeaderSize) ||
			!strings.Contains(config, "read_header "+gatewayReadHeaderTimeout) ||
			!strings.Contains(config, "read_body "+gatewayReadBodyTimeout) ||
			!strings.Contains(config, "idle "+gatewayIdleTimeout) ||
			!strings.Contains(config, "tls_timeout "+gatewayTransportTLSHandshakeTimeout) {
			t.Fatalf("%s variant lost required Caddy 2.11.4 security directives:\n%s", name, config)
		}
		if strings.Contains(config, "read_header_timeout") ||
			strings.Contains(config, "read_body_timeout") ||
			strings.Contains(config, "idle_timeout") ||
			strings.Contains(config, "tls_handshake_timeout") {
			t.Fatalf("%s variant uses directive names Caddy 2.11.4 does not recognize:\n%s", name, config)
		}

		dir := t.TempDir()
		// The rendered configuration references absolute /gateway paths; place
		// the probe material so `caddy adapt` resolves every referenced file.
		gatewayDir := filepath.Join(dir, "gateway")
		if err := os.MkdirAll(filepath.Join(gatewayDir, "trust"), 0o755); err != nil {
			t.Fatal(err)
		}
		cert, key := filepath.Join(gatewayDir, "server.pem"), filepath.Join(gatewayDir, "server-key.pem")
		if err := writeGatewayAdaptProbeCertificate(t, cert, key); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gatewayDir, "trust", "route-000.pem"), []byte("probe\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gatewayDir, "trust", "route-001.pem"), []byte("probe\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		relocated := strings.ReplaceAll(config, "/gateway/", gatewayDir+"/")
		path := filepath.Join(dir, "Caddyfile")
		if err := os.WriteFile(path, []byte(relocated), 0o600); err != nil {
			t.Fatal(err)
		}
		output, err := runGatewayPinnedCaddyAdapt(t, binary, path)
		if err != nil {
			t.Fatalf("caddy 2.11.4 adapt rejected the rendered %s Caddyfile: %v\nconfig:\n%s\noutput:\n%s",
				name, err, config, output)
		}
		if !strings.Contains(output, `"read_header_timeout":`) ||
			!strings.Contains(output, `"max_header_bytes":`) {
			t.Fatalf("caddy 2.11.4 adapted %s Caddyfile without the expected server bounds:\n%s", name, output)
		}
	}
}
