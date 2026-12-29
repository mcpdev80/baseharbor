package logs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/logs"
	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestLokiHARuntimeFailoverAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_LOKI_HA_ACCEPTANCE") != "1" {
		t.Skip("Loki HA acceptance requires BASEHARBOR_LOKI_HA_ACCEPTANCE=1")
	}
	runLokiHARuntimeAcceptance(t, false)
}

func TestLokiComponentOverrideRuntimeAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_PROVIDER_TOPOLOGY_ACCEPTANCE") != "1" {
		t.Skip("isolated component topology acceptance is not enabled")
	}
	runLokiHARuntimeAcceptance(t, true)
}

// This is a separate narrow retained-owner native journey; it does not repeat
// the existing member-loss and credential-rotation acceptance matrix.
func TestLokiSharedHAUnregisterRetainsProtectedSiblingInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_LOKI_HA_ACCEPTANCE") != "1" {
		t.Skip("Loki HA acceptance requires BASEHARBOR_LOKI_HA_ACCEPTANCE=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
	defer cancel()
	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	namespace := "loki-ha-unregister"
	t.Setenv("BASEHARBOR_STATE_DIR", dataDir)
	t.Setenv(application.LogsEnabledEnv, "true")
	t.Setenv(application.ProviderScopeEnv(capability.ProviderLoki), "shared")
	manifest := func(name string) application.Manifest {
		m := application.WithLogsCollection(application.New(name, "test", false, false, false), "application")
		m.HA = true
		return m
	}
	departing, sibling := manifest("loki-departing"), manifest("loki-sibling")
	issuer := serviceissuer.New(t)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := objectstorage.DestroySharedProviderAt(cleanup, runtime, dataDir, namespace); err != nil {
			t.Errorf("owned retained test storage cleanup: %v", err)
		}
	}()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := logs.DestroyProviderAt(cleanup, runtime, dataDir, namespace, sibling); err != nil {
			t.Errorf("owned retained test Loki cleanup: %v", err)
		}
	}()
	for _, m := range []application.Manifest{departing, sibling} {
		driver := logs.NewDriverAt(runtime, m, issuer, dataDir, namespace)
		resource := capability.Resource{Application: m.Name, Kind: capability.Logs, Name: "api", Provider: capability.ProviderLoki}
		binding := capability.Binding{Resource: resource, Workload: "service/api", Logs: &capability.LogsBinding{Direction: "collect", Format: "syslog-rfc5424", Service: "api"}}
		if err := driver.Preflight(ctx, resource, binding); err != nil {
			t.Fatal(err)
		}
		if err := driver.Provision(ctx, resource, binding); err != nil {
			t.Fatalf("provision retained owner %s: %v", m.Name, err)
		}
		if err := driver.Bind(ctx, resource, binding); err != nil {
			t.Fatal(err)
		}
	}
	registration, err := logs.ApplicationRegistrationAt(dataDir, namespace, sibling)
	if err != nil {
		t.Fatal(err)
	}
	project := application.WorkloadProjectNameForNamespace(sibling, namespace)
	workdir := t.TempDir()
	composeFile, envFile := filepath.Join(workdir, "compose.yaml"), filepath.Join(workdir, "runtime.env")
	workload := fmt.Sprintf(`services:
  api:
    image: docker.io/library/busybox:1.37
    command: ["sh", "-c", "echo baseharbor-loki-sibling-before > /tmp/marker; while true; do cat /tmp/marker; sleep 1; done"]
    logging:
      driver: syslog
      options:
        syslog-address: "tcp://127.0.0.1:%d"
        syslog-format: rfc5424
        tag: "api"
`, registration.SyslogPort)
	if runtime.LogCollectionMode() == bhruntime.LogCollectionJournald {
		workload = `services:
  api:
    image: docker.io/library/busybox:1.37
    command: ["sh", "-c", "echo baseharbor-loki-sibling-before > /tmp/marker; while true; do cat /tmp/marker; sleep 1; done"]
    logging:
      driver: journald
`
	}
	if err := os.WriteFile(composeFile, []byte(workload), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := runtime.DestroyProject(cleanup, project, composeFile, envFile); err != nil {
			t.Errorf("owned retained workload cleanup: %v", err)
		}
	}()
	if err := runtime.UpProject(ctx, project, composeFile, envFile); err != nil {
		t.Fatal(err)
	}
	placement, err := logs.PlacementForAt(dataDir, namespace, sibling)
	if err != nil {
		t.Fatal(err)
	}
	files, err := logs.ExistingProviderFilesAt(dataDir, namespace, sibling)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := logs.ProviderEndpoint(files)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := serviceaccess.Resolve(sibling.Environment, "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		t.Fatal(err)
	}
	waitRetainedLokiLine(t, ctx, client, endpoint, policy.ServerName, sibling, "baseharbor-loki-sibling-before")
	beforeIDs := retainedLokiNativeMemberIDs(t, ctx, runtime, placement.Project)
	beforeEnv := mustReadLokiPKIFile(t, files.Env)
	beforeMemberCA := mustReadLokiPKIFile(t, filepath.Join(files.Dir, "members", "server", "ca.pem"))
	// The departing app's newer single intent is not authority to replace
	// the retained shared HA provider's actual existing storage or members.
	departing.HA = false
	if err := logs.UnregisterApplicationAt(ctx, runtime, issuer, dataDir, namespace, departing); err != nil {
		t.Fatal(err)
	}
	afterRegistration, err := logs.ApplicationRegistrationAt(dataDir, namespace, sibling)
	if err != nil || afterRegistration != registration {
		t.Fatalf("retained registration changed: %v", err)
	}
	if registered, err := logs.ApplicationRegisteredAt(dataDir, namespace, departing); err != nil || registered {
		t.Fatalf("departing registration retained: %v", err)
	}
	if current, err := logs.ProviderEndpoint(files); err != nil || current != endpoint {
		t.Fatalf("retained endpoint changed: %v", err)
	}
	if !bytes.Equal(beforeEnv, mustReadLokiPKIFile(t, files.Env)) || !bytes.Equal(beforeMemberCA, mustReadLokiPKIFile(t, filepath.Join(files.Dir, "members", "server", "ca.pem"))) {
		t.Fatal("retained provider configuration or private trust changed")
	}
	if afterIDs := retainedLokiNativeMemberIDs(t, ctx, runtime, placement.Project); !maps.Equal(beforeIDs, afterIDs) {
		t.Fatal("unregister replaced retained native Loki/S3 members")
	}
	if output, err := runtime.ExecProject(ctx, project, composeFile, envFile, "api", "sh", "-c", "echo baseharbor-loki-sibling-after > /tmp/marker"); err != nil {
		t.Fatalf("emit retained sibling line: %v %s", err, output)
	}
	waitRetainedLokiLine(t, ctx, client, endpoint, policy.ServerName, sibling, "baseharbor-loki-sibling-after")
	t.Log("actual retained sibling: departing owner removed; same live Loki/S3 member IDs, endpoint, provider environment and private CA; authorized query sees newly emitted sibling line")
}

func retainedLokiNativeMemberIDs(t *testing.T, ctx context.Context, runtime runtimecontract.RuntimeProvider, project string) map[string]string {
	t.Helper()
	inventory, err := runtime.ListRuntimeContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	members := map[string]string{}
	for _, item := range inventory {
		if item.Project != project || !(item.Service == "loki-1" || item.Service == "loki-2" || item.Service == "loki-3" || strings.HasPrefix(item.Service, "seaweedfs-node-")) {
			continue
		}
		if !item.Running || item.ID == "" || members[item.Service] != "" {
			t.Fatalf("retained native member not uniquely running: %s", item.Service)
		}
		members[item.Service] = item.ID
	}
	if members["loki-1"] == "" || members["loki-2"] == "" || members["loki-3"] == "" || len(members) != 6 {
		t.Fatalf("retained HA Loki/S3 member inventory incomplete: %d", len(members))
	}
	return members
}

func waitRetainedLokiLine(t *testing.T, ctx context.Context, client *http.Client, endpoint, serverName string, m application.Manifest, marker string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	query := fmt.Sprintf(`{baseharbor_application=%q,baseharbor_environment=%q,baseharbor_service="api"} |= %q`, m.Name, m.Environment, marker)
	for {
		now := time.Now()
		values := url.Values{"query": {query}, "start": {strconv.FormatInt(now.Add(-10*time.Minute).UnixNano(), 10)}, "end": {strconv.FormatInt(now.UnixNano(), 10)}, "limit": {"10"}}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/loki/api/v1/query_range?"+values.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = serverName
		response, err := client.Do(request)
		if err == nil {
			var payload struct {
				Status string `json:"status"`
				Data   struct {
					Result []struct {
						Values [][]string `json:"values"`
					} `json:"result"`
				} `json:"data"`
			}
			decodeErr := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK && decodeErr == nil && payload.Status == "success" {
				for _, stream := range payload.Data.Result {
					for _, value := range stream.Values {
						if len(value) == 2 && strings.Contains(value[1], marker) {
							return
						}
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("actual retained sibling marker %s not received: %v", marker, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func runLokiHARuntimeAcceptance(t *testing.T, componentOverride bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
	defer cancel()

	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	namespace := "loki-ha-acceptance"
	if componentOverride {
		namespace += "-component"
	}
	t.Setenv(application.LogsEnabledEnv, "true")

	m := application.WithLogsCollection(application.New("loki-ha-ci", "test", false, false, false), "application")
	m.HA = true
	if componentOverride {
		yes, no := true, false
		m.HA = false
		m.Availability = map[string]availability.Override{"logs": {HA: &yes}, "object_storage": {HA: &no}}
	}
	issuer := serviceissuer.New(t)
	driver := logs.NewDriverAt(runtime, m, issuer, dataDir, namespace)
	resource := capability.Resource{Application: m.Name, Kind: capability.Logs, Name: "api", Provider: capability.ProviderLoki}
	binding := capability.Binding{
		Resource: resource,
		Workload: "service/api",
		Logs:     &capability.LogsBinding{Direction: "collect", Format: "syslog-rfc5424", Service: "api"},
	}
	if err := driver.Preflight(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	// Register only this isolated fixture's cleanup before provision: even a
	// partially provisioned HA provider can leave owned storage/member state.
	// The LIFO order retains S3 until Loki has stopped, on both HA routes.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := objectstorage.DestroySharedProviderAt(cleanup, runtime, dataDir, namespace); err != nil {
			t.Errorf("owned object-storage destroy: %v", err)
		}
	}()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := logs.DestroyProviderAt(cleanup, runtime, dataDir, namespace, m); err != nil {
			t.Errorf("owned Loki HA destroy: %v", err)
		}
	}()
	if err := driver.Provision(ctx, resource, binding); err != nil {
		t.Fatalf("provision Loki HA: %v", err)
	}
	if componentOverride {
		inventory, err := runtime.ListRuntimeContainers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		nodes := 0
		for _, c := range inventory {
			if c.Project == bhruntime.SharedProjectName(namespace) && c.Running && strings.HasPrefix(c.Service, "seaweedfs-node-") {
				nodes++
			}
		}
		if nodes != 1 {
			t.Fatalf("Loki component HA implicitly enabled object-storage HA: native data members=%d, want 1", nodes)
		}
	}
	if err := driver.Bind(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}

	registration, err := logs.ApplicationRegistrationAt(dataDir, namespace, m)
	if err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	composeFile := filepath.Join(workdir, "compose.yaml")
	envFile := filepath.Join(workdir, "runtime.env")
	project := application.WorkloadProjectNameForNamespace(m, namespace)
	yaml := strings.ReplaceAll(`services:
  api:
    image: busybox:1.37
    command: ["sh", "-c", "while true; do echo baseharbor-loki-ha-acceptance; sleep 1; done"]
    logging:
      driver: syslog
      options:
        syslog-address: "tcp://127.0.0.1:PORT"
        syslog-format: rfc5424
        tag: "api"
`, "PORT", fmt.Sprint(registration.SyslogPort))
	if runtime.LogCollectionMode() == bhruntime.LogCollectionJournald {
		yaml = `services:
  api:
    image: busybox:1.37
    command: ["sh", "-c", "while true; do echo baseharbor-loki-ha-acceptance; sleep 1; done"]
    logging:
      driver: journald
`
	}
	if err := os.WriteFile(composeFile, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runtime.UpProject(ctx, project, composeFile, envFile); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = runtime.DestroyProject(context.Background(), project, composeFile, envFile)
	}()

	files, err := logs.ExistingProviderFilesAt(dataDir, namespace, m)
	if err != nil {
		t.Fatal(err)
	}
	placement, err := logs.PlacementForAt(dataDir, namespace, m)
	if err != nil {
		t.Fatal(err)
	}
	env := readLokiHAEnv(t, files.Env)
	diagnose := func() string {
		diagnosticCtx, diagnosticCancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer diagnosticCancel()
		detail := runtime.DiagnosticsProject(diagnosticCtx, placement.Project, files.Compose, files.Env)
		metrics, metricsErr := runtime.ExecProject(
			diagnosticCtx,
			placement.Project,
			files.Compose,
			files.Env,
			"alloy",
			"/bin/bash",
			"-lc",
			"exec 3<>/dev/tcp/127.0.0.1/12345; printf 'GET /metrics HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3; cat <&3",
		)
		if metricsErr != nil {
			return detail + "\nalloy metrics: " + metricsErr.Error()
		}
		var relevant []string
		for _, line := range strings.Split(metrics, "\n") {
			if strings.Contains(line, "loki_source_") || strings.Contains(line, "loki_write_") {
				relevant = append(relevant, line)
			}
		}
		if len(relevant) > 0 {
			detail += "\nalloy metrics:\n" + strings.Join(relevant, "\n")
		}
		return detail
	}

	emitProbes := func() {
		if runtime.LogCollectionMode() == bhruntime.LogCollectionJournald {
			if output, err := runtime.ExecProject(ctx, project, composeFile, envFile, "api", "sh", "-c",
				"echo baseharbor-loki-ha-probe > /proc/1/fd/1"); err != nil {
				t.Fatalf("emit Loki HA journal probe: %v\n%s", err, output)
			}
			return
		}
		emitLokiHAProbes(t, registration.SyslogPort)
	}

	emitProbes()
	waitLokiHA(t, ctx, driver, resource, binding, diagnose)
	assertLokiHAForeignStoragePeerDenied(t, ctx, runtime, dataDir, namespace, placement, m, files)
	if err := runtime.StopProjectFilesSelected(ctx, placement.Project, files.Dir, env, []string{"loki-2"}, files.Compose); err != nil {
		t.Fatalf("stop Loki member: %v", err)
	}
	emitProbes()
	waitLokiHA(t, ctx, driver, resource, binding, diagnose)
	if err := runtime.UpProjectFilesSelected(ctx, placement.Project, files.Dir, env, []string{"loki-2"}, files.Compose); err != nil {
		t.Fatalf("restart Loki member: %v", err)
	}
	emitProbes()
	waitLokiHA(t, ctx, driver, resource, binding, diagnose)

	if err := driver.RotateStorageCredentials(ctx); err != nil {
		t.Fatalf("rotate Loki platform-storage credentials: %v", err)
	}
	emitProbes()
	waitLokiHA(t, ctx, driver, resource, binding, diagnose)

	accessPolicy, err := serviceaccess.Resolve(m.Environment, "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	accessDir := filepath.Join(files.Dir, "service-access", "pki")
	oldMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
	if err != nil {
		t.Fatal(err)
	}
	oldCA := mustReadLokiPKIFile(t, oldMaterial.CA)
	oldClientCert := mustReadLokiPKIFile(t, oldMaterial.ClientCertificate)
	oldClientKey := mustReadLokiPKIFile(t, oldMaterial.ClientKey)

	issuer.Rotate(t)
	if err := driver.RotateAccessPKI(ctx); err != nil {
		t.Fatalf("rotate Loki access PKI: %v", err)
	}
	emitProbes()
	waitLokiHA(t, ctx, driver, resource, binding, diagnose)

	newMaterial, err := serviceaccess.ExistingTLSMaterial(accessPolicy, accessDir)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := logs.ProviderEndpoint(files)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := serviceaccess.NewHTTPClientForPolicy(newMaterial, accessPolicy)
	if err != nil {
		t.Fatal(err)
	}
	assertLokiConsumerAdminDenied(t, ctx, consumer, endpoint, accessPolicy.ServerName)
	assertLokiRetiredMaterialRejected(t, ctx, accessPolicy, endpoint, newMaterial, oldCA, nil, nil, "retired CA")
	assertLokiRetiredMaterialRejected(t, ctx, accessPolicy, endpoint, newMaterial, nil, oldClientCert, oldClientKey, "retired client certificate")
}

// An ordinary, separate project on the public object-storage network must not
// reach the Loki members' direct HTTP listener. Check both name resolution and
// actual member IPs, not just generated Compose text or absence of host ports.
// A successful TCP handshake to the legitimate S3 gateway is the positive
// control for the same peer, network, engine and probe program; the existing
// HA journey separately proves authorized S3-backed Loki continuity/rotation.
func assertLokiHAForeignStoragePeerDenied(t *testing.T, ctx context.Context, runtime runtimecontract.RuntimeProvider, dataDir, namespace string, placement logs.Placement, owner application.Manifest, files logs.ProviderFiles) {
	t.Helper()
	storage, err := objectstorage.ExistingProviderFilesAt(dataDir, namespace)
	if err != nil {
		t.Fatal(err)
	}
	foreign := application.New("loki-foreign-storage-peer", "test", false, false, false)
	project := application.WorkloadProjectNameForNamespace(foreign, namespace)
	workdir := t.TempDir()
	composeFile, envFile := filepath.Join(workdir, "compose.yaml"), filepath.Join(workdir, "runtime.env")
	// This disposable foreign peer intentionally has the legitimate public
	// consumer certificate but never a member client or private issuer key.
	// The same public identity must be denied at each direct member address.
	policy, err := serviceaccess.Resolve(owner.Environment, "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	outer, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		t.Fatal(err)
	}
	storageCA, err := objectstorage.ServiceTrustBundle(storage)
	if err != nil {
		t.Fatal(err)
	}
	peerTLS := filepath.Join(workdir, "peer-tls")
	if err := os.Mkdir(peerTLS, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"member-ca.pem": filepath.Join(files.Dir, "members", "server", "ca.pem"), "storage-ca.pem": storageCA, "consumer.pem": outer.ClientCertificate, "consumer-key.pem": outer.ClientKey} {
		if err := os.WriteFile(filepath.Join(peerTLS, name), mustReadLokiPKIFile(t, path), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	yaml := fmt.Sprintf(`services:
  peer:
    image: %q
    user: "65534:65534"
    read_only: true
    cap_drop: ["ALL"]
    security_opt: ["no-new-privileges:true"]
    entrypoint: ["/bin/sh", "-c"]
    command: ["while true; do sleep 60; done"]
    volumes:
      - ./peer-tls:/run/peer-tls:ro
    networks: [storage-peer]
networks:
  storage-peer:
    external: true
    name: %q
`, serviceaccess.GatewayImage, storage.Network)
	if err := os.WriteFile(composeFile, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := runtime.DestroyProject(cleanup, project, composeFile, envFile); err != nil {
			t.Errorf("owned storage-peer cleanup: %v", err)
		}
	}()
	if err := runtime.UpProject(ctx, project, composeFile, envFile); err != nil {
		t.Fatal(err)
	}
	inventory, err := runtime.ListRuntimeContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var peerID string
	members := make(map[string]string)
	for _, item := range inventory {
		if item.Project == project && item.Service == "peer" && item.Running {
			if peerID != "" {
				t.Fatal("ambiguous foreign storage peer")
			}
			peerID = item.ID
		}
		if item.Project == placement.Project && item.Running && (item.Service == "loki-1" || item.Service == "loki-2" || item.Service == "loki-3") {
			if members[item.Service] != "" {
				t.Fatalf("ambiguous Loki member %s", item.Service)
			}
			members[item.Service] = item.ID
		}
	}
	if peerID == "" || len(members) != 3 {
		t.Fatalf("foreign peer/member inventory incomplete: peer=%t members=%d", peerID != "", len(members))
	}
	peerNetworks, err := runtime.ContainerNetworks(ctx, peerID)
	if err != nil || len(peerNetworks) != 1 || peerNetworks[0] != storage.Network {
		t.Fatalf("foreign peer must join only public storage network: %v (%v)", peerNetworks, err)
	}
	// A real authenticated-server TLS response from the S3 gateway is the
	// positive control for the same peer and engine. This peer intentionally
	// has no S3 credentials; existing HA ingestion/rotation exercises the
	// provider's actual authorized bucket operations independently.
	storageProbe := runLokiNativeCurl(t, ctx, runtime, project, composeFile, envFile, "peer", "--cacert", "/run/peer-tls/storage-ca.pem", "https://seaweedfs:8443/")
	if storageProbe.exit != 0 || storageProbe.http < 200 || storageProbe.http >= 500 {
		t.Fatalf("foreign storage peer cannot reach verified S3 gateway: exit=%d HTTP=%d", storageProbe.exit, storageProbe.http)
	}

	// The same real foreign project cannot cross the managed source-owner
	// boundary. The source descriptor must be valid; a generic validation
	// error would not prove the ownership denial before any raw Loki query.
	foreignSource := observability.SignalSource{
		ID: "foreign-storage-peer-provider-logs", Kind: observability.SignalLogs,
		Provider: capability.ProviderSeaweedFS, Class: observability.SourceApplicationProvider,
		Scope: capability.ScopeApplication, OwnerApplication: foreign.Name,
		Target: observability.RuntimeTarget(project, "peer"), Protocol: "stdout-stderr",
	}
	if err := foreignSource.Validate(); err != nil {
		t.Fatalf("invalid foreign fixture source: %v", err)
	}
	if err := logs.VerifyProviderSourcesAt(ctx, owner, []observability.SignalSource{foreignSource}, dataDir, namespace); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("belongs to application %q, want %q", foreign.Name, owner.Name)) {
		t.Fatalf("foreign source must be denied by scoped provider ownership policy before query: %v", err)
	}
	t.Log("actual foreign project source denied by managed owner policy before raw Loki query")

	for _, name := range []string{"loki-1", "loki-2", "loki-3"} {
		id := members[name]
		networks, err := runtime.ContainerNetworks(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(networks) != 2 || !containsLokiNetwork(networks, placement.Network) || !containsLokiNetwork(networks, storage.Network+"-internal") || containsLokiNetwork(networks, storage.Network) {
			t.Fatalf("Loki member %s has unexpected native network membership: %v", name, networks)
		}
		// The protected gateway must reach this exact member with its private
		// client, while even its own public consumer client cannot bypass it.
		assertLokiMemberAccessDenied(t, ctx, runtime, placement, files, name)
		for _, ip := range lokiMemberIPs(t, ctx, runtime, id, networks) {
			host := ip
			if strings.Contains(ip, ":") {
				host = "[" + ip + "]"
			}
			resolve := "loki-member:3100:" + host
			base := []string{"--cacert", "/run/peer-tls/member-ca.pem", "--resolve", resolve}
			anonymous := runLokiNativeCurl(t, ctx, runtime, project, composeFile, envFile, "peer", append(append([]string{}, base...), "https://loki-member:3100/config")...)
			public := runLokiNativeCurl(t, ctx, runtime, project, composeFile, envFile, "peer", append(append([]string{}, base...), "--cert", "/run/peer-tls/consumer.pem", "--key", "/run/peer-tls/consumer-key.pem", "https://loki-member:3100/config")...)
			for _, result := range []lokiNativeCurlResult{anonymous, public} {
				if !result.clientRejected() && !result.networkDenied() {
					t.Fatalf("foreign storage peer direct Loki %s member %s not refused: exit=%d HTTP=%d connected=%g", runtime.Kind(), name, result.exit, result.http, result.connect)
				}
			}
		}
	}
	t.Log("actual foreign project: verified S3 gateway reachable; all three members reject direct anonymous and public consumer access over every live member IP")
}

// Only status and bounded transport diagnostics are recorded, never a provider
// admin response body. Distinguish a client certificate alert from connectivity
// failure and from a TLS server trust error.
type lokiNativeCurlResult struct {
	exit, http int
	connect    float64
	diagnostic string
}

func runLokiNativeCurl(t *testing.T, ctx context.Context, runtime runtimecontract.RuntimeProvider, project, compose, env, service string, args ...string) lokiNativeCurlResult {
	t.Helper()
	const probe = `curl --noproxy '*' --connect-timeout 2 --max-time 5 --silent --show-error --output /dev/null --write-out '\nBH_HTTP=%{http_code}\nBH_CONNECT=%{time_connect}\n' "$@" 2>&1; rc=$?; printf 'BH_EXIT=%s\n' "$rc"`
	argv := append([]string{"sh", "-c", probe, "probe"}, args...)
	output, err := runtime.ExecProject(ctx, project, compose, env, service, argv...)
	if err != nil {
		t.Fatalf("native Loki probe did not execute: %v", err)
	}
	result := lokiNativeCurlResult{exit: -1, http: -1, connect: -1}
	for _, line := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(line, "BH_HTTP="):
			result.http, err = strconv.Atoi(strings.TrimPrefix(line, "BH_HTTP="))
		case strings.HasPrefix(line, "BH_EXIT="):
			result.exit, err = strconv.Atoi(strings.TrimPrefix(line, "BH_EXIT="))
		case strings.HasPrefix(line, "BH_CONNECT="):
			result.connect, err = strconv.ParseFloat(strings.TrimPrefix(line, "BH_CONNECT="), 64)
		default:
			result.diagnostic += " " + strings.ToLower(line)
		}
		if err != nil {
			t.Fatalf("invalid native Loki probe status: %v", err)
		}
	}
	if result.exit < 0 || result.http < 0 || result.connect < 0 {
		t.Fatal("native Loki probe returned no complete status")
	}
	return result
}

func (r lokiNativeCurlResult) clientRejected() bool {
	if r.http != 0 || (r.exit != 35 && r.exit != 56) {
		return false
	}
	for _, token := range []string{"certificate required", "unknown ca", "unknown certificate authority", "bad certificate", "certificate unknown"} {
		if strings.Contains(r.diagnostic, token) {
			return true
		}
	}
	return false
}

func (r lokiNativeCurlResult) networkDenied() bool {
	return r.http == 0 && r.connect == 0 && (r.exit == 7 || r.exit == 28)
}

func assertLokiMemberAccessDenied(t *testing.T, ctx context.Context, runtime runtimecontract.RuntimeProvider, placement logs.Placement, files logs.ProviderFiles, member string) {
	t.Helper()
	gateway := "loki-access"
	if placement.Scope == capability.ScopeApplication {
		gateway = "baseharbor-internal-loki-access"
	}
	url := "https://" + member + ":3100"
	probe := func(args ...string) lokiNativeCurlResult {
		return runLokiNativeCurl(t, ctx, runtime, placement.Project, files.Compose, files.Env, gateway, args...)
	}
	private := probe("--cacert", "/upstream/ca.pem", "--cert", "/upstream/client-cert.pem", "--key", "/upstream/client-key.pem", url+"/ready")
	if private.exit != 0 || private.http != http.StatusOK {
		t.Fatalf("authorized private gateway cannot verify member %s: exit=%d HTTP=%d", member, private.exit, private.http)
	}
	anonymous := probe("--cacert", "/upstream/ca.pem", url+"/config")
	public := probe("--cacert", "/upstream/ca.pem", "--cert", "/certs/client-cert.pem", "--key", "/certs/client-key.pem", url+"/config")
	for label, result := range map[string]lokiNativeCurlResult{"anonymous": anonymous, "public consumer certificate": public} {
		if !result.clientRejected() {
			t.Fatalf("direct %s to verified member %s did not get client authentication refusal: exit=%d HTTP=%d (%s)", label, member, result.exit, result.http, result.diagnostic)
		}
	}
	plain := probe("http://" + member + ":3100/config")
	if plain.exit != 0 || plain.http != http.StatusBadRequest {
		t.Fatalf("direct plaintext member %s did not reject HTTP: exit=%d HTTP=%d", member, plain.exit, plain.http)
	}
	t.Logf("actual member %s: private gateway mTLS ready; plaintext, missing certificate and valid public consumer certificate rejected", member)
}

func containsLokiNetwork(networks []string, name string) bool {
	for _, n := range networks {
		if n == name {
			return true
		}
	}
	return false
}

func lokiMemberIPs(t *testing.T, ctx context.Context, runtime runtimecontract.RuntimeProvider, id string, networks []string) []string {
	t.Helper()
	// Match the selected engine and its existing isolated-store semantics.
	engine := string(runtime.Kind())
	if engine != "docker" && engine != "podman" {
		t.Fatalf("unexpected native engine %q", engine)
	}
	cmd := exec.CommandContext(ctx, engine, "container", "inspect", "--format", "{{json .NetworkSettings.Networks}}", id)
	if engine == "podman" {
		cmd.Env = []string{}
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") && !strings.HasPrefix(entry, "XDG_DATA_HOME=") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
	}
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("inspect exact Loki member network addresses: %v", err)
	}
	var addresses map[string]struct{ IPAddress, GlobalIPv6Address string }
	if err := json.Unmarshal(raw, &addresses); err != nil {
		t.Fatal(err)
	}
	if len(addresses) != len(networks) {
		t.Fatal("Loki member network address inventory incomplete")
	}
	var result []string
	for _, name := range networks {
		address, found := addresses[name]
		if !found || net.ParseIP(address.IPAddress) == nil {
			t.Fatalf("Loki member has no verified IPv4 address on %s", name)
		}
		result = append(result, address.IPAddress)
		if address.GlobalIPv6Address != "" {
			if net.ParseIP(address.GlobalIPv6Address) == nil {
				t.Fatal("invalid Loki member IPv6 address")
			}
			result = append(result, address.GlobalIPv6Address)
		}
	}
	return result
}

func mustReadLokiPKIFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertLokiRetiredMaterialRejected(t *testing.T, ctx context.Context, policy serviceaccess.Policy, endpoint string, current serviceaccess.TLSMaterial, oldCA, oldClientCert, oldClientKey []byte, label string) {
	t.Helper()
	dir := t.TempDir()
	material := current
	if oldCA != nil {
		material.CA = filepath.Join(dir, "old-ca.pem")
		if err := os.WriteFile(material.CA, oldCA, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if oldClientCert != nil {
		material.ClientCertificate = filepath.Join(dir, "old-client.pem")
		material.ClientKey = filepath.Join(dir, "old-client-key.pem")
		if err := os.WriteFile(material.ClientCertificate, oldClientCert, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(material.ClientKey, oldClientKey, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		t.Fatal(err)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/loki/api/v1/status/buildinfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("%s still authenticates/validates the rotated Loki endpoint", label)
	}
}

func emitLokiHAProbes(t *testing.T, port int) {
	t.Helper()
	for i := 0; i < 5; i++ {
		emitLokiHAProbe(t, port)
		time.Sleep(250 * time.Millisecond)
	}
}

func emitLokiHAProbe(t *testing.T, port int) {
	t.Helper()
	conn, err := net.DialTimeout("udp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("connect to Alloy syslog ingress: %v", err)
	}
	defer conn.Close()
	message := fmt.Sprintf(
		"<14>1 %s localhost api - - - baseharbor-loki-ha-probe\n",
		time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
	)
	if _, err := conn.Write([]byte(message)); err != nil {
		t.Fatalf("write Alloy syslog ingress probe: %v", err)
	}
}

func waitLokiHA(t *testing.T, ctx context.Context, driver interface {
	Verify(context.Context, capability.Resource, capability.Binding) error
}, resource capability.Resource, binding capability.Binding, diagnose func() string) {
	t.Helper()
	deadline := time.Now().Add(75 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		if last = driver.Verify(ctx, resource, binding); last == nil {
			return
		}
		time.Sleep(time.Second)
	}
	detail := ""
	if diagnose != nil {
		detail = strings.TrimSpace(diagnose())
	}
	if detail != "" {
		t.Fatalf("stable Loki endpoint lost ingestion/query continuity: %v\n%s", last, detail)
	}
	t.Fatalf("stable Loki endpoint lost ingestion/query continuity: %v", last)
}

func readLokiHAEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("invalid Loki env line %q", line)
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return values
}
