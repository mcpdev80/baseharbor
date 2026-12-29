package logs

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestLokiHARenderUsesProcessTrustStoreForSeaweedFS(t *testing.T) {
	cfg := lokiHAConfig()
	if strings.Contains(cfg, "tls_ca_path") {
		t.Fatalf("Loki HA config contains unsupported aws.http_config tls_ca_path:\n%s", cfg)
	}

	placement := Placement{
		Scope:      capability.ScopeShared,
		Project:    "bh-test-shared",
		Network:    "bh-test-logs",
		LokiVolume: "bh-test-loki",
	}
	access := serviceaccess.HTTPGatewayFiles{
		Caddyfile: "./service-access/Caddyfile",
		Material: serviceaccess.TLSMaterial{
			CA:                "./service-access/runtime/ca.pem",
			ServerCertificate: "./service-access/runtime/server.pem",
			ServerKey:         "./service-access/runtime/server-key.pem",
		},
	}
	compose := providerComposeYAMLForModeAndAccess(
		placement,
		nil,
		bhruntime.LogCollectionSyslog,
		access,
		0,
		"bh-test-object-storage",
	)
	for _, want := range []string{
		"SSL_CERT_FILE: /run/baseharbor/object-storage/ca.pem",
		"./object-storage-ca.pem:/run/baseharbor/object-storage/ca.pem:ro",
		"loki-1:",
		"loki-2:",
		"loki-3:",
	} {
		if !strings.Contains(compose, want) {
			t.Fatalf("Loki HA compose missing %q:\n%s", want, compose)
		}
	}
}

func TestSyslogComposeDoesNotReceivePodmanJournalGroup(t *testing.T) {
	compose := providerComposeYAMLForModeAndAccess(
		Placement{Scope: capability.ScopeShared, Project: "bh-test-shared", Network: "bh-test-logs", LokiVolume: "bh-test-loki"},
		nil,
		bhruntime.LogCollectionSyslog,
		serviceaccess.HTTPGatewayFiles{Caddyfile: "./service-access/Caddyfile"},
		journalGroupMapping{HostGID: "999"},
	)
	if strings.Contains(compose, "group_add:") || strings.Contains(compose, "x-baseharbor-podman-gid-map") {
		t.Fatalf("syslog Compose path must not acquire Podman journal group access:\n%s", compose)
	}
}

func TestLokiHACompactorAvoidsUnsupportedHorizontalGRPCWiring(t *testing.T) {
	cfg := lokiHAConfig()
	for _, forbidden := range []string{
		"compactor_grpc_address:",
		"horizontal_scaling_mode:",
		"worker_config:",
		"delete_request_store:",
		"retention_enabled: true",
	} {
		if strings.Contains(cfg, forbidden) {
			t.Fatalf("Loki HA config contains unsupported compactor setting %q:\n%s", forbidden, cfg)
		}
	}
	if !strings.Contains(cfg, "retention_enabled: false") {
		t.Fatalf("Loki HA config must explicitly keep retention disabled until a supported compactor topology is realized:\n%s", cfg)
	}
}

func TestLokiHAReplicationFactorToleratesOneMemberLoss(t *testing.T) {
	cfg := lokiHAConfig()
	if !strings.Contains(cfg, "replication_factor: 2") {
		t.Fatalf("Loki HA must use replication factor 2 across 3 members so one unhealthy member remains tolerable:\n%s", cfg)
	}
	if strings.Contains(cfg, "replication_factor: 3") {
		t.Fatalf("Loki HA must not require all three members for every replicated operation:\n%s", cfg)
	}
}

func TestLokiHAIsolatesObjectStorageNetwork(t *testing.T) {
	placement := Placement{
		Scope:      capability.ScopeShared,
		Project:    "bh-test-shared",
		Network:    "bh-test-logs",
		LokiVolume: "bh-test-loki",
	}
	access := serviceaccess.HTTPGatewayFiles{
		Caddyfile: "./service-access/Caddyfile",
		Material: serviceaccess.TLSMaterial{
			CA:                "./service-access/runtime/ca.pem",
			ServerCertificate: "./service-access/runtime/server.pem",
			ServerKey:         "./service-access/runtime/server-key.pem",
		},
	}
	storageNetwork := "bh-test-object-storage"
	compose := providerComposeYAMLForModeAndAccess(
		placement,
		nil,
		bhruntime.LogCollectionSyslog,
		access,
		0,
		storageNetwork,
	)

	// Verify that Loki members attach to the internal storage network.
	if !strings.Contains(compose, "object-storage-internal:") {
		t.Errorf("Loki HA compose missing internal object storage network definition")
	}
	expectedNetworkName := fmt.Sprintf("name: %q", storageNetwork+"-internal")
	if !strings.Contains(compose, expectedNetworkName) {
		t.Errorf("Loki HA compose missing expected internal network name %s", expectedNetworkName)
	}

	// Verify that Loki members do NOT attach to the shared external object storage network.
	// The service definitions should use object-storage-internal.
	if strings.Contains(compose, "networks:\n      logs-internal: {}\n      object-storage: {}") {
		t.Errorf("Loki HA compose still contains attachment to shared object-storage network")
	}
}

func TestLokiCollectorURLAndSNIUseTheSameVerifiedGatewayHost(t *testing.T) {
	config := lokiAlloyConfigWithAccess(alloyConfig(nil))
	if !strings.Contains(config, `url = "https://`+lokiGatewayHost+`:8443/loki/api/v1/push"`) || !strings.Contains(config, `server_name = "`+lokiGatewayHost+`"`) || strings.Contains(config, "http://loki:3100") {
		t.Fatal("Loki collector URL/SNI mismatch or plaintext member fallback")
	}
}

func TestLokiMemberTrustIsSeparateFromPublicConsumerAndRotation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	issuer := serviceissuer.New(t)
	policy, err := serviceaccess.Resolve("test", "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	placement := Placement{Scope: capability.ScopeShared}
	access, err := ensureLokiGateway(ctx, issuer, policy, root, placement, true)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		value, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	memberCA := read(filepath.Join(root, "members/server/ca.pem"))
	if bytes.Equal(memberCA, read(access.Material.CA)) {
		t.Fatal("member trust reuses public consumer authority")
	}
	certPool := x509.NewCertPool()
	if !certPool.AppendCertsFromPEM(memberCA) {
		t.Fatal("invalid member CA")
	}
	verifyClient := func(path string) error {
		block, _ := pem.Decode(read(path))
		if block == nil {
			t.Fatal("invalid client cert")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		_, err = cert.Verify(x509.VerifyOptions{Roots: certPool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		return err
	}
	if err := verifyClient(filepath.Join(root, "members/gateway/client-cert.pem")); err != nil {
		t.Fatal(err)
	}
	if err := verifyClient(access.Material.ClientCertificate); err == nil {
		t.Fatal("public consumer certificate authenticates as member gateway")
	}
	for dir, want := range map[string][]string{
		"members/server":   {"ca.pem", "server-key.pem", "server.pem"},
		"members/gateway":  {"ca.pem", "client-cert.pem", "client-key.pem"},
		"collector-access": {"ca.pem", "client-cert.pem", "client-key.pem"},
	} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if !reflect.DeepEqual(names, want) {
			t.Fatalf("unexpected %s projection contents: %v", dir, names)
		}
	}
	issuer.Rotate(t)
	rotated, err := ensureLokiGateway(ctx, issuer, policy, root, placement, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(memberCA, read(filepath.Join(root, "members/server/ca.pem"))) {
		t.Fatal("public CA rotation changed private member trust")
	}
	if err := verifyClient(rotated.Material.ClientCertificate); err == nil {
		t.Fatal("rotated public consumer certificate authenticates as member gateway")
	}
	if err := os.Remove(filepath.Join(root, "members/issuer/issuer.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureLokiGateway(ctx, issuer, policy, root, placement, true); err == nil || !strings.Contains(err.Error(), "recover its private issuer") {
		t.Fatalf("lost retained private authority did not fail closed: %v", err)
	}
}
