package hostplatformtest_test

import (
	"encoding/json"
	"runtime"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// TestConformanceEvidenceBinding is the anti-substitution rule of card
// 0429-026: evidence is bound to the runtime that generated it, so Linux
// fixtures can never satisfy a native Darwin or Windows conformance lane.
func TestConformanceEvidenceBinding(t *testing.T) {
	live := hostplatformtest.NewConformanceEvidence()

	// Evidence always records the runtime that produced it.
	if live.Class != hostplatformtest.EvidenceClassHostPlatformConformance {
		t.Fatalf("evidence class = %q, want %q", live.Class, hostplatformtest.EvidenceClassHostPlatformConformance)
	}
	if live.Platform != runtime.GOOS {
		t.Errorf("evidence platform = %q, want the live runtime GOOS %q", live.Platform, runtime.GOOS)
	}
	if live.Architecture != runtime.GOARCH || live.GoVersion != runtime.Version() {
		t.Errorf("evidence = %+v, want live runtime architecture and toolchain", live)
	}

	// The live evidence binds to its own platform.
	hostplatformtest.CheckConformanceEvidenceBinding(t, live, runtime.GOOS)

	// A Linux fixture cannot satisfy a Darwin or Windows lane.
	linuxFixture := hostplatformtest.ConformanceEvidence{
		Class:        hostplatformtest.EvidenceClassHostPlatformConformance,
		Platform:     "linux",
		Architecture: "amd64",
		GoVersion:    runtime.Version(),
	}
	for _, lane := range []string{"darwin", "windows"} {
		if err := hostplatformtest.VerifyConformanceEvidenceBinding(linuxFixture, lane); err == nil {
			t.Errorf("linux evidence was accepted for the %q lane", lane)
		}
	}
	// Even on a Linux runner the live evidence rejects foreign lanes.
	if live.Platform == "linux" {
		for _, lane := range []string{"darwin", "windows"} {
			if err := hostplatformtest.VerifyConformanceEvidenceBinding(live, lane); err == nil {
				t.Errorf("live linux evidence was accepted for the %q lane", lane)
			}
		}
	}

	// Empty, foreign-class and missing-field records fail closed.
	if err := hostplatformtest.VerifyConformanceEvidenceBinding(hostplatformtest.ConformanceEvidence{}, "linux"); err == nil {
		t.Error("empty evidence was accepted")
	}
	foreignClass := linuxFixture
	foreignClass.Class = "linux-unit-tests"
	if err := hostplatformtest.VerifyConformanceEvidenceBinding(foreignClass, linuxFixture.Platform); err == nil {
		t.Error("evidence from a foreign class was accepted")
	}
	noArch := linuxFixture
	noArch.Architecture = " "
	if err := hostplatformtest.VerifyConformanceEvidenceBinding(noArch, linuxFixture.Platform); err == nil {
		t.Error("evidence without a runner architecture was accepted")
	}
	if err := hostplatformtest.VerifyConformanceEvidenceBinding(noArch, ""); err == nil {
		t.Error("evidence without a declared lane platform was accepted")
	}

	// The serialized lane evidence keeps the binding fields, so the runner
	// lane script re-validates exactly these values after execution.
	data, err := json.Marshal(live)
	if err != nil {
		t.Fatalf("marshal evidence: %v", err)
	}
	var roundTrip hostplatformtest.ConformanceEvidence
	if err := json.Unmarshal(data, &roundTrip); err != nil {
		t.Fatalf("unmarshal evidence: %v", err)
	}
	hostplatformtest.CheckConformanceEvidenceBinding(t, roundTrip, runtime.GOOS)
}
