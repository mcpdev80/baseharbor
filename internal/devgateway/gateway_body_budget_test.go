package devgateway

import (
	"strings"
	"testing"
)

// TestGatewayRequestBodyBudgetOnAllListeners verifies that the request_body
// size limit is enforced on both the regular listener and direct-IP management
// listeners (card 0430-020 follow-up). Before the fix, only the regular
// listener received the budget block, leaving direct-IP listeners unbounded.
//
// This is a native regression test: it renders the Caddyfile through the same
// code path used by production and verifies the budget appears for every
// listener.
func TestGatewayRequestBodyBudgetOnAllListeners(t *testing.T) {
	routes := normalizedRoutes([]Route{
		{
			Owner:      "app/test/dev",
			Key:        "app:test:api",
			Host:       "api.test.baha.localhost",
			Upstream:   "http://test-upstream:8080",
			Network:    "test-network",
			TrustFile:  "/tmp/test-ca.pem",
			ServerName: "test-upstream",
		},
		{
			Owner:         "app/test/dev",
			Key:           "app:test:mgmt",
			Host:          "mgmt.test.baha.localhost",
			Upstream:      "http://mgmt-upstream:8080",
			Network:       "test-network",
			TrustFile:     "/tmp/test-ca.pem",
			ServerName:    "mgmt-upstream",
			ManagementKey: "mgmt-key",
			DirectIPPort:  19443,
		},
	})

	// Render with direct-IP enabled to exercise both listener paths.
	config := renderCaddyfile(routes, 18443, "192.0.2.10")

	// The regular listener (:18443) must have the request_body block.
	if !strings.Contains(config, ":18443 {") {
		t.Fatal("rendered Caddyfile missing regular listener :18443")
	}

	// The direct-IP listener (:19443) must have the request_body block.
	if !strings.Contains(config, ":19443 {") {
		t.Fatal("rendered Caddyfile missing direct-IP listener :19443")
	}

	// Count request_body blocks: there must be exactly 2 (one per listener).
	// Before the fix, only the regular listener had it.
	blockCount := strings.Count(config, "request_body {")
	if blockCount != 2 {
		t.Errorf("expected 2 request_body blocks (regular + direct-IP), got %d\nconfig:\n%s", blockCount, config)
	}

	// Verify both listeners enforce the same limit.
	limitStr := "max_size " + gatewayRequestBodyLimit
	limitCount := strings.Count(config, limitStr)
	if limitCount != 2 {
		t.Errorf("expected 2 occurrences of '%s' (one per listener), got %d\nconfig:\n%s", limitStr, limitCount, config)
	}

	// Negative check: the direct-IP listener must not be missing the budget.
	// Extract the :19443 listener block and verify it contains the limit.
	directIPIdx := strings.Index(config, ":19443 {")
	if directIPIdx < 0 {
		t.Fatal("could not locate :19443 listener in config")
	}
	// Find the closing brace of this listener (simplified: next "}" at start of line).
	directIPBlock := config[directIPIdx:]
	endIdx := strings.Index(directIPBlock, "\n}\n")
	if endIdx < 0 {
		t.Fatal("could not find end of :19443 listener block")
	}
	directIPBlock = directIPBlock[:endIdx]

	if !strings.Contains(directIPBlock, "request_body {") || !strings.Contains(directIPBlock, limitStr) {
		t.Errorf("direct-IP listener :19443 missing request_body budget:\n%s", directIPBlock)
	}

	// Similarly verify the regular listener block.
	regularIdx := strings.Index(config, ":18443 {")
	if regularIdx < 0 {
		t.Fatal("could not locate :18443 listener in config")
	}
	regularBlock := config[regularIdx:directIPIdx]
	if !strings.Contains(regularBlock, "request_body {") || !strings.Contains(regularBlock, limitStr) {
		t.Errorf("regular listener :18443 missing request_body budget:\n%s", regularBlock)
	}
}
