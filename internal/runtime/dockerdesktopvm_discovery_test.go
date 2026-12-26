package runtime

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// discoveryFixture controls the injected probe surface of one discovery
// observation: the settings store content, the Desktop socket stat, the
// endpoint CLI answer and the host user are each independently drivable, so
// every fact class the proof needs can be driven deterministically.
type discoveryFixture struct {
	store        *string // settings store content; nil means no store file
	storeErr     error
	socketExists bool
	info         string // docker info JSON answer; empty means the CLI fails
	infoErr      error
	hostUser     string // host user probe answer; empty means unknown ownership
	hostUserErr  error
}

// discoveryProbeTest builds the adapter over a fixture and resolves the real
// Docker Desktop socket candidate the fixture host carries.
func discoveryProbeTest(t *testing.T, fixture discoveryFixture) *DockerDesktopVMDiscovery {
	t.Helper()
	return &DockerDesktopVMDiscovery{probes: dockerDesktopVMProbes{
		desktopVMHostPaths: func() (settings, sockets []string, err error) {
			return []string{"/fixture/store.json"}, []string{"/fixture/docker-desktop.sock"}, nil
		},
		readFile: func(path string) ([]byte, error) {
			if path != "/fixture/store.json" {
				return nil, fs.ErrNotExist
			}
			if fixture.storeErr != nil {
				return nil, fixture.storeErr
			}
			if fixture.store == nil {
				return nil, fs.ErrNotExist
			}
			return []byte(*fixture.store), nil
		},
		stat: func(path string) (hostplatform.FileInfo, error) {
			if fixture.socketExists && path == "/fixture/docker-desktop.sock" {
				return hostplatform.FileInfo{Name: "docker.sock", Mode: uint32(os.ModeSocket)}, nil
			}
			return hostplatform.FileInfo{}, fs.ErrNotExist
		},
		evalSymlinks: func(path string) (string, error) { return path, nil },
		runCLI: func(context.Context, string, []string) ([]byte, error) {
			if fixture.infoErr != nil {
				return nil, fixture.infoErr
			}
			if fixture.info == "" {
				return nil, errors.New("docker info unavailable")
			}
			return []byte(fixture.info), nil
		},
		hostUser: func() (string, error) {
			if fixture.hostUserErr != nil {
				return "", fixture.hostUserErr
			}
			return fixture.hostUser, nil
		},
		now: time.Now,
	}}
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

// desktopInfoJSON is the docker info answer of a genuine Desktop VM daemon:
// the verified daemon identity, the Docker Desktop classification and usable
// memory and CPU evidence.
const desktopInfoJSON = `{"ID":"verified-daemon","OperatingSystem":"Docker Desktop","MemTotal":8589934592,"NCPU":4}`

// fullStoreJSON is a Desktop VM settings store in the real schema: the disk
// allocation and the confined file-sharing directories a genuine VM evidence
// set needs.
const fullStoreJSON = `{"DiskSizeMiB":61440,"FilesharingDirectories":["/Users","/private"]}`

// healthyFixture is the genuine Desktop VM host: Desktop socket, real-schema
// store, Desktop daemon answer and a known host user.
func healthyFixture() discoveryFixture {
	return discoveryFixture{store: strPtr(fullStoreJSON), socketExists: true, info: desktopInfoJSON, hostUser: "fixture-host-user"}
}

// strPtr is a small fixture helper for pointer-valued store strings.
func strPtr(s string) *string { return &s }

func TestMacOSDockerDesktopRejectsSharingItsAuthorityDirectory(t *testing.T) {
	home := t.TempDir()
	authority := filepath.Join(home, ".docker", "run")
	child := filepath.Join(authority, "child")
	project := filepath.Join(home, "project")
	for _, path := range []string{child, project} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(home, "authority-alias")
	if err := os.Symlink(authority, alias); err != nil {
		t.Fatal(err)
	}
	endpoint := "unix://" + filepath.Join(authority, "docker.sock")
	if !macOSDockerDesktopSharesSafe(endpoint, []string{project}) {
		t.Fatal("unrelated project root should remain available for sharing")
	}
	for _, path := range []string{home, authority, child, alias, filepath.Join(home, "unresolved")} {
		if macOSDockerDesktopSharesSafe(endpoint, []string{project, path}) {
			t.Errorf("shared authority or unresolved path %q was accepted", path)
		}
	}
}

// TestDockerDesktopVMDiscoveryNotDiscoveredWithoutDesktopEvidence verifies an
// endpoint on a host without Desktop socket match and without the daemon's
// Docker Desktop answer carries no vm-isolated claim and no failure: the
// caller operates the engine it verified.
func TestDockerDesktopVMDiscoveryNotDiscoveredWithoutDesktopEvidence(t *testing.T) {
	discovery := discoveryProbeTest(t, discoveryFixture{store: strPtr(fullStoreJSON), socketExists: false, info: `{"ID":"native-daemon","MemTotal":8589934592,"NCPU":4}`, hostUser: "fixture-host-user"})
	observation, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
	if err != nil {
		t.Fatalf("a native endpoint must not fail: %v", err)
	}
	if observation.Discovered || observation.Proof != nil {
		t.Fatalf("unexpected Desktop VM discovery: %+v", observation)
	}
}

// TestDockerDesktopVMDiscoveryNativeSocketWithStoreStaysUnclassified verifies
// the endpoint match: a native Rootless or System socket stays the engine it
// verified even when a Docker Desktop settings store sits on the host, because
// the endpoint is neither a resolved Desktop socket nor a Docker Desktop
// daemon answer.
func TestDockerDesktopVMDiscoveryNativeSocketWithStoreStaysUnclassified(t *testing.T) {
	for name, endpoint := range map[string]string{
		"rootless": "unix:///run/user/1000/docker.sock",
		"system":   "unix:///var/run/docker.sock",
	} {
		t.Run(name, func(t *testing.T) {
			engine := verifiedDiscoveryEngine()
			engine.Endpoint = endpoint
			engine.DaemonID = "native-daemon"
			// The daemon answers natively: no Docker Desktop classification, so the
			// settings store on the host cannot turn the native socket into a VM claim.
			discovery := discoveryProbeTest(t, discoveryFixture{store: strPtr(fullStoreJSON), socketExists: false, info: `{"ID":"native-daemon","MemTotal":8589934592,"NCPU":4}`, hostUser: "fixture-host-user"})
			observation, err := discovery.Observe(t.Context(), engine)
			if err != nil {
				t.Fatalf("a native engine with a settings store must not fail: %v", err)
			}
			if observation.Discovered || observation.Proof != nil {
				t.Fatal("a native engine must not carry a Desktop VM claim")
			}
		})
	}
}

// TestDockerDesktopVMDiscoveryNativeDaemonBehindDesktopSocketFailsClosed verifies the D1 classification: a Desktop socket match alone never classifies an endpoint. A native host daemon answering behind a matched Desktop socket, with a Desktop settings store on the host, is not a Docker Desktop VM: the discovery fails closed with the docker.desktop.vm.isolated diagnosis instead of adopting the socket path or the host daemon's physical MemTotal as a VM claim.
func TestDockerDesktopVMDiscoveryNativeDaemonBehindDesktopSocketFailsClosed(t *testing.T) {
	// The Desktop socket matches and the host carries a Desktop settings store,
	// but the daemon behind the socket answers natively: no Docker Desktop
	// classification, so the endpoint must not become a Desktop VM.
	fixture := healthyFixture()
	fixture.info = `{"ID":"verified-daemon","OperatingSystem":"Linux","MemTotal":8589934592,"NCPU":4}`
	discovery := discoveryProbeTest(t, fixture)
	_, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
	if err == nil {
		t.Fatal("a native host daemon behind a Desktop socket must not be adopted as a Desktop VM")
	}
	hostplatformtest.CheckUnsupported(t, err)
	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) || unsupported.CapabilityName != "docker.desktop.vm.isolated" {
		t.Fatalf("want the docker.desktop.vm.isolated diagnosis, got %v", err)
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
			discovery := discoveryProbeTest(t, healthyFixture())
			_, err := discovery.Observe(t.Context(), engine)
			if err == nil {
				t.Fatal("expected a typed diagnosis for an unverified endpoint")
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}
}

// TestDockerDesktopVMDiscoveryStoreGapFailsClosed verifies an existing but
// unreadable or unparseable Docker Desktop settings store is an evidence gap on
// a Desktop host and fails closed with a typed diagnosis.
func TestDockerDesktopVMDiscoveryStoreGapFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		store    *string
		storeErr error
	}{
		"unreadable":  {store: strPtr(fullStoreJSON), storeErr: errors.New("permission denied")},
		"unparseable": {store: strPtr("not-json")},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := healthyFixture()
			fixture.store, fixture.storeErr = tc.store, tc.storeErr
			discovery := discoveryProbeTest(t, fixture)
			_, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
			if err == nil {
				t.Fatal("expected a typed diagnosis for an unreadable settings store")
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}
}

// TestDockerDesktopVMDiscoveryVerifiedHostObservesProof verifies a genuine
// Desktop VM host: the discovery observes the real-schema settings, the Desktop
// socket match, the endpoint probe identity and fresh capacity through the
// injected probes and yields the verified proof for the endpoint's own daemon
// identity.
func TestDockerDesktopVMDiscoveryVerifiedHostObservesProof(t *testing.T) {
	discovery := discoveryProbeTest(t, healthyFixture())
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
	// The single endpoint probe answer converts to the effective capacity:
	// docker reports MemTotal in bytes and the CPU count, and the one settings
	// store read supplies the disk allocation in MiB.
	if got := observation.Proof.AvailableMemoryMB().Value; got != 8192 {
		t.Errorf("memory = %d MB, want 8192 MB converted from 8589934592 bytes", got)
	}
	if got := observation.Proof.AvailableCPUMillis().Value; got != 4000 {
		t.Errorf("CPU = %d millicores, want 4000 from 4 CPUs", got)
	}
	if got := observation.Proof.DiskAvailableMB().Value; got != 61440 {
		t.Errorf("disk = %d MB, want the recorded 61440 MiB", got)
	}
	if observation.Proof.AvailableMemoryMB().Quality != hostplatform.QualityMeasured || observation.Proof.DiskAvailableMB().Quality != hostplatform.QualityMeasured {
		t.Error("capacity quality must be measured evidence")
	}
}

// TestDockerDesktopVMDiscoveryEvidenceGapFailsClosed verifies every evidence
// gap on a discovered Desktop VM host fails closed with a typed diagnosis:
// missing store, unknown owner, unprotected or root-wide bind-mounts, an
// unmatched socket behind the Desktop answer, a missing or conflicting daemon
// identity and unusable capacity evidence. The adapter never adopts a partial
// Desktop VM.
func TestDockerDesktopVMDiscoveryEvidenceGapFailsClosed(t *testing.T) {
	for name, mutate := range map[string]func(discoveryFixture) discoveryFixture{
		"no-store": func(f discoveryFixture) discoveryFixture {
			f.store = nil
			return f
		},
		"unknown-owner": func(f discoveryFixture) discoveryFixture {
			f.hostUser = ""
			return f
		},
		"no-bindmount": func(f discoveryFixture) discoveryFixture {
			f.store = strPtr(`{"DiskSizeMiB":61440}`)
			return f
		},
		"root-filesharing": func(f discoveryFixture) discoveryFixture {
			f.store = strPtr(`{"DiskSizeMiB":61440,"FilesharingDirectories":["/"]}`)
			return f
		},
		"desktop-answer-unmatched-socket": func(f discoveryFixture) discoveryFixture {
			f.socketExists = false
			return f
		},
		"missing-identity": func(f discoveryFixture) discoveryFixture {
			f.info = `{"OperatingSystem":"Docker Desktop","MemTotal":8589934592,"NCPU":4}`
			return f
		},
		"conflicting-identity": func(f discoveryFixture) discoveryFixture {
			f.info = `{"ID":"other-daemon","OperatingSystem":"Docker Desktop","MemTotal":8589934592,"NCPU":4}`
			return f
		},
		"unusable-memory": func(f discoveryFixture) discoveryFixture {
			f.info = `{"ID":"verified-daemon","OperatingSystem":"Docker Desktop","MemTotal":524288,"NCPU":4}`
			return f
		},
		"no-disk": func(f discoveryFixture) discoveryFixture {
			f.store = strPtr(`{"FilesharingDirectories":["/Users"]}`)
			return f
		},
	} {
		t.Run(name, func(t *testing.T) {
			discovery := discoveryProbeTest(t, mutate(healthyFixture()))
			_, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
			if err == nil {
				t.Fatal("expected a typed diagnosis for the evidence gap")
			}
			hostplatformtest.CheckUnsupported(t, err)
		})
	}
}

// TestDockerDesktopVMDiscoveryEndpointProbeErrorFailsClosed verifies an
// endpoint probe failure on a Desktop host fails closed with the typed
// diagnosis instead of adopting the endpoint.
func TestDockerDesktopVMDiscoveryEndpointProbeErrorFailsClosed(t *testing.T) {
	fixture := healthyFixture()
	fixture.infoErr = errors.New("endpoint unreachable")
	discovery := discoveryProbeTest(t, fixture)
	_, err := discovery.Observe(t.Context(), verifiedDiscoveryEngine())
	if err == nil {
		t.Fatal("expected a typed diagnosis for an endpoint probe failure")
	}
	hostplatformtest.CheckUnsupported(t, err)
}

// TestNewDockerDesktopVMDiscoveryProbesRealHost verifies the production probe
// wiring against a real fixture host: a user home without Docker Desktop
// metadata discovers nothing, and the production probes are all wired.
func TestNewDockerDesktopVMDiscoveryProbesRealHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// A stand-in CLI answers the endpoint probe like a native daemon: no
	// OperatingSystem field, so the endpoint stays the engine it verified.
	cli := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\nprintf '%s' '{\"ID\":\"native-daemon\",\"MemTotal\":8589934592,\"NCPU\":4}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	discovery := NewDockerDesktopVMDiscovery(cli)
	if discovery.probes.desktopVMHostPaths == nil || discovery.probes.readFile == nil || discovery.probes.stat == nil ||
		discovery.probes.evalSymlinks == nil || discovery.probes.runCLI == nil || discovery.probes.hostUser == nil ||
		discovery.probes.now == nil {
		t.Fatal("production discovery left a probe unwired")
	}
	engine := verifiedDiscoveryEngine()
	engine.Endpoint = "unix:///run/user/1000/docker.sock"
	engine.DaemonID = "native-daemon"
	observation, err := discovery.Observe(t.Context(), engine)
	if err != nil {
		t.Fatalf("a native endpoint on a host without Desktop VM metadata must not fail: %v", err)
	}
	if observation.Discovered {
		t.Fatal("a host without Desktop VM metadata must not discover a Desktop VM")
	}
}
