package runtime

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// discoveryFixtureProbes builds an injected probe surface for a fixture host:
// the metadata store, the run-socket stat, the endpoint CLI and the VM
// capacity collector are each independently controllable, so every fact class
// the proof needs can be driven deterministically.
func discoveryFixtureProbes(store *string, storeErr error, socketExists bool, capacity DockerDesktopVMCapacity, capacityErr error) dockerDesktopVMProbes {
	return dockerDesktopVMProbes{
		vmStores: func() ([]string, error) { return []string{"/fixture/store.json", "/fixture/missing.json"}, nil },
		readFile: func(path string) ([]byte, error) {
			if path != "/fixture/store.json" {
				return nil, fs.ErrNotExist
			}
			if storeErr != nil {
				return nil, storeErr
			}
			if store == nil {
				return nil, fs.ErrNotExist
			}
			return []byte(*store), nil
		},
		stat: func(path string) (hostplatform.FileInfo, error) {
			if socketExists && path == "/fixture/docker-desktop.sock" {
				return hostplatform.FileInfo{Name: "docker.sock", Mode: uint32(os.ModeSocket)}, nil
			}
			return hostplatform.FileInfo{}, fs.ErrNotExist
		},
		runCLI: func(context.Context, string, []string) ([]byte, error) {
			return []byte(`{"MemTotal":6291456,"NCPU":2}`), nil
		},
		observeVMCapacity: func(context.Context, string) (DockerDesktopVMCapacity, error) {
			if capacityErr != nil {
				return capacity, capacityErr
			}
			return capacity, nil
		},
		now: time.Now,
	}
}

// verifiedDiscoveryEngine is the verified engine endpoint the discovery
// observations run against: a verified unix socket with a daemon identity.
func verifiedDiscoveryEngine() DockerEngineObservation {
	return DockerEngineObservation{
		Endpoint:        "unix:///fixture/docker-desktop.sock",
		Mode:            "rootful",
		DaemonID:        "verified-daemon",
		SelectionOrigin: "target-endpoint",
		Verified:        true,
	}
}

// fullStoreJSON is a Desktop VM metadata store that records the owner, the
// run socket and the bind-mount protection a genuine VM evidence set needs.
const fullStoreJSON = `{"vmOwner":"docker-desktop-vm","runSocket":"/fixture/docker-desktop.sock","bindMountProtected":true}`

func discoveryProbeTest(t *testing.T, probes dockerDesktopVMProbes) *DockerDesktopVMDiscovery {
	t.Helper()
	return &DockerDesktopVMDiscovery{probes: probes}
}

// strPtr is a small fixture helper for pointer-valued store strings.
func strPtr(s string) *string { return &s }

// TestDockerDesktopVMDiscoveryNotDiscoveredWithoutMetadata verifies an endpoint
// on a host without Docker Desktop VM metadata carries no vm-isolated claim
// and no failure: the caller operates the engine it verified.
func TestDockerDesktopVMDiscoveryNotDiscoveredWithoutMetadata(t *testing.T) {
	discovery := discoveryProbeTest(t, discoveryFixtureProbes(nil, nil, false, DockerDesktopVMCapacity{}, nil))
	observation, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
	if err != nil {
		t.Fatalf("a host without Desktop VM metadata must not fail: %v", err)
	}
	if observation.Discovered || observation.Proof != nil {
		t.Fatalf("unexpected Desktop VM discovery: %+v", observation)
	}
}

// TestDockerDesktopVMDiscoveryRequiresVerifiedEndpoint verifies the discovery
// fails closed on an unverified or identity-less endpoint instead of observing
// nothing.
func TestDockerDesktopVMDiscoveryRequiresVerifiedEndpoint(t *testing.T) {
	for name, engine := range map[string]DockerEngineObservation{
		"unverified":  {Endpoint: "unix:///fixture/docker-desktop.sock", DaemonID: "verified-daemon"},
		"no-identity": {Endpoint: "unix:///fixture/docker-desktop.sock", Verified: true},
		"no-endpoint": {DaemonID: "verified-daemon", Verified: true},
	} {
		t.Run(name, func(t *testing.T) {
			store := fullStoreJSON
			discovery := discoveryProbeTest(t, discoveryFixtureProbes(&store, nil, true, freshCapacity(), nil))
			_, err := discovery.Observe(t.Context(), engine)
			if err == nil {
				t.Fatal("expected a typed diagnosis for an unverified endpoint")
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}
}

// TestDockerDesktopVMDiscoveryStoreGapFailsClosed verifies an existing but
// unreadable or unparseable Desktop VM metadata store is an evidence gap on a
// Desktop host and fails closed with a typed diagnosis.
func TestDockerDesktopVMDiscoveryStoreGapFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		store    *string
		storeErr error
	}{
		"unreadable":  {store: strPtr(fullStoreJSON), storeErr: errors.New("permission denied")},
		"unparseable": {store: strPtr("not-json")},
	} {
		t.Run(name, func(t *testing.T) {
			probes := discoveryFixtureProbes(tc.store, tc.storeErr, true, freshCapacity(), nil)
			discovery := discoveryProbeTest(t, probes)
			_, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
			if err == nil {
				t.Fatal("expected a typed diagnosis for an unreadable metadata store")
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}
}

// TestDockerDesktopVMDiscoveryVerifiedHostObservesProof verifies a genuine
// Desktop VM host: the discovery observes owner, protection and fresh capacity
// through the injected probes and yields the verified proof for the endpoint's
// own daemon identity.
func TestDockerDesktopVMDiscoveryVerifiedHostObservesProof(t *testing.T) {
	store := fullStoreJSON
	discovery := discoveryProbeTest(t, discoveryFixtureProbes(&store, nil, true, freshCapacity(), nil))
	observation, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
	if err != nil {
		t.Fatalf("verified Desktop VM rejected: %v", err)
	}
	if !observation.Discovered || observation.Proof == nil {
		t.Fatalf("Desktop VM not discovered: %+v", observation)
	}
	if got := observation.Proof.PlatformID(); got != verifiedDiscoveryEngine().DaemonID {
		t.Fatalf("proof platform identity = %q, want the verified daemon identity %q", got, verifiedDiscoveryEngine().DaemonID)
	}
	if got := observation.Proof.PlatformType(); got != "docker-desktop-vm" {
		t.Errorf("proof platform type = %q, want docker-desktop-vm", got)
	}
}

// TestDockerDesktopVMDiscoveryEvidenceGapFailsClosed verifies every evidence
// gap on a discovered Desktop VM host fails closed with a typed diagnosis:
// unknown owner, unprotected bind-mount, mismatched or missing run socket and
// unusable capacity. The adapter never adopts a partial Desktop VM.
func TestDockerDesktopVMDiscoveryEvidenceGapFailsClosed(t *testing.T) {
	staleCapacity := freshCapacity()
	staleCapacity.MemoryMB.Timestamp = time.Now().Add(-2 * capacityFreshness)
	for name, tc := range map[string]struct {
		store        *string
		socketExists bool
		capacity     DockerDesktopVMCapacity
	}{
		"unknown-owner":     {store: strPtr(`{"runSocket":"/fixture/docker-desktop.sock","bindMountProtected":true}`), socketExists: true, capacity: freshCapacity()},
		"no-bindmount":      {store: strPtr(`{"vmOwner":"docker-desktop-vm","runSocket":"/fixture/docker-desktop.sock"}`), socketExists: true, capacity: freshCapacity()},
		"foreign-socket":    {store: strPtr(`{"vmOwner":"docker-desktop-vm","runSocket":"/fixture/other.sock","bindMountProtected":true}`), socketExists: true, capacity: freshCapacity()},
		"missing-socket":    {store: strPtr(fullStoreJSON), socketExists: false, capacity: freshCapacity()},
		"stale-capacity":    {store: strPtr(fullStoreJSON), socketExists: true, capacity: staleCapacity},
		"capacity-unusable": {store: strPtr(fullStoreJSON), socketExists: true, capacity: DockerDesktopVMCapacity{}},
	} {
		t.Run(name, func(t *testing.T) {
			discovery := discoveryProbeTest(t, discoveryFixtureProbes(tc.store, nil, tc.socketExists, tc.capacity, nil))
			_, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
			if err == nil {
				t.Fatal("expected a typed diagnosis for the evidence gap")
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}
}

// TestDockerDesktopVMDiscoveryCapacityProbeErrorFailsClosed verifies a capacity
// collector failure on a discovered Desktop VM fails closed with the typed
// diagnosis instead of adopting the endpoint.
func TestDockerDesktopVMDiscoveryCapacityProbeErrorFailsClosed(t *testing.T) {
	store := fullStoreJSON
	discovery := discoveryProbeTest(t, discoveryFixtureProbes(&store, nil, true, DockerDesktopVMCapacity{}, errors.New("collector unavailable")))
	_, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
	if err == nil {
		t.Fatal("expected a typed diagnosis for a capacity collector failure")
	}
	hostplatformtest.CheckUnsupported(t, err)
}

// TestNewDockerDesktopVMDiscoveryProbesRealHost verifies the production probe
// wiring against a real fixture host: a user home without Docker Desktop
// metadata discovers nothing, and the production probes are all wired.
func TestNewDockerDesktopVMDiscoveryProbesRealHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	discovery := NewDockerDesktopVMDiscovery("docker")
	if discovery.probes.vmStores == nil || discovery.probes.readFile == nil || discovery.probes.stat == nil ||
		discovery.probes.runCLI == nil || discovery.probes.observeVMCapacity == nil || discovery.probes.now == nil {
		t.Fatal("production discovery left a probe unwired")
	}
	observation, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
	if err != nil {
		t.Fatalf("a host without Desktop VM metadata must not fail: %v", err)
	}
	if observation.Discovered {
		t.Fatal("a host without Desktop VM metadata must not discover a Desktop VM")
	}
}

// TestResolveDockerEngineWiresDesktopVMDiscovery verifies the production
// wiring: the verified engine resolution runs the Desktop VM discovery and
// either carries the passing proof as a runtime-only fact or fails closed. A
// second engine is never probed at either outcome.
func TestResolveDockerEngineWiresDesktopVMDiscovery(t *testing.T) {
	engineRun := func(t *testing.T, probes *[]string) func(context.Context, string, []string, []string) ([]byte, error) {
		return func(_ context.Context, _ string, args []string, _ []string) ([]byte, error) {
			if args[0] == "context" {
				t.Fatalf("unexpected context probe: %v", args)
			}
			*probes = append(*probes, strings.Join(args, " "))
			return []byte(`{"ID":"verified-daemon","SecurityOptions":[]}`), nil
		}
	}
	t.Run("verified-desktop-vm-carries-proof", func(t *testing.T) {
		var probes []string
		store := fullStoreJSON
		discovery := discoveryProbeTest(t, discoveryFixtureProbes(&store, nil, true, freshCapacity(), nil))
		got, err := resolveDockerEngine(t.Context(), "docker",
			DockerEngineSelection{Endpoint: "unix:///fixture/docker-desktop.sock", Mode: "rootful"},
			engineRun(t, &probes), func(string) string { return "" }, os.Getuid(), discovery)
		if err != nil {
			t.Fatalf("verified Desktop VM endpoint rejected: %v", err)
		}
		if !got.Verified || got.DesktopVM == nil {
			t.Fatalf("verified Desktop VM endpoint carries no proof: %+v", got)
		}
		if got.DesktopVM.PlatformID() != got.DaemonID {
			t.Fatalf("proof identity %q does not match the verified daemon %q", got.DesktopVM.PlatformID(), got.DaemonID)
		}
		if len(probes) != 1 {
			t.Fatalf("engine fallback: %v", probes)
		}
	})
	t.Run("desktop-vm-evidence-gap-fails-closed", func(t *testing.T) {
		var probes []string
		// The metadata store records no owner: the proof fails closed.
		store := `{"runSocket":"/fixture/docker-desktop.sock","bindMountProtected":true}`
		discovery := discoveryProbeTest(t, discoveryFixtureProbes(&store, nil, true, freshCapacity(), nil))
		_, err := resolveDockerEngine(t.Context(), "docker",
			DockerEngineSelection{Endpoint: "unix:///fixture/docker-desktop.sock", Mode: "rootful"},
			engineRun(t, &probes), func(string) string { return "" }, os.Getuid(), discovery)
		if err == nil {
			t.Fatal("expected a typed diagnosis for a Desktop VM evidence gap")
		}
		hostplatformtest.CheckUnsupported(t, err)
		if len(probes) != 1 {
			t.Fatalf("a failed Desktop VM proof must not probe another engine: %v", probes)
		}
	})
	t.Run("non-desktop-engine-stays-unclassified", func(t *testing.T) {
		var probes []string
		discovery := discoveryProbeTest(t, discoveryFixtureProbes(nil, nil, false, DockerDesktopVMCapacity{}, nil))
		got, err := resolveDockerEngine(t.Context(), "docker",
			DockerEngineSelection{Endpoint: "unix:///fixture/engine.sock", Mode: "rootful"},
			engineRun(t, &probes), func(string) string { return "" }, os.Getuid(), discovery)
		if err != nil {
			t.Fatalf("non-Desktop engine rejected: %v", err)
		}
		if got.DesktopVM != nil {
			t.Fatal("a non-Desktop engine must not carry a vm-isolated proof")
		}
	})
}

// capacityFixtureProbes builds the injected probe surface of the production
// capacity collector: the endpoint CLI answers with docker info JSON (MemTotal
// in bytes, as docker reports it) and the VM metadata store records the disk
// allocation in MiB.
func capacityFixtureProbes(info, store string) dockerDesktopVMProbes {
	return dockerDesktopVMProbes{
		vmStores: func() ([]string, error) { return []string{"/fixture/store.json"}, nil },
		readFile: func(string) ([]byte, error) { return []byte(store), nil },
		runCLI: func(context.Context, string, []string) ([]byte, error) {
			return []byte(info), nil
		},
		now: time.Now,
	}
}

// TestObserveDesktopVMCapacityConvertsByteEvidence verifies the production
// capacity collector against genuine evidence shapes: docker info reports
// MemTotal in bytes, so the collector converts it to MB, keeps the CPU count
// as millicores and reads the disk allocation from the VM metadata store.
func TestObserveDesktopVMCapacityConvertsByteEvidence(t *testing.T) {
	probes := capacityFixtureProbes(`{"MemTotal":8589934592,"NCPU":4}`, `{"diskSizeMiB":61440}`)
	capacity, err := observeDesktopVMCapacity(&probes)(t.Context(), "unix:///fixture/docker-desktop.sock")
	if err != nil {
		t.Fatalf("capacity collector rejected genuine byte evidence: %v", err)
	}
	if got := capacity.MemoryMB.Value; got != 8192 {
		t.Errorf("memory = %d MB, want 8192 MB converted from 8589934592 bytes", got)
	}
	if got := capacity.CPUMillis.Value; got != 4000 {
		t.Errorf("CPU = %d millicores, want 4000 from 4 CPUs", got)
	}
	if got := capacity.DiskMB.Value; got != 61440 {
		t.Errorf("disk = %d MB, want the recorded 61440 MiB", got)
	}
	if capacity.MemoryMB.Quality != hostplatform.QualityMeasured || capacity.DiskMB.Quality != hostplatform.QualityMeasured {
		t.Errorf("capacity quality = %v/%v, want measured evidence", capacity.MemoryMB.Quality, capacity.DiskMB.Quality)
	}
}

// TestObserveDesktopVMCapacityFailsClosedWithoutUsableEvidence verifies the
// collector fails closed with a typed diagnosis when the endpoint reports no
// usable memory or the VM metadata records no disk allocation.
func TestObserveDesktopVMCapacityFailsClosedWithoutUsableEvidence(t *testing.T) {
	for name, tc := range map[string]struct {
		info  string
		store string
	}{
		"zero-memory": {info: `{"MemTotal":0,"NCPU":4}`, store: `{"diskSizeMiB":61440}`},
		"no-disk":     {info: `{"MemTotal":8589934592,"NCPU":4}`, store: `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			probes := capacityFixtureProbes(tc.info, tc.store)
			_, err := observeDesktopVMCapacity(&probes)(t.Context(), "unix:///fixture/docker-desktop.sock")
			if err == nil {
				t.Fatal("expected a typed diagnosis for unusable capacity evidence")
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}
}
