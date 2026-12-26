package gatewayacceptance

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/runtime"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// runtimeCLI wraps the container runtime CLI with the engine endpoint the
// resolved provider actually addresses. The Docker provider pins --host to
// the selected engine (Rootless Docker where the host can run it); Podman
// addresses its single per-user engine directly.
type runtimeCLI struct {
	name    string
	hostArg []string
}

func newRuntimeCLI(t *testing.T, runtimeName string, compose runtimecontract.RuntimeProvider) runtimeCLI {
	t.Helper()
	cli := runtimeCLI{name: runtimeName}
	if runtimeName == string(runtimecontract.ProviderDocker) {
		if engine := runtime.DockerEngineForProvider(compose); engine != nil && strings.TrimSpace(engine.Endpoint) != "" {
			cli.hostArg = []string{"--host", engine.Endpoint}
		}
	}
	return cli
}

func (c runtimeCLI) run(ctx context.Context, args ...string) (string, error) {
	return runCmd(ctx, c.name, append(append([]string{}, c.hostArg...), args...)...)
}

// TestServiceAccessHTTPGatewayAcceptance is the native integration witness for
// the shared managed-provider HTTP gateway. It verifies real container runtime
// security properties of the rendered shared gateway: nonroot UID/GID
// 65534:65534, read-only rootfs, effective capability set, no-new-privileges,
// loopback-only publication, and upstream invisibility — plus the genuine
// mTLS enforcement of the rendered Caddyfile (a valid client certificate is
// proxied to the upstream, a missing or untrusted client certificate is
// refused at the TLS handshake), the atomic Caddyfile/certificate reload of
// the running gateway through Caddy --watch, and the shared internal network
// that connects the gateway with its upstream.
//
// Per confirmed follow-up task for card 0429-066:
//   - Uses serviceaccess.EnsureHTTPGateway + HTTPGatewayComposeService to render
//   - Runs via internal/testsupport/runtimeprovider respecting BASEHARBOR_TEST_RUNTIME
//   - Gateway and upstream share one internal network; the gateway reaches its
//     upstream through that network only
//   - The gateway port is published through PublishedPortEnv on 127.0.0.1 only
//   - Real mTLS requests: valid client certificate -> 200 upstream-ok;
//     missing/untrusted client certificate -> handshake refusal
//   - The upstream is never directly reachable from the host
//   - Atomic Caddyfile/certificate reload of the running gateway (--watch)
func TestServiceAccessHTTPGatewayAcceptance(t *testing.T) {
	if os.Getenv("BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("set BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE=1 to run real gateway acceptance")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	// Resolve the container runtime via the canonical test runtime provider.
	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect Compose runtime: %v", err)
	}
	runtimeName := string(compose.Kind())
	cli := newRuntimeCLI(t, runtimeName, compose)

	// Unique names keep concurrent runs and retained resources apart.
	suffix := randomToken(t)
	gatewayProject := "gateway-acceptance-gw-" + suffix
	upstreamProject := "gateway-acceptance-up-" + suffix
	networkName := "gateway-acceptance-net-" + suffix
	networkKey := "gateway-acceptance-net"
	const publishedPortEnv = "GATEWAY_ACCEPTANCE_HOST_PORT"

	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create state directory: %v", err)
	}

	// Issue test certificates via the canonical service issuer.
	issuer := serviceissuer.New(t)

	policy := serviceaccess.Policy{
		AuthenticationRequired: true,
		Authentication:         serviceaccess.AuthenticationMTLS,
		TLSRequired:            true,
		PKISource:              serviceaccess.PKIManagedLocal,
		ServerName:             "gateway-acceptance.test",
		Environment:            "test",
		Provider:               "gateway-acceptance",
	}
	hostPort := freeLoopbackPort(t)
	spec := serviceaccess.HTTPGatewaySpec{
		ServiceName:      "gateway-acceptance",
		Upstream:         "http://upstream.test:9443",
		ContainerPort:    8443,
		RequireClient:    true,
		PublishedPortEnv: publishedPortEnv,
		Networks:         []string{networkKey},
		CertificateNames: []string{"upstream.test"},
	}
	files, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, policy, stateDir, spec)
	if err != nil {
		t.Fatalf("ensure HTTP gateway: %v", err)
	}
	if strings.TrimSpace(files.Material.ClientCertificate) == "" || strings.TrimSpace(files.Material.ClientKey) == "" {
		t.Fatalf("the managed mTLS reconciliation must enroll a client identity, got %+v", files.Material)
	}

	// Render the gateway compose service. The shared network is created by the
	// upstream project and referenced here as external.
	composeService := serviceaccess.HTTPGatewayComposeService(files, spec)
	gatewayDir := filepath.Join(stateDir, "gateway")
	if err := os.MkdirAll(gatewayDir, 0o700); err != nil {
		t.Fatalf("create gateway directory: %v", err)
	}
	gatewayComposeFile := filepath.Join(gatewayDir, "compose.yaml")
	gatewayCompose := fmt.Sprintf("services:\n%s\nnetworks:\n  %s:\n    external: true\n    name: %s\n",
		composeService, networkKey, networkName)
	if err := os.WriteFile(gatewayComposeFile, []byte(gatewayCompose), 0o600); err != nil {
		t.Fatalf("write gateway compose file: %v", err)
	}
	gatewayEnvFile := filepath.Join(gatewayDir, "runtime.env")
	if err := os.WriteFile(gatewayEnvFile, []byte(publishedPortEnv+"="+strconv.Itoa(hostPort)+"\n"), 0o600); err != nil {
		t.Fatalf("write gateway env file: %v", err)
	}

	// The upstream serves the shared internal network. It is deliberately not
	// published to the host and carries the upstream.test alias the gateway
	// proxy targets.
	upstreamDir := filepath.Join(stateDir, "upstream")
	if err := os.MkdirAll(upstreamDir, 0o700); err != nil {
		t.Fatalf("create upstream directory: %v", err)
	}
	upstreamComposeFile := filepath.Join(upstreamDir, "compose.yaml")
	upstreamCompose := fmt.Sprintf(`services:
  upstream:
    image: %s
    user: "65534:65534"
    read_only: true
    cap_drop: ["ALL"]
    security_opt: ["no-new-privileges:true"]
    tmpfs:
      - /tmp:rw,noexec,nosuid,nodev
      - /data:rw,noexec,nosuid,nodev,mode=1777
      - /run/baseharbor:rw,exec,nosuid,nodev,mode=1777
    entrypoint: ["/bin/sh", "-ec"]
    command:
      - |
        cat > /data/Caddyfile <<'EOF'
        :9443 {
          respond "upstream-ok"
        }
        EOF
        # The image binary carries the cap_net_bind_service file capability;
        # executing it under cap_drop ALL plus no-new-privileges fails with
        # EPERM, so run the capability-free copy on the exec tmpfs,
        # mirroring the gateway renderer.
        cat /usr/bin/caddy > /run/baseharbor/caddy
        chmod 0755 /run/baseharbor/caddy
        exec /run/baseharbor/caddy run --config /data/Caddyfile --adapter caddyfile
    networks:
      default:
        aliases:
          - upstream.test
networks:
  default:
    name: %s
`, serviceaccess.GatewayImage, networkName)
	if err := os.WriteFile(upstreamComposeFile, []byte(upstreamCompose), 0o600); err != nil {
		t.Fatalf("write upstream compose file: %v", err)
	}
	upstreamEnvFile := filepath.Join(upstreamDir, "runtime.env")
	if err := os.WriteFile(upstreamEnvFile, nil, 0o600); err != nil {
		t.Fatalf("write upstream env file: %v", err)
	}

	// Deploy the upstream first: it creates the shared internal network the
	// gateway joins as an external network.
	upstreamCtx, upstreamCancel := context.WithTimeout(ctx, 2*time.Minute)
	if err := compose.UpProject(upstreamCtx, upstreamProject, upstreamComposeFile, upstreamEnvFile); err != nil {
		upstreamCancel()
		t.Fatalf("deploy upstream: %v", err)
	}
	upstreamCancel()
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		_ = compose.DestroyProject(cleanupCtx, upstreamProject, upstreamComposeFile, upstreamEnvFile)
	})

	// Deploy the gateway through the rendered compose service.
	gatewayCtx, gatewayCancel := context.WithTimeout(ctx, 2*time.Minute)
	if err := compose.UpProject(gatewayCtx, gatewayProject, gatewayComposeFile, gatewayEnvFile); err != nil {
		gatewayCancel()
		t.Fatalf("deploy gateway: %v", err)
	}
	gatewayCancel()
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		_ = compose.DestroyProject(cleanupCtx, gatewayProject, gatewayComposeFile, gatewayEnvFile)
	})

	// The gateway publishes the port on the host loopback, but Caddy enforces
	// strict SNI-Host alignment whenever client authentication is configured:
	// the HTTP Host must match the certificate name. Reach the publication
	// under the managed server name and map the dial target to the loopback
	// publication, mirroring the product's managedGatewayDialContext pattern.
	gatewayURL := fmt.Sprintf("https://%s:%d/", files.Material.ServerName, hostPort)
	validClient := gatewayClient(t, files.Material, true)
	gatewayRoots := trustPool(t, files.Material.CA)

	// Wait until the gateway serves the proxied upstream through real mTLS.
	if err := waitForGateway(ctx, validClient, gatewayURL, "upstream-ok", 2*time.Minute); err != nil {
		dumpStackLogs(t, ctx, compose, gatewayProject, gatewayComposeFile, gatewayEnvFile)
		dumpStackLogs(t, ctx, compose, upstreamProject, upstreamComposeFile, upstreamEnvFile)
		t.Fatalf("gateway did not serve %q: %v", "upstream-ok", err)
	}

	t.Run("runs as nonroot user 65534:65534", func(t *testing.T) {
		container := containerFor(t, ctx, cli, gatewayProject, spec.ServiceName)
		if got := strings.TrimSpace(mustRun(t, ctx, cli, "inspect", container, "--format", "{{.Config.User}}")); got != "65534:65534" {
			t.Errorf("expected Config.User 65534:65534, got: %q", got)
		}
		idOutput := execIn(t, ctx, cli, container, "id")
		if !strings.Contains(idOutput, "uid=65534") || !strings.Contains(idOutput, "gid=65534") {
			t.Errorf("expected live uid=65534 gid=65534, got: %s", idOutput)
		}
	})

	t.Run("rootfs is read-only", func(t *testing.T) {
		container := containerFor(t, ctx, cli, gatewayProject, spec.ServiceName)
		if got := strings.TrimSpace(mustRun(t, ctx, cli, "inspect", container, "--format", "{{.HostConfig.ReadonlyRootfs}}")); got != "true" {
			t.Errorf("expected read-only rootfs, got: %q", got)
		}
		// Live proof: the gateway cannot write to its root filesystem.
		if output, err := cli.run(ctx, "exec", container, "/bin/sh", "-c", "touch /ro-probe"); err == nil {
			t.Errorf("write to the read-only rootfs must fail, got success: %s", output)
		}
	})

	t.Run("capabilities are dropped", func(t *testing.T) {
		container := containerFor(t, ctx, cli, gatewayProject, spec.ServiceName)
		capDrop := strings.TrimSpace(mustRun(t, ctx, cli, "inspect", container, "--format", "{{.HostConfig.CapDrop}}"))
		if capDrop == "[]" || capDrop == "<nil>" || capDrop == "" {
			t.Errorf("expected a dropped capability set, got: %q", capDrop)
		}
		capAdd := strings.TrimSpace(mustRun(t, ctx, cli, "inspect", container, "--format", "{{.HostConfig.CapAdd}}"))
		if capAdd != "[]" && capAdd != "<nil>" && capAdd != "" {
			t.Errorf("expected no capabilities added on port 8443, got: %q", capAdd)
		}
		// Read the live Caddy process status inside the Linux container.
		const caddyCapabilities = `awk '
FNR == 1 { caddy = ($1 == "Name:" && $2 == "caddy") }
caddy && $1 == "CapEff:" { seen = 1; if ($2 !~ /^0+$/) nonzero = 1 }
END { exit (!seen || nonzero) }
' /proc/[0-9]*/status`
		if output, err := cli.run(ctx, "exec", container, "sh", "-ec", caddyCapabilities); err != nil {
			t.Errorf("Caddy must be running with zero effective capabilities: %v\n%s", err, output)
		}
	})

	t.Run("no-new-privileges is set", func(t *testing.T) {
		container := containerFor(t, ctx, cli, gatewayProject, spec.ServiceName)
		securityOpt := strings.TrimSpace(mustRun(t, ctx, cli, "inspect", container, "--format", "{{.HostConfig.SecurityOpt}}"))
		if !strings.Contains(securityOpt, "no-new-privileges") {
			t.Errorf("expected no-new-privileges, got: %q", securityOpt)
		}
	})

	t.Run("gateway publishes only the loopback endpoint", func(t *testing.T) {
		container := containerFor(t, ctx, cli, gatewayProject, spec.ServiceName)
		output := strings.TrimSpace(mustRun(t, ctx, cli, "inspect", container, "--format", "{{json .HostConfig.PortBindings}}"))
		var bindings map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		}
		if err := json.Unmarshal([]byte(output), &bindings); err != nil {
			t.Fatalf("parse port bindings %q: %v", output, err)
		}
		published, ok := bindings["8443/tcp"]
		if !ok || len(published) != 1 {
			t.Fatalf("expected exactly one 8443/tcp publication, got: %s", output)
		}
		if published[0].HostIP != "127.0.0.1" || published[0].HostPort != strconv.Itoa(hostPort) {
			t.Errorf("gateway port must be published on 127.0.0.1:%d only, got: %s", hostPort, output)
		}
		for port := range bindings {
			if port != "8443/tcp" {
				t.Errorf("unexpected additional publication %q: %s", port, output)
			}
		}
	})

	t.Run("mTLS accepts a valid client certificate", func(t *testing.T) {
		response, err := validClient.Get(gatewayURL)
		if err != nil {
			t.Fatalf("mTLS request with the enrolled client certificate: %v", err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
		if err != nil {
			t.Fatalf("read gateway response: %v", err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("mTLS request status = %d, want 200", response.StatusCode)
		}
		if got := strings.TrimSpace(string(body)); got != "upstream-ok" {
			t.Fatalf("mTLS request body = %q, want %q", got, "upstream-ok")
		}
	})

	t.Run("mTLS refuses a missing client certificate", func(t *testing.T) {
		anonymous := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
					RootCAs:    gatewayRoots,
					ServerName: files.Material.ServerName,
				},
				TLSHandshakeTimeout: 5 * time.Second,
				DialContext:         gatewayDialContext(files.Material.ServerName),
			},
			Timeout: 10 * time.Second,
		}
		response, err := anonymous.Get(gatewayURL)
		if err == nil {
			response.Body.Close()
			t.Fatalf("anonymous request must be refused at the TLS handshake, got status %d", response.StatusCode)
		}
	})

	t.Run("mTLS refuses an untrusted client certificate", func(t *testing.T) {
		untrusted := untrustedClientIdentity(t)
		client := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					MinVersion:   tls.VersionTLS12,
					RootCAs:      gatewayRoots,
					ServerName:   files.Material.ServerName,
					Certificates: []tls.Certificate{untrusted},
				},
				TLSHandshakeTimeout: 5 * time.Second,
				DialContext:         gatewayDialContext(files.Material.ServerName),
			},
			Timeout: 10 * time.Second,
		}
		response, err := client.Get(gatewayURL)
		if err == nil {
			response.Body.Close()
			t.Fatalf("request with an untrusted client certificate must be refused, got status %d", response.StatusCode)
		}
	})

	t.Run("upstream is not directly reachable", func(t *testing.T) {
		// The upstream lives only on the shared internal network; nothing
		// publishes it to the host loopback.
		conn, err := net.DialTimeout("tcp", "127.0.0.1:9443", 2*time.Second)
		if err == nil {
			conn.Close()
			t.Fatal("upstream port 9443 must not be reachable from the host")
		}
		// The gateway project publishes no upstream port either.
		ports := mustRun(t, ctx, cli, "ps", "--filter",
			"label=com.docker.compose.project="+gatewayProject, "--format", "{{.Ports}}")
		if strings.Contains(ports, ":9443->") {
			t.Errorf("upstream port 9443 must not be exposed to the host in the gateway project: %s", ports)
		}
	})

	t.Run("atomic Caddyfile reload through --watch", func(t *testing.T) {
		reloaded := `{
  auto_https disable_redirects
}

:` + strconv.Itoa(spec.ContainerPort) + ` {
  tls /certs/server.pem /certs/server-key.pem {
    client_auth {
      mode require_and_verify
      trust_pool file {
        pem_file /certs/ca.pem
      }
    }
  }
  respond "reloaded"
}
`
		// Replace the managed Caddyfile atomically (temporary file + rename,
		// the writeAtomic semantics the renderer guarantees). The running
		// gateway must pick the replacement up through Caddy --watch.
		if err := atomicWriteFile(files.Caddyfile, []byte(reloaded), 0o644); err != nil {
			t.Fatalf("atomically replace the Caddyfile: %v", err)
		}
		if err := waitForGateway(ctx, validClient, gatewayURL, "reloaded", 60*time.Second); err != nil {
			t.Fatal(err)
		}
		// The reloaded configuration must keep enforcing mTLS.
		anonymous := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
					RootCAs:    gatewayRoots,
					ServerName: files.Material.ServerName,
				},
				TLSHandshakeTimeout: 5 * time.Second,
				DialContext:         gatewayDialContext(files.Material.ServerName),
			},
			Timeout: 10 * time.Second,
		}
		if response, err := anonymous.Get(gatewayURL); err == nil {
			response.Body.Close()
			t.Fatalf("reloaded gateway must still refuse anonymous callers, got status %d", response.StatusCode)
		}
	})

	t.Run("atomic certificate reload through --watch", func(t *testing.T) {
		address := fmt.Sprintf("127.0.0.1:%d", hostPort)
		before := dialPeerSerial(t, address, gatewayRoots, files.Material.ServerName)
		if before == "" {
			t.Fatal("gateway must serve a certificate before the rotation")
		}
		// Rotate the issuer and reconcile again: the managed path mints a new
		// server/client identity and re-projects the runtime material
		// atomically. The running gateway must reload the new certificate
		// through Caddy --watch.
		issuer.Rotate(t)
		rotated, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, policy, stateDir, spec)
		if err != nil {
			t.Fatalf("reconcile the rotated gateway material: %v", err)
		}
		rotatedRoots := trustPool(t, rotated.Material.CA)
		deadline := time.Now().Add(60 * time.Second)
		after := ""
		for time.Now().Before(deadline) {
			after = dialPeerSerial(t, address, rotatedRoots, rotated.Material.ServerName)
			if after != "" && after != before {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("context before the certificate reload completed: %v", ctx.Err())
			case <-time.After(500 * time.Millisecond):
			}
		}
		if after == "" || after == before {
			t.Fatalf("gateway must serve the rotated certificate (before %s, after %q)", before, after)
		}
		// The rotated identity still serves the proxied upstream under mTLS.
		rotatedClient := gatewayClient(t, rotated.Material, true)
		if err := waitForGateway(ctx, rotatedClient, gatewayURL, "upstream-ok", 60*time.Second); err != nil {
			t.Fatal(err)
		}
	})
}

// containerFor resolves the running container of a Compose service through
// the Compose project/service labels both realizations carry.
func containerFor(t *testing.T, ctx context.Context, cli runtimeCLI, project, service string) string {
	t.Helper()
	output := mustRun(t, ctx, cli, "ps", "--filter",
		"label=com.docker.compose.project="+project,
		"--filter", "label=com.docker.compose.service="+service,
		"--format", "{{.Names}}")
	name := strings.TrimSpace(output)
	if name == "" {
		// Diagnose: show what the runtime actually sees for this project.
		all := mustRun(t, ctx, cli, "ps", "-a", "--filter",
			"label=com.docker.compose.project="+project,
			"--format", "{{.Names}} | {{.Label \"com.docker.compose.service\"}} | {{.State}}")
		t.Logf("diagnostics: containers of project %q:\n%s", project, all)
		t.Fatalf("no running container found for project %q service %q", project, service)
	}
	return strings.Fields(name)[0]
}

// mustRun executes a runtime CLI command and fails the test on error.
func mustRun(t *testing.T, ctx context.Context, cli runtimeCLI, args ...string) string {
	t.Helper()
	output, err := cli.run(ctx, args...)
	if err != nil {
		t.Fatalf("exec %s %v: %v\n%s", cli.name, args, err, output)
	}
	return output
}

// runCmd executes a runtime CLI command, returning combined output and error
// without failing the test.
func runCmd(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	combined := strings.TrimSpace(stdout.String() + " " + stderr.String())
	return combined, err
}

// execIn runs a command inside the gateway container.
func execIn(t *testing.T, ctx context.Context, cli runtimeCLI, container string, args ...string) string {
	t.Helper()
	output, err := cli.run(ctx, append([]string{"exec", container}, args...)...)
	if err != nil {
		t.Fatalf("exec %s in %s: %v\n%s", args, container, err, output)
	}
	return output
}

// gatewayDialContext maps the managed server name to the host loopback
// publication while the TLS ServerName and the HTTP Host keep the
// certificate name, mirroring the product's managedGatewayDialContext
// pattern. Caddy enforces strict SNI-Host alignment whenever client
// authentication is configured, so the request Host must match the
// certificate even though the TCP target is the loopback publication.
func gatewayDialContext(serverName string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if host, port, err := net.SplitHostPort(address); err == nil && host == serverName {
			address = net.JoinHostPort("127.0.0.1", port)
		}
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		return dialer.DialContext(ctx, network, address)
	}
}

// gatewayClient builds a verified mTLS client for the published gateway
// endpoint under the managed server name.
func gatewayClient(t *testing.T, material serviceaccess.TLSMaterial, requireClient bool) *http.Client {
	t.Helper()
	config := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    trustPool(t, material.CA),
		ServerName: material.ServerName,
	}
	if requireClient {
		cert, err := tls.LoadX509KeyPair(material.ClientCertificate, material.ClientKey)
		if err != nil {
			t.Fatalf("load the enrolled client certificate: %v", err)
		}
		config.Certificates = []tls.Certificate{cert}
	}
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     config,
			TLSHandshakeTimeout: 5 * time.Second,
			DialContext:         gatewayDialContext(material.ServerName),
		},
		Timeout: 10 * time.Second,
	}
}

// trustPool builds a root pool from the projected trust bundle.
func trustPool(t *testing.T, caFile string) *x509.CertPool {
	t.Helper()
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatalf("read service trust bundle: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("service trust bundle contains no certificates")
	}
	return roots
}

// waitForGateway polls the mTLS endpoint until it serves the expected body.
func waitForGateway(ctx context.Context, client *http.Client, url, wantBody string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	last := "no request yet"
	for time.Now().Before(deadline) {
		response, err := client.Get(url)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
			response.Body.Close()
			if readErr == nil {
				last = fmt.Sprintf("status=%d body=%q", response.StatusCode, strings.TrimSpace(string(body)))
				if response.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == wantBody {
					return nil
				}
			} else {
				last = readErr.Error()
			}
		} else {
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("context expired while waiting for the gateway: %w (last: %s)", ctx.Err(), last)
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("gateway did not serve %q within %s (last: %s)", wantBody, timeout, last)
}

// dumpStackLogs records the runtime status and recent logs of a project for
// failure diagnosis.
func dumpStackLogs(t *testing.T, ctx context.Context, compose interface {
	StatusProject(context.Context, string, string, string) (string, error)
	LogsProject(context.Context, string, string, string, ...string) (string, error)
}, project, composeFile, envFile string) {
	t.Helper()
	status, statusErr := compose.StatusProject(ctx, project, composeFile, envFile)
	logs, logsErr := compose.LogsProject(ctx, project, composeFile, envFile)
	t.Logf("diagnostics %s status (%v):\n%s", project, statusErr, status)
	t.Logf("diagnostics %s logs (%v):\n%s", project, logsErr, logs)
}

// dialPeerSerial reads the serial of the certificate the endpoint serves.
func dialPeerSerial(t *testing.T, address string, roots *x509.CertPool, serverName string) string {
	t.Helper()
	conn, err := tls.Dial("tcp", address, &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: serverName,
	})
	if err != nil {
		return ""
	}
	defer conn.Close()
	peer := conn.ConnectionState().PeerCertificates
	if len(peer) == 0 {
		return ""
	}
	return peer[0].SerialNumber.String()
}

// atomicWriteFile replaces path atomically (temporary file + rename), the
// write semantics the managed renderer guarantees for Caddyfile and
// certificate material.
func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// freeLoopbackPort reserves an unused host loopback port for the publication.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a loopback port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("release the loopback port: %v", err)
	}
	return port
}

// randomToken builds a short lowercase-hex uniqueness suffix.
func randomToken(t *testing.T) string {
	t.Helper()
	buffer := make([]byte, 6)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("generate a unique suffix: %v", err)
	}
	return fmt.Sprintf("%x", buffer)
}

// untrustedClientIdentity mints a client certificate chain under a CA the
// gateway does not trust, for the negative mTLS witness.
func untrustedClientIdentity(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the untrusted CA key: %v", err)
	}
	now := time.Now().UTC()
	serial := func() *big.Int {
		value, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if err != nil {
			t.Fatalf("generate a serial: %v", err)
		}
		return value
	}()
	caTemplate := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Untrusted Gateway Acceptance CA"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create the untrusted CA: %v", err)
	}
	clientTemplate := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "untrusted-gateway-client"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, clientTemplate, caTemplate, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create the untrusted client certificate: %v", err)
	}
	return tls.Certificate{
		Certificate: [][]byte{clientDER, caDER},
		PrivateKey:  key,
	}
}
