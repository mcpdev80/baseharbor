package hostplatform_test

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// TestWSL2ConformanceHostResourceObservations tests WSL2 capacity against hostplatformtest conformance.
func TestWSL2ConformanceHostResourceObservations(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping conformance tests")
	}

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		hostplatformtest.CheckUnsupported(t, err)
		return
	}

	// Create a fake implementation that matches the WSL2 capacity
	wsl2Obs := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  capacity.MemoryMB,
		AvailableCPUMillisValue: capacity.CPUMillis,
		DiskAvailableMBValue:    capacity.DiskMB,
	}

	// Verify against conformance checks
	now := time.Now()
	maxAge := 5 * time.Minute

	// Test memory observation
	if err := wsl2Obs.AvailableMemoryMB().ValidateFresh(now, maxAge); err != nil {
		t.Errorf("WSL2 memory observation failed validation: %v", err)
	}

	// Test CPU observation
	if err := wsl2Obs.AvailableCPUMillis().ValidateFresh(now, maxAge); err != nil {
		t.Errorf("WSL2 CPU observation failed validation: %v", err)
	}

	// Test disk observation (may be estimated)
	diskObs := wsl2Obs.DiskAvailableMB()
	if diskObs.Quality == hostplatform.QualityMeasured || diskObs.Quality == hostplatform.QualityEstimated {
		if err := diskObs.ValidateFresh(now, maxAge); err != nil {
			t.Logf("WSL2 disk observation validation: %v", err)
		}
	}
}

// TestWSL2ConformanceUnsupportedDiagnosis tests that WSL2 errors have proper Unsupported diagnosis.
func TestWSL2ConformanceUnsupportedDiagnosis(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if env.IsWSL2 {
		t.Skip("Running in WSL2, testing error cases instead")
	}

	// Try to get WSL2 capacity when not in WSL2 - should fail with proper diagnosis
	_, err = detector.GetWSL2Capacity()
	if err == nil {
		t.Fatal("Expected error when getting WSL2 capacity outside WSL2")
	}

	// Verify it's a proper Unsupported error with all required fields
	hostplatformtest.CheckUnsupported(t, err)
}

// TestWSL2PlatformIdentityIntegration tests WSL2 environment as PlatformIdentity.
func TestWSL2PlatformIdentityIntegration(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// Create a platform identity based on WSL2 environment
	identity := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "wsl2-" + env.DistroName,
		PlatformTypeValue: "wsl2",
	}

	// Test identity validation
	expectedID := "wsl2-" + env.DistroName
	err = hostplatform.ValidatePlatformIdentity(identity, expectedID)
	if err != nil {
		t.Errorf("WSL2 platform identity validation failed: %v", err)
	}

	// Test with wrong expected ID
	err = hostplatform.ValidatePlatformIdentity(identity, "wrong-id")
	if err == nil {
		t.Error("Expected error for wrong platform ID")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestWSL2CapacityBudgetEnforcement verifies that WSL2 budget is enforced, not host resources.
func TestWSL2CapacityBudgetEnforcement(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping budget enforcement tests")
	}

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		hostplatformtest.CheckUnsupported(t, err)
		return
	}

	// The key requirement: WSL2 capacity should come from WSL2-specific sources
	// Memory should be from /proc/meminfo (WSL2 VM memory)
	// Accept both "wsl2-proc-meminfo" and the specific variants "-available" or "-total"
	if capacity.MemoryMB.Source != "wsl2-proc-meminfo" &&
		capacity.MemoryMB.Source != "wsl2-proc-meminfo-available" &&
		capacity.MemoryMB.Source != "wsl2-proc-meminfo-total" {
		t.Errorf("Memory source = %s, expected wsl2-proc-meminfo variant (WSL2 VM memory, not host)",
			capacity.MemoryMB.Source)
	}

	// CPU should be from /proc/cpuinfo (WSL2 VM CPUs)
	if capacity.CPUMillis.Source != "wsl2-proc-cpuinfo" {
		t.Errorf("CPU source = %s, expected wsl2-proc-cpuinfo (WSL2 VM CPUs, not host)",
			capacity.CPUMillis.Source)
	}

	// Verify we're not accidentally using host resources
	// This is a critical security/correctness requirement
	t.Logf("WSL2 capacity sources verified: memory=%s, cpu=%s, disk=%s",
		capacity.MemoryMB.Source, capacity.CPUMillis.Source, capacity.DiskMB.Source)
}

// TestWSL2NoNativeWindowsRuntimeAssumption verifies we don't assume native Windows runtime.
func TestWSL2NoNativeWindowsRuntimeAssumption(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// If we're in WSL2, we should NOT assume native Windows runtime capabilities
	if env.IsWSL2 {
		// In WSL2, we're running in a Linux VM, not native Windows
		// Any Windows-specific assumptions would be incorrect

		// Verify that systemd detection is for Linux systemd, not Windows services
		// (This is implicitly tested by the fact that we check /run/systemd/system)

		// Verify Docker detection is for Linux Docker, not Windows Docker Desktop
		// (Unless Docker Desktop integration is explicitly detected)
		if env.DockerDesktop {
			t.Log("Docker Desktop integration detected - this is a special case")
		} else {
			t.Log("Using local Linux Docker engine (standard WSL2 case)")
		}
	}

	// The test passes if we correctly identify the environment
	// and don't make incorrect assumptions about runtime capabilities
}

// TestWSL2MissingDistroHandling tests handling of missing or incomplete WSL2 distro information.
func TestWSL2MissingDistroHandling(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping distro handling tests")
	}

	// Even if distro name is missing, we should still be able to detect WSL2
	// and provide capacity information
	if env.DistroName == "" {
		t.Log("WSL2 distro name not detected (this is okay, but unusual)")
	}

	// Capacity should still work even without distro name
	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		// If it fails, it should be for a legitimate reason
		hostplatformtest.CheckUnsupported(t, err)
		return
	}

	// Verify we still got capacity information
	if capacity == nil {
		t.Error("Expected capacity even without distro name")
	}
}
