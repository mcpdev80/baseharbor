package runtime

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// verifiedState is a healthy verified Desktop VM endpoint with a bound owner,
// intact bind-mount and socket protection and fresh effective capacity.
func verifiedState() DockerDesktopVMState {
	return DockerDesktopVMState{
		EndpointID:         "docker-desktop-daemon-1",
		VMOwner:            "docker-desktop-vm",
		IsDesktopVM:        true,
		BindMountProtected: true,
		SocketProtected:    true,
	}
}

// freshCapacity returns measured effective VM capacity observed now.
func freshCapacity() DockerDesktopVMCapacity {
	now := time.Now()
	return DockerDesktopVMCapacity{
		MemoryMB:  hostplatform.ResourceObservation{Value: 6144, Source: "docker-desktop-vm/meminfo", Timestamp: now, Quality: hostplatform.QualityMeasured},
		CPUMillis: hostplatform.ResourceObservation{Value: 2000, Source: "docker-desktop-vm/cpuinfo", Timestamp: now, Quality: hostplatform.QualityMeasured},
		DiskMB:    hostplatform.ResourceObservation{Value: 51200, Source: "docker-desktop-vm/disk", Timestamp: now, Quality: hostplatform.QualityMeasured},
	}
}

// TestVerifyDockerDesktopVMIsolationVerifiedPasses verifies a verified endpoint
// with a bound owner, intact isolation and fresh capacity passes the D1/D2
// proof.
func TestVerifyDockerDesktopVMIsolationVerifiedPasses(t *testing.T) {
	proof := NewDockerDesktopVMIsolation(verifiedState(), freshCapacity())
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err != nil {
		t.Fatalf("verified endpoint rejected: %v", err)
	}
}

// provenanceState binds an observed platform identity to a Desktop VM proof
// through the adapter's provenance fixture. It never copies the observed
// identity blindly: it carries the observed PlatformID as the endpoint
// daemon identity only, and always attaches the verified VM owner, isolation
// and fresh capacity a genuine endpoint probe would supply. This mirrors how
// production observation feeds a verified docker-info probe plus the VM's own
// bind-mount, socket protection and capacity evidence into the proof.
func provenanceState(observed hostplatform.PlatformIdentity) DockerDesktopVMState {
	return DockerDesktopVMState{
		EndpointID:         observed.PlatformID(),
		VMOwner:            "docker-desktop-vm",
		IsDesktopVM:        true,
		BindMountProtected: true,
		SocketProtected:    true,
	}
}

// TestVerifyDockerDesktopVMIsolationEndpointOwnership exercises the shared
// ownership contract with the adapter as the observed PlatformIdentity. The
// provenance fixture feeds the observed identity into the proof, and the
// privileged-fallback instrument is wired so the contract asserts the proof
// never falls back to a host daemon at either execution boundary.
func TestVerifyDockerDesktopVMIsolationEndpointOwnership(t *testing.T) {
	hostplatformtest.CheckEndpointOwnership(t, func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, usePrivilegedFallback func()) error {
		proof := NewDockerDesktopVMIsolation(provenanceState(observed), freshCapacity())
		if err := proof.VerifyDockerDesktopVMIsolation(expectedID, DockerDesktopVMCapacityRequirement{}); err != nil {
			return err
		}
		useEndpoint()
		return nil
	})
}

// TestVerifyDockerDesktopVMIsolationRejectsUnknownOwnership verifies an endpoint
// with no binding is rejected as unknown ownership instead of accepted.
func TestVerifyDockerDesktopVMIsolationRejectsUnknownOwnership(t *testing.T) {
	proof := NewDockerDesktopVMIsolation(
		DockerDesktopVMState{
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{})
	if err == nil {
		t.Fatal("expected unknown-ownership rejection for an endpoint with no identity")
	}
	hostplatformtest.CheckUnsupported(t, err)
}

// TestVerifyDockerDesktopVMIsolationRejectsMismownedEndpoint verifies an endpoint
// whose daemon identity does not match the binding is rejected, never accepted
// as a different VM.
func TestVerifyDockerDesktopVMIsolationRejectsMismatchedEndpoint(t *testing.T) {
	proof := NewDockerDesktopVMIsolation(
		DockerDesktopVMState{
			EndpointID:         "other-daemon",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected mismatched-endpoint rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationRejectsUnknownOwner verifies an endpoint
// that carries no verified VM owner is rejected, because a bare socket is not a
// verified VM.
func TestVerifyDockerDesktopVMIsolationRejectsUnknownOwner(t *testing.T) {
	proof := NewDockerDesktopVMIsolation(
		DockerDesktopVMState{
			EndpointID:         "docker-desktop-daemon-1",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected unknown-owner rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationRejectsStoppedVM verifies a stopped, missing
// or non-Desktop VM endpoint never counts as vm-isolated.
func TestVerifyDockerDesktopVMIsolationRejectsStoppedVM(t *testing.T) {
	proof := NewDockerDesktopVMIsolation(
		DockerDesktopVMState{
			EndpointID:         "docker-desktop-daemon-1",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        false,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected stopped-VM rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationRejectsUnprotectedBindMount rejects an
// endpoint whose bind-mount protection is not intact.
func TestVerifyDockerDesktopVMIsolationRejectsUnprotectedBindMount(t *testing.T) {
	proof := NewDockerDesktopVMIsolation(
		DockerDesktopVMState{
			EndpointID:         "docker-desktop-daemon-1",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: false,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected unsecured bind-mount rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationRejectsExposedSocket rejects an endpoint
// whose daemon socket is not confined to the VM.
func TestVerifyDockerDesktopVMIsolationRejectsExposedSocket(t *testing.T) {
	proof := NewDockerDesktopVMIsolation(
		DockerDesktopVMState{
			EndpointID:         "docker-desktop-daemon-1",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    false,
		},
		freshCapacity(),
	)
	if err := proof.VerifyDockerDesktopVMIsolation(verifiedState().EndpointID, DockerDesktopVMCapacityRequirement{}); err == nil {
		t.Fatal("expected exposed-socket rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyDockerDesktopVMIsolationNilReceiverStaysTyped verifies the
// nil-receiver guard: a missing proof fails closed with a typed Unsupported
// diagnosis instead of panicking.
func TestVerifyDockerDesktopVMIsolationNilReceiverStaysTyped(t *testing.T) {
	var proof *DockerDesktopVMIsolation
	err := proof.VerifyDockerDesktopVMIsolation("anything", DockerDesktopVMCapacityRequirement{})
	if err == nil {
		t.Fatal("expected a typed diagnosis for a nil proof")
	}
	hostplatformtest.CheckUnsupported(t, err)
}
