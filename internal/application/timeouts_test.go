package application

import (
	"testing"
	"time"
)

// TestStatusTimeoutMatrixValues asserts the documented per-group timeout
// constants bind to the exact literal values the CLI probes historically used,
// so the refactor from scattered literals to one matrix is provably
// behaviour-preserving (H-V42, 0428-315).
func TestStatusTimeoutMatrixValues(t *testing.T) {
	cases := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"overall", OverallTimeout, 120 * time.Second},
		{"requiredSecret", RequiredSecretTimeout, 40 * time.Second},
		{"managementService", ManagementServiceTimeout, 30 * time.Second},
		{"postgresStatus", PostgresStatusTimeout, 15 * time.Second},
		{"fastService", FastServiceTimeout, 10 * time.Second},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Fatalf("%s timeout = %s, want %s", tc.name, tc.got, tc.want)
		}
	}
}
