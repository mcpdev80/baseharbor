package hostplatform_test

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// TestWSL2DetectionWithFixtures tests WSL2 detection using fixture filesystem.
func TestWSL2DetectionWithFixtures(t *testing.T) {
	tests := []struct {
		name           string
		procVersion    string
		osRelease      string
		expectedWSL2   bool
		expectedDistro string
	}{
		{
			name:           "WSL2 Ubuntu kernel",
			procVersion:    "Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP Fri Mar 20 20:16:26 UTC 2021",
			osRelease:      "NAME=\"Ubuntu\"\nVERSION=\"20.04.2 LTS\"\nID=ubuntu",
			expectedWSL2:   true,
			expectedDistro: "Ubuntu",
		},
		{
			name:           "WSL2 Debian kernel",
			procVersion:    "Linux localhost 4.19.128-microsoft-standard #1 SMP Wed Jun 16 00:58:37 UTC 2021",
			osRelease:      "NAME=\"Debian GNU/Linux\"\nVERSION=\"10 (buster)\"\nID=debian",
			expectedWSL2:   true,
			expectedDistro: "Debian GNU/Linux",
		},
		{
			name:           "Native Linux kernel",
			procVersion:    "Linux localhost 5.4.0-70-generic #78-Ubuntu SMP Fri Apr 23 00:34:59 UTC 2021",
			osRelease:      "NAME=\"Ubuntu\"\nVERSION=\"20.04.2 LTS\"\nID=ubuntu",
			expectedWSL2:   false,
			expectedDistro: "",
		},
		{
			name:           "WSL1 kernel (not WSL2)",
			procVersion:    "Linux localhost 4.4.0-19041-Microsoft #1-Microsoft Wed Dec 31 14:42:53 PST 1969",
			osRelease:      "NAME=\"Ubuntu\"\nVERSION=\"20.04.2 LTS\"\nID=ubuntu",
			expectedWSL2:   false,
			expectedDistro: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := hostplatform.NewFakeFilesystem()
			fs.Storage["/proc/version"] = []byte(tt.procVersion)
			if tt.osRelease != "" {
				fs.Storage["/etc/os-release"] = []byte(tt.osRelease)
			}

			detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
			env, err := detector.Detect()
			if err != nil {
				t.Fatalf("Detect() failed: %v", err)
			}

			if env.IsWSL2 != tt.expectedWSL2 {
				t.Errorf("IsWSL2 = %v, want %v", env.IsWSL2, tt.expectedWSL2)
			}

			if tt.expectedDistro != "" && env.DistroName != tt.expectedDistro {
				t.Errorf("DistroName = %q, want %q", env.DistroName, tt.expectedDistro)
			}
		})
	}
}

// TestWSL2MemoryCapacityWithFixtures tests memory capacity extraction from fixtures.
func TestWSL2MemoryCapacityWithFixtures(t *testing.T) {
	tests := []struct {
		name            string
		meminfo         string
		expectedValue   int64
		expectedSource  string
		expectedQuality hostplatform.ObservationQuality
	}{
		{
			name: "MemAvailable present",
			meminfo: `MemTotal:       16384000 kB
MemFree:         8192000 kB
MemAvailable:   12288000 kB
Buffers:          512000 kB
Cached:          4096000 kB`,
			expectedValue:   12000, // 12288000 KB / 1024 = 12000 MB
			expectedSource:  "wsl2-proc-meminfo-available",
			expectedQuality: hostplatform.QualityMeasured,
		},
		{
			name: "MemAvailable missing, fallback to MemTotal",
			meminfo: `MemTotal:       8192000 kB
MemFree:         4096000 kB
Buffers:          256000 kB
Cached:          2048000 kB`,
			expectedValue:   8000, // 8192000 KB / 1024 = 8000 MB
			expectedSource:  "wsl2-proc-meminfo-total",
			expectedQuality: hostplatform.QualityEstimated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := hostplatform.NewFakeFilesystem()
			fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
			fs.Storage["/proc/meminfo"] = []byte(tt.meminfo)
			fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\nprocessor\t: 1\n")
			fs.IsDir["/"] = true

			detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
			_, err := detector.Detect()
			if err != nil {
				t.Fatalf("Detect() failed: %v", err)
			}

			capacity, err := detector.GetWSL2Capacity()
			if err != nil {
				t.Fatalf("GetWSL2Capacity() failed: %v", err)
			}

			if capacity.MemoryMB.Value != tt.expectedValue {
				t.Errorf("MemoryMB.Value = %d, want %d", capacity.MemoryMB.Value, tt.expectedValue)
			}

			if capacity.MemoryMB.Source != tt.expectedSource {
				t.Errorf("MemoryMB.Source = %q, want %q", capacity.MemoryMB.Source, tt.expectedSource)
			}

			if capacity.MemoryMB.Quality != tt.expectedQuality {
				t.Errorf("MemoryMB.Quality = %v, want %v", capacity.MemoryMB.Quality, tt.expectedQuality)
			}
		})
	}
}

// TestWSL2WindowsMountDetection tests Windows mount point detection in WSL2.
func TestWSL2WindowsMountDetection(t *testing.T) {
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"\nVERSION=\"20.04.2 LTS\"")
	fs.IsDir["/mnt/c"] = true
	fs.IsDir["/mnt/d"] = true
	// /mnt/e does not exist
	fs.IsDir["/"] = true

	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWSL2 {
		t.Fatal("Expected WSL2 environment")
	}

	if len(env.WindowsMounts) != 2 {
		t.Errorf("WindowsMounts count = %d, want 2", len(env.WindowsMounts))
	}

	// Verify mounts are sorted and correct
	expectedMounts := []string{"/mnt/c", "/mnt/d"}
	for i, expected := range expectedMounts {
		if i >= len(env.WindowsMounts) {
			t.Errorf("Missing expected mount: %s", expected)
			continue
		}
		if env.WindowsMounts[i] != expected {
			t.Errorf("WindowsMounts[%d] = %q, want %q", i, env.WindowsMounts[i], expected)
		}
	}
}

// TestWSL2RuntimeTypeDetection tests container runtime detection.
func TestWSL2RuntimeTypeDetection(t *testing.T) {
	tests := []struct {
		name              string
		dockerDesktopSock bool
		dockerSock        bool
		podmanSock        bool
		expectedRuntime   string
	}{
		{
			name:              "Docker Desktop",
			dockerDesktopSock: true,
			dockerSock:        false,
			podmanSock:        false,
			expectedRuntime:   "docker-desktop",
		},
		{
			name:              "Docker Engine",
			dockerDesktopSock: false,
			dockerSock:        true,
			podmanSock:        false,
			expectedRuntime:   "docker-engine",
		},
		{
			name:              "Podman",
			dockerDesktopSock: false,
			dockerSock:        false,
			podmanSock:        true,
			expectedRuntime:   "podman",
		},
		{
			name:              "No runtime",
			dockerDesktopSock: false,
			dockerSock:        false,
			podmanSock:        false,
			expectedRuntime:   "none",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := hostplatform.NewFakeFilesystem()
			fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
			fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")

			if tt.dockerDesktopSock {
				fs.IsDir["/var/run/docker"] = true
				fs.Storage["/var/run/docker/desktop.sock"] = []byte{}
			}
			if tt.dockerSock {
				fs.IsDir["/var/run"] = true
				fs.Storage["/var/run/docker.sock"] = []byte{}
			}
			if tt.podmanSock {
				fs.IsDir["/run/podman"] = true
				fs.Storage["/run/podman/podman.sock"] = []byte{}
			}
			fs.IsDir["/"] = true

			detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
			env, err := detector.Detect()
			if err != nil {
				t.Fatalf("Detect() failed: %v", err)
			}

			if env.RuntimeType != tt.expectedRuntime {
				t.Errorf("RuntimeType = %q, want %q", env.RuntimeType, tt.expectedRuntime)
			}
		})
	}
}

// TestWSL2PlatformIdentityWithFixtures tests PlatformIdentity interface implementation.
func TestWSL2PlatformIdentityWithFixtures(t *testing.T) {
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"\nVERSION=\"20.04.2 LTS\"")
	fs.IsDir["/"] = true

	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	_, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// Test PlatformID
	expectedID := "wsl2-Ubuntu"
	if detector.PlatformID() != expectedID {
		t.Errorf("PlatformID() = %q, want %q", detector.PlatformID(), expectedID)
	}

	// Test PlatformType
	expectedType := "wsl2"
	if detector.PlatformType() != expectedType {
		t.Errorf("PlatformType() = %q, want %q", detector.PlatformType(), expectedType)
	}
}

// TestWSL2HostResourceObservations tests HostResourceObservations interface.
func TestWSL2HostResourceObservations(t *testing.T) {
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	fs.Storage["/proc/meminfo"] = []byte("MemTotal:       16384000 kB\nMemAvailable:   12288000 kB")
	fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\nprocessor\t: 1\nprocessor\t: 2\n")
	fs.IsDir["/"] = true

	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	_, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// Test AvailableMemoryMB
	memObs := detector.AvailableMemoryMB()
	if memObs.Value != 12000 {
		t.Errorf("AvailableMemoryMB().Value = %d, want 12000", memObs.Value)
	}
	if memObs.Source != "wsl2-proc-meminfo-available" {
		t.Errorf("AvailableMemoryMB().Source = %q, want wsl2-proc-meminfo-available", memObs.Source)
	}

	// Test AvailableCPUMillis
	cpuObs := detector.AvailableCPUMillis()
	if cpuObs.Value != 3000 {
		t.Errorf("AvailableCPUMillis().Value = %d, want 3000", cpuObs.Value)
	}
	if cpuObs.Source != "wsl2-proc-cpuinfo" {
		t.Errorf("AvailableCPUMillis().Source = %q, want wsl2-proc-cpuinfo", cpuObs.Source)
	}

	// Test DiskAvailableMB (now uses real filesystem, so quality is measured)
	diskObs := detector.DiskAvailableMB()
	if diskObs.Quality != hostplatform.QualityMeasured && diskObs.Quality != hostplatform.QualityEstimated {
		t.Errorf("DiskAvailableMB().Quality = %v, want measured or estimated", diskObs.Quality)
	}
	// With real filesystem, we should get measured quality and positive value
	if diskObs.Quality == hostplatform.QualityMeasured && diskObs.Value <= 0 {
		t.Errorf("DiskAvailableMB().Value = %d, want positive value for measured quality", diskObs.Value)
	}
}

// TestWSL2NativeWindowsDetection tests native Windows detection.
func TestWSL2NativeWindowsDetection(t *testing.T) {
	// On Linux, we should not detect native Windows
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.4.0-70-generic #78-Ubuntu SMP")
	fs.IsDir["/"] = true

	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// On Linux, IsWindows should be false
	if env.IsWindows {
		t.Error("IsWindows should be false on Linux")
	}

	if env.IsWSL2 {
		t.Error("IsWSL2 should be false for non-WSL2 kernel")
	}
}

// TestWSL2CapacityFreshness verifies observation timestamps.
func TestWSL2CapacityFreshness(t *testing.T) {
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	fs.Storage["/proc/meminfo"] = []byte("MemTotal:       16384000 kB\nMemAvailable:   12288000 kB")
	fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\n")
	fs.IsDir["/"] = true

	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	_, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		t.Fatalf("GetWSL2Capacity() failed: %v", err)
	}

	now := time.Now()
	maxAge := 5 * time.Minute

	// All observations should be fresh
	if err := capacity.MemoryMB.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("MemoryMB not fresh: %v", err)
	}

	if err := capacity.CPUMillis.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("CPUMillis not fresh: %v", err)
	}

	if err := capacity.DiskMB.ValidateFresh(now, maxAge); err != nil {
		t.Errorf("DiskMB not fresh: %v", err)
	}
}
