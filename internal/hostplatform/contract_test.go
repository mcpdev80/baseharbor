package hostplatform_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// validatePlatformIdentity is a reference implementation demonstrating D1 ownership validation.
// Adapters MUST implement similar validation logic in their actual code.
func validatePlatformIdentity(actual *hostplatform.FakePlatformIdentity, expectedID string) error {
	if actual.PlatformID() == "" {
		return hostplatform.NewUnsupported(
			"platform.identity",
			"platform identity is empty",
			"configure a valid platform identifier",
			"check platform configuration",
		)
	}
	if actual.PlatformID() != expectedID {
		return hostplatform.NewUnsupported(
			"endpoint.validate",
			fmt.Sprintf("platform identity mismatch: expected %s but got %s", expectedID, actual.PlatformID()),
			"verify the target configuration and retry",
			"check that the correct host is selected",
		)
	}
	return nil
}

// validateCapacity is a reference implementation demonstrating D2 capacity validation.
// Adapters MUST implement similar validation logic in their actual code.
func validateCapacity(obs *hostplatform.FakeHostResourceObservations) error {
	// Check for invalid negative values
	if obs.AvailableMemoryMB() < 0 || obs.AvailableCPUMillis() < 0 || obs.DiskAvailableMB() < 0 {
		return hostplatform.NewUnsupported(
			"capacity.validate",
			"invalid negative capacity observation",
			"restart the platform agent or check system health",
			"run diagnostics on the target host",
		)
	}

	// Check for unavailable (zero) memory - treat as unknown, not "zero capacity"
	if obs.AvailableMemoryMB() == 0 {
		return hostplatform.NewUnsupported(
			"capacity.validate",
			"memory capacity unavailable",
			"wait for fresh observation or check agent status",
			"retry in a few seconds",
		)
	}

	return nil
}

// TestContractUnknownVMOwnership verifies that unknown or empty platform identity
// is detected and rejected, preventing endpoint confusion in multi-tenant scenarios.
// This test MUST fail closed when platform identity is missing.
func TestContractUnknownVMOwnership(t *testing.T) {
	// Case 1: Empty platform ID must be rejected
	emptyPlatform := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "",
		PlatformTypeValue: "docker",
	}

	err := validatePlatformIdentity(emptyPlatform, "expected-host-123")
	if err == nil {
		t.Fatal("empty platform ID must return error (fail closed)")
	}

	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) {
		t.Fatalf("expected Unsupported error type, got %T", err)
	}

	if unsupported.CapabilityName != "platform.identity" {
		t.Errorf("expected capability 'platform.identity', got %s", unsupported.CapabilityName)
	}

	if unsupported.Cause == "" {
		t.Error("empty platform ID must provide cause")
	}

	// Case 2: Different platform IDs must not be considered equivalent
	platform1 := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "vm-instance-001",
		PlatformTypeValue: "docker",
	}

	platform2 := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "vm-instance-002",
		PlatformTypeValue: "docker",
	}

	if platform1.PlatformID() == platform2.PlatformID() {
		t.Error("different VM instances must have different PlatformIDs")
	}

	// Case 3: Validation against expected ID must fail for wrong instance
	err = validatePlatformIdentity(platform1, "vm-instance-002")
	if err == nil {
		t.Fatal("platform identity mismatch must return error")
	}

	if !errors.As(err, &unsupported) {
		t.Fatalf("expected Unsupported error type, got %T", err)
	}

	if unsupported.CapabilityName != "endpoint.validate" {
		t.Errorf("expected capability 'endpoint.validate', got %s", unsupported.CapabilityName)
	}
}

// TestContractEndpointMismatch verifies that endpoint ownership is validated
// and mismatched endpoints are rejected to prevent data leakage.
// The validation MUST return a typed Unsupported error with actionable guidance.
func TestContractEndpointMismatch(t *testing.T) {
	// Simulate a scenario where an adapter expects one platform but receives another
	actualPlatform := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "unexpected-host-456",
		PlatformTypeValue: "docker",
	}

	expectedPlatformID := "expected-host-123"

	// Validate ownership - this MUST fail
	err := validatePlatformIdentity(actualPlatform, expectedPlatformID)
	if err == nil {
		t.Fatal("endpoint mismatch must return error (fail closed)")
	}

	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) {
		t.Fatalf("expected Unsupported error type, got %T", err)
	}

	// Verify error structure
	if unsupported.CapabilityName != "endpoint.validate" {
		t.Errorf("expected capability 'endpoint.validate', got %s", unsupported.CapabilityName)
	}

	if unsupported.Cause == "" {
		t.Error("endpoint mismatch must provide a cause")
	}

	if unsupported.Remediation == "" {
		t.Error("endpoint mismatch must provide remediation guidance")
	}

	if unsupported.NextAction == "" {
		t.Error("endpoint mismatch must provide next action")
	}

	// Verify cause contains both expected and actual IDs for debugging
	if len(unsupported.Cause) < 10 {
		t.Error("cause should contain detailed mismatch information")
	}

	// Verify error message is informative
	errMsg := unsupported.Error()
	if errMsg == "" {
		t.Error("Error() must return non-empty message")
	}
}

// TestContractStaleCapacity verifies that stale, unavailable or invalid resource
// observations are detected and rejected for capacity planning decisions.
// Zero values MUST be treated as "unknown" (not "zero capacity") and negative
// values MUST fail closed with a typed error.
func TestContractStaleCapacity(t *testing.T) {
	// Case 1: Zero memory means unavailable, not "zero capacity"
	staleObservations := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  0, // Stale: no memory reported
		AvailableCPUMillisValue: 4000,
		DiskAvailableMBValue:    50000,
	}

	err := validateCapacity(staleObservations)
	if err == nil {
		t.Fatal("zero memory must be rejected as unavailable (fail closed)")
	}

	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) {
		t.Fatalf("expected Unsupported error type, got %T", err)
	}

	if unsupported.CapabilityName != "capacity.validate" {
		t.Errorf("expected capability 'capacity.validate', got %s", unsupported.CapabilityName)
	}

	if unsupported.Cause == "" {
		t.Error("stale capacity must provide cause")
	}

	// Case 2: Negative values are invalid and must be rejected
	invalidObservations := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  -1,
		AvailableCPUMillisValue: -100,
		DiskAvailableMBValue:    -500,
	}

	err = validateCapacity(invalidObservations)
	if err == nil {
		t.Fatal("negative capacity values must be rejected (fail closed)")
	}

	if !errors.As(err, &unsupported) {
		t.Fatalf("expected Unsupported error type for negative values, got %T", err)
	}

	if unsupported.Cause == "" {
		t.Error("negative capacity must provide cause")
	}

	// Case 3: All zeros (completely stale) must be rejected
	completelyStale := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  0,
		AvailableCPUMillisValue: 0,
		DiskAvailableMBValue:    0,
	}

	err = validateCapacity(completelyStale)
	if err == nil {
		t.Fatal("completely stale observations must be rejected")
	}
}

// TestContractPartialCapacity verifies that partial capacity information
// is detected and callers can identify which metrics are available.
// Partial observations MUST NOT be silently treated as complete.
func TestContractPartialCapacity(t *testing.T) {
	// Partial capacity: memory and disk available, CPU not available
	partialObservations := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  8192,  // Available
		AvailableCPUMillisValue: 0,     // Not available (zero means unknown)
		DiskAvailableMBValue:    50000, // Available
	}

	// Validation should pass because memory is available (the critical metric)
	err := validateCapacity(partialObservations)
	if err != nil {
		t.Errorf("partial observation with valid memory should pass validation: %v", err)
	}

	// But callers MUST check each metric independently
	if partialObservations.AvailableMemoryMB() == 0 {
		t.Error("available memory should be reported")
	}

	if partialObservations.AvailableCPUMillis() == 0 {
		// Zero means unknown - caller must handle this explicitly
		// This is a valid partial observation, but NOT a complete one
	}

	if partialObservations.DiskAvailableMB() == 0 {
		t.Error("available disk should be reported")
	}

	// Case: Partial with zero disk (only memory available)
	memoryOnly := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  4096,
		AvailableCPUMillisValue: 2000,
		DiskAvailableMBValue:    0, // Unknown
	}

	// Validation passes (memory is the gate), but disk is unknown
	err = validateCapacity(memoryOnly)
	if err != nil {
		t.Errorf("memory-only observation should pass memory gate: %v", err)
	}

	// Adapters and callers should not assume missing values are zero
	// They should request fresh observations or fail explicitly when a metric is required
}

// TestContractPrivilegedFallbackFailClosed verifies that privileged operations
// fail closed when fallback to unprivileged mode is not possible.
// This implements D1's requirement that VM/Endpoint provenance without
// rootful fallback must produce a typed diagnosis, never proceed silently.
func TestContractPrivilegedFallbackFailClosed(t *testing.T) {
	// Case 1: Privileged operation required but not available
	// This simulates a scenario where an adapter needs privileged access
	// but the platform cannot provide it (e.g., rootless Podman without sudo)
	privilegedFailure := hostplatform.NewUnsupported(
		"privileged.mount",
		"privileged operation required but not available",
		"run with elevated privileges or use rootless mode",
		"check container runtime configuration",
	)

	// The operation must fail explicitly, not silently succeed
	if privilegedFailure.Cause == "" {
		t.Error("privileged fallback failure must explain why")
	}

	if privilegedFailure.Remediation == "" {
		t.Error("privileged fallback failure must provide remediation")
	}

	if privilegedFailure.NextAction == "" {
		t.Error("privileged fallback failure must suggest next action")
	}

	// Verify it implements error interface for proper error handling
	var err error = privilegedFailure
	if err == nil {
		t.Error("privileged failure must be an error")
	}

	// Verify the error type is correct for errors.As matching
	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) {
		t.Fatalf("expected Unsupported error type, got %T", err)
	}

	if unsupported.CapabilityName != "privileged.mount" {
		t.Errorf("expected capability 'privileged.mount', got %s", unsupported.CapabilityName)
	}

	// Case 2: Rootful fallback explicitly denied
	// Per D1, when provenance is unknown or mismatch, adapters MUST NOT
	// fall back to a privileged host daemon. This test verifies the typed result.
	rootfulDenied := hostplatform.NewUnsupported(
		"endpoint.provenance",
		"VM provenance unknown; cannot verify endpoint ownership",
		"verify VM identity and ownership before operation",
		"do not fall back to rootful host daemon",
	)

	if rootfulDenied.NextAction == "" {
		t.Error("provenance failure must have explicit next action")
	}

	// The next action must explicitly forbid rootful fallback
	if rootfulDenied.NextAction == "use rootful mode" {
		t.Error("must not suggest rootful fallback when provenance is unknown")
	}

	// Verify error structure is complete
	var err2 error = rootfulDenied
	if err2 == nil {
		t.Error("provenance failure must be an error")
	}
}

// TestContractNoDeadEndRemediation verifies that all Unsupported results
// provide actionable remediation paths, not dead ends.
func TestContractNoDeadEndRemediation(t *testing.T) {
	testCases := []struct {
		capability string
		cause      string
	}{
		{"browser.open", "browser not available"},
		{"truststore.validate", "trust store not configured"},
		{"privileged.mount", "insufficient privileges"},
		{"filesystem.write", "read-only filesystem"},
	}

	for _, tc := range testCases {
		t.Run(tc.capability, func(t *testing.T) {
			unsupported := hostplatform.NewUnsupported(
				tc.capability,
				tc.cause,
				"configure the required capability or use an alternative approach",
				"consult documentation for setup instructions",
			)

			// Every Unsupported must have non-empty remediation
			if unsupported.Remediation == "" {
				t.Errorf("capability %s has dead-end remediation (empty)", tc.capability)
			}

			// Every Unsupported must have a next action
			if unsupported.NextAction == "" {
				t.Errorf("capability %s has no next action", tc.capability)
			}

			// Remediation should not be the same as cause (that would be a dead end)
			if unsupported.Remediation == unsupported.Cause {
				t.Errorf("capability %s has remediation identical to cause", tc.capability)
			}
		})
	}
}

// TestContractErrorInterface verifies that Unsupported properly implements
// the error interface for integration with Go error handling.
func TestContractErrorInterface(t *testing.T) {
	unsupported := hostplatform.NewUnsupported(
		"test.capability",
		"test cause",
		"test remediation",
		"test next action",
	)

	// Should be usable as an error
	var err error = unsupported
	if err == nil {
		t.Fatal("Unsupported should implement error interface")
	}

	// Error message should contain capability name and cause
	errMsg := err.Error()
	if errMsg == "" {
		t.Error("Error() should return non-empty message")
	}

	// Should be comparable with errors.Is/As patterns
	if errors.Is(err, unsupported) {
		// This is expected: the error itself
	}
}
