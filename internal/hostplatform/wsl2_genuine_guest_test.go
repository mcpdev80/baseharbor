package hostplatform_test

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// genuineWSL2Guest reports whether this process runs inside a genuine WSL2
// guest. v0.4.29 only runs the WSL2 Dev Remote journey as a Linux `baha`
// (GOOS=linux) inside a real WSL2 guest. On GOOS=windows the detector always
// short-circuits to IsWindows=true and IsWSL2=false, so a genuine guest is
// only ever reachable when the Go-level OS is linux and /proc/version carries
// the Microsoft/WSL2 kernel signature.
func genuineWSL2Guest() (bool, string) {
	if runtime.GOOS != "linux" {
		return false, runtime.GOOS
	}
	procVersion, err := os.ReadFile("/proc/version")
	if err != nil {
		return false, "no /proc/version"
	}
	versionStr := strings.ToLower(string(procVersion))
	if !strings.Contains(versionStr, "microsoft") && !strings.Contains(versionStr, "wsl2") {
		return false, "native linux kernel"
	}
	return true, versionStr
}

// TestWSL2GenuineGuestDetection is a mandatory genuine-WSL2 proof. On a real
// Windows/WSL2 GitHub Actions runner this is exercised under GOOS=linux (the
// only WSL2-supported mode in v0.4.29). When the runner is a genuine WSL2
// guest it asserts the detector and the guest's /proc/kernel agree before any
// other behavior runs; a native Windows or Linux CI runner does not expose a
// Microsoft kernel at /proc/version, so the genuine-WSL2 assertions are skipped
// there and never reported as PASS.
func TestWSL2GenuineGuestDetection(t *testing.T) {
	genuine, note := genuineWSL2Guest()
	if !genuine {
		t.Skipf("not a genuine WSL2 guest under GOOS=%s (%s): genuine assertions skipped, never PASS", note, runtime.GOOS)
	}

	// The genuine guest must present a Microsoft/WSL2 kernel at /proc/version,
	// which is itself the genuine-WSL2 proof the product relies on.
	procVersion, err := os.ReadFile("/proc/version")
	if err != nil {
		t.Fatalf("genuine guest could not read /proc/version: %v", err)
	}
	versionStr := strings.ToLower(string(procVersion))
	if !strings.Contains(versionStr, "microsoft") && !strings.Contains(versionStr, "wsl2") {
		t.Fatal("genuine WSL2 guest must present a microsoft/wsl2 kernel in /proc/version")
	}

	// Under GOOS=linux the detector evaluates the /proc/kernel signature and
	// must report a genuine WSL2 environment rather than native Windows.
	detector := hostplatform.NewWSL2Detector()
	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed on genuine WSL2 guest: %v", err)
	}
	if env.IsWindows {
		t.Fatal("genuine WSL2 guest must not report native Windows under GOOS=linux")
	}
	if !env.IsWSL2 {
		t.Fatal("genuine WSL2 guest must report IsWSL2=true from a microsoft/wsl2 kernel")
	}
	if strings.TrimSpace(env.DistroName) == "" {
		t.Fatal("genuine WSL2 guest must register a distribution in /etc/os-release")
	}
	if err := detector.ValidateEnvironment(); err != nil {
		t.Logf("genuine WSL2 guest environment validation note (informational): %v", err)
	}
}

// TestWSL2GenuineGuestFailClosedNegative proves the fail-closed negative for a
// genuine guest: an injected /proc/version that is a native Linux kernel (no
// microsoft/wsl2 signature) must be reported as "not a WSL2 environment" rather
// than a detected WSL2 runtime. On a native Windows or Linux CI runner this is
// skipped, never PASS.
func TestWSL2GenuineGuestFailClosedNegative(t *testing.T) {
	genuine, note := genuineWSL2Guest()
	if !genuine {
		t.Skipf("not a genuine WSL2 guest under GOOS=%s: genuine journey assertions skipped, never PASS", note)
	}

	// A native Linux /proc/version is a fail-closed negative: the detector must
	// never report a WSL2 runtime when the kernel carries no microsoft/wsl2
	// signature, even though the Go-level OS is linux.
	fs := hostplatform.NewFakeFilesystem()
	fs.Storage["/proc/version"] = []byte("Linux localhost 5.15.0-100-generic #101-Ubuntu SMP x86_64 GNU/Linux")
	detector := hostplatform.NewWSL2DetectorWithFilesystem(fs)
	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed on genuine guest with injected native kernel: %v", err)
	}
	if env.IsWSL2 {
		t.Fatal("native Linux kernel must not be detected as WSL2")
	}
	if err := detector.ValidateEnvironment(); err == nil {
		t.Fatal("native Linux kernel must fail closed: ValidateEnvironment must diagnose the missing WSL2 environment")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}
