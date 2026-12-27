package runtime

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// capacityFor builds a capacity whose metrics carry the given qualities and
// timestamps so D2 tests control freshness deterministically.
func capacityFor(memQuality hostplatform.ObservationQuality, memTS, cpuTS, diskTS time.Time) DockerDesktopVMCapacity {
	return DockerDesktopVMCapacity{
		MemoryMB:  hostplatform.ResourceObservation{Value: 6144, Source: "docker-desktop-vm/meminfo", Timestamp: memTS, Quality: memQuality},
		CPUMillis: hostplatform.ResourceObservation{Value: 2000, Source: "docker-desktop-vm/cpuinfo", Timestamp: cpuTS, Quality: hostplatform.QualityMeasured},
		DiskMB:    hostplatform.ResourceObservation{Value: 51200, Source: "docker-desktop-vm/disk", Timestamp: diskTS, Quality: hostplatform.QualityMeasured},
	}
}

// fixedNow anchors every fixed-date test to one evaluation instant.
var fixedNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// proofAt builds a proof whose freshness clock reads the given time, so a
// fixed-date fixture falls inside or outside the freshness window
// deterministically.
func proofAt(now time.Time, capacity DockerDesktopVMCapacity) *DockerDesktopVMIsolation {
	return NewDockerDesktopVMIsolationWithClock(verifiedState(), capacity, func() time.Time { return now })
}

// TestVerifyDockerDesktopVMIsolationFreshCapacityPasses verifies fresh measured
// capacity passes the D2 proof.
func TestVerifyDockerDesktopVMIsolationFreshCapacityPasses(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err != nil {
		t.Fatalf("fresh capacity rejected: %v", err)
	}
}

// TestVerifyDockerDesktopVMIsolationStaleCapacityRejected verifies a stale
// required metric is rejected, never accepted as a genuine zero or estimate.
func TestVerifyDockerDesktopVMIsolationStaleCapacityRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow.Add(-capacityFreshness-time.Nanosecond), fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected stale-memory rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationUnknownQualityRejected verifies unknown
// quality evidence is rejected instead of accepted as a fabricated estimate.
func TestVerifyDockerDesktopVMIsolationUnknownQualityRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityUnknown, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected unknown-quality rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationNegativeCapacityRejected verifies a negative
// value is rejected.
func TestVerifyDockerDesktopVMIsolationNegativeCapacityRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	capacity.MemoryMB.Value = -1
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected negative-value rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationMissingSourceRejected verifies a metric
// without a source is rejected.
func TestVerifyDockerDesktopVMIsolationMissingSourceRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	capacity.DiskMB.Source = ""
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected missing-source rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationZeroCapacityValid verifies a measured zero
// capacity is a genuine zero, not a missing budget, when no budget is required.
func TestVerifyDockerDesktopVMIsolationZeroCapacityValid(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	capacity.MemoryMB.Value = 0
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err != nil {
		t.Fatalf("measured zero capacity rejected: %v", err)
	}
}

// TestVerifyDockerDesktopVMIsolationInsufficientBudgetRejected verifies a
// required budget that the effective capacity does not meet is rejected, naming
// the observed value and not substituting physical host RAM.
func TestVerifyDockerDesktopVMIsolationInsufficientBudgetRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{MemoryMB: 999999})
	if err == nil {
		t.Fatal("expected insufficient-memory rejection")
	}
	hostplatformtest.CheckUnsupported(t, err)
}

// TestVerifyDockerDesktopVMIsolationSufficientBudgetPasses verifies the effective
// capacity meets a required budget.
func TestVerifyDockerDesktopVMIsolationSufficientBudgetPasses(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{MemoryMB: 4096, CPUMillis: 1000, DiskMB: 20480}); err != nil {
		t.Fatalf("sufficient budget rejected: %v", err)
	}
}

// TestVerifyDockerDesktopVMIsolationNoPhysicalHostFallback verifies no metric is
// inferred from the physical host: a fresh measured source is required for every
// metric.
func TestVerifyDockerDesktopVMIsolationNoPhysicalHostFallback(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	// CPU missing a source must fail; there is no physical-host fallback.
	capacity.CPUMillis.Source = ""
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{CPUMillis: 500}); err == nil {
		t.Fatal("expected CPU source fallback rejection; no physical host may substitute")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationEndpointOwnershipContractReusesVerifiedIdentity
// confirms the adapter's PlatformID matches the verified endpoint identity used
// in the ownership contract.
func TestVerifyDockerDesktopVMIsolationEndpointOwnershipContractReusesVerifiedIdentity(t *testing.T) {
	state := verifiedState()
	proof := proofAt(fixedNow, capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow))
	if got, want := proof.PlatformID(), state.EndpointID; got != want {
		t.Fatalf("PlatformID() = %q, want %q", got, state.EndpointID)
	}
	if got := proof.PlatformType(); got != "docker-desktop-vm" {
		t.Errorf("PlatformType() = %q, want docker-desktop-vm", got)
	}
}
