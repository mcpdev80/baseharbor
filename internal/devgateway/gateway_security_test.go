package devgateway

import (
	"strings"
	"testing"
)

// TestGatewayConfigurationEnforcesRequestBounds verifies that the rendered
// Caddyfile configuration enforces all required security bounds for requests.
func TestGatewayConfigurationEnforcesRequestBounds(t *testing.T) {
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

	// Verify server-level security bounds are present. Caddy 2.11.4 places
	// max_header_size and the timeouts sub-block in the global servers options
	// block (verified against the pinned version with `caddy adapt`).
	serverBounds := map[string]string{
		"request_body_limit":   "max_size " + gatewayRequestBodyLimit,
		"header_size_limit":    "max_header_size " + gatewayMaxHeaderSize,
		"global_servers_block": "servers {",
		"read_header_timeout":  "read_header " + gatewayReadHeaderTimeout,
		"read_body_timeout":    "read_body " + gatewayReadBodyTimeout,
		"idle_timeout":         "idle " + gatewayIdleTimeout,
	}

	for bound, expected := range serverBounds {
		if !strings.Contains(config, expected) {
			t.Errorf("gateway configuration missing %s bound (%s)", bound, expected)
		}
	}

	// Note: Transport-level timeouts are only configured for HTTPS upstreams
	// This is verified in TestGatewayConfigurationEnforcesUpstreamTrust
}

// TestGatewayConfigurationDoesNotTrustForwardedHeaders verifies that the
// configuration does not accept or propagate untrusted forwarded headers.
func TestGatewayConfigurationDoesNotTrustForwardedHeaders(t *testing.T) {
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

	config := renderCaddyfile(routes, 18443, "192.0.2.10")

	// Verify that no untrusted X-Forwarded-For or X-Real-IP headers are accepted
	forbidden := []string{
		"header_up X-Forwarded-For",
		"header_up X-Real-IP",
		"header_up X-Forwarded-Proto",
		"header_up Forwarded",
	}

	for _, hdr := range forbidden {
		if strings.Contains(config, hdr) {
			t.Errorf("gateway must not forward untrusted header %q", hdr)
		}
	}
}

// TestGatewayConfigurationEnforcesUpstreamTrust verifies that only explicitly
// verified upstream trust is configured.
func TestGatewayConfigurationEnforcesUpstreamTrust(t *testing.T) {
	routes := []Route{
		{
			Owner:      "app/test/dev",
			Key:        "app:test:mtls",
			Host:       "mtls.test.baha.localhost",
			Upstream:   "https://mtls-upstream:8443",
			Network:    "test-network",
			TrustFile:  "/tmp/test-mtls-ca.pem",
			ServerName: "mtls-upstream",
		},
	}

	normalized := normalizedRoutes(routes)
	config := renderCaddyfile(normalized, 18443)

	// Verify TLS verification is not disabled
	if strings.Contains(config, "tls_insecure_skip_verify") {
		t.Error("gateway must not disable upstream TLS verification")
	}

	// Verify explicit trust pool is used
	if !strings.Contains(config, "tls_trust_pool file") {
		t.Error("gateway must use explicit trust pool for upstream")
	}

	// Verify ServerName is set for SNI
	if !strings.Contains(config, "tls_server_name") {
		t.Error("gateway must set explicit TLS server name for SNI")
	}

	// Verify transport timeouts are configured (Caddy 2.11.4 names the
	// upstream TLS handshake timeout tls_timeout)
	timeouts := []string{
		"dial_timeout",
		"expect_continue_timeout",
		"read_timeout",
		"write_timeout",
		"tls_timeout",
	}

	for _, timeout := range timeouts {
		if !strings.Contains(config, timeout) {
			t.Errorf("gateway must configure %s for upstream", timeout)
		}
	}
}

// TestGatewayConfigurationHasRejectionEvidence verifies that the gateway
// configuration includes logging for rejection evidence.
func TestGatewayConfigurationHasRejectionEvidence(t *testing.T) {
	routes := []Route{
		{
			Owner:    "app/test/dev",
			Key:      "app:test:api",
			Host:     "api.test.baha.localhost",
			Upstream: "http://test-upstream:8080",
			Network:  "test-network",
		},
	}

	config := renderCaddyfile(routes, 18443)

	// Verify logging is configured
	if !strings.Contains(config, "log {") {
		t.Error("gateway must have logging configured for rejection evidence")
	}

	// Verify sampling configuration is present (bounded log volume)
	if !strings.Contains(config, "sampling {") {
		t.Error("gateway must have log sampling configured")
	}

	// Verify proper error handling (404 for unmatched routes)
	if !strings.Contains(config, "respond 404") {
		t.Error("gateway must have proper 404 response for unmatched routes")
	}
}

// TestGatewayConfigurationEnforcesConcurrencyBounds verifies that the
// configuration does not explicitly disable concurrency limits.
func TestGatewayConfigurationEnforcesConcurrencyBounds(t *testing.T) {
	routes := []Route{
		{
			Owner:    "app/test/dev",
			Key:      "app:test:api",
			Host:     "api.test.baha.localhost",
			Upstream: "http://test-upstream:8080",
			Network:  "test-network",
		},
	}

	config := renderCaddyfile(routes, 18443)

	// Verify that the gateway does not have unlimited concurrency settings
	if strings.Contains(config, "concurrency") && strings.Contains(config, "unlimited") {
		t.Error("gateway must not have unlimited concurrency settings")
	}

	// Verify reverse_proxy is present
	if !strings.Contains(config, "reverse_proxy") {
		t.Error("gateway must have reverse_proxy directive")
	}
}
