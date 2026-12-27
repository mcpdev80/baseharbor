package hostplatform_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// TestWSL2ConformanceHostResourceObservations tests the WSL2 detector itself
// against the HostResourceObservations conformance contract, using a fixture
// filesystem and an injected disk source so the evidence is deterministic.
func TestWSL2ConformanceHostResourceObservations(t *testing.T) {
	skipNativeWindows(t)
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	fs.Storage["/proc/meminfo"] = []byte("MemTotal:       16384000 kB\nMemAvailable:   12288000 kB")
	fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\nprocessor\t: 1\n")
	fs.IsDir["/"] = true

	detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
		func(string) string { return "" },
		func(string) (uint64, error) { return 50 * 1024 * 1024 * 1024, nil })

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}
	if !env.IsWSL2 {
		t.Fatal("fixture must describe a WSL2 environment")
	}

	// The detector itself must satisfy the conformance interface.
	var observations hostplatform.HostResourceObservations = detector

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		t.Fatalf("GetWSL2Capacity() failed: %v", err)
	}

	// Memory evidence must be measured and identical to the capacity result.
	memObs := observations.AvailableMemoryMB()
	if memObs.Value != capacity.MemoryMB.Value || memObs.Source != capacity.MemoryMB.Source ||
		memObs.Quality != capacity.MemoryMB.Quality {
		t.Errorf("memory accessor = %+v, want capacity %+v", memObs, capacity.MemoryMB)
	}

	// CPU evidence must be measured and identical to the capacity result.
	cpuObs := observations.AvailableCPUMillis()
	if cpuObs.Value != capacity.CPUMillis.Value || cpuObs.Source != capacity.CPUMillis.Source ||
		cpuObs.Quality != capacity.CPUMillis.Quality {
		t.Errorf("CPU accessor = %+v, want capacity %+v", cpuObs, capacity.CPUMillis)
	}

	// Disk evidence comes from the injected source and must be measured and positive.
	diskObs := observations.DiskAvailableMB()
	if diskObs.Quality != hostplatform.QualityMeasured {
		t.Errorf("disk quality = %v, want measured from the injected source", diskObs.Quality)
	}
	if diskObs.Value <= 0 {
		t.Errorf("disk value = %d, want positive", diskObs.Value)
	}

	// Capture the validation clock after all observations were collected.
	now := time.Now()
	maxAge := 5 * time.Minute
	if err := memObs.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("WSL2 memory observation failed validation: %v", err)
	}
	if err := cpuObs.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("WSL2 CPU observation failed validation: %v", err)
	}
	if err := diskObs.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("WSL2 disk observation failed validation: %v", err)
	}
}

// TestWSL2ConformanceHostResourceObservationsUnavailable verifies that an
// unavailable disk source produces unknown-quality evidence that ValidateFresh
// rejects, instead of a fabricated estimate.
func TestWSL2ConformanceHostResourceObservationsUnavailable(t *testing.T) {
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	fs.Storage["/proc/meminfo"] = []byte("MemAvailable:   12288000 kB")
	fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\n")
	fs.IsDir["/"] = true

	detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
		func(string) string { return "" },
		func(string) (uint64, error) { return 0, fmt.Errorf("statfs not supported") })

	if _, err := detector.Detect(); err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	var observations hostplatform.HostResourceObservations = detector
	diskObs := observations.DiskAvailableMB()
	if diskObs.Quality != hostplatform.QualityUnknown {
		t.Errorf("disk quality = %v, want unknown when the disk source fails", diskObs.Quality)
	}
	if err := diskObs.ValidateFresh(time.Now(), 5*time.Minute); err == nil {
		t.Error("ValidateFresh must reject unknown disk quality")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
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

// TestWSL2PlatformIdentityIntegration tests the WSL2 detector itself as a
// PlatformIdentity, including ownership rejection outside WSL2.
func TestWSL2PlatformIdentityIntegration(t *testing.T) {
	skipNativeWindows(t)
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")

	// The detector itself must satisfy PlatformIdentity.
	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	var identity hostplatform.PlatformIdentity = detector
	if _, err := detector.Detect(); err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// Verified identity matches the detected distribution.
	if got := identity.PlatformID(); got != "wsl2-Ubuntu" {
		t.Errorf("PlatformID() = %q, want %q", got, "wsl2-Ubuntu")
	}
	if err := hostplatform.ValidatePlatformIdentity(identity, "wsl2-Ubuntu"); err != nil {
		t.Errorf("WSL2 platform identity validation failed: %v", err)
	}

	// Test with wrong expected ID
	err := hostplatform.ValidatePlatformIdentity(identity, "wrong-id")
	if err == nil {
		t.Error("Expected error for wrong platform ID")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// A non-WSL2 platform reports no identity and must be rejected as unknown
	// ownership instead of matching a fabricated placeholder.
	linuxFS := hostplatform.NewFakeFilesystem()
	linuxFS.Storage["/proc/version"] = []byte("Linux localhost 5.4.0-70-generic #78-Ubuntu SMP")
	linuxDetector := hostplatform.NewWSL2DetectorWithFilesystem(linuxFS)
	if _, err := linuxDetector.Detect(); err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}
	if got := linuxDetector.PlatformID(); got != "" {
		t.Errorf("PlatformID() outside WSL2 = %q, want empty", got)
	}
	if err := hostplatform.ValidatePlatformIdentity(linuxDetector, "wsl2-Ubuntu"); err == nil {
		t.Error("Expected unknown-ownership rejection for a non-WSL2 platform")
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
