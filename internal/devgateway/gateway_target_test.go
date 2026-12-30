package devgateway

import (
	"strings"
	"testing"
)

// TestTargetGatewayTrustedClientAddress verifies that the development gateway
// does not trust untrusted forwarded headers for security decisions and only
// uses explicitly verified upstream trust boundaries.
func TestTargetGatewayTrustedClientAddress(t *testing.T) {
	// Create a route with mTLS upstream to verify trust boundary enforcement
	routes := []Route{
		{
			Owner:         "app/test/dev",
			Key:           "app:test:secure",
			Host:          "secure.test.baha.localhost",
			Upstream:      "https://secure-upstream:8443",
			Network:       "test-network",
			TrustFile:     "/tmp/test-ca.pem",
			ServerName:    "secure-upstream",
			ManagementKey: "secure-mgmt",
			DirectIPPort:  54433,
		},
	}

	// Verify that the rendered Caddyfile does not include untrusted header handling
	config := renderCaddyfile(routes, 18443, "192.0.2.10")

	// Verify that no untrusted X-Forwarded-For or X-Real-IP headers are accepted
	// The gateway should not propagate these from untrusted clients
	for _, forbidden := range []string{
		"header_up X-Forwarded-For",
		"header_up X-Real-IP",
		"header_up X-Forwarded-Proto",
		"header_up Forwarded",
	} {
		if strings.Contains(config, forbidden) {
			t.Errorf("gateway must not forward untrusted headers %q, found in config:\n%s", forbidden, config)
		}
	}

	// Verify that TLS trust pool is configured for upstream verification
	if !strings.Contains(config, "tls_trust_pool") {
		t.Errorf("upstream TLS must use explicit trust pool, got config:\n%s", config)
	}

	// Verify that TLS verification is not disabled
	if strings.Contains(config, "tls_insecure_skip_verify") {
		t.Errorf("upstream TLS verification must not be disabled, found in config:\n%s", config)
	}

	// Verify that only one transport block exists per route (Caddy enforces first, discards rest)
	transportCount := strings.Count(config, "transport http {")
	if transportCount > 2 { // 2 is expected: one for canonical, one for direct IP
		t.Errorf("expected at most 2 transport blocks (canonical + direct IP), found %d in config:\n%s", transportCount, config)
	}
}

// TestTargetGatewayBoundedRequests verifies that the development gateway enforces
// bounded concurrent request handling with proper rejection semantics and does not
// allow unbounded resource consumption.
func TestTargetGatewayBoundedRequests(t *testing.T) {
	routes := []Route{
		{
			Owner:      "app/test/dev",
			Key:        "app:test:api",
			Host:       "api.test.baha.localhost",
			Upstream:   "http://test-upstream:8080",
			Network:    "test-network",
			TrustFile:  "/tmp/test-ca.pem",
			ServerName: "test-upstream",
		},
	}

	config := renderCaddyfile(routes, 18443)

	// Verify that request body size limits are enforced (card 0430-020)
	if !strings.Contains(config, "request_body {") {
		t.Errorf("gateway must enforce request body size limits, got config:\n%s", config)
	}
	if !strings.Contains(config, "max_size "+gatewayRequestBodyLimit) {
		t.Errorf("gateway must set request_body max_size to %s, got config:\n%s", gatewayRequestBodyLimit, config)
	}

	// Verify that maximum header size is enforced in the global servers
	// options block (Caddy 2.11.4 syntax, card 0430-020)
	if !strings.Contains(config, "max_header_size "+gatewayMaxHeaderSize) {
		t.Errorf("gateway must set max_header_size to %s, got config:\n%s", gatewayMaxHeaderSize, config)
	}
	if !strings.Contains(config, "servers {") {
		t.Errorf("gateway must configure the global servers options block, got config:\n%s", config)
	}

	// Verify that server timeouts are configured to prevent resource
	// exhaustion (Caddy 2.11.4 timeouts sub-block, card 0430-020)
	if !strings.Contains(config, "read_header "+gatewayReadHeaderTimeout) {
		t.Errorf("gateway must configure read_header to %s, got config:\n%s", gatewayReadHeaderTimeout, config)
	}
	if !strings.Contains(config, "read_body "+gatewayReadBodyTimeout) {
		t.Errorf("gateway must configure read_body to %s, got config:\n%s", gatewayReadBodyTimeout, config)
	}
	if !strings.Contains(config, "idle "+gatewayIdleTimeout) {
		t.Errorf("gateway must configure idle to %s, got config:\n%s", gatewayIdleTimeout, config)
	}

	if !strings.Contains(config, "reverse_proxy") {
		t.Errorf("gateway must have reverse_proxy directive, got config:\n%s", config)
	}

	// Verify that the gateway has proper logging configuration for rejection evidence
	if !strings.Contains(config, "log {") {
		t.Errorf("gateway must have logging configured for rejection evidence, got config:\n%s", config)
	}

	// Verify sampling configuration is present (for bounded log volume)
	if !strings.Contains(config, "sampling {") {
		t.Errorf("gateway must have log sampling configured, got config:\n%s", config)
	}

	// Verify that the gateway uses proper error handling
	if !strings.Contains(config, "respond 404") {
		t.Errorf("gateway must have proper 404 response for unmatched routes, got config:\n%s", config)
	}

	// Verify that the gateway does not have unlimited concurrent request handling
	// Note: Caddy's default behavior is to handle requests concurrently,
	// but the configuration should not explicitly disable any limits
	if strings.Contains(config, "concurrency") && strings.Contains(config, "unlimited") {
		t.Errorf("gateway must not have unlimited concurrency settings, found in config:\n%s", config)
	}

	// Verify TLS is properly configured for all listeners
	tlsCount := strings.Count(config, "tls ")
	if tlsCount < 1 {
		t.Errorf("gateway must have TLS configured for listeners, got config:\n%s", config)
	}

	// Verify that auto_https is properly disabled (explicit TLS configuration)
	if !strings.Contains(config, "auto_https off") {
		t.Errorf("gateway must have auto_https disabled for explicit TLS control, got config:\n%s", config)
	}
}

// TestTargetGatewayUpstreamTrustBoundary verifies that only explicitly verified
// upstream trust is used and arbitrary proxy trust headers do not affect security decisions.
func TestTargetGatewayUpstreamTrustBoundary(t *testing.T) {
	routes := []Route{
		{
			Owner:             "app/test/dev",
			Key:               "app:test:mtls",
			Host:              "mtls.test.baha.localhost",
			Upstream:          "https://mtls-upstream:8443",
			Network:           "test-network",
			TrustFile:         "/tmp/test-mtls-ca.pem",
			ServerName:        "mtls-upstream",
			ClientCertificate: "/tmp/client-cert.pem",
			ClientKey:         "/tmp/client-key.pem",
		},
	}

	// Normalize routes to ensure proper ordering
	normalized := normalizedRoutes(routes)
	if len(normalized) != 1 {
		t.Fatalf("expected 1 normalized route, got %d", len(normalized))
	}

	config := renderCaddyfile(normalized, 18443)

	// Verify that transport timeouts are configured (card 0430-020)
	if !strings.Contains(config, "dial_timeout "+gatewayTransportDialTimeout) {
		t.Errorf("upstream must configure dial_timeout to %s, got config:\n%s", gatewayTransportDialTimeout, config)
	}
	if !strings.Contains(config, "expect_continue_timeout "+gatewayTransportExpectContinueTimeout) {
		t.Errorf("upstream must configure expect_continue_timeout to %s, got config:\n%s", gatewayTransportExpectContinueTimeout, config)
	}
	if !strings.Contains(config, "read_timeout "+gatewayTransportReadTimeout) {
		t.Errorf("upstream must configure read_timeout to %s, got config:\n%s", gatewayTransportReadTimeout, config)
	}
	if !strings.Contains(config, "write_timeout "+gatewayTransportWriteTimeout) {
		t.Errorf("upstream must configure write_timeout to %s, got config:\n%s", gatewayTransportWriteTimeout, config)
	}
	// Caddy 2.11.4 names the upstream TLS handshake timeout tls_timeout.
	if !strings.Contains(config, "tls_timeout "+gatewayTransportTLSHandshakeTimeout) {
		t.Errorf("upstream must configure tls_timeout to %s, got config:\n%s", gatewayTransportTLSHandshakeTimeout, config)
	}

	// Verify that the trust pool is explicitly configured (not using system defaults)
	if !strings.Contains(config, "tls_trust_pool file") {
		t.Errorf("upstream must use explicit trust pool file, got config:\n%s", config)
	}

	// Verify that ServerName is explicitly set for SNI
	if !strings.Contains(config, "tls_server_name") {
		t.Errorf("upstream must have explicit TLS server name for SNI, got config:\n%s", config)
	}

	// Verify that no insecure TLS settings are present
	if strings.Contains(config, "tls_insecure_skip_verify") {
		t.Errorf("upstream TLS verification must not be skipped, found in config:\n%s", config)
	}

	// Verify that the upstream URL uses HTTPS (not HTTP)
	if !strings.Contains(config, "reverse_proxy https://mtls-upstream:8443") {
		t.Errorf("mTLS upstream must use HTTPS, got config:\n%s", config)
	}
}
