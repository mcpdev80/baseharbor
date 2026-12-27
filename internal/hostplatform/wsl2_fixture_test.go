package hostplatform_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// newWSL2Fixture builds a deterministic, healthy WSL2 environment fixture:
// WSL2 kernel, Ubuntu distro, systemd running and a Docker engine socket.
func newWSL2Fixture() *hostplatform.FakeFilesystem {
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	fs.Storage["/proc/meminfo"] = []byte("MemTotal:       16384000 kB\nMemAvailable:   12288000 kB")
	fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\nprocessor\t: 1\n")
	fs.IsDir["/"] = true
	fs.IsDir["/run/systemd/system"] = true
	fs.Storage["/var/run/docker.sock"] = []byte{}
	return fs
}

// unsupportedCapability extracts the capability name from a typed
// Unsupported diagnosis.
func unsupportedCapability(t *testing.T, err error) string {
	t.Helper()
	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) || unsupported == nil {
		t.Fatalf("want a typed Unsupported diagnosis, got %v", err)
	}
	return unsupported.CapabilityName
}

// TestWSL2DetectionWithFixtures tests WSL2 detection using fixture filesystem.
func TestWSL2DetectionWithFixtures(t *testing.T) {
	skipNativeWindows(t)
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

			detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
				func(string) string { return "" }, nil)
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
	skipNativeWindows(t)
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

			// Disk evidence is injected so the fixture never observes the real host disk.
			detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
				func(string) string { return "" },
				func(string) (uint64, error) { return 100 * 1024 * 1024 * 1024, nil })
			_, err := detector.Detect()
			if err != nil {
				t.Fatalf("Detect() failed: %v", err)
			}

			capacity, err := detector.GetWSL2Capacity()
			if err != nil {
				t.Fatalf("GetWSL2Capacity() failed: %v", err)
			}

			if capacity.DiskMB.Quality != hostplatform.QualityMeasured || capacity.DiskMB.Value != 102400 {
				t.Errorf("DiskMB = %+v, want measured 102400 from the injected source", capacity.DiskMB)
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
	skipNativeWindows(t)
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
	skipNativeWindows(t)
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
	skipNativeWindows(t)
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
	skipNativeWindows(t)
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	fs.Storage["/proc/meminfo"] = []byte("MemTotal:       16384000 kB\nMemAvailable:   12288000 kB")
	fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\nprocessor\t: 1\nprocessor\t: 2\n")
	fs.IsDir["/"] = true

	// Disk evidence is injected so the fixture never observes the real host disk.
	detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
		func(string) string { return "" },
		func(string) (uint64, error) { return 50 * 1024 * 1024 * 1024, nil })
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

	// Test DiskAvailableMB through the injected disk source.
	diskObs := detector.DiskAvailableMB()
	if diskObs.Quality != hostplatform.QualityMeasured {
		t.Errorf("DiskAvailableMB().Quality = %v, want measured from the injected source", diskObs.Quality)
	}
	if diskObs.Value != 51200 {
		t.Errorf("DiskAvailableMB().Value = %d, want 51200", diskObs.Value)
	}
	if diskObs.Source != "wsl2-disk-available" {
		t.Errorf("DiskAvailableMB().Source = %q, want wsl2-disk-available", diskObs.Source)
	}
}

// TestWSL2NativeWindowsDetection tests native Windows detection.
func TestWSL2NativeWindowsDetection(t *testing.T) {
	skipNativeWindows(t)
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
	skipNativeWindows(t)
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	fs.Storage["/proc/meminfo"] = []byte("MemTotal:       16384000 kB\nMemAvailable:   12288000 kB")
	fs.Storage["/proc/cpuinfo"] = []byte("processor\t: 0\n")
	fs.IsDir["/"] = true

	// Disk evidence is injected so the freshness check is deterministic.
	detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
		func(string) string { return "" },
		func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })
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

// TestWSL2DiskCapacityFailureWithFixtures verifies that a failing disk source
// produces unknown-quality disk evidence instead of a fabricated zero estimate,
// while memory and CPU evidence remain usable.
func TestWSL2DiskCapacityFailureWithFixtures(t *testing.T) {
	skipNativeWindows(t)
	fs := newWSL2Fixture()

	detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
		func(string) string { return "" },
		func(string) (uint64, error) { return 0, fmt.Errorf("statfs not supported") })

	if _, err := detector.Detect(); err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		t.Fatalf("GetWSL2Capacity() failed: %v", err)
	}

	if capacity.DiskMB.Quality != hostplatform.QualityUnknown {
		t.Errorf("DiskMB.Quality = %v, want unknown when the disk source fails", capacity.DiskMB.Quality)
	}
	if capacity.DiskMB.Source != "wsl2-disk-unsupported" {
		t.Errorf("DiskMB.Source = %q, want wsl2-disk-unsupported", capacity.DiskMB.Source)
	}
	if capacity.MemoryMB.Quality != hostplatform.QualityMeasured {
		t.Errorf("MemoryMB.Quality = %v, want measured; memory evidence must survive disk failures", capacity.MemoryMB.Quality)
	}
	if capacity.CPUMillis.Quality != hostplatform.QualityMeasured {
		t.Errorf("CPUMillis.Quality = %v, want measured; CPU evidence must survive disk failures", capacity.CPUMillis.Quality)
	}

	// The unknown disk observation must be rejected by ValidateFresh with a
	// typed diagnosis instead of passing as a valid estimate.
	if err := capacity.DiskMB.ValidateFresh(time.Now(), 5*time.Minute); err == nil {
		t.Error("ValidateFresh must reject unknown disk quality")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// CheckCapacity must surface the unavailable disk evidence as typed error.
	err = detector.CheckCapacity(hostplatform.WSL2CapacityRequirement{MemoryMB: 1024})
	if err == nil {
		t.Fatal("CheckCapacity must fail when disk evidence is unavailable")
	}
	hostplatformtest.CheckUnsupported(t, err)
	if got := unsupportedCapability(t, err); got != "wsl2.capacity.disk" {
		t.Errorf("capability = %q, want wsl2.capacity.disk", got)
	}
}

// TestWSL2DiskRootPathFailureWithFixtures verifies that an unusable WSL_ROOT
// path produces a typed Unsupported disk diagnosis.
func TestWSL2DiskRootPathFailureWithFixtures(t *testing.T) {
	skipNativeWindows(t)
	fs := newWSL2Fixture()
	// /data is not registered as a directory in the fixture.

	detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
		func(key string) string {
			if key == "WSL_ROOT" {
				return "/data"
			}
			return ""
		},
		func(string) (uint64, error) { return 1024, nil })

	if _, err := detector.Detect(); err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	capacity, err := detector.GetWSL2Capacity()
	if err != nil {
		t.Fatalf("GetWSL2Capacity() failed: %v", err)
	}
	if capacity.DiskMB.Quality != hostplatform.QualityUnknown {
		t.Errorf("DiskMB.Quality = %v, want unknown for an inaccessible WSL_ROOT", capacity.DiskMB.Quality)
	}

	err = detector.CheckCapacity(hostplatform.WSL2CapacityRequirement{})
	if err == nil {
		t.Fatal("CheckCapacity must fail for an inaccessible WSL_ROOT")
	}
	if got := unsupportedCapability(t, err); got != "wsl2.capacity.disk" {
		t.Errorf("capability = %q, want wsl2.capacity.disk", got)
	}
}

// TestWSL2ValidateEnvironmentWithFixtures verifies typed Unsupported diagnoses
// for missing distro, missing systemd, missing runtime and non-WSL2 hosts.
func TestWSL2ValidateEnvironmentWithFixtures(t *testing.T) {
	skipNativeWindows(t)
	tests := []struct {
		name               string
		prepare            func(fs *hostplatform.FakeFilesystem)
		expectedCapability string
	}{
		{
			name:               "healthy WSL2 environment",
			prepare:            func(fs *hostplatform.FakeFilesystem) {},
			expectedCapability: "",
		},
		{
			name: "missing distro",
			prepare: func(fs *hostplatform.FakeFilesystem) {
				delete(fs.Storage, "/etc/os-release")
			},
			expectedCapability: "wsl2.distro",
		},
		{
			name: "missing systemd",
			prepare: func(fs *hostplatform.FakeFilesystem) {
				delete(fs.IsDir, "/run/systemd/system")
			},
			expectedCapability: "wsl2.systemd",
		},
		{
			name: "missing runtime",
			prepare: func(fs *hostplatform.FakeFilesystem) {
				delete(fs.Storage, "/var/run/docker.sock")
			},
			expectedCapability: "wsl2.runtime",
		},
		{
			name: "non-WSL2 host",
			prepare: func(fs *hostplatform.FakeFilesystem) {
				fs.Storage["/proc/version"] = []byte("Linux localhost 5.4.0-70-generic #78-Ubuntu SMP")
			},
			expectedCapability: "wsl2.environment",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newWSL2Fixture()
			tt.prepare(fs)

			detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
			if _, err := detector.Detect(); err != nil {
				t.Fatalf("Detect() failed: %v", err)
			}

			err := detector.ValidateEnvironment()
			if tt.expectedCapability == "" {
				if err != nil {
					t.Fatalf("ValidateEnvironment() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateEnvironment() = nil, want typed Unsupported %q", tt.expectedCapability)
			}
			hostplatformtest.CheckUnsupported(t, err)
			if got := unsupportedCapability(t, err); got != tt.expectedCapability {
				t.Errorf("capability = %q, want %q", got, tt.expectedCapability)
			}
		})
	}
}

// TestWSL2CheckCapacityWithFixtures verifies insufficient-capacity modeling
// with typed Unsupported diagnoses per metric.
func TestWSL2CheckCapacityWithFixtures(t *testing.T) {
	skipNativeWindows(t)
	newDetector := func(diskBytes uint64, diskErr error) *hostplatform.WSL2Detector {
		fs := newWSL2Fixture()
		return hostplatform.NewWSL2DetectorWithDependencies(fs,
			func(string) string { return "" },
			func(string) (uint64, error) { return diskBytes, diskErr })
	}

	t.Run("sufficient capacity", func(t *testing.T) {
		detector := newDetector(100*1024*1024*1024, nil)
		if _, err := detector.Detect(); err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		// Fixture: 12000 MB memory, 2000 millicores CPU, 102400 MB disk.
		err := detector.CheckCapacity(hostplatform.WSL2CapacityRequirement{
			MemoryMB:  8000,
			CPUMillis: 1500,
			DiskMB:    51200,
		})
		if err != nil {
			t.Fatalf("CheckCapacity() = %v, want nil", err)
		}
	})

	t.Run("insufficient memory", func(t *testing.T) {
		detector := newDetector(100*1024*1024*1024, nil)
		if _, err := detector.Detect(); err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		err := detector.CheckCapacity(hostplatform.WSL2CapacityRequirement{MemoryMB: 999999})
		if err == nil {
			t.Fatal("CheckCapacity() = nil, want insufficient memory diagnosis")
		}
		hostplatformtest.CheckUnsupported(t, err)
		if got := unsupportedCapability(t, err); got != "wsl2.capacity.memory.insufficient" {
			t.Errorf("capability = %q, want wsl2.capacity.memory.insufficient", got)
		}
		if !strings.Contains(err.Error(), "12000") {
			t.Errorf("diagnosis should name the observed value, got %q", err.Error())
		}
	})

	t.Run("insufficient cpu", func(t *testing.T) {
		detector := newDetector(100*1024*1024*1024, nil)
		if _, err := detector.Detect(); err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		err := detector.CheckCapacity(hostplatform.WSL2CapacityRequirement{CPUMillis: 999999})
		if err == nil {
			t.Fatal("CheckCapacity() = nil, want insufficient CPU diagnosis")
		}
		hostplatformtest.CheckUnsupported(t, err)
		if got := unsupportedCapability(t, err); got != "wsl2.capacity.cpu.insufficient" {
			t.Errorf("capability = %q, want wsl2.capacity.cpu.insufficient", got)
		}
	})

	t.Run("insufficient disk", func(t *testing.T) {
		detector := newDetector(1024*1024*1024, nil)
		if _, err := detector.Detect(); err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		err := detector.CheckCapacity(hostplatform.WSL2CapacityRequirement{DiskMB: 51200})
		if err == nil {
			t.Fatal("CheckCapacity() = nil, want insufficient disk diagnosis")
		}
		hostplatformtest.CheckUnsupported(t, err)
		if got := unsupportedCapability(t, err); got != "wsl2.capacity.disk.insufficient" {
			t.Errorf("capability = %q, want wsl2.capacity.disk.insufficient", got)
		}
	})
}

// TestWSL2EnvironmentInjectionWithFixtures verifies that environment lookups
// go through the injected source so tests never depend on the process
// environment.
func TestWSL2EnvironmentInjectionWithFixtures(t *testing.T) {
	skipNativeWindows(t)
	t.Run("DOCKER_HOST desktop detection", func(t *testing.T) {
		fs := newWSL2Fixture()
		delete(fs.Storage, "/var/run/docker.sock")

		detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
			func(key string) string {
				if key == "DOCKER_HOST" {
					return "unix:///var/run/docker/desktop.sock"
				}
				return ""
			}, nil)

		env, err := detector.Detect()
		if err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		if !env.DockerDesktop {
			t.Error("DockerDesktop = false, want true from injected DOCKER_HOST")
		}
		if env.RuntimeType != "docker-desktop" {
			t.Errorf("RuntimeType = %q, want docker-desktop", env.RuntimeType)
		}
	})

	t.Run("user space docker socket via HOME", func(t *testing.T) {
		fs := newWSL2Fixture()
		delete(fs.Storage, "/var/run/docker.sock")
		fs.Storage["/home/tester/.docker/run/docker.sock"] = []byte{}

		detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
			func(key string) string {
				if key == "HOME" {
					return "/home/tester"
				}
				return ""
			}, nil)

		env, err := detector.Detect()
		if err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		if env.RuntimeType != "docker-engine" {
			t.Errorf("RuntimeType = %q, want docker-engine from injected HOME socket", env.RuntimeType)
		}
	})

	t.Run("WSL_ROOT is honored by disk capacity", func(t *testing.T) {
		fs := newWSL2Fixture()
		fs.IsDir["/data"] = true

		var observedPath string
		detector := hostplatform.NewWSL2DetectorWithDependencies(fs,
			func(key string) string {
				if key == "WSL_ROOT" {
					return "/data"
				}
				return ""
			},
			func(path string) (uint64, error) {
				observedPath = path
				return 10 * 1024 * 1024 * 1024, nil
			})

		if _, err := detector.Detect(); err != nil {
			t.Fatalf("Detect() failed: %v", err)
		}
		capacity, err := detector.GetWSL2Capacity()
		if err != nil {
			t.Fatalf("GetWSL2Capacity() failed: %v", err)
		}
		if observedPath != "/data" {
			t.Errorf("disk stat observed path = %q, want /data from injected WSL_ROOT", observedPath)
		}
		if capacity.DiskMB.Quality != hostplatform.QualityMeasured || capacity.DiskMB.Value != 10240 {
			t.Errorf("DiskMB = %+v, want measured 10240 from the injected source", capacity.DiskMB)
		}
	})
}
