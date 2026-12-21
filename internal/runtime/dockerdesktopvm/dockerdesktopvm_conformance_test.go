package dockerdesktopvm_test

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
	dockerdesktopvm "github.com/mcpdev80/baseharbor/internal/runtime/dockerdesktopvm"
)

// TestDockerDesktopVMImplementsPlatformIdentity verifies the adapter is a
// genuine PlatformIdentity: a verified endpoint passes the ownership contract
// and a mismatched endpoint is rejected with a typed Unsupported diagnosis.
func TestDockerDesktopVMImplementsPlatformIdentity(t *testing.T) {
	verified := dockerdesktopvm.NewVMIsolation(verifiedState(), freshCapacity())
	if err := hostplatform.ValidatePlatformIdentity(verified, verifiedState().EndpointID); err != nil {
		t.Fatalf("verified endpoint identity rejected: %v", err)
	}
	if err := hostplatform.ValidatePlatformIdentity(verified, "other-daemon"); err == nil {
		t.Fatal("expected identity mismatch rejection for a different daemon")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestDockerDesktopVMResourceObservationsConformance exercises the adapter's
// resource observations through the shared conformance check with real
// adapter outputs for a controlled fixture, including a fresh, estimated and
// partially missing metric.
func TestDockerDesktopVMResourceObservationsConformance(t *testing.T) {
	now := fixedNow
	fresh := hostplatform.ResourceObservation{Value: 6144, Source: "docker-desktop-vm/meminfo", Timestamp: now, Quality: hostplatform.QualityMeasured}
	estimated := hostplatform.ResourceObservation{Value: 2000, Source: "docker-desktop-vm/cpuinfo", Timestamp: now, Quality: hostplatform.QualityEstimated}
	missing := hostplatform.ResourceObservation{} // no source, zero timestamp, unknown quality

	proof := dockerdesktopvm.NewVMIsolationWithClock(
		verifiedState(),
		dockerdesktopvm.VMCapacity{
			MemoryMB:  fresh,
			CPUMillis: estimated,
			DiskMB:    missing,
		},
		func() time.Time { return now },
	)

	// The real adapter must satisfy the HostResourceObservations contract.
	var observations hostplatform.HostResourceObservations = proof
	want := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  fresh,
		AvailableCPUMillisValue: estimated,
		DiskAvailableMBValue:    missing,
	}
	hostplatformtest.CheckResourceObservations(t, observations, want)

	// Fresh measured and estimated evidence validates; the missing disk
	// evidence fails validation with a typed diagnosis, never a fabricated
	// estimate.
	if err := observations.AvailableMemoryMB().ValidateFresh(now, capacityFreshness); err != nil {
		t.Fatalf("fresh memory evidence must validate: %v", err)
	}
	if err := observations.AvailableCPUMillis().ValidateFresh(now, capacityFreshness); err != nil {
		t.Fatalf("estimated CPU evidence must validate: %v", err)
	}
	if err := observations.DiskAvailableMB().ValidateFresh(now, capacityFreshness); err == nil {
		t.Error("missing disk evidence must fail validation")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}

	// The full VM proof rejects the partially missing capacity with a typed
	// diagnosis rather than accepting the missing disk metric.
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected missing-disk rejection from the full D2 proof")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}
