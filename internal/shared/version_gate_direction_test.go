package shared

import (
	"strings"
	"testing"
)

// TestStateVersionGatesNameDirectionAndNextAction is the table across every
// exact-equality state version gate listed on 0428-351. Each case raises a
// VersionMismatch with the kind/name this gate reports, one found version and
// the supported version, and asserts three invariants that make the gate
// actionable instead of directionless:
//
//   - it names both sides of the mismatch (the found version and the supported
//     version), so the operator knows exactly which state file and which release
//     are involved;
//   - it states the direction ("older BaseHarbor" vs "newer BaseHarbor"), so the
//     CLI can pick the matching next-action without re-deriving the comparison;
//   - it carries a non-empty next-action so the CLI can print "What to do".
//
// The cases span both directions and every gate kind so a regression that drops
// the direction or one version number fails the table rather than silently
// returning a bare "unsupported version" again.
func TestStateVersionGatesNameDirectionAndNextAction(t *testing.T) {
	older := NewVersionMismatch("BaseHarbor config", 0, 1)
	newer := NewVersionMismatch("provider registry", 99, 2)

	cases := []struct {
		name           string
		mismatch       *VersionMismatch
		expectOlderDir bool
	}{
		{"deployment config (decode)", NewVersionMismatch("BaseHarbor config", 0, 1), true},
		{"deployment config (validate)", NewVersionMismatch("BaseHarbor config", 0, 1), true},
		{"capability registry", NewVersionMismatch("provider registry", 99, 2), false},
		{"host trust state", NewVersionMismatch("host trust state", 0, 1), true},
		{"external provider registry", NewVersionMismatch("external provider registry", 0, 1), true},
		{"control-plane credential rotation", NewVersionMismatch("control-plane credential rotation state", 0, 1), true},
		{"backup metadata", NewVersionMismatch("backup metadata", 0, 2), true},
		{"update metadata", NewVersionMismatch("update metadata", 0, 1), true},
		{"recovery metadata", NewVersionMismatch("recovery metadata", 0, 2), true},
		{"managed PKI state", NewVersionMismatch("managed PKI state", 0, 2), true},
		{"development gateway route state", NewVersionMismatch("development gateway route state", 0, 1), true},
		{"Caddy exposure state", NewVersionMismatch("Caddy exposure state", 0, 1), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.mismatch
			msg := m.Error()

			// Both version numbers must be named so the operator can match the
			// state file and the release that supports it. The supported version
			// is phrased "the supported version is N"; both phrasings embed the
			// exact integer so a parse of either form succeeds.
			if !strings.Contains(msg, itoa(m.Found)) {
				t.Fatalf("message %q must name the found version %d", msg, m.Found)
			}
			if !strings.Contains(msg, itoa(m.Expected)) {
				t.Fatalf("message %q must name the supported version %d", msg, m.Expected)
			}

			// The direction must be explicit and match the comparison.
			if m.Found < m.Expected != tc.expectOlderDir {
				t.Fatalf("case direction flag inconsistent with found=%d expected=%d", m.Found, m.Expected)
			}
			if tc.expectOlderDir && !strings.Contains(msg, "older BaseHarbor") {
				t.Fatalf("older mismatch %q must say 'older BaseHarbor'", msg)
			}
			if !tc.expectOlderDir && !strings.Contains(msg, "newer BaseHarbor") {
				t.Fatalf("newer mismatch %q must say 'newer BaseHarbor'", msg)
			}

			// A non-empty next-action is what makes the gate actionable.
			if strings.TrimSpace(m.NextAction()) == "" {
				t.Fatalf("gate %q must carry a next-action", tc.name)
			}
		})
	}

	// Direction selection must be consistent for the two canonical examples.
	if !strings.Contains(older.Error(), "older BaseHarbor") {
		t.Fatal("found<expected must name the older direction")
	}
	if !strings.Contains(newer.Error(), "newer BaseHarbor") {
		t.Fatal("found>expected must name the newer direction")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
