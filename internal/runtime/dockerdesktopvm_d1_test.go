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

// TestVerifyDockerDesktopVMIsolationEndpointOwnership exercises the shared
// ownership contract with the adapter as the observed PlatformIdentity.
func TestVerifyDockerDesktopVMIsolationEndpointOwnership(t *testing.T) {
	hostplatformtest.CheckEndpointOwnership(t, func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, _ func()) error {
		proof := NewDockerDesktopVMIsolation(
			DockerDesktopVMState{
				EndpointID:         observed.PlatformID(),
				VMOwner:            "docker-desktop-vm",
				IsDesktopVM:        true,
				BindMountProtected: true,
				SocketProtected:    true,
			},
			freshCapacity(),
		)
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
