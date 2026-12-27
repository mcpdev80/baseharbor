package hostplatformtest

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// EvidenceClassHostPlatformConformance is the evidence class produced by the
// targeted host-platform conformance lanes. It is kept distinct from the
// Linux unit/runtime evidence classes so CI can never merge a Linux fixture
// result into a native Darwin or Windows conformance claim.
const EvidenceClassHostPlatformConformance = "host-platform-conformance"

// ConformanceEvidence records the native platform that produced conformance
// evidence. The platform and architecture are bound to the runtime that
// generated the evidence: a test executed on Linux can only ever produce
// Linux evidence, so a Linux fixture cannot satisfy a Darwin or Windows lane.
type ConformanceEvidence struct {
	Class        string `json:"class"`
	Platform     string `json:"platform"`
	Architecture string `json:"architecture"`
	GoVersion    string `json:"goVersion"`
}

// NewConformanceEvidence binds new evidence to the runtime executing it.
// It deliberately reads the live runtime values; callers cannot override the
// platform without forging the serialized record, which
// VerifyConformanceEvidenceBinding then rejects for a foreign lane.
func NewConformanceEvidence() ConformanceEvidence {
	return ConformanceEvidence{
		Class:        EvidenceClassHostPlatformConformance,
		Platform:     runtime.GOOS,
		Architecture: runtime.GOARCH,
		GoVersion:    runtime.Version(),
	}
}

// VerifyConformanceEvidenceBinding proves that evidence was generated on the
// expected native platform. Empty records, a foreign evidence class and a
// platform mismatch (for example Linux evidence presented to a Darwin lane)
// all fail, which is the fail-closed rule against fixture substitution.
func VerifyConformanceEvidenceBinding(evidence ConformanceEvidence, expectedPlatform string) error {
	if strings.TrimSpace(evidence.Class) != EvidenceClassHostPlatformConformance {
		return fmt.Errorf("evidence class %q is not %q", evidence.Class, EvidenceClassHostPlatformConformance)
	}
	if strings.TrimSpace(expectedPlatform) == "" {
		return fmt.Errorf("no expected platform was declared for the conformance lane")
	}
	if evidence.Platform != expectedPlatform {
		return fmt.Errorf("evidence was generated on %q, but the lane requires native %q evidence",
			evidence.Platform, expectedPlatform)
	}
	if strings.TrimSpace(evidence.Architecture) == "" {
		return fmt.Errorf("evidence has no runner architecture")
	}
	if strings.TrimSpace(evidence.GoVersion) == "" {
		return fmt.Errorf("evidence has no toolchain version")
	}
	return nil
}

// CheckConformanceEvidenceBinding fails the test when the evidence does not
// bind to the expected native platform.
func CheckConformanceEvidenceBinding(t *testing.T, evidence ConformanceEvidence, expectedPlatform string) {
	t.Helper()
	if err := VerifyConformanceEvidenceBinding(evidence, expectedPlatform); err != nil {
		t.Fatalf("conformance evidence binding: %v", err)
	}
}
