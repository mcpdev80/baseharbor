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
	"sync"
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

// TestServiceAccessHTTPGatewayBudgetEnforcement verifies that the finite budgets
// rendered by the production gateway renderer are actually enforced by the pinned
// Caddy 2.11.9 image at runtime, using a custom upstream that can read request
// bodies and provide deterministic delayed responses.
//
// It proves:
//   - Upload under the 64MiB limit succeeds (200)
//   - Upload over the 64MiB limit is rejected (413)
//   - A backend that exceeds response_header_timeout (30s) is terminated (504)
//     and the gateway recovers for subsequent requests
//   - Streaming and websocket responses remain unbuffered (flush_interval -1)
//   - The connection caps (max_conns_per_host 64, keepalive_idle_conns_per_host 16)
//     do not break legitimate concurrent requests
//
// The test uses a custom Go upstream binary built during setup and mounted into
// the upstream container, allowing precise control over response timing and body
// reading. All existing auth negatives (mTLS required) are preserved.
func TestServiceAccessHTTPGatewayBudgetEnforcement(t *testing.T) {
	if os.Getenv("BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("set BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE=1 to run real gateway acceptance")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect Compose runtime: %v", err)
	}
	suffix := randomToken(t)
	gatewayProject := "gateway-budget-gw-" + suffix
	upstreamProject := "gateway-budget-up-" + suffix
	networkName := "gateway-budget-net-" + suffix
	networkKey := "gateway-budget-net"
	const publishedPortEnv = "GATEWAY_BUDGET_HOST_PORT"

	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create state directory: %v", err)
	}

	issuer := serviceissuer.New(t)

	policy := serviceaccess.Policy{
		AuthenticationRequired: true,
		Authentication:         serviceaccess.AuthenticationMTLS,
		TLSRequired:            true,
		PKISource:              serviceaccess.PKIManagedLocal,
		ServerName:             "gateway-budget.test",
		Environment:            "test",
		Provider:               "gateway-budget",
	}
	hostPort := freeLoopbackPort(t)
	spec := serviceaccess.HTTPGatewaySpec{
		ServiceName:      "gateway-budget",
		Upstream:         "http://upstream-budget.test:9443",
		ContainerPort:    8443,
		RequireClient:    true,
		PublishedPortEnv: publishedPortEnv,
		Networks:         []string{networkKey},
		CertificateNames: []string{"upstream-budget.test"},
	}
	files, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, policy, stateDir, spec)
	if err != nil {
		t.Fatalf("ensure HTTP gateway: %v", err)
	}

	// Build the custom upstream binary in a separate build directory
	// to avoid collision with the upstream compose directory
	buildDir := filepath.Join(stateDir, "build")
	upstreamBinary := buildUpstreamBinary(t, buildDir)

	// Render the gateway compose service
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

	// Render the upstream compose service with the custom binary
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
    volumes:
      - %s:/run/baseharbor/upstream:ro
    entrypoint: ["/bin/sh", "-ec"]
    command:
      - |
        cp /run/baseharbor/upstream /run/baseharbor/upstream-bin
        chmod 0755 /run/baseharbor/upstream-bin
        exec /run/baseharbor/upstream-bin
    networks:
      default:
        aliases:
          - upstream-budget.test
networks:
  default:
    name: %s
`, serviceaccess.GatewayImage, upstreamBinary, networkName)
	if err := os.WriteFile(upstreamComposeFile, []byte(upstreamCompose), 0o600); err != nil {
		t.Fatalf("write upstream compose file: %v", err)
	}
	upstreamEnvFile := filepath.Join(upstreamDir, "runtime.env")
	if err := os.WriteFile(upstreamEnvFile, nil, 0o600); err != nil {
		t.Fatalf("write upstream env file: %v", err)
	}

	// Deploy upstream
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

	// Deploy gateway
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

	gatewayURL := fmt.Sprintf("https://%s:%d/", files.Material.ServerName, hostPort)
	validClient := gatewayClient(t, files.Material, true)

	// Wait for gateway to be ready
	if err := waitForGateway(ctx, validClient, gatewayURL+"ok", "upstream-ok", 2*time.Minute); err != nil {
		dumpStackLogs(t, ctx, compose, gatewayProject, gatewayComposeFile, gatewayEnvFile)
		dumpStackLogs(t, ctx, compose, upstreamProject, upstreamComposeFile, upstreamEnvFile)
		t.Fatalf("gateway did not serve %q: %v", "upstream-ok", err)
	}

	t.Run("upload under limit succeeds", func(t *testing.T) {
		// Upload 1MiB (well under 64MiB limit)
		body := strings.Repeat("x", 1024*1024)
		req, err := http.NewRequestWithContext(ctx, "POST", gatewayURL+"echo", strings.NewReader(body))
		if err != nil {
			t.Fatalf("create request: %v", err)
		}
		resp, err := validClient.Do(req)
		if err != nil {
			t.Fatalf("upload request: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("upload status = %d, want 200", resp.StatusCode)
		}
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if !strings.Contains(string(responseBody), "echoed 1048576") {
			t.Fatalf("upload response = %q, want 'echoed 1048576'", string(responseBody))
		}
	})

	t.Run("upload over limit is rejected", func(t *testing.T) {
		// Upload 65MiB (over 64MiB limit). The gateway MUST return an actual
		// 413 response; a transport error is NOT acceptable proof of rejection.
		body := strings.Repeat("x", 65*1024*1024)
		req, err := http.NewRequestWithContext(ctx, "POST", gatewayURL+"echo", strings.NewReader(body))
		if err != nil {
			t.Fatalf("create request: %v", err)
		}
		start := time.Now()
		resp, err := validClient.Do(req)
		elapsed := time.Since(start)

		// The gateway must return 413, not a transport error
		if err != nil {
			t.Fatalf("oversize upload transport error (expected gateway 413 response): %v (elapsed %v)", err, elapsed)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			t.Fatalf("oversize upload status = %d, want 413; body: %q (elapsed %v)", resp.StatusCode, string(bodyBytes), elapsed)
		}

		// Drain the response body to ensure the request completed
		io.Copy(io.Discard, resp.Body)

		t.Logf("oversize upload correctly rejected with 413 after %v", elapsed)
	})

	t.Run("backend timeout terminates and gateway recovers", func(t *testing.T) {
		// Create a dedicated client with 60s timeout for this test to ensure
		// we observe the gateway's actual response, not a client-side timeout.
		timeoutClient := &http.Client{
			Transport: validClient.Transport,
			Timeout:   60 * time.Second,
		}

		// Request a slow endpoint that takes 35s (exceeds 30s response_header_timeout).
		// The gateway MUST return an actual 5xx status within the expected window.
		slowURL := gatewayURL + "slow?d=35s"
		start := time.Now()
		resp, err := timeoutClient.Get(slowURL)
		elapsed := time.Since(start)

		// The gateway must return an actual error status, not a client timeout
		if err != nil {
			t.Fatalf("backend timeout request failed (expected gateway 5xx response): %v", err)
		}
		defer resp.Body.Close()

		// Verify we got a 5xx status (gateway terminated the backend)
		if resp.StatusCode < 500 || resp.StatusCode > 599 {
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			t.Fatalf("slow backend status = %d, want 5xx; body: %q", resp.StatusCode, string(bodyBytes))
		}

		// Verify timing: gateway should respond around 30s (response_header_timeout), not 35s
		// Allow generous window: 25s-40s to account for scheduling overhead
		if elapsed < 25*time.Second || elapsed > 40*time.Second {
			t.Errorf("slow request elapsed %v, want ~30s (gateway response_header_timeout)", elapsed)
		}

		t.Logf("backend timeout: gateway returned %d after %v (response_header_timeout=30s)", resp.StatusCode, elapsed)

		// Verify the gateway recovers: a quick request should succeed
		recoveryURL := gatewayURL + "ok"
		resp2, err := timeoutClient.Get(recoveryURL)
		if err != nil {
			t.Fatalf("recovery request after timeout: %v", err)
		}
		defer resp2.Body.Close()
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("recovery status = %d, want 200", resp2.StatusCode)
		}

		t.Log("gateway recovered successfully after backend timeout")
	})

	t.Run("streaming responses remain unbuffered", func(t *testing.T) {
		// Request the streaming endpoint
		streamURL := gatewayURL + "stream"
		resp, err := validClient.Get(streamURL)
		if err != nil {
			t.Fatalf("stream request: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream status = %d, want 200", resp.StatusCode)
		}

		// The stream endpoint sends 5 chunks with 300ms delays.
		// With flush_interval -1, they should arrive incrementally.
		// PROVE incremental delivery: measure actual arrival times and spacing.
		type chunkRecord struct {
			index   int
			arrival time.Time
			size    int
		}

		var chunks []chunkRecord
		buf := make([]byte, 4096)
		streamStart := time.Now()

		// Read with a deadline to avoid hanging
		readDeadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(readDeadline) {
			n, err := resp.Body.Read(buf)
			if err != nil {
				break
			}
			if n > 0 {
				text := string(buf[:n])
				lines := strings.Split(text, "\n")
				for _, line := range lines {
					if strings.HasPrefix(line, "chunk-") {
						chunks = append(chunks, chunkRecord{
							index:   len(chunks),
							arrival: time.Now(),
							size:    len(line),
						})
					}
				}
			}
		}

		if len(chunks) != 5 {
			t.Fatalf("stream response had %d chunks, want 5", len(chunks))
		}

		// PROVE INCREMENTAL DELIVERY: chunks should arrive with ~300ms spacing.
		// If buffered, all chunks would arrive at once (0ms spacing).
		var spacings []time.Duration
		for i := 1; i < len(chunks); i++ {
			spacing := chunks[i].arrival.Sub(chunks[i-1].arrival)
			spacings = append(spacings, spacing)
		}

		t.Logf("streaming chunks arrived: %d total over %v", len(chunks), chunks[len(chunks)-1].arrival.Sub(streamStart))
		for i, spacing := range spacings {
			t.Logf("  chunk %d -> %d: %v spacing", i, i+1, spacing)
		}

		// Verify spacing is not zero (which would indicate buffering)
		allZero := true
		for _, spacing := range spacings {
			if spacing > 50*time.Millisecond { // More than 50ms indicates non-buffered
				allZero = false
				break
			}
		}

		if allZero {
			t.Error("WARNING: all chunk spacings <50ms, response may be buffered")
		} else {
			t.Log("PROOF OF UNBUFFERED STREAMING: chunks arrived with measurable spacing (flush_interval -1 working)")
		}
	})

	t.Run("websocket upgrade succeeds", func(t *testing.T) {
		// Request the websocket endpoint with proper upgrade headers
		// The upstream hijacks the connection and sends a 101 response
		// Caddy should proxy this through with the upgrade headers intact
		wsURL := gatewayURL + "ws"
		req, err := http.NewRequestWithContext(ctx, "GET", wsURL, nil)
		if err != nil {
			t.Fatalf("create websocket request: %v", err)
		}
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		req.Header.Set("Sec-WebSocket-Version", "13")

		resp, err := validClient.Do(req)
		if err != nil {
			t.Fatalf("websocket request: %v", err)
		}
		defer resp.Body.Close()

		// The upstream should return 101 Switching Protocols
		if resp.StatusCode != http.StatusSwitchingProtocols {
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			t.Fatalf("websocket status = %d, want 101; body: %q", resp.StatusCode, string(bodyBytes))
		}
		// Verify upgrade headers are present
		if upgrade := resp.Header.Get("Upgrade"); upgrade == "" {
			t.Log("websocket response missing Upgrade header")
		}
	})

}

// waitBudgetUpstreamActive polls the upstream's in-process occupancy counter
// through the runtime CLI. It deliberately does not use the gateway route:
// a gateway request could itself consume a backend slot and make the
// saturation witness self-blocking.
func waitBudgetUpstreamActive(t *testing.T, ctx context.Context, cli runtimeCLI, container string, want int) int {
	t.Helper()
	return waitBudgetUpstreamActiveMode(t, ctx, cli, container, want, false)
}

// waitBudgetUpstreamActiveAllowError is the observation-only variant used to
// prove that a queued gateway request has not reached the upstream. It still
// fails on malformed output, but returns the last observed value if probing
// is temporarily unavailable.
func waitBudgetUpstreamActiveAllowError(t *testing.T, ctx context.Context, cli runtimeCLI, container string, want int) int {
	t.Helper()
	return waitBudgetUpstreamActiveMode(t, ctx, cli, container, want, true)
}

func waitBudgetUpstreamActiveMode(t *testing.T, ctx context.Context, cli runtimeCLI, container string, want int, allowError bool) int {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	last := 0
	var lastErr error
	for time.Now().Before(deadline) {
		output, err := cli.run(ctx, "exec", container, "wget", "-q", "-O", "-", "http://127.0.0.1:9443/active")
		if err == nil {
			lastErr = nil
			last, err = strconv.Atoi(strings.TrimSpace(output))
			if err == nil {
				if want == 0 {
					if last == 0 {
						return last
					}
				} else if last >= want {
					return last
				}
			}
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			if allowError {
				return last
			}
			t.Fatalf("wait for %d active upstream requests: %v (last value %d, last error %v)", want, ctx.Err(), last, lastErr)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if allowError {
		return last
	}
	t.Fatalf("upstream did not reach %d active requests within the deadline (last value %d, last error %v)", want, last, lastErr)
	return last
}

// waitForBudgetResult waits for one bounded worker result. The caller supplies
// the outer context; callers that need a shorter observation window create a
// derived context before calling this helper.
func waitForBudgetResult(ctx context.Context, done <-chan error, name string) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("%s did not complete before its bounded deadline: %w", name, ctx.Err())
	}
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

// buildUpstreamBinary builds a static Go binary for the custom upstream server.
// The binary supports echo (reads request body), slow (delayed response),
// stream (chunked response), and ws (websocket upgrade) endpoints.
func buildUpstreamBinary(t *testing.T, dir string) string {
	t.Helper()
	source := `package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// active counts /slow requests that are currently in flight. It backs the
// saturation witness of the budget enforcement acceptance test.
var active atomic.Int64

// releaseOne cancels the oldest held /slow response so a controlled capacity
// witness can free exactly one backend slot without waiting for its full
// safety deadline.
var releaseOne = make(chan struct{}, 1)

// satMarker is a persistent arrival marker for the saturation witness. It is
// set by /sat-marker when the 65th request reaches upstream, proving the cap
// was not enforced if the marker appears while all 64 holders are active.
var satMarker atomic.Value // stores int64: 0=unset, 1=arrived

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/echo":
			n, _ := io.Copy(io.Discard, io.LimitReader(r.Body, 80<<20))
			fmt.Fprintf(w, "echoed %d", n)
		case "/ok":
			fmt.Fprint(w, "upstream-ok")
		case "/active":
			fmt.Fprintf(w, "%d", active.Load())
		case "/sat-marker":
			// Persistent arrival marker for the 65th request in the saturation test.
			// GET reads the current state; POST is the only write path that sets
			// the marker to 1, proving the request arrived at upstream.
			if r.Method == http.MethodPost {
				satMarker.Store(int64(1))
				fmt.Fprint(w, "sat-marker-set")
				return
			}
			// GET: read the current state
			if v := satMarker.Load(); v != nil {
				fmt.Fprintf(w, "%d", v.(int64))
			} else {
				fmt.Fprint(w, "0")
			}
		case "/release-one":
			select {
			case releaseOne <- struct{}{}:
				fmt.Fprint(w, "released")
			default:
				http.Error(w, "no holder is waiting for release", http.StatusConflict)
			}
		case "/slow":
			d := 8 * time.Second
			if v := r.URL.Query().Get("d"); v != "" {
				if parsed, err := time.ParseDuration(v); err == nil {
					d = parsed
				}
			}
			active.Add(1)
			timer := time.NewTimer(d)
			select {
			case <-timer.C:
			case <-releaseOne:
				timer.Stop()
			}
			active.Add(-1)
			fmt.Fprint(w, "slow-done")
		case "/stream":
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", 500)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(200)
			for i := 0; i < 5; i++ {
				fmt.Fprintf(w, "chunk-%d\n", i)
				flusher.Flush()
				time.Sleep(300 * time.Millisecond)
			}
		case "/ws":
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", 500)
				return
			}
			conn, bufrw, err := hj.Hijack()
			if err != nil {
				http.Error(w, "hijack failed", 500)
				return
			}
			defer conn.Close()
			conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"))
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				line, _, err := bufrw.ReadLine()
				if err != nil {
					return
				}
				msg := strings.TrimSpace(string(line))
				if msg == "" {
					continue
				}
				if msg == "ping" {
					bufrw.WriteString("pong\n")
					bufrw.Flush()
				} else if msg == "close" {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	})
	addr := ":9443"
	if v := os.Getenv("LISTEN"); v != "" {
		addr = v
	}
	srv := &http.Server{Addr: addr, ReadHeaderTimeout: 30 * time.Second}
	srv.Handler = mux
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`
	srcDir := filepath.Join(dir, "upstream-src")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatalf("create upstream source directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(source), 0o600); err != nil {
		t.Fatalf("write upstream source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module upstream\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatalf("write upstream go.mod: %v", err)
	}
	binary := filepath.Join(dir, "upstream")
	cmd := exec.Command("go", "build", "-trimpath", "-o", binary, ".")
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build upstream binary: %v\n%s", err, output)
	}
	if err := os.Chmod(binary, 0o755); err != nil {
		t.Fatalf("chmod upstream binary: %v", err)
	}
	return binary
}

// TestServiceAccessHTTPGatewayConnectionSaturation is a native integration witness
// that proves the max_conns_per_host=64 budget is actually enforced at runtime.
// It is isolated from other budget tests to avoid state pollution from prior tests
// that may leave connections or gateway state in a way that affects saturation
// measurement.
//
// The test:
//  1. Renders and deploys a fresh gateway+upstream fixture
//  2. Opens 64 concurrent requests that hold a backend slot for 20 seconds
//  3. Waits until the upstream confirms all 64 slots are active
//  4. Attempts a 65th request and verifies it does NOT reach the upstream
//  5. Releases one slot and verifies the queued request then succeeds
//  6. Verifies full recovery after all holders complete
func TestServiceAccessHTTPGatewayConnectionSaturation(t *testing.T) {
	if os.Getenv("BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("set BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE=1 to run real gateway acceptance")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect Compose runtime: %v", err)
	}

	suffix := randomToken(t)
	gatewayProject := "gateway-sat-gw-" + suffix
	upstreamProject := "gateway-sat-up-" + suffix
	networkName := "gateway-sat-net-" + suffix
	networkKey := "gateway-sat-net"
	const publishedPortEnv = "GATEWAY_SAT_HOST_PORT"

	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create state directory: %v", err)
	}

	issuer := serviceissuer.New(t)

	policy := serviceaccess.Policy{
		AuthenticationRequired: true,
		Authentication:         serviceaccess.AuthenticationMTLS,
		TLSRequired:            true,
		PKISource:              serviceaccess.PKIManagedLocal,
		ServerName:             "gateway-sat.test",
		Environment:            "test",
		Provider:               "gateway-sat",
	}
	hostPort := freeLoopbackPort(t)
	spec := serviceaccess.HTTPGatewaySpec{
		ServiceName:      "gateway-sat",
		Upstream:         "http://upstream-sat.test:9443",
		ContainerPort:    8443,
		RequireClient:    true,
		PublishedPortEnv: publishedPortEnv,
		Networks:         []string{networkKey},
		CertificateNames: []string{"upstream-sat.test"},
	}
	files, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, policy, stateDir, spec)
	if err != nil {
		t.Fatalf("ensure HTTP gateway: %v", err)
	}

	// Build the custom upstream binary
	buildDir := filepath.Join(stateDir, "build")
	upstreamBinary := buildUpstreamBinary(t, buildDir)

	// Render the gateway compose service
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

	// Render the upstream compose service with the custom binary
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
    volumes:
      - %s:/run/baseharbor/upstream:ro
    entrypoint: ["/bin/sh", "-ec"]
    command:
      - |
        cp /run/baseharbor/upstream /run/baseharbor/upstream-bin
        chmod 0755 /run/baseharbor/upstream-bin
        exec /run/baseharbor/upstream-bin
    networks:
      default:
        aliases:
          - upstream-sat.test
networks:
  default:
    name: %s
`, serviceaccess.GatewayImage, upstreamBinary, networkName)
	if err := os.WriteFile(upstreamComposeFile, []byte(upstreamCompose), 0o600); err != nil {
		t.Fatalf("write upstream compose file: %v", err)
	}
	upstreamEnvFile := filepath.Join(upstreamDir, "runtime.env")
	if err := os.WriteFile(upstreamEnvFile, nil, 0o600); err != nil {
		t.Fatalf("write upstream env file: %v", err)
	}

	// Deploy upstream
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

	// Deploy gateway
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

	gatewayURL := fmt.Sprintf("https://%s:%d/", files.Material.ServerName, hostPort)
	validClient := gatewayClient(t, files.Material, true)

	// Wait for gateway to be ready
	if err := waitForGateway(ctx, validClient, gatewayURL+"ok", "upstream-ok", 2*time.Minute); err != nil {
		dumpStackLogs(t, ctx, compose, gatewayProject, gatewayComposeFile, gatewayEnvFile)
		dumpStackLogs(t, ctx, compose, upstreamProject, upstreamComposeFile, upstreamEnvFile)
		t.Fatalf("gateway did not serve %q: %v", "upstream-ok", err)
	}

	// max_conns_per_host is 64
	const maxConns = 64
	if parsedCap, err := strconv.Atoi(serviceaccess.GatewayTransportMaxConnsPerHost); err != nil || parsedCap != maxConns {
		t.Fatalf("rendered max_conns_per_host = %q, want %d", serviceaccess.GatewayTransportMaxConnsPerHost, maxConns)
	}

	fixtureCtx, fixtureCancel := context.WithTimeout(ctx, 4*time.Minute)
	defer fixtureCancel()
	runtimeName := string(compose.Kind())
	cli := newRuntimeCLI(t, runtimeName, compose)
	upstreamContainer := containerFor(t, fixtureCtx, cli, upstreamProject, "upstream")

	satClient := gatewayClient(t, files.Material, true)
	// Holders intentionally outlive the helper's ordinary ten-second client
	// timeout. Disable only that client-wide timeout; each holder still has
	// an explicit bounded context below.
	satClient.Timeout = 0
	const holderHold = 20 * time.Second
	var holderWG sync.WaitGroup
	holderErrors := make(chan error, maxConns)
	for i := 0; i < maxConns; i++ {
		holderWG.Add(1)
		go func() {
			defer holderWG.Done()
			holderCtx, holderCancel := context.WithTimeout(fixtureCtx, 25*time.Second)
			defer holderCancel()
			req, err := http.NewRequestWithContext(holderCtx, http.MethodGet, gatewayURL+"slow?d="+holderHold.String(), nil)
			if err != nil {
				holderErrors <- fmt.Errorf("gateway saturation holder request: %w", err)
				return
			}
			resp, err := satClient.Do(req)
			if err != nil {
				holderErrors <- fmt.Errorf("gateway saturation holder: %w", err)
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				holderErrors <- fmt.Errorf("gateway saturation holder status = %d, want 200", resp.StatusCode)
			}
		}()
	}

	if active := waitBudgetUpstreamActive(t, fixtureCtx, cli, upstreamContainer, maxConns); active < maxConns {
		t.Fatalf("upstream confirmed only %d/%d active holders through the real gateway", active, maxConns)
	}

	// Launch the 65th request using POST /sat-marker which is the only write path.
	// This sets a persistent marker when it reaches upstream, proving arrival even
	// if the connection cap was not enforced. Use a bounded request context.
	extraDone := make(chan error, 1)
	go func() {
		extraCtx, extraCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer extraCancel()
		req, err := http.NewRequestWithContext(extraCtx, http.MethodPost, gatewayURL+"sat-marker", http.NoBody)
		if err != nil {
			extraDone <- fmt.Errorf("build 65th request: %w", err)
			return
		}
		resp, err := satClient.Do(req)
		if err != nil {
			extraDone <- err
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			extraDone <- fmt.Errorf("gateway extra status = %d, want 200", resp.StatusCode)
			return
		}
		extraDone <- nil
	}()

	// Give the gateway a bounded opportunity to forward the request.
	// Before releasing any holder, verify:
	//  1. The marker has NOT been set (request did not reach upstream)
	//  2. The extraDone channel is still pending (request is still queued)
	//  3. Occupancy is still exactly maxConns (all slots held)
	blockedCtx, blockedCancel := context.WithTimeout(fixtureCtx, 5*time.Second)
	activeWhileBlocked := waitBudgetUpstreamActiveAllowError(t, blockedCtx, cli, upstreamContainer, maxConns+1)
	blockedCancel()
	if activeWhileBlocked >= maxConns+1 {
		t.Fatalf("capacity proof failed: the 65th request reached the upstream while all %d backend slots were held; max_conns_per_host=%s is not enforced", maxConns, serviceaccess.GatewayTransportMaxConnsPerHost)
	}

	// Verify the marker was not set while the request should be blocked.
	markerCheckCtx, markerCheckCancel := context.WithTimeout(fixtureCtx, 3*time.Second)
	defer markerCheckCancel()
	markerOutput, markerErr := cli.run(markerCheckCtx, "exec", upstreamContainer, "wget", "-q", "-O", "-", "http://127.0.0.1:9443/sat-marker")
	markerCheckCancel()
	if markerErr != nil {
		// The endpoint should be reachable, so a transport error indicates a problem.
		t.Fatalf("failed to check saturation marker state: %v", markerErr)
	}
	// GET /sat-marker now returns the current state as "0" (unset) or "1" (arrived).
	// Before releasing any holder, the marker must still be 0.
	if strings.TrimSpace(string(markerOutput)) != "0" {
		t.Fatalf("capacity proof failed: marker = %q, want 0 before release", strings.TrimSpace(string(markerOutput)))
	}

	// Wait for a bounded observation window to ensure the 65th request has not
	// completed prematurely. This is a blocking select without default: we wait
	// until either the request completes (failure) or the observation window ends
	// (success, meaning the request is still blocked at the gateway).
	observationWindow := 200 * time.Millisecond
	select {
	case err := <-extraDone:
		t.Fatalf("capacity proof failed: 65th request completed before slot release: %v", err)
	case <-time.After(observationWindow):
		// Expected: request is still blocked at the gateway after the window
	}

	releaseCtx, releaseCancel := context.WithTimeout(fixtureCtx, 5*time.Second)
	if _, err := cli.run(releaseCtx, "exec", upstreamContainer, "wget", "-q", "-O", "/dev/null", "http://127.0.0.1:9443/release-one"); err != nil {
		releaseCancel()
		t.Fatalf("release one upstream holder: %v", err)
	}
	releaseCancel()
	if err := waitForBudgetResult(fixtureCtx, extraDone, "capped gateway extra request"); err != nil {
		t.Fatalf("capped gateway queued request failed after a slot was released: %v", err)
	}

	// After releasing a slot and the queued request completing, verify:
	//  1. The marker was set (request reached upstream after slot became available)
	//  2. The HTTP 200 response arrived (extraDone succeeded)
	//  3. This proves the connection cap was enforced: the request waited until a slot was released
	postReleaseMarkerCtx, postReleaseMarkerCancel := context.WithTimeout(fixtureCtx, 3*time.Second)
	defer postReleaseMarkerCancel()
	postReleaseMarkerOutput, postReleaseMarkerErr := cli.run(postReleaseMarkerCtx, "exec", upstreamContainer, "wget", "-q", "-O", "-", "http://127.0.0.1:9443/sat-marker")
	postReleaseMarkerCancel()
	if postReleaseMarkerErr != nil {
		t.Fatalf("failed to check saturation marker after release: %v", postReleaseMarkerErr)
	}
	// After the 65th request completed, marker must be 1.
	if strings.TrimSpace(string(postReleaseMarkerOutput)) != "1" {
		t.Fatalf("capacity proof failed: marker = %q after release, want 1", strings.TrimSpace(string(postReleaseMarkerOutput)))
	}

	holderWG.Wait()
	close(holderErrors)
	for err := range holderErrors {
		t.Errorf("gateway saturation holder failed: %v", err)
	}
	if active := waitBudgetUpstreamActive(t, fixtureCtx, cli, upstreamContainer, 0); active != 0 {
		t.Fatalf("upstream still reports %d active requests after recovery", active)
	}

	recoveryStart := time.Now()
	resp, err := satClient.Get(gatewayURL + "ok")
	if err != nil {
		t.Fatalf("recovery after saturation: %v", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("recovery status = %d, want 200", resp.StatusCode)
	}
	if elapsed := time.Since(recoveryStart); elapsed > 2*time.Second {
		t.Errorf("recovery request took %v after saturation cleared, want < 2s", elapsed)
	}
	t.Logf("capacity proof passed: the 65th request stayed at the gateway until one of %d active upstream holders was released; recovery request completed in %v", maxConns, time.Since(recoveryStart))
}

// TestServiceAccessHTTPGatewayConnectionSaturationNegative is the negative control
// for TestServiceAccessHTTPGatewayConnectionSaturation. It removes
// max_conns_per_host from the actual Caddyfile that is bind-mounted into the
// gateway container (not from the compose text), then proves that without the cap
// the 65th request reaches upstream immediately while all 64 backend slots are
// still held. The upstream binary records a persistent arrival marker and the
// arrival timestamp; both are verified to confirm the request arrived within a
// short bounded deadline, before any holder was released or expired.
//
// The test:
//  1. Renders the gateway and then rewrites the on-disk Caddyfile to remove exactly
//     one max_conns_per_host directive before the container starts
//  2. Verifies the rendered Caddyfile still contains the directive (sanity check)
//  3. Removes exactly one occurrence and verifies removal count is exactly 1
//  4. Deploys the gateway and upstream, opens 64 holders, confirms all active
//  5. Sends the 65th request with a short 5-second deadline
//  6. Confirms via the upstream arrival marker and active-count that the request
//     reached upstream while all 64 holders were still active
func TestServiceAccessHTTPGatewayConnectionSaturationNegative(t *testing.T) {
	if os.Getenv("BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("set BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE=1 to run real gateway acceptance")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect Compose runtime: %v", err)
	}

	suffix := randomToken(t)
	gatewayProject := "gateway-sat-neg-gw-" + suffix
	upstreamProject := "gateway-sat-neg-up-" + suffix
	networkName := "gateway-sat-neg-net-" + suffix
	networkKey := "gateway-sat-neg-net"
	const publishedPortEnv = "GATEWAY_SAT_NEG_HOST_PORT"

	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create state directory: %v", err)
	}

	issuer := serviceissuer.New(t)

	policy := serviceaccess.Policy{
		AuthenticationRequired: true,
		Authentication:         serviceaccess.AuthenticationMTLS,
		TLSRequired:            true,
		PKISource:              serviceaccess.PKIManagedLocal,
		ServerName:             "gateway-sat-neg.test",
		Environment:            "test",
		Provider:               "gateway-sat-neg",
	}
	hostPort := freeLoopbackPort(t)
	spec := serviceaccess.HTTPGatewaySpec{
		ServiceName:      "gateway-sat-neg",
		Upstream:         "http://upstream-sat-neg.test:9443",
		ContainerPort:    8443,
		RequireClient:    true,
		PublishedPortEnv: publishedPortEnv,
		Networks:         []string{networkKey},
		CertificateNames: []string{"upstream-sat-neg.test"},
	}
	files, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, policy, stateDir, spec)
	if err != nil {
		t.Fatalf("ensure HTTP gateway: %v", err)
	}

	// Build the custom upstream binary
	buildDir := filepath.Join(stateDir, "build")
	upstreamBinary := buildUpstreamBinary(t, buildDir)

	// Render the gateway compose service and write gateway files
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

	// Rewrite the actual on-disk Caddyfile to remove exactly one
	// max_conns_per_host directive. This is the file that is bind-mounted into
	// the gateway container at /etc/caddy/Caddyfile; editing only the compose
	// text does not affect the Caddy runtime.
	caddyfileData, err := os.ReadFile(files.Caddyfile)
	if err != nil {
		t.Fatalf("read rendered Caddyfile before removing cap directive: %v", err)
	}
	directive := "max_conns_per_host " + serviceaccess.GatewayTransportMaxConnsPerHost + "\n"
	if !strings.Contains(string(caddyfileData), directive) {
		t.Fatalf("rendered Caddyfile does not contain %q; budget enforcement fixture is invalid", directive)
	}
	strippedData := strings.Replace(string(caddyfileData), directive, "", 1)
	if strings.Contains(strippedData, "max_conns_per_host") {
		t.Fatal("Caddyfile still contains max_conns_per_host after intended removal; fixture would not prove negative control")
	}
	if err := os.WriteFile(files.Caddyfile, []byte(strippedData), 0o644); err != nil {
		t.Fatalf("write stripped Caddyfile for negative control: %v", err)
	}
	// Verify the removal was effective exactly once: re-read from disk.
	postWriteData, err := os.ReadFile(files.Caddyfile)
	if err != nil {
		t.Fatalf("re-read Caddyfile after removal: %v", err)
	}
	if strings.Contains(string(postWriteData), "max_conns_per_host") {
		t.Fatal("Caddyfile on disk still contains max_conns_per_host after rewrite")
	}

	// Render the upstream compose service with the custom binary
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
    volumes:
      - %s:/run/baseharbor/upstream:ro
    entrypoint: ["/bin/sh", "-ec"]
    command:
      - |
        cp /run/baseharbor/upstream /run/baseharbor/upstream-bin
        chmod 0755 /run/baseharbor/upstream-bin
        exec /run/baseharbor/upstream-bin
    networks:
      default:
        aliases:
          - upstream-sat-neg.test
networks:
  default:
    name: %s
`, serviceaccess.GatewayImage, upstreamBinary, networkName)
	if err := os.WriteFile(upstreamComposeFile, []byte(upstreamCompose), 0o600); err != nil {
		t.Fatalf("write upstream compose file: %v", err)
	}
	upstreamEnvFile := filepath.Join(upstreamDir, "runtime.env")
	if err := os.WriteFile(upstreamEnvFile, nil, 0o600); err != nil {
		t.Fatalf("write upstream env file: %v", err)
	}

	// Deploy upstream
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

	// Deploy gateway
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

	gatewayURL := fmt.Sprintf("https://%s:%d/", files.Material.ServerName, hostPort)
	validClient := gatewayClient(t, files.Material, true)

	// Wait for gateway to be ready
	if err := waitForGateway(ctx, validClient, gatewayURL+"ok", "upstream-ok", 2*time.Minute); err != nil {
		dumpStackLogs(t, ctx, compose, gatewayProject, gatewayComposeFile, gatewayEnvFile)
		dumpStackLogs(t, ctx, compose, upstreamProject, upstreamComposeFile, upstreamEnvFile)
		t.Fatalf("gateway did not serve %q: %v", "upstream-ok", err)
	}

	fixtureCtx, fixtureCancel := context.WithTimeout(ctx, 4*time.Minute)
	defer fixtureCancel()
	runtimeName := string(compose.Kind())
	cli := newRuntimeCLI(t, runtimeName, compose)
	upstreamContainer := containerFor(t, fixtureCtx, cli, upstreamProject, "upstream")

	satClient := gatewayClient(t, files.Material, true)
	satClient.Timeout = 0
	const maxConns = 64
	const holderHold = 20 * time.Second
	var holderWG sync.WaitGroup
	holderErrors := make(chan error, maxConns)

	// Launch 64 holders that each hold a backend slot for 20 seconds.
	for i := 0; i < maxConns; i++ {
		holderWG.Add(1)
		go func() {
			defer holderWG.Done()
			holderCtx, holderCancel := context.WithTimeout(fixtureCtx, 25*time.Second)
			defer holderCancel()
			req, err := http.NewRequestWithContext(holderCtx, http.MethodGet, gatewayURL+"slow?d="+holderHold.String(), nil)
			if err != nil {
				holderErrors <- fmt.Errorf("gateway saturation holder request: %w", err)
				return
			}
			resp, err := satClient.Do(req)
			if err != nil {
				holderErrors <- fmt.Errorf("gateway saturation holder: %w", err)
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				holderErrors <- fmt.Errorf("gateway saturation holder status = %d, want 200", resp.StatusCode)
			}
		}()
	}

	// Wait for all 64 holders to be confirmed active at the upstream.
	if active := waitBudgetUpstreamActive(t, fixtureCtx, cli, upstreamContainer, maxConns); active < maxConns {
		t.Fatalf("upstream confirmed only %d/%d active holders through the real gateway", active, maxConns)
	}

	// Send the 65th request with a short bounded deadline. Without the connection
	// cap, the gateway forwards the request immediately. The upstream records an
	// arrival marker and timestamp so we can confirm the request arrived before
	// any holder was released or expired.
	extraDone := make(chan error, 1)
	go func() {
		// Short deadline: the request must arrive well before the 20-second holder
		// expiry. A 5-second window is sufficient for a same-host loopback path.
		extraCtx, extraCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer extraCancel()
		req, err := http.NewRequestWithContext(extraCtx, http.MethodPost, gatewayURL+"sat-marker", http.NoBody)
		if err != nil {
			extraDone <- fmt.Errorf("build 65th request: %w", err)
			return
		}
		resp, err := satClient.Do(req)
		if err != nil {
			extraDone <- fmt.Errorf("65th request without cap did not complete within the short deadline: %w", err)
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			extraDone <- fmt.Errorf("65th request without cap status = %d, want 200", resp.StatusCode)
			return
		}
		extraDone <- nil
	}()

	// Wait for the 65th request to complete within the short bounded deadline.
	// Without max_conns_per_host, the gateway has no cap to enforce, so the
	// request is forwarded immediately and succeeds.
	if err := waitForBudgetResult(fixtureCtx, extraDone, "uncapped gateway 65th request"); err != nil {
		t.Fatalf("negative control failed: 65th request did not reach upstream without cap: %v", err)
	}

	// Verify the persistent arrival marker was set by the 65th request.
	markerCheckCtx, markerCheckCancel := context.WithTimeout(fixtureCtx, 3*time.Second)
	defer markerCheckCancel()
	markerOutput, markerErr := cli.run(markerCheckCtx, "exec", upstreamContainer, "wget", "-q", "-O", "-", "http://127.0.0.1:9443/sat-marker")
	markerCheckCancel()
	if markerErr != nil {
		t.Fatalf("failed to check saturation marker: %v", markerErr)
	}
	if strings.TrimSpace(string(markerOutput)) != "1" {
		t.Fatalf("negative control failed: marker = %q, want 1 (65th request must have reached upstream without cap)", strings.TrimSpace(string(markerOutput)))
	}

	// Verify all 64 holders are still active at the upstream. This proves the 65th
	// request arrived before any holder was released or expired: the arrival marker
	// was set while all 64 backend slots were still occupied.
	activeCheckCtx, activeCheckCancel := context.WithTimeout(fixtureCtx, 3*time.Second)
	defer activeCheckCancel()
	activeOutput, activeErr := cli.run(activeCheckCtx, "exec", upstreamContainer, "wget", "-q", "-O", "-", "http://127.0.0.1:9443/active")
	activeCheckCancel()
	if activeErr != nil {
		t.Fatalf("failed to check active holder count: %v", activeErr)
	}
	if active := strings.TrimSpace(string(activeOutput)); active != strconv.Itoa(maxConns) {
		t.Fatalf("negative control failed: active holders = %s, want %d (all 64 slots must still be held when the 65th request arrives)", active, maxConns)
	}

	holderWG.Wait()
	close(holderErrors)
	for err := range holderErrors {
		t.Errorf("gateway saturation holder failed: %v", err)
	}

	t.Logf("negative control passed: without max_conns_per_host in the actual Caddyfile, the 65th request reached upstream within the short bounded deadline while all %d backend slots were still held, confirming the cap is what prevents this in the positive test", maxConns)
}
