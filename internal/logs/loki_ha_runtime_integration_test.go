package logs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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
	assertLokiHAForeignStoragePeerDenied(t, ctx, runtime, dataDir, namespace, placement, m)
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
func assertLokiHAForeignStoragePeerDenied(t *testing.T, ctx context.Context, runtime runtimecontract.RuntimeProvider, dataDir, namespace string, placement logs.Placement, owner application.Manifest) {
	t.Helper()
	storage, err := objectstorage.ExistingProviderFilesAt(dataDir, namespace)
	if err != nil {
		t.Fatal(err)
	}
	foreign := application.New("loki-foreign-storage-peer", "test", false, false, false)
	project := application.WorkloadProjectNameForNamespace(foreign, namespace)
	workdir := t.TempDir()
	composeFile, envFile := filepath.Join(workdir, "compose.yaml"), filepath.Join(workdir, "runtime.env")
	yaml := fmt.Sprintf(`services:
  peer:
    image: docker.io/library/busybox:1.37
    user: "65534:65534"
    read_only: true
    cap_drop: ["ALL"]
    security_opt: ["no-new-privileges:true"]
    command: ["sh", "-c", "while true; do sleep 60; done"]
    networks: [storage-peer]
networks:
  storage-peer:
    external: true
    name: %q
`, storage.Network)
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
	// BusyBox nc executes /bin/true only after establishing the connection;
	// do not interpret an HTTP error or a post-connect read timeout as denial.
	probe := func(host, port string) bool {
		output, err := runtime.ExecProject(ctx, project, composeFile, envFile, "peer", "sh", "-c", `if nc -w 2 "$1" "$2" -e /bin/true </dev/null >/dev/null 2>&1; then echo CONNECTED; else echo REFUSED; fi`, "probe", host, port)
		if err != nil {
			t.Fatalf("storage peer TCP probe %s:%s did not execute: %v", host, port, err)
		}
		switch strings.TrimSpace(output) {
		case "CONNECTED":
			return true
		case "REFUSED":
			return false
		default:
			t.Fatalf("unexpected storage peer probe result: %q", output)
			return false
		}
	}
	if !probe("seaweedfs", "8443") {
		t.Fatal("foreign storage peer cannot reach legitimate S3 gateway; negative control invalid")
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
		if probe(name, "3100") {
			t.Fatalf("foreign storage peer can directly reach %s:3100", name)
		}
		for _, ip := range lokiMemberIPs(t, ctx, runtime, id, networks) {
			if probe(ip, "3100") {
				t.Fatalf("foreign storage peer can directly reach Loki member %s IP:3100", name)
			}
		}
	}
	t.Log("actual foreign project: public S3 gateway reachable; all three live Loki member names and IPs reject direct HTTP TCP access")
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
