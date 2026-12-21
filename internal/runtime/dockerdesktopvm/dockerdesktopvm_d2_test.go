package dockerdesktopvm_test

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
	dockerdesktopvm "github.com/mcpdev80/baseharbor/internal/runtime/dockerdesktopvm"
)

// capacityFor builds a capacity whose metrics carry the given qualities and
// timestamps so D2 tests control freshness deterministically.
func capacityFor(memQuality hostplatform.ObservationQuality, memTS, cpuTS, diskTS time.Time) dockerdesktopvm.VMCapacity {
	return dockerdesktopvm.VMCapacity{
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
func proofAt(now time.Time, capacity dockerdesktopvm.VMCapacity) *dockerdesktopvm.VMIsolation {
	return dockerdesktopvm.NewVMIsolationWithClock(verifiedState(), capacity, func() time.Time { return now })
}

// capacityFreshness is the D2 freshness window the adapter uses.
const capacityFreshness = 5 * time.Minute

// TestVerifyVMIsolationFreshCapacityPasses verifies fresh measured capacity
// passes the D2 proof.
func TestVerifyVMIsolationFreshCapacityPasses(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err != nil {
		t.Fatalf("fresh capacity rejected: %v", err)
	}
}

// TestVerifyVMIsolationStaleCapacityRejected verifies a stale required metric
// is rejected, never accepted as a genuine zero or estimate.
func TestVerifyVMIsolationStaleCapacityRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow.Add(-capacityFreshness-time.Nanosecond), fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected stale-memory rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationUnknownQualityRejected verifies unknown-quality
// evidence is rejected instead of accepted as a fabricated estimate.
func TestVerifyVMIsolationUnknownQualityRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityUnknown, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected unknown-quality rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationNegativeCapacityRejected verifies a negative value is
// rejected.
func TestVerifyVMIsolationNegativeCapacityRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	capacity.MemoryMB.Value = -1
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected negative-value rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationMissingSourceRejected verifies a metric without a source
// is rejected.
func TestVerifyVMIsolationMissingSourceRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	capacity.DiskMB.Source = ""
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected missing-source rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationZeroCapacityValid verifies a measured zero capacity is a
// genuine zero, not a missing budget, when no budget is required.
func TestVerifyVMIsolationZeroCapacityValid(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	capacity.MemoryMB.Value = 0
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err != nil {
		t.Fatalf("measured zero capacity rejected: %v", err)
	}
}

// TestVerifyVMIsolationInsufficientBudgetRejected verifies a required budget
// that the effective capacity does not meet is rejected, naming the observed
// value and not substituting physical host RAM.
func TestVerifyVMIsolationInsufficientBudgetRejected(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{MemoryMB: 999999})
	if err == nil {
		t.Fatal("expected insufficient-memory rejection")
	}
	hostplatformtest.CheckUnsupported(t, err)
}

// TestVerifyVMIsolationSufficientBudgetPasses verifies the effective capacity
// meets a required budget.
func TestVerifyVMIsolationSufficientBudgetPasses(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{MemoryMB: 4096, CPUMillis: 1000, DiskMB: 20480}); err != nil {
		t.Fatalf("sufficient budget rejected: %v", err)
	}
}

// TestVerifyVMIsolationNoPhysicalHostFallback verifies no metric is inferred
// from the physical host: a fresh measured source is required for every metric.
func TestVerifyVMIsolationNoPhysicalHostFallback(t *testing.T) {
	capacity := capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow)
	// CPU missing a source must fail; there is no physical-host fallback.
	capacity.CPUMillis.Source = ""
	proof := proofAt(fixedNow, capacity)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{CPUMillis: 500}); err == nil {
		t.Fatal("expected CPU source fallback rejection; no physical host may substitute")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationEndpointOwnershipContractReusesVerifiedIdentity
// confirms the adapter's PlatformID matches the verified endpoint identity used
// in the ownership contract.
func TestVerifyVMIsolationEndpointOwnershipContractReusesVerifiedIdentity(t *testing.T) {
	state := verifiedState()
	proof := proofAt(fixedNow, capacityFor(hostplatform.QualityMeasured, fixedNow, fixedNow, fixedNow))
	if got, want := proof.PlatformID(), state.EndpointID; got != want {
		t.Fatalf("PlatformID() = %q, want %q", got, want)
	}
	if got := proof.PlatformType(); got != "docker-desktop-vm" {
		t.Errorf("PlatformType() = %q, want docker-desktop-vm", got)
	}
}
