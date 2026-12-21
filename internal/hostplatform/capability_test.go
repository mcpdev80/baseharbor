package hostplatform_test

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

func TestUnsupported(t *testing.T) {
	unsupported := hostplatform.NewUnsupported(
		"browser.open",
		"browser not available on this platform",
		"install a browser or use headless mode",
		"use --headless flag instead",
	)

	if unsupported.CapabilityName != "browser.open" {
		t.Errorf("CapabilityName = %v, want %v", unsupported.CapabilityName, "browser.open")
	}

	if unsupported.Cause != "browser not available on this platform" {
		t.Errorf("Cause = %v, want %v", unsupported.Cause, "browser not available on this platform")
	}

	if unsupported.Remediation != "install a browser or use headless mode" {
		t.Errorf("Remediation = %v, want %v", unsupported.Remediation, "install a browser or use headless mode")
	}

	if unsupported.NextAction != "use --headless flag instead" {
		t.Errorf("NextAction = %v, want %v", unsupported.NextAction, "use --headless flag instead")
	}

	// Test Error() method
	errStr := unsupported.Error()
	if errStr == "" {
		t.Error("Error() returned empty string")
	}

	// Test ToCapability()
	cap := unsupported.ToCapability()
	if cap.Name != "browser.open" {
		t.Errorf("ToCapability().Name = %v, want %v", cap.Name, "browser.open")
	}

	if cap.Supported {
		t.Error("ToCapability().Supported = true, want false")
	}

	if cap.Cause != unsupported.Cause {
		t.Errorf("ToCapability().Cause = %v, want %v", cap.Cause, unsupported.Cause)
	}
}

func TestUnsupportedAsError(t *testing.T) {
	unsupported := hostplatform.NewUnsupported(
		"truststore.validate",
		"trust store not configured",
		"configure trust store with --trust-store flag",
		"run initialization wizard",
	)

	// Verify it implements error interface
	var err error = unsupported
	if err.Error() == "" {
		t.Error("Unsupported.Error() returned empty string")
	}
}
