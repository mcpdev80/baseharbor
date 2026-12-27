package hostplatform_test

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// genuineWSL2Host reports whether this process genuinely runs inside WSL2: a
// Linux kernel whose real /proc/version carries a WSL2 marker ("wsl2" or
// "microsoft-standard"). Native Windows and ordinary Linux hosts (including
// ubuntu-latest CI runners) return false, so assertions bound to genuine WSL2
// can never be simulated or passed as WSL2 evidence elsewhere.
func genuineWSL2Host(t *testing.T) bool {
	t.Helper()
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return false
	}
	version := strings.ToLower(string(data))
	return strings.Contains(version, "wsl2") || strings.Contains(version, "microsoft-standard")
}

// TestWSL2DevLocalCheckRealHostBinding binds the WSL2 Dev-Local environment
// check (card 0429-004) to the actual host instead of fixtures. Off genuine
// WSL2 the check must never pass as WSL2: detection stays false, no platform
// identity exists, and both the environment check and capacity admission
// return typed Unsupported diagnoses. On genuine WSL2 the check remains
// fail-closed against the real observed engine: without a detected runtime it
// must diagnose, and a nil result is only honest when the distribution,
// systemd and engine evidence behind it were actually observed. The genuine
// WSL2 branch executes only under GOOS=linux with a real WSL2 kernel and a
// real engine; it is never emulated on ubuntu-latest or native Windows.
func TestWSL2DevLocalCheckRealHostBinding(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()
	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	genuine := genuineWSL2Host(t)
	if env.IsWSL2 != genuine {
		t.Fatalf("IsWSL2 = %v, but the real /proc/version evidence says genuine WSL2 = %v", env.IsWSL2, genuine)
	}

	if !genuine {
		// Off genuine WSL2 (native Linux CI, native Windows) the detector
		// must never claim a WSL2 platform or admit WSL2 capacity.
		if got := detector.PlatformID(); got != "" {
			t.Errorf("PlatformID() = %q off WSL2, want empty (no fabricated identity)", got)
		}
		err = detector.ValidateEnvironment()
		if err == nil {
			t.Fatal("ValidateEnvironment() = nil off WSL2; the Dev-Local check must never pass outside genuine WSL2")
		}
		hostplatformtest.CheckUnsupported(t, err)
		if got := unsupportedCapability(t, err); got != "wsl2.environment" {
			t.Errorf("capability = %q, want wsl2.environment", got)
		}
		_, err = detector.GetWSL2Capacity()
		if err == nil {
			t.Fatal("GetWSL2Capacity() = nil off WSL2; capacity must never be admitted outside genuine WSL2")
		}
		hostplatformtest.CheckUnsupported(t, err)
		if got := unsupportedCapability(t, err); got != "wsl2.capacity" {
			t.Errorf("capacity capability = %q, want wsl2.capacity", got)
		}
		return
	}

	// Genuine WSL2 branch. Every assertion is derived from the real observed
	// environment; nothing is faked from fixtures.
	if strings.TrimSpace(env.KernelVersion) == "" {
		t.Error("genuine WSL2 must report the kernel version from the real /proc/version")
	}

	err = detector.ValidateEnvironment()
	if env.RuntimeType == "" || env.RuntimeType == "none" {
		// No real engine observed: the Dev-Local check must fail closed with
		// a typed diagnosis instead of passing.
		if err == nil {
			t.Fatal("ValidateEnvironment() = nil without a detected runtime; the Dev-Local check must fail closed")
		}
		hostplatformtest.CheckUnsupported(t, err)
		return
	}

	// A real engine was observed, so the runtime gap must not be diagnosed.
	if err != nil {
		hostplatformtest.CheckUnsupported(t, err)
		if got := unsupportedCapability(t, err); got == "wsl2.runtime" {
			t.Errorf("ValidateEnvironment() diagnosed wsl2.runtime although runtime type %q was observed", env.RuntimeType)
		}
		return
	}

	// A nil result is only honest when the evidence behind it was observed.
	if strings.TrimSpace(env.DistroName) == "" {
		t.Error("ValidateEnvironment() passed without an observed WSL2 distribution")
	}
	if !env.HasSystemd {
		t.Error("ValidateEnvironment() passed without observed systemd")
	}
}

// TestWSL2DevLocalOwnershipNegativesWithFixtures proves the platform-ownership
// negatives of the Dev-Local boundary with fixtures: a verified WSL2 identity
// cannot validate a foreign or empty expected identity, and capacity evidence
// is never substituted for a missing WSL2 identity. Cleanup of exclusive
// Dev-Local resources preserves foreign resources in the dedicated
// cmd/baha ownership tests.
func TestWSL2DevLocalOwnershipNegativesWithFixtures(t *testing.T) {
	skipNativeWindows(t)

	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	fs.Storage["/etc/os-release"] = []byte("NAME=\"Ubuntu\"")
	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	if _, err := detector.Detect(); err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	// A foreign platform identity must be rejected, never silently accepted.
	if err := hostplatform.ValidatePlatformIdentity(detector, "windows-native"); err == nil {
		t.Error("ValidatePlatformIdentity accepted a foreign expected identity for a WSL2 platform")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// An empty expected identity is unknown ownership and must be rejected.
	if err := hostplatform.ValidatePlatformIdentity(detector, "  "); err == nil {
		t.Error("ValidatePlatformIdentity accepted an empty expected identity")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// Without a registered distribution there is no identity; capacity
	// observations must not fabricate one.
	noDistroFS := hostplatform.NewFakeFilesystem()
	noDistroFS.Storage["/proc/version"] = []byte("Linux localhost 5.10.16.3-microsoft-standard-WSL2 #1 SMP")
	noDistroDetector := hostplatform.NewWSL2DetectorWithFilesystem(noDistroFS)
	if _, err := noDistroDetector.Detect(); err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}
	if got := noDistroDetector.PlatformID(); got != "" {
		t.Errorf("PlatformID() = %q without a distribution, want empty", got)
	}
	if err := hostplatform.ValidatePlatformIdentity(noDistroDetector, "wsl2-Ubuntu"); err == nil {
		t.Error("ValidatePlatformIdentity accepted a distribution-less WSL2 identity")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}
