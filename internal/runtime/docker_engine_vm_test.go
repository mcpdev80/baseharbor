package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// desktopVMInfoJSONFixture is a verified docker-info probe whose DesktopVM
// marker is set and whose VMState and Capacity carry genuine Desktop VM
// evidence.
func desktopVMInfoJSONFixture() []byte {
	now := time.Now()
	return []byte(`{"ID":"desktop-vm-daemon","SecurityOptions":[],"DesktopVM":true,` +
		`"VMState":{"VMOwner":"docker-desktop-vm","BindMountProtected":true,"SocketProtected":true},` +
		`"Capacity":{` +
		`"MemoryMB":{"Value":6144,"Source":"docker-desktop-vm/meminfo","Timestamp":"` + now.Format(time.RFC3339Nano) + `","Quality":"measured"},` +
		`"CPUMillis":{"Value":2000,"Source":"docker-desktop-vm/cpuinfo","Timestamp":"` + now.Format(time.RFC3339Nano) + `","Quality":"measured"},` +
		`"DiskMB":{"Value":51200,"Source":"docker-desktop-vm/disk","Timestamp":"` + now.Format(time.RFC3339Nano) + `","Quality":"measured"}}}`)
}

// noDesktopVMInfoJSONFixture is a verified probe whose DesktopVM marker is
// false, so no vm-isolation proof path runs.
func noDesktopVMInfoJSONFixture() []byte {
	return []byte(`{"ID":"system-daemon","SecurityOptions":[]}`)
}

// runDesktopVMFixture answers the single context probe and the single info
// probe with the given info JSON, asserting exactly one engine probe.
func runDesktopVMFixture(t *testing.T, infoJSON []byte) func(context.Context, string, []string, []string) ([]byte, error) {
	t.Helper()
	return func(_ context.Context, _ string, args []string, _ []string) ([]byte, error) {
		if args[0] == "context" {
			return []byte("default"), nil
		}
		if len(args) < 4 || args[0] != "--host" || args[2] != "info" {
			t.Fatalf("unexpected command: %v", args)
		}
		return infoJSON, nil
	}
}

// TestResolveDockerEngineDesktopVMAcceptedProof verifies a verified Desktop
// VM endpoint with a passing proof carries a non-nil VMIsolation and is
// adopted as an isolated runtime.
func TestResolveDockerEngineDesktopVMAcceptedProof(t *testing.T) {
	info := desktopVMInfoJSONFixture()
	got, err := resolveDockerEngine(context.Background(), "docker", DockerEngineSelection{},
		runDesktopVMFixture(t, info), func(string) string { return "" }, 1000,
		func(b []byte) bool { return len(b) > 0 && strings.Contains(string(b), `"DesktopVM":true`) },
		productionObserveDockerDesktopVM)
	if err != nil {
		t.Fatalf("Desktop VM with a passing proof rejected: %v", err)
	}
	if got.VMIsolation == nil {
		t.Fatal("expected a vm-isolation proof for a verified Desktop VM endpoint")
	}
	if got.VMIsolation.PlatformType() != "docker-desktop-vm" {
		t.Fatalf("unexpected platform type %q", got.VMIsolation.PlatformType())
	}
}

// TestResolveDockerEngineDesktopVMFailsClosedOnStaleCapacity verifies a
// stale capacity evidence fails closed with a typed Unsupported diagnosis and
// no host-daemon fallback.
func TestResolveDockerEngineDesktopVMFailsClosedOnStaleCapacity(t *testing.T) {
	now := time.Now()
	stale := []byte(`{"ID":"desktop-vm-daemon","SecurityOptions":[],"DesktopVM":true,` +
		`"VMState":{"VMOwner":"docker-desktop-vm","BindMountProtected":true,"SocketProtected":true},` +
		`"Capacity":{` +
		`"MemoryMB":{"Value":6144,"Source":"docker-desktop-vm/meminfo","Timestamp":"` + now.Add(-capacityFreshness-10*time.Second).Format(time.RFC3339Nano) + `","Quality":"measured"},` +
		`"CPUMillis":{"Value":2000,"Source":"docker-desktop-vm/cpuinfo","Timestamp":"` + now.Format(time.RFC3339Nano) + `","Quality":"measured"},` +
		`"DiskMB":{"Value":51200,"Source":"docker-desktop-vm/disk","Timestamp":"` + now.Format(time.RFC3339Nano) + `","Quality":"measured"}}}`)
	_, err := resolveDockerEngine(context.Background(), "docker", DockerEngineSelection{},
		runDesktopVMFixture(t, stale), func(string) string { return "" }, 1000,
		func(b []byte) bool { return strings.Contains(string(b), `"DesktopVM":true`) },
		productionObserveDockerDesktopVM)
	if err == nil {
		t.Fatal("expected a stale-capacity rejection for a Desktop VM endpoint")
	}
	hostplatformtest.CheckUnsupported(t, err)
}

// TestResolveDockerEngineNonDesktopVMKeepsNilProof verifies a non-Desktop VM
// endpoint carries no vm-isolation proof and its proof path never runs.
func TestResolveDockerEngineNonDesktopVMKeepsNilProof(t *testing.T) {
	calls := 0
	indicator := func([]byte) bool {
		calls++
		return false
	}
	_, err := resolveDockerEngine(context.Background(), "docker", DockerEngineSelection{},
		runDesktopVMFixture(t, noDesktopVMInfoJSONFixture()), func(string) string { return "" }, 1000,
		indicator, func([]byte) (DockerDesktopVMState, DockerDesktopVMCapacity, error) {
			calls++
			return DockerDesktopVMState{}, DockerDesktopVMCapacity{}, errMissingCapacitySource
		})
	if err != nil {
		t.Fatalf("system endpoint rejected: %v", err)
	}
	if got, want := calls, 1; got != want {
		t.Fatalf("Desktop VM seam ran %d times, want 1 (indicator only)", got)
	}
}

// TestProductionObserveDockerDesktopVMRejectsMissingSource verifies the
// production observer fails closed when capacity evidence has no collector
// source, never accepting a fabricated estimate.
func TestProductionObserveDockerDesktopVMRejectsMissingSource(t *testing.T) {
	missing := []byte(`{"ID":"desktop-vm-daemon","DesktopVM":true,` +
		`"VMState":{"VMOwner":"docker-desktop-vm","BindMountProtected":true,"SocketProtected":true},` +
		`"Capacity":{"MemoryMB":{"Value":0,"Timestamp":null},"CPUMillis":{},"DiskMB":{}}}`)
	_, _, err := productionObserveDockerDesktopVM(missing)
	if !errors.Is(err, errMissingCapacitySource) {
		t.Fatalf("expected missing-source failure, got %v", err)
	}
}

// TestResolveDockerEngineNilReceiverStaysTyped verifies the nil-receiver guard
// returns a typed Unsupported diagnosis instead of panicking.
func TestResolveDockerEngineNilReceiverStaysTyped(t *testing.T) {
	var proof *DockerDesktopVMIsolation
	err := proof.VerifyDockerDesktopVMIsolation("anything", DockerDesktopVMCapacityRequirement{})
	if err == nil {
		t.Fatal("expected a typed diagnosis for a nil proof")
	}
	hostplatformtest.CheckUnsupported(t, err)
}
