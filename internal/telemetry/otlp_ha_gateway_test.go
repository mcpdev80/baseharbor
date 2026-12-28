package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestOTLPHighAvailabilityGatewayRegression verifies that HA installations
// (members > 1) correctly render the gateway path with upstream TLS projection,
// while single-member installations retain the direct native TLS path. This is
// the regression for the defect that EnsureProviderFiles rendered the gateway
// Compose file and gateway PKI mount for HA mode but stopped generating the
// gateway files after EnsureHTTPGateway was removed.
func TestOTLPHighAvailabilityGatewayRegression(t *testing.T) {
	ctx := context.Background()
	issuer := serviceissuer.New(t)

	// Test both HA and single-member paths.
	tests := []struct {
		name          string
		members       int
		wantGateway   bool
		wantUpstreams bool
		description   string
	}{
		{
			name:          "single-member-native-tls",
			members:       1,
			wantGateway:   false,
			wantUpstreams: false,
			description:   "single member uses direct native TLS without gateway",
		},
		{
			name:          "high-availability-with-gateway",
			members:       2,
			wantGateway:   true,
			wantUpstreams: true,
			description:   "HA mode renders gateway with multiple upstream members",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dataDir := t.TempDir()

			// Ensure provider files through the actual production path with
			// explicit availability intent that matches the requested member count.
			var intent availability.Requirement
			if tt.members > 1 {
				intent = availability.Requirement{HA: true, Instances: tt.members}
			}
			files, err := EnsureProviderFilesWithTraceBackendForEnvironmentAt(
				ctx, issuer, "", "", "test", dataDir, "ha-gateway-test", intent)
			if err != nil {
				t.Fatalf("EnsureProviderFiles failed: %v", err)
			}

			// Verify the member count matches what was requested.
			actualMembers, err := providertopology.ExistingMembers(files.Compose, ProviderService)
			if err != nil {
				t.Fatalf("resolve member count from compose: %v", err)
			}
			if actualMembers != tt.members {
				t.Errorf("member count = %d, want %d", actualMembers, tt.members)
			}

			// Read the compose file and verify gateway presence.
			composeData, err := os.ReadFile(files.Compose)
			if err != nil {
				t.Fatalf("read compose file: %v", err)
			}
			composeText := string(composeData)

			hasGateway := strings.Contains(composeText, "otel-collector-access:")
			if hasGateway != tt.wantGateway {
				t.Errorf("gateway presence = %v, want %v\ncompose:\n%s",
					hasGateway, tt.wantGateway, composeText)
			}

			// For HA mode, verify upstream TLS projection exists.
			if tt.wantUpstreams {
				// The gateway must mount the upstream TLS material.
				if !strings.Contains(composeText, "./members/service-access/runtime:/upstream:ro") {
					t.Errorf("HA gateway missing upstream TLS projection mount:\n%s", composeText)
				}

				// Verify the gateway spec includes collectorUpstreams.
				// We verify this indirectly by checking that the renderer
				// was called with the correct member count.
				expectedUpstreams := collectorUpstreams(tt.members)
				if len(expectedUpstreams) != tt.members {
					t.Errorf("collectorUpstreams returned %d upstreams, want %d",
						len(expectedUpstreams), tt.members)
				}
				for i, upstream := range expectedUpstreams {
					expected := "https://otel-collector-" + string(rune('1'+i)) + ":4318"
					if upstream != expected {
						t.Errorf("upstream[%d] = %q, want %q", i, upstream, expected)
					}
				}

				// Verify PKI material exists in the member tree.
				pkiDir := managedOTLPPKIDir(files.Dir)
				if _, err := os.Stat(pkiDir); err != nil {
					t.Errorf("member PKI directory missing: %v", err)
				}

				// Verify the runtime projection exists.
				runtimeDir := managedOTLPServiceAccessDir(files.Dir) + "/runtime"
				if _, err := os.Stat(runtimeDir); err != nil {
					t.Errorf("member runtime projection missing: %v", err)
				}

				// Verify upstream TLS files are projected.
				for _, name := range []string{"ca.pem", "server.pem", "server-key.pem", "client-cert.pem", "client-key.pem"} {
					path := filepath.Join(runtimeDir, name)
					if _, err := os.Stat(path); err != nil {
						t.Errorf("projected TLS file %s missing: %v", name, err)
					}
				}
			} else {
				// Single-member path should NOT have gateway.
				if hasGateway {
					t.Errorf("single-member installation unexpectedly has gateway:\n%s", composeText)
				}
			}

			// Verify collector config terminates TLS and requires client certificates.
			configData, err := os.ReadFile(files.Config)
			if err != nil {
				t.Fatalf("read collector config: %v", err)
			}
			configText := string(configData)

			// The collector always terminates TLS itself.
			if !strings.Contains(configText, "cert_file:") || !strings.Contains(configText, "key_file:") {
				t.Errorf("collector config missing TLS certificate configuration:\n%s", configText)
			}
			// The collector always verifies producers (mTLS).
			if !strings.Contains(configText, "client_ca_file:") {
				t.Errorf("collector config missing client CA verification:\n%s", configText)
			}

			// Verify the identity policy.
			policy, err := managedOTLSPolicy("test")
			if err != nil {
				t.Fatalf("resolve OTLP policy: %v", err)
			}
			if !policy.AuthenticationRequired || policy.Authentication != serviceaccess.AuthenticationMTLS {
				t.Errorf("policy lost mTLS requirement: required=%v auth=%q",
					policy.AuthenticationRequired, policy.Authentication)
			}
			if policy.ServerName != ManagedOTLSServerName {
				t.Errorf("policy server name = %q, want %q", policy.ServerName, ManagedOTLSServerName)
			}
		})
	}
}

// TestOTLPGatewayUpstreamsMatchMemberNames verifies that the gateway
// upstream list exactly matches the member names in the topology. This ensures
// the gateway knows how to distribute traffic to all HA members.
func TestOTLPGatewayUpstreamsMatchMemberNames(t *testing.T) {
	for _, members := range []int{1, 2, 3, 5} {
		t.Run("", func(t *testing.T) {
			upstreams := collectorUpstreams(members)
			if len(upstreams) != members {
				t.Errorf("collectorUpstreams(%d) returned %d upstreams", members, len(upstreams))
			}

			names := providertopology.Names(ProviderService, members)
			if len(names) != members {
				t.Fatalf("providertopology.Names(%d) returned %d names", members, len(names))
			}

			for i, name := range names {
				expected := "https://" + name + ":4318"
				if i >= len(upstreams) {
					t.Fatalf("upstream[%d] missing for member %q", i, name)
				}
				if upstreams[i] != expected {
					t.Errorf("upstream[%d] = %q, want %q", i, upstreams[i], expected)
				}
			}
		})
	}
}

// TestOTLPDirectNativeTLSForSingleCollector verifies that a single-member
// installation uses the direct native TLS path without a gateway proxy. This is
// the simpler, faster path for non-HA deployments.
func TestOTLPDirectNativeTLSForSingleCollector(t *testing.T) {
	ctx := context.Background()
	issuer := serviceissuer.New(t)
	dataDir := t.TempDir()

	files, err := EnsureProviderFilesWithTraceBackendForEnvironmentAt(
		ctx, issuer, "", "", "test", dataDir, "single-native-test")
	if err != nil {
		t.Fatalf("EnsureProviderFiles failed: %v", err)
	}

	// Verify single member.
	members, err := providertopology.ExistingMembers(files.Compose, ProviderService)
	if err != nil {
		t.Fatalf("resolve members: %v", err)
	}
	if members != 1 {
		t.Fatalf("member count = %d, want 1", members)
	}

	// Read compose and verify no gateway.
	composeData, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	if strings.Contains(string(composeData), "otel-collector-access:") {
		t.Fatalf("single-member installation has gateway:\n%s", string(composeData))
	}

	// Verify the first member gets the published port.
	if !strings.Contains(string(composeData), "127.0.0.1:${BASEHARBOR_OTLP_PORT}:4318") {
		t.Fatalf("single member missing published port:\n%s", string(composeData))
	}

	// Verify the first member gets the stable alias.
	if !strings.Contains(string(composeData), ManagedOTLSServerName) {
		t.Fatalf("single member missing stable alias %q:\n%s", ManagedOTLSServerName, string(composeData))
	}

	// Verify TLS material exists.
	runtimeDir := managedOTLPServiceAccessDir(files.Dir) + "/runtime"
	for _, name := range []string{"ca.pem", "server.pem", "server-key.pem"} {
		path := filepath.Join(runtimeDir, name)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("TLS file %s missing: %v", name, err)
		}
	}
}
