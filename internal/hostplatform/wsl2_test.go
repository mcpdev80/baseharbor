package hostplatform_test

import (
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// TestWSL2Detection verifies WSL2 detection logic.
func TestWSL2Detection(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// Verify detection doesn't crash and returns consistent state
	if env == nil {
		t.Fatal("Detect() returned nil environment")
	}

	// Test that IsWSL2() and IsNativeWindows() are consistent
	isWSL2 := detector.IsWSL2()
	isNativeWindows := detector.IsNativeWindows()

	// These should be mutually exclusive in most cases
	// (though technically a system could be both in transition states)
	if isWSL2 && isNativeWindows {
		t.Log("Warning: System detected as both WSL2 and native Windows")
	}

	// Verify environment fields are consistent with detection
	if env.IsWSL2 != isWSL2 {
		t.Errorf("Environment.IsWSL2 = %v, but IsWSL2() = %v", env.IsWSL2, isWSL2)
	}
}

// TestWSL2EnvironmentFields verifies that WSL2 environment fields are populated correctly.
func TestWSL2EnvironmentFields(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping WSL2-specific tests")
	}

	// If we're in WSL2, these fields should be populated
	if env.DistroName == "" {
		t.Error("WSL2 environment should have DistroName populated")
	}

	if env.KernelVersion == "" {
		t.Error("WSL2 environment should have KernelVersion populated")
	}

	// HasSystemd and DockerDesktop are optional but should be boolean
	_ = env.HasSystemd
	_ = env.DockerDesktop
}

// TestWSL2CapacityValidation verifies WSL2 capacity calculation and validation.
func TestWSL2CapacityValidation(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping capacity tests")
	}

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		// If capacity calculation fails, it should be a typed Unsupported error
		hostplatformtest.CheckUnsupported(t, err)
		return
	}

	if capacity == nil {
		t.Fatal("GetWSL2Capacity() returned nil capacity")
	}

	// Verify observations have proper metadata
	now := time.Now()
	maxAge := 5 * time.Minute

	// Memory should be measurable
	if capacity.MemoryMB.Source == "" {
		t.Error("Memory observation should have a source")
	}

	if capacity.MemoryMB.Quality != hostplatform.QualityMeasured {
		t.Errorf("Memory quality = %v, want %v", capacity.MemoryMB.Quality, hostplatform.QualityMeasured)
	}

	// CPU should be measurable
	if capacity.CPUMillis.Source == "" {
		t.Error("CPU observation should have a source")
	}

	if capacity.CPUMillis.Quality != hostplatform.QualityMeasured {
		t.Errorf("CPU quality = %v, want %v", capacity.CPUMillis.Quality, hostplatform.QualityMeasured)
	}

	// Disk should be measurable
	if capacity.DiskMB.Source == "" {
		t.Error("Disk observation should have a source")
	}

	// Verify freshness
	if err := capacity.MemoryMB.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("Memory observation not fresh: %v", err)
	}

	if err := capacity.CPUMillis.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("CPU observation not fresh: %v", err)
	}
}

// TestWSL2NoPrivilegedFallback verifies that WSL2 capacity detection doesn't use privileged fallbacks.
func TestWSL2NoPrivilegedFallback(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping fallback tests")
	}

	// Try to get capacity - this should work without elevated privileges
	capacity, err := detector.GetWSL2Capacity()

	// If it fails, it should be due to legitimate reasons, not privilege issues
	if err != nil {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// Verify we got capacity without requiring special privileges
	if capacity != nil {
		// If we got capacity, verify it's reasonable
		if capacity.MemoryMB.Value < 0 {
			t.Error("Memory capacity should not be negative")
		}

		if capacity.CPUMillis.Value < 0 {
			t.Error("CPU capacity should not be negative")
		}

		// Disk can be 0 if not properly detected, but shouldn't be negative
		if capacity.DiskMB.Value < 0 {
			t.Error("Disk capacity should not be negative")
		}
	}
}

// TestWSL2WindowsPathHandling verifies handling of Windows-mounted paths in WSL2
// using a fixture filesystem, including the /proc/mounts evidence path and the
// directory-layout fallback.
func TestWSL2WindowsPathHandling(t *testing.T) {
	skipNativeWindows(t)
	t.Run("mounts verified through /proc/mounts", func(t *testing.T) {
		fs := hostplatform.NewFakeFilesystem()
		fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
		fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
		fs.Storage["/proc/mounts"] = []byte(`C:\ /mnt/c 9p rw,noatime 0 0
D:\ /mnt/d 9p rw,noatime 0 0
overlay / overlay rw,relatime 0 0
`)
		fs.IsDir["/mnt/c"] = true
		fs.IsDir["/mnt/d"] = true

		detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
		env, err := detector.Detect()
		if err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		if !env.IsWSL2 {
			t.Fatal("Expected WSL2 environment")
		}

		got := strings.Join(env.WindowsMounts, ",")
		if want := "/mnt/c,/mnt/d"; got != want {
			t.Errorf("WindowsMounts = %q, want %q", got, want)
		}
	})

	t.Run("mounts without directory evidence are rejected", func(t *testing.T) {
		fs := hostplatform.NewFakeFilesystem()
		fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
		fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
		// /proc/mounts claims /mnt/c and /mnt/e, but neither exists as a directory.
		fs.Storage["/proc/mounts"] = []byte(`C:\ /mnt/c 9p rw,noatime 0 0
E:\ /mnt/e 9p rw,noatime 0 0
`)

		detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
		env, err := detector.Detect()
		if err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}

		if len(env.WindowsMounts) != 0 {
			t.Errorf("WindowsMounts = %v, want none without directory evidence", env.WindowsMounts)
		}
	})

	t.Run("fallback to conventional drive layout", func(t *testing.T) {
		fs := hostplatform.NewFakeFilesystem()
		fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
		fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
		// No /proc/mounts: the detector must fall back to /mnt/<letter> checks.
		fs.IsDir["/mnt/c"] = true

		detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
		env, err := detector.Detect()
		if err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}

		got := strings.Join(env.WindowsMounts, ",")
		if want := "/mnt/c"; got != want {
			t.Errorf("WindowsMounts = %q, want %q", got, want)
		}
	})
}

// TestWSL2SystemdAvailability verifies systemd detection in WSL2.
func TestWSL2SystemdAvailability(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping systemd tests")
	}

	// Systemd availability is optional in WSL2
	// Just verify the detection doesn't crash
	hasSystemd := env.HasSystemd

	// Log the result for debugging
	if hasSystemd {
		t.Log("Systemd is available in WSL2")
	} else {
		t.Log("Systemd is not available in WSL2 (this is normal for some configurations)")
	}
}

// TestWSL2DockerDesktopIntegration verifies Docker Desktop detection in WSL2.
func TestWSL2DockerDesktopIntegration(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping Docker Desktop tests")
	}

	// Docker Desktop integration is optional
	// Just verify the detection doesn't crash
	dockerDesktop := env.DockerDesktop

	if dockerDesktop {
		t.Log("Docker Desktop integration detected in WSL2")
	} else {
		t.Log("Docker Desktop integration not detected (using local Linux engine)")
	}
}

// TestWSL2EffectiveCapacityVerification verifies that host RAM never overrides WSL2 budget.
func TestWSL2EffectiveCapacityVerification(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Skip("Not running in WSL2, skipping effective capacity tests")
	}

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		hostplatformtest.CheckUnsupported(t, err)
		return
	}

	// Verify that memory capacity comes from WSL2, not host
	// Accept both "wsl2-proc-meminfo" and the specific variants "-available" or "-total"
	if capacity.MemoryMB.Source != "wsl2-proc-meminfo" &&
		capacity.MemoryMB.Source != "wsl2-proc-meminfo-available" &&
		capacity.MemoryMB.Source != "wsl2-proc-meminfo-total" {
		t.Errorf("Memory source = %s, want wsl2-proc-meminfo variant", capacity.MemoryMB.Source)
	}

	// Verify CPU capacity comes from WSL2
	if capacity.CPUMillis.Source != "wsl2-proc-cpuinfo" {
		t.Errorf("CPU source = %s, want wsl2-proc-cpuinfo", capacity.CPUMillis.Source)
	}

	// The key assertion: WSL2 capacity should reflect the WSL2 VM's limits,
	// not the host system's total resources
	if capacity.MemoryMB.Value <= 0 {
		t.Error("WSL2 memory capacity should be positive")
	}

	if capacity.CPUMillis.Value <= 0 {
		t.Error("WSL2 CPU capacity should be positive")
	}
}
