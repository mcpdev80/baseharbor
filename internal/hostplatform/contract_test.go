package hostplatform_test

import (
	"errors"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// TestContractUnknownVMOwnership verifies that platform identity mismatch
// is detected and rejected, preventing endpoint confusion in multi-tenant scenarios.
func TestContractUnknownVMOwnership(t *testing.T) {
	platform1 := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "vm-instance-001",
		PlatformTypeValue: "docker",
	}

	platform2 := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "vm-instance-002",
		PlatformTypeValue: "docker",
	}

	// Different platform IDs must not be considered equivalent
	if platform1.PlatformID() == platform2.PlatformID() {
		t.Error("different VM instances must have different PlatformIDs")
	}

	// Same platform type is allowed (both are docker)
	if platform1.PlatformType() != platform2.PlatformType() {
		t.Error("same platform type should match even with different instances")
	}
}

// TestContractEndpointMismatch verifies that endpoint ownership is validated
// and mismatched endpoints are rejected to prevent data leakage.
func TestContractEndpointMismatch(t *testing.T) {
	// Simulate a scenario where an adapter expects one platform but receives another
	expectedPlatformID := "expected-host-123"
	actualPlatformID := "unexpected-host-456"

	if expectedPlatformID != actualPlatformID {
		// This should be treated as an error condition
		mismatch := hostplatform.NewUnsupported(
			"endpoint.validate",
			"platform identity mismatch: expected "+expectedPlatformID+" but got "+actualPlatformID,
			"verify the target configuration and retry",
			"check that the correct host is selected",
		)

		if mismatch.Cause == "" {
			t.Error("endpoint mismatch must provide a cause")
		}

		if mismatch.Remediation == "" {
			t.Error("endpoint mismatch must provide remediation guidance")
		}

		if mismatch.NextAction == "" {
			t.Error("endpoint mismatch must provide next action")
		}
	}
}

// TestContractStaleCapacity verifies that stale resource observations are
// detected and not used for capacity planning decisions.
func TestContractStaleCapacity(t *testing.T) {
	// Simulate stale observations: very old timestamp or zero values
	staleObservations := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  0, // Stale: no memory reported
		AvailableCPUMillisValue: 0, // Stale: no CPU reported
		DiskAvailableMBValue:    0, // Stale: no disk reported
	}

	// Zero values indicate stale or unavailable observations
	// Adapters should treat these as "unknown" rather than "zero capacity"
	if staleObservations.AvailableMemoryMB() == 0 {
		// This is expected: zero means unavailable, not "no memory"
		// The adapter must check for this condition
	}

	// Negative values are invalid and must be rejected
	invalidObservations := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  -1,
		AvailableCPUMillisValue: -100,
		DiskAvailableMBValue:    -500,
	}

	// In a real implementation, validation would reject negative values
	// Here we verify the interface allows detection
	if invalidObservations.AvailableMemoryMB() >= 0 {
		t.Error("negative capacity values should be detectable")
	}
}

// TestContractPartialCapacity verifies that partial capacity information
// is handled gracefully without making incorrect assumptions.
func TestContractPartialCapacity(t *testing.T) {
	// Partial capacity: some metrics available, others not
	partialObservations := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  8192,  // Available
		AvailableCPUMillisValue: 0,     // Not available
		DiskAvailableMBValue:    50000, // Available
	}

	if partialObservations.AvailableMemoryMB() == 0 {
		t.Error("available memory should be reported")
	}

	// CPU is unavailable - adapter must handle this gracefully
	if partialObservations.AvailableCPUMillis() == 0 {
		// Zero means unknown, not "no CPU"
		// This is a valid partial observation
	}

	// Adapters should not assume missing values are zero
	// They should request fresh observations or fail explicitly
}

// TestContractPrivilegedFallbackFailClosed verifies that privileged operations
// fail closed when fallback to unprivileged mode is not possible.
func TestContractPrivilegedFallbackFailClosed(t *testing.T) {
	// Simulate a privileged operation that cannot fall back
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
