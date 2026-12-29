package identityprovider

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestClassifyKeycloakHAFailureError tests that the error classifier never
// returns raw error text, only fixed category strings.
func TestClassifyKeycloakHAFailureError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected string
	}{
		{"nil_error", nil, "none"},
		{"generic_error", errors.New("some random error text"), "unknown"},
		{"timeout_error", &timeoutError{}, "timeout"},
		{"context_deadline", &deadlineError{}, "timeout"},
		{"no_such_service", errors.New("no such service"), "service_missing"},
		{"no_such_container", errors.New("no such container"), "service_missing"},
		{"not_part_of_project", errors.New("not part of project"), "service_missing"},
		{"no_such_network", errors.New("no such network"), "service_missing"},
		{"service_not_running", errors.New("service \"keycloak-1\" is not running"), "service_missing"},
		{"permission_denied", errors.New("permission denied"), "permission_denied"},
		{"operation_not_permitted", errors.New("operation not permitted"), "permission_denied"},
		{"unauthorized", errors.New("unauthorized"), "permission_denied"},
		{"connection_refused", errors.New("connection refused"), "network_unavailable"},
		{"connection_reset", errors.New("connection reset"), "network_unavailable"},
		{"no_such_host", errors.New("no such host"), "network_unavailable"},
		{"network_unreachable", errors.New("network is unreachable"), "network_unavailable"},
		{"io_timeout", errors.New("i/o timeout"), "network_unavailable"},
		{"http_500", errors.New("http 500"), "upstream_server_error"},
		{"http_502", errors.New("http 502"), "upstream_server_error"},
		{"http_503", errors.New("http 503"), "upstream_server_error"},
		{"internal_server_error", errors.New("internal server error"), "upstream_server_error"},
		{"bad_gateway", errors.New("bad gateway"), "upstream_server_error"},
		{"service_unavailable", errors.New("service unavailable"), "upstream_server_error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := classifyKeycloakHAFailureError(tt.err)
			if result != tt.expected {
				t.Errorf("classifyKeycloakHAFailureError() = %q, want %q", result, tt.expected)
			}
		})
	}
}

// TestClassifyKeycloakHAFailureError_NoRawText verifies that the classifier
// never leaks raw error text, even when the error contains sensitive data.
func TestClassifyKeycloakHAFailureError_NoRawText(t *testing.T) {
	// Create an error with synthetic credentials and tokens
	sensitiveError := errors.New("failed to authenticate user admin with password secret123 token abc123def456")

	result := classifyKeycloakHAFailureError(sensitiveError)

	// Verify result is a fixed category, not raw text
	if strings.Contains(result, "admin") ||
		strings.Contains(result, "secret123") ||
		strings.Contains(result, "abc123def456") {
		t.Errorf("classifyKeycloakHAFailureError() leaked raw text: %q", result)
	}

	// Verify result is one of the known categories
	knownCategories := map[string]bool{
		"none":                  true,
		"timeout":               true,
		"service_missing":       true,
		"permission_denied":     true,
		"network_unavailable":   true,
		"upstream_server_error": true,
		"unknown":               true,
	}

	if !knownCategories[result] {
		t.Errorf("classifyKeycloakHAFailureError() returned unknown category: %q", result)
	}
}

// TestClassifyKeycloakHAFailureError_LongInput verifies that the classifier
// handles long input strings without issues and still returns fixed categories.
func TestClassifyKeycloakHAFailureError_LongInput(t *testing.T) {
	// Create a very long error message (10KB)
	longText := strings.Repeat("A", 10240)
	longError := errors.New("error: " + longText)

	result := classifyKeycloakHAFailureError(longError)

	// Verify result is a fixed category
	if result != "unknown" {
		t.Errorf("classifyKeycloakHAFailureError() for long input = %q, want %q", result, "unknown")
	}

	// Verify result is short (not echoing the long input)
	if len(result) > 50 {
		t.Errorf("classifyKeycloakHAFailureError() returned unexpectedly long result: %q (%d bytes)", result, len(result))
	}
}

// TestKeycloakHAProvisionFailureMessage tests that the provision failure
// message generator never echoes raw error text.
func TestKeycloakHAProvisionFailureMessage(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected string
	}{
		{"nil_error", nil, "Provision failed (category: none)"},
		{"generic_error", errors.New("some random error text"), "Provision failed (category: unknown)"},
		{"timeout_error", &timeoutError{}, "Provision failed (category: timeout)"},
		{"permission_denied", errors.New("permission denied"), "Provision failed (category: permission_denied)"},
		{"network_unavailable", errors.New("connection refused"), "Provision failed (category: network_unavailable)"},
		{"upstream_server_error", errors.New("http 500"), "Provision failed (category: upstream_server_error)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := keycloakHAProvisionFailureMessage(tt.err)
			if result != tt.expected {
				t.Errorf("keycloakHAProvisionFailureMessage() = %q, want %q", result, tt.expected)
			}
		})
	}
}

// TestKeycloakHAProvisionFailureMessage_NoRawText verifies that the provision
// failure message never leaks raw error text, even when the error contains
// sensitive data.
func TestKeycloakHAProvisionFailureMessage_NoRawText(t *testing.T) {
	// Create an error with synthetic credentials and tokens
	sensitiveError := errors.New("failed to provision with admin password secret123 token abc123def456")

	result := keycloakHAProvisionFailureMessage(sensitiveError)

	// Verify result does not contain raw error text
	if strings.Contains(result, "admin") ||
		strings.Contains(result, "secret123") ||
		strings.Contains(result, "abc123def456") {
		t.Errorf("keycloakHAProvisionFailureMessage() leaked raw text: %q", result)
	}

	// Verify result has the expected format
	if !strings.HasPrefix(result, "Provision failed (category: ") {
		t.Errorf("keycloakHAProvisionFailureMessage() has unexpected format: %q", result)
	}
}

// TestKeycloakHAProvisionFailureMessage_LongInput verifies that the provision
// failure message handles long input strings without issues.
func TestKeycloakHAProvisionFailureMessage_LongInput(t *testing.T) {
	// Create a very long error message (10KB)
	longText := strings.Repeat("B", 10240)
	longError := errors.New("error: " + longText)

	result := keycloakHAProvisionFailureMessage(longError)

	// Verify result is short (not echoing the long input)
	if len(result) > 100 {
		t.Errorf("keycloakHAProvisionFailureMessage() returned unexpectedly long result: %q (%d bytes)", result, len(result))
	}

	// Verify result has the expected format
	if !strings.HasPrefix(result, "Provision failed (category: ") {
		t.Errorf("keycloakHAProvisionFailureMessage() has unexpected format: %q", result)
	}
}

// TestKeycloakHAFailureLogBudget verifies that the log budget constant is
// set to a reasonable value (4KB).
func TestKeycloakHAFailureLogBudget(t *testing.T) {
	if keycloakHAFailureLogBudget != 4096 {
		t.Errorf("keycloakHAFailureLogBudget = %d, want 4096", keycloakHAFailureLogBudget)
	}
}

// TestKeycloakHAProviderServices verifies that the provider services list
// contains the expected services.
func TestKeycloakHAProviderServices(t *testing.T) {
	expected := []string{
		"keycloak-1", "keycloak-2", "keycloak-3",
		"keycloak-db-member-1", "keycloak-db-member-2", "keycloak-db-member-3",
	}

	if len(keycloakHAProviderServices) != len(expected) {
		t.Errorf("keycloakHAProviderServices has %d items, want %d", len(keycloakHAProviderServices), len(expected))
	}

	for i, svc := range keycloakHAProviderServices {
		if i < len(expected) && svc != expected[i] {
			t.Errorf("keycloakHAProviderServices[%d] = %q, want %q", i, svc, expected[i])
		}
	}
}

// Helper types for testing timeout and deadline errors.

type timeoutError struct{}

func (e *timeoutError) Error() string   { return "timeout" }
func (e *timeoutError) Timeout() bool   { return true }
func (e *timeoutError) Temporary() bool { return true }

type deadlineError struct{}

func (e *deadlineError) Error() string   { return "deadline exceeded" }
func (e *deadlineError) Timeout() bool   { return true }
func (e *deadlineError) Temporary() bool { return true }
func (e *deadlineError) Deadline() (time.Time, bool) {
	return time.Now().Add(-1 * time.Hour), true
}
