//go:build windows

package hostplatform_test

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// TestWSL2NativeWindowsConformance verifies native Windows behavior: the
// detector identifies native Windows, claims no WSL2 runtime or platform
// identity, reports unknown-quality capacity evidence and never substitutes
// host resources for a WSL2 budget. Native Windows conformance complements,
// but does not replace, genuine WSL2 evidence.
func TestWSL2NativeWindowsConformance(t *testing.T) {
	detector := hostplatform.NewWSL2Detector()

	env, err := detector.Detect()
	if err != nil {
		t.Fatalf("Detect() failed: %v", err)
	}

	if !env.IsWindows {
		t.Fatal("IsWindows = false on native Windows")
	}
	if env.IsWSL2 {
		t.Error("IsWSL2 = true on native Windows")
	}
	if got := detector.PlatformType(); got != "windows" {
		t.Errorf("PlatformType() = %q, want windows", got)
	}
	if got := detector.PlatformID(); got != "" {
		t.Errorf("PlatformID() = %q, want empty on native Windows", got)
	}

	// Ownership validation must reject the native Windows platform instead of
	// accepting a fabricated WSL2 identity.
	if err := hostplatform.ValidatePlatformIdentity(detector, "wsl2-Ubuntu"); err == nil {
		t.Error("expected unknown-ownership rejection on native Windows")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// Capacity must not be claimed from host resources on native Windows.
	if _, err := detector.GetWSL2Capacity(); err == nil {
		t.Fatal("expected typed error for WSL2 capacity on native Windows")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// Environment validation must diagnose the missing WSL2 environment.
	if err := detector.ValidateEnvironment(); err == nil {
		t.Fatal("expected typed error outside WSL2")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// Resource accessors must report unknown quality instead of host values.
	for _, observation := range []hostplatform.ResourceObservation{
		detector.AvailableMemoryMB(),
		detector.AvailableCPUMillis(),
		detector.DiskAvailableMB(),
	} {
		if observation.Quality != hostplatform.QualityUnknown {
			t.Errorf("observation quality = %v, want unknown on native Windows", observation.Quality)
		}
	}
}
