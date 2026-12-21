package dockerdesktopvm_test

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
	dockerdesktopvm "github.com/mcpdev80/baseharbor/internal/runtime/dockerdesktopvm"
)

// verifiedState is a healthy verified Desktop VM endpoint with a bound owner,
// intact bind-mount and socket protection and fresh effective capacity.
func verifiedState() dockerdesktopvm.VMState {
	return dockerdesktopvm.VMState{
		EndpointID:         "docker-desktop-daemon-1",
		VMOwner:            "docker-desktop-vm",
		IsDesktopVM:        true,
		BindMountProtected: true,
		SocketProtected:    true,
	}
}

// freshCapacity returns measured effective VM capacity observed now.
func freshCapacity() dockerdesktopvm.VMCapacity {
	now := time.Now()
	return dockerdesktopvm.VMCapacity{
		MemoryMB:  hostplatform.ResourceObservation{Value: 6144, Source: "docker-desktop-vm/meminfo", Timestamp: now, Quality: hostplatform.QualityMeasured},
		CPUMillis: hostplatform.ResourceObservation{Value: 2000, Source: "docker-desktop-vm/cpuinfo", Timestamp: now, Quality: hostplatform.QualityMeasured},
		DiskMB:    hostplatform.ResourceObservation{Value: 51200, Source: "docker-desktop-vm/disk", Timestamp: now, Quality: hostplatform.QualityMeasured},
	}
}

// TestVerifyVMIsolationVerifiedPasses verifies a verified endpoint with a bound
// owner, intact isolation and fresh capacity passes the D1/D2 proof.
func TestVerifyVMIsolationVerifiedPasses(t *testing.T) {
	proof := dockerdesktopvm.NewVMIsolation(verifiedState(), freshCapacity())
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err != nil {
		t.Fatalf("verified endpoint rejected: %v", err)
	}
}

// TestVerifyVMIsolationEndpointOwnership exercises the shared ownership
// contract with the adapter as the observed PlatformIdentity.
func TestVerifyVMIsolationEndpointOwnership(t *testing.T) {
	hostplatformtest.CheckEndpointOwnership(t, func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, _ func()) error {
		proof := dockerdesktopvm.NewVMIsolation(
			dockerdesktopvm.VMState{
				EndpointID:         observed.PlatformID(),
				VMOwner:            "docker-desktop-vm",
				IsDesktopVM:        true,
				BindMountProtected: true,
				SocketProtected:    true,
			},
			freshCapacity(),
		)
		if err := proof.VerifyVMIsolation(expectedID, dockerdesktopvm.CapacityRequirement{}); err != nil {
			return err
		}
		useEndpoint()
		return nil
	})
}

// TestVerifyVMIsolationRejectsUnknownOwnership verifies an endpoint with no
// binding is rejected as unknown ownership instead of accepted.
func TestVerifyVMIsolationRejectsUnknownOwnership(t *testing.T) {
	proof := dockerdesktopvm.NewVMIsolation(
		dockerdesktopvm.VMState{
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{})
	if err == nil {
		t.Fatal("expected unknown-ownership rejection for an endpoint with no identity")
	}
	hostplatformtest.CheckUnsupported(t, err)
}

// TestVerifyVMIsolationRejectsMismownedEndpoint verifies an endpoint whose
// daemon identity does not match the binding is rejected, never accepted as a
// different VM.
func TestVerifyVMIsolationRejectsMismatchedEndpoint(t *testing.T) {
	proof := dockerdesktopvm.NewVMIsolation(
		dockerdesktopvm.VMState{
			EndpointID:         "other-daemon",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected mismatched-endpoint rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationRejectsUnknownOwner verifies an endpoint that carries no
// verified VM owner is rejected, because a bare socket is not a verified VM.
func TestVerifyVMIsolationRejectsUnknownOwner(t *testing.T) {
	proof := dockerdesktopvm.NewVMIsolation(
		dockerdesktopvm.VMState{
			EndpointID:         "docker-desktop-daemon-1",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected unknown-owner rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationRejectsStoppedVM verifies a stopped, missing or
// non-Desktop VM endpoint never counts as vm-isolated.
func TestVerifyVMIsolationRejectsStoppedVM(t *testing.T) {
	proof := dockerdesktopvm.NewVMIsolation(
		dockerdesktopvm.VMState{
			EndpointID:         "docker-desktop-daemon-1",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        false,
			BindMountProtected: true,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected stopped-VM rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationRejectsUnprotectedBindMount rejects an endpoint whose
// bind-mount protection is not intact.
func TestVerifyVMIsolationRejectsUnprotectedBindMount(t *testing.T) {
	proof := dockerdesktopvm.NewVMIsolation(
		dockerdesktopvm.VMState{
			EndpointID:         "docker-desktop-daemon-1",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: false,
			SocketProtected:    true,
		},
		freshCapacity(),
	)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected unsecured bind-mount rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}

// TestVerifyVMIsolationRejectsExposedSocket rejects an endpoint whose daemon
// socket is not confined to the VM.
func TestVerifyVMIsolationRejectsExposedSocket(t *testing.T) {
	proof := dockerdesktopvm.NewVMIsolation(
		dockerdesktopvm.VMState{
			EndpointID:         "docker-desktop-daemon-1",
			VMOwner:            "docker-desktop-vm",
			IsDesktopVM:        true,
			BindMountProtected: true,
			SocketProtected:    false,
		},
		freshCapacity(),
	)
	if err := proof.VerifyVMIsolation(verifiedState().EndpointID, dockerdesktopvm.CapacityRequirement{}); err == nil {
		t.Fatal("expected exposed-socket rejection")
	} else {
		hostplatformtest.CheckUnsupported(t, err)
	}
}
