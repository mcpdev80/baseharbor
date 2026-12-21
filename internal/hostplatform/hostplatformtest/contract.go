// Package hostplatformtest provides reusable conformance checks for host adapters.
package hostplatformtest

import (
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// CheckEndpointOwnership exercises the adapter's operation with verified,
// unknown and mismatched identity fixtures. Wire the callbacks to the selected
// endpoint and privileged fallback execution boundaries of the adapter under test.
func CheckEndpointOwnership(t *testing.T, run func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, usePrivilegedFallback func()) error) {
	t.Helper()
	for _, tc := range []struct {
		name, observed, expected string
		allowed                  bool
	}{
		{name: "verified", observed: "vm-1", expected: "vm-1", allowed: true},
		{name: "unknown VM ownership", expected: "vm-1"},
		{name: "missing binding", observed: "vm-1"},
		{name: "both unknown"},
		{name: "endpoint mismatch", observed: "vm-2", expected: "vm-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpointCalls, fallbackCalls := 0, 0
			err := run(&hostplatform.FakePlatformIdentity{PlatformIDValue: tc.observed, PlatformTypeValue: "vm"}, tc.expected,
				func() { endpointCalls++ }, func() { fallbackCalls++ })
			if fallbackCalls != 0 {
				t.Errorf("privileged fallback executed %d times", fallbackCalls)
			}
			if tc.allowed {
				if err != nil || endpointCalls != 1 {
					t.Fatalf("verified endpoint: got %d calls and error %v, want one call and success", endpointCalls, err)
				}
				return
			}
			if endpointCalls != 0 {
				t.Errorf("unverified endpoint executed %d times", endpointCalls)
			}
			CheckUnsupported(t, err)
		})
	}
}

// CheckUnsupported verifies the typed diagnosis from an adapter operation,
// including a cause, a remediation and a next action.
func CheckUnsupported(t *testing.T, err error) {
	t.Helper()
	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) || unsupported == nil {
		t.Fatalf("want a typed Unsupported diagnosis, got %v", err)
	}
	for _, field := range []struct{ name, value string }{
		{"capability", unsupported.CapabilityName},
		{"cause", unsupported.Cause},
		{"remediation", unsupported.Remediation},
		{"next action", unsupported.NextAction},
	} {
		if strings.TrimSpace(field.value) == "" {
			t.Errorf("Unsupported diagnosis has no %s", field.name)
		}
	}
	for _, guidance := range []string{unsupported.Remediation, unsupported.NextAction} {
		if strings.EqualFold(strings.TrimSpace(guidance), strings.TrimSpace(unsupported.Cause)) {
			t.Error("Unsupported guidance repeats the cause")
		}
	}
}

// CheckResourceObservations compares each observation from an adapter with the
// expected evidence for its fixture, including per-metric provenance and quality.
func CheckResourceObservations(t *testing.T, got, want hostplatform.HostResourceObservations) {
	t.Helper()
	for _, metric := range []struct {
		name      string
		got, want hostplatform.ResourceObservation
	}{
		{"memory", got.AvailableMemoryMB(), want.AvailableMemoryMB()},
		{"CPU", got.AvailableCPUMillis(), want.AvailableCPUMillis()},
		{"disk", got.DiskAvailableMB(), want.DiskAvailableMB()},
	} {
		if metric.got.Value != metric.want.Value || metric.got.Source != metric.want.Source ||
			metric.got.Quality != metric.want.Quality || !metric.got.Timestamp.Equal(metric.want.Timestamp) {
			t.Errorf("%s observation = %+v, want %+v", metric.name, metric.got, metric.want)
		}
	}
}
