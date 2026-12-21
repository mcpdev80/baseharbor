package hostplatformtest_test

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

func TestContractEndpointOwnership(t *testing.T) {
	hostplatformtest.CheckEndpointOwnership(t, func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, _ func()) error {
		if err := hostplatform.ValidatePlatformIdentity(observed, expectedID); err != nil {
			return err
		}
		useEndpoint()
		return nil
	})
}

func TestContractResourceObservations(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	const maxAge = time.Minute
	fresh := hostplatform.ResourceObservation{
		Value: 8192, Source: "fixture-memory", Timestamp: now, Quality: hostplatform.QualityMeasured,
	}
	atLimit := hostplatform.ResourceObservation{
		Value: 0, Source: "fixture-disk", Timestamp: now.Add(-maxAge), Quality: hostplatform.QualityMeasured,
	}
	stale := fresh
	stale.Timestamp = now.Add(-maxAge - time.Nanosecond)
	future := fresh
	future.Timestamp = now.Add(time.Second)
	negative := fresh
	negative.Value = -1
	noSource := fresh
	noSource.Source = ""
	noTime := fresh
	noTime.Timestamp = time.Time{}
	unknown := fresh
	unknown.Quality = hostplatform.QualityUnknown
	invalidQuality := fresh
	invalidQuality.Quality = "invalid"
	estimated := fresh
	estimated.Quality = hostplatform.QualityEstimated

	for _, tc := range []struct {
		name         string
		observation  hostplatform.ResourceObservation
		stale, valid bool
	}{
		{"fresh", fresh, false, true},
		{"zero at freshness boundary", atLimit, false, true},
		{"estimated", estimated, false, true},
		{"stale positive value", stale, true, false},
		{"future timestamp", future, true, false},
		{"negative", negative, false, false},
		{"missing source", noSource, false, false},
		{"missing timestamp", noTime, true, false},
		{"unknown quality with nonzero value", unknown, false, false},
		{"invalid quality", invalidQuality, false, false},
		{"unavailable", hostplatform.ResourceObservation{}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.observation.IsStale(now, maxAge); got != tc.stale {
				t.Errorf("IsStale = %t, want %t", got, tc.stale)
			}
			err := tc.observation.ValidateFresh(now, maxAge)
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}

	t.Run("partial observation", func(t *testing.T) {
		var partial hostplatform.HostResourceObservations = &hostplatform.FakeHostResourceObservations{
			AvailableMemoryMBValue: fresh,
			DiskAvailableMBValue:   atLimit,
		}
		want := &hostplatform.FakeHostResourceObservations{AvailableMemoryMBValue: fresh, DiskAvailableMBValue: atLimit}
		hostplatformtest.CheckResourceObservations(t, partial, want)
		if err := partial.AvailableMemoryMB().ValidateFresh(now, maxAge); err != nil {
			t.Fatal(err)
		}
		if err := partial.DiskAvailableMB().ValidateFresh(now, maxAge); err != nil {
			t.Fatal(err)
		}
		hostplatformtest.CheckUnsupported(t, partial.AvailableCPUMillis().ValidateFresh(now, maxAge))
	})
}
