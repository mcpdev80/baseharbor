package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestNewAlloyListenersUseDistinctAvailableLoopbackTCPPorts(t *testing.T) {
	root := t.TempDir()
	registrationsPath := filepath.Join(root, "registrations.json")
	envPath := filepath.Join(root, "runtime.env")
	listen := func(port int) int {
		t.Helper()
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			t.Fatalf("bind Alloy TCP port %d: %v", port, err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		return listener.Addr().(*net.TCPAddr).Port
	}
	occupied := listen(0)

	m := application.New("demo", "dev", true, false, false)
	registrations, err := reconcileRegistrationAt(registrationsPath, m, "fixture", true, occupied)
	if err != nil || len(registrations) != 1 {
		t.Fatalf("allocate application listeners: %v", err)
	}
	ports := syslogPorts(registrations)
	loki, err := persistedOrAllocatedPort(envPath, "BASEHARBOR_LOKI_PORT", ports...)
	if err != nil {
		t.Fatal(err)
	}
	ports = append(ports, loki)
	platform, err := persistedOrAllocatedPort(envPath, "BASEHARBOR_PLATFORM_PROVIDER_SYSLOG_PORT", ports...)
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range append(ports, platform) {
		listen(port)
	}

	if err := os.WriteFile(envPath, []byte(fmt.Sprintf("BASEHARBOR_LOKI_PORT=%d\nBASEHARBOR_PLATFORM_PROVIDER_SYSLOG_PORT=%d\n", loki, platform)), 0600); err != nil {
		t.Fatal(err)
	}
	retained, err := reconcileRegistrationAt(registrationsPath, m, "fixture", true, ports...)
	if err != nil || !slices.Equal(registrations, retained) {
		t.Fatalf("an existing registration changed while its listeners were live: %v", err)
	}
	retainedPlatform, err := persistedOrAllocatedPort(envPath, "BASEHARBOR_PLATFORM_PROVIDER_SYSLOG_PORT", platform)
	if err != nil || retainedPlatform != platform {
		t.Fatalf("platform listener changed from %d to %d: %v", platform, retainedPlatform, err)
	}
}

func TestApplicationRegistrationTeardownReadOnly(t *testing.T) {
	for _, mode := range []string{"absent", "own", "other", "corrupt", "incomplete"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			m := application.New("demo", "dev", true, false, false)
			p, err := PlacementForAt(root, "fixture", m)
			if err != nil {
				t.Fatal(err)
			}
			files := providerFiles(p)
			if mode != "absent" {
				if err := os.MkdirAll(files.Dir, 0700); err != nil {
					t.Fatal(err)
				}
				if mode == "incomplete" {
					if err := os.WriteFile(files.Compose, []byte("retained"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					registration := Registration{Application: "demo", Environment: "dev", SyslogPort: 15140, ProviderSyslogPort: 15141}
					if mode == "other" {
						registration.Application = "foreign"
					}
					data, err := json.Marshal([]Registration{registration})
					if err != nil {
						t.Fatal(err)
					}
					if mode == "corrupt" {
						data = []byte("invalid")
					}
					if err := os.WriteFile(files.Registrations, data, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			before, _ := os.ReadFile(files.Registrations)
			found, err := ApplicationRegisteredAt(root, "fixture", m)
			if found != (mode == "own") || (err != nil) != (mode == "corrupt" || mode == "incomplete") {
				t.Fatalf("found=%v err=%v", found, err)
			}
			after, _ := os.ReadFile(files.Registrations)
			if string(before) != string(after) {
				t.Fatal("registration mutated")
			}
			if mode == "absent" {
				if _, err := os.Stat(filepath.Dir(files.Registrations)); !os.IsNotExist(err) {
					t.Fatal("provider state materialized")
				}
			}
		})
	}
}

// Retained sibling unregister must validate complete real topology and external
// storage before any registration or provider files can be changed.
type retainedUnregisterRuntime struct{ config, up int }

func (r *retainedUnregisterRuntime) ConfigProject(context.Context, string, string, string) error {
	r.config++
	return nil
}
func (r *retainedUnregisterRuntime) UpProject(context.Context, string, string, string) error {
	r.up++
	return nil
}
func (*retainedUnregisterRuntime) StopProject(context.Context, string, string, string) error {
	return errors.New("unexpected stop")
}
func (*retainedUnregisterRuntime) DestroyProject(context.Context, string, string, string) error {
	return errors.New("unexpected destroy")
}

func TestUnregisterSharedLokiValidatesRetainedTopologyBeforeMutation(t *testing.T) {
	for _, tc := range []struct {
		name           string
		ha             bool
		corrupt        string
		missingStorage bool
		storageMembers int
	}{
		{name: "single"}, {name: "ha", ha: true}, {name: "ha-five-storage-members", ha: true, storageMembers: 5},
		{name: "single-with-orphan", corrupt: "services:\n  loki: {}\n  loki-2: {}\n"},
		{name: "ha-partial", ha: true, corrupt: "services:\n  loki-1: {}\n  loki-3: {}\n"},
		{name: "ha-mixed", ha: true, corrupt: "services:\n  loki: {}\n  loki-1: {}\n  loki-2: {}\n  loki-3: {}\n"},
		{name: "ha-storage-missing", ha: true, missingStorage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			t.Setenv("BASEHARBOR_STATE_DIR", root)
			t.Setenv(application.ProviderScopeEnv(capability.ProviderLoki), "shared")
			issuer := serviceissuer.New(t)
			a := application.WithAvailabilityOverride(application.New("departing", "test", false, false, false), "logs", &tc.ha, 0)
			b := application.WithAvailabilityOverride(application.New("retained", "test", false, false, false), "logs", &tc.ha, 0)
			var storage *objectstorage.PlatformBucket
			var storageFiles objectstorage.ProviderFiles
			if tc.ha {
				var err error
				var intent []availability.Requirement
				if tc.storageMembers > 0 {
					intent = []availability.Requirement{{HA: true, Instances: tc.storageMembers}}
				}
				storageFiles, err = objectstorage.EnsureProviderFilesAt(ctx, issuer, root, "retained-unregister", intent...)
				if err != nil {
					t.Fatal(err)
				}
				storage = &objectstorage.PlatformBucket{Network: storageFiles.Network, TrustBundle: filepath.Join(storageFiles.Dir, "service-access", "runtime", "ca.pem"), Endpoint: "https://seaweedfs:8443", Name: "fixture"}
			}
			if _, err := ensureProviderFilesForModeAt(ctx, issuer, root, "retained-unregister", a, bhruntime.LogCollectionSyslog, storage); err != nil {
				t.Fatal(err)
			}
			files, err := ensureProviderFilesForModeAt(ctx, issuer, root, "retained-unregister", b, bhruntime.LogCollectionSyslog, storage)
			if err != nil {
				t.Fatal(err)
			}
			if tc.corrupt != "" {
				if err := os.WriteFile(files.Compose, []byte(tc.corrupt), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missingStorage {
				if err := os.Remove(storageFiles.Compose); err != nil {
					t.Fatal(err)
				}
			}
			before := map[string][]byte{}
			for _, path := range []string{files.Registrations, files.Compose, files.Env, files.LokiConfig, files.AlloyConfig} {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				before[path] = data
			}
			runtime := &retainedUnregisterRuntime{}
			// The departing card's current HA intent is not authority for the
			// real retained sibling's already-materialized storage topology.
			no := false
			a = application.WithAvailabilityOverride(a, "logs", &no, 0)
			err = UnregisterApplicationAt(ctx, runtime, issuer, root, "retained-unregister", a)
			if tc.corrupt != "" || tc.missingStorage {
				if err == nil || runtime.config != 0 || runtime.up != 0 {
					t.Fatalf("invalid retained state was mutated: %v", err)
				}
				for path, original := range before {
					current, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(original, current) {
						t.Fatalf("retained file changed before rejection: %s (%v)", filepath.Base(path), err)
					}
				}
				return
			}
			if err != nil || runtime.config != 1 || runtime.up != 1 {
				t.Fatalf("valid sibling unregister: %v", err)
			}
			rows, err := readRegistrations(files.Registrations)
			if err != nil || len(rows) != 1 || rows[0].Application != b.Name {
				t.Fatalf("sibling registration not retained: %v", err)
			}
			retained, err := os.ReadFile(files.Compose)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(retained), "./members/server:/run/baseharbor/loki-member:ro") {
				t.Fatal("protected native member mount lost")
			}
			for _, name := range []string{"loki-1:", "loki-2:", "loki-3:"} {
				if strings.Contains(string(retained), "  "+name) != tc.ha {
					t.Fatal("retained topology changed")
				}
			}
			if tc.ha && !strings.Contains(string(retained), storageFiles.Network+"-internal") {
				t.Fatal("external retained storage network lost")
			}
			currentEnv, err := os.ReadFile(files.Env)
			if err != nil || !bytes.Equal(before[files.Env], currentEnv) {
				t.Fatal("retained provider environment changed")
			}
		})
	}
}
