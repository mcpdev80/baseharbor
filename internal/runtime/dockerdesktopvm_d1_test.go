package runtime

import (
	"context"
	"io/fs"
	"os"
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

// ownershipFixtureDiscovery builds the Desktop VM discovery adapter with the
// adapter-provenance fixture: every proof fact is established by the adapter's
// own probes for the fixture host — the metadata store records the VM owner,
// its run socket and the bind-mount protection, the filesystem probe reports
// the run socket as a socket, and the VM capacity probe reports fresh measured
// capacity. No proof boolean is hard-coded into the proof itself; the observed
// endpoint identity flows in through the engine the contract supplies.
func ownershipFixtureDiscovery(runSocket string) *DockerDesktopVMDiscovery {
	return &DockerDesktopVMDiscovery{probes: dockerDesktopVMProbes{
		vmStores: func() ([]string, error) { return []string{"/fixture/docker-desktop-store.json"}, nil },
		readFile: func(string) ([]byte, error) {
			return []byte(`{"vmOwner":"docker-desktop-vm","runSocket":"` + runSocket + `","bindMountProtected":true}`), nil
		},
		stat: func(path string) (hostplatform.FileInfo, error) {
			if path == runSocket {
				return hostplatform.FileInfo{Name: "docker.sock", Mode: uint32(os.ModeSocket)}, nil
			}
			return hostplatform.FileInfo{}, fs.ErrNotExist
		},
		observeVMCapacity: func(context.Context, string) (DockerDesktopVMCapacity, error) {
			return freshCapacity(), nil
		},
		now: time.Now,
	}}
}

// TestDockerDesktopVMDiscoveryEndpointOwnershipContract exercises the shared
// ownership contract against the adapter's real operation: the Desktop VM
// discovery/observation runs over the fixture probes and verifies the proof at
// both execution boundaries. The instruments are wired to the adapter's
// endpoint-execution and privileged-fallback boundaries inside
// VerifyEndpointOwnership, so the contract asserts that a verified endpoint is
// adopted exactly once and a host-daemon fallback never executes at either
// boundary. Unknown ownership, a missing binding and a mismatched endpoint
// fail closed with a typed diagnosis before either boundary fires.
func TestDockerDesktopVMDiscoveryEndpointOwnershipContract(t *testing.T) {
	hostplatformtest.CheckEndpointOwnership(t, func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, usePrivilegedFallback func()) error {
		engine := DockerEngineObservation{
			Endpoint:        "unix:///fixture/docker-desktop.sock",
			Mode:            "rootful",
			DaemonID:        observed.PlatformID(),
			SelectionOrigin: "target-endpoint",
			Verified:        true,
		}
		discovery := ownershipFixtureDiscovery("/fixture/docker-desktop.sock")
		return discovery.VerifyEndpointOwnership(t.Context(), engine, expectedID, useEndpoint, usePrivilegedFallback)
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
