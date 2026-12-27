package logs

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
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
