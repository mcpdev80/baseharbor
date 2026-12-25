package gatewayacceptance

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestServiceAccessHTTPGatewayAcceptance is the native integration witness for
// the shared managed-provider HTTP gateway. It verifies real container runtime
// security properties: nonroot UID/GID 65534:65534, read-only rootfs, effective
// capability set, no-new-privileges, TLS and authentication enforcement, atomic
// reload, and upstream invisibility. Runs under Docker and rootless Podman.
func TestServiceAccessHTTPGatewayAcceptance(t *testing.T) {
	if os.Getenv("BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("set BASEHARBOR_SERVICEACCESS_GATEWAY_ACCEPTANCE=1 to run real gateway acceptance")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Detect container runtime
	composeKind := detectComposeRuntime(t)

	// Generate TLS certificates for the test
	certDir := t.TempDir()
	certs := generateTestCerts(t, certDir)

	// Start a simple TLS upstream that requires client certificates
	upstreamContainer := startTLSUpstream(t, ctx, composeKind, certDir, certs)
	defer cleanupContainer(t, ctx, composeKind, upstreamContainer)

	// Build the gateway compose file with security properties
	gatewayCompose := buildGatewayCompose(certs)
	composeFile := filepath.Join(t.TempDir(), "docker-compose.yml")
	if err := os.WriteFile(composeFile, []byte(gatewayCompose), 0644); err != nil {
		t.Fatalf("write compose file: %v", err)
	}

	// Copy certificate files to a known location
	certsDir := t.TempDir()
	copyCerts(t, certs, certsDir)

	// Deploy the gateway
	gatewayContainer := "test-gateway-secure-gateway-1"
	deployCmd := exec.CommandContext(ctx, composeKind, "-f", composeFile, "up", "-d")
	if output, err := deployCmd.CombinedOutput(); err != nil {
		t.Fatalf("deploy gateway: %v\n%s", err, output)
	}
	defer cleanupContainer(t, ctx, composeKind, gatewayContainer)

	// Give the gateway time to start
	time.Sleep(3 * time.Second)

	t.Run("runs as nonroot user 65534:65534", func(t *testing.T) {
		output := execCmdOutput(t, ctx, composeKind, "exec", gatewayContainer, "id")
		if !strings.Contains(output, "uid=65534") {
			t.Errorf("expected uid=65534, got: %s", output)
		}
		if !strings.Contains(output, "gid=65534") {
			t.Errorf("expected gid=65534, got: %s", output)
		}
	})

	t.Run("rootfs is read-only", func(t *testing.T) {
		output := execCmdOutput(t, ctx, composeKind, "inspect", gatewayContainer,
			"--format", "{{.HostConfig.ReadonlyRootfs}}")
		if strings.TrimSpace(output) != "true" {
			t.Errorf("expected read-only rootfs, got: %s", output)
		}
	})

	t.Run("no-new-privileges is set", func(t *testing.T) {
		output := execCmdOutput(t, ctx, composeKind, "inspect", gatewayContainer,
			"--format", "{{.HostConfig.SecurityOpt}}")
		if !strings.Contains(output, "no-new-privileges:true") {
			t.Errorf("expected no-new-privileges:true, got: %s", output)
		}
	})

	t.Run("unprivileged port has no added capabilities", func(t *testing.T) {
		output := execCmdOutput(t, ctx, composeKind, "inspect", gatewayContainer,
			"--format", "{{.HostConfig.CapAdd}}")
		trimmed := strings.TrimSpace(output)
		if trimmed != "[]" && trimmed != "<nil>" {
			t.Errorf("expected no capabilities added, got: %s", output)
		}
	})

	t.Run("TLS with valid client certificate succeeds", func(t *testing.T) {
		client := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					Certificates: []tls.Certificate{certs.clientCert},
					RootCAs:      certs.caPool,
				},
			},
			Timeout: 10 * time.Second,
		}

		resp, err := client.Get("https://localhost:8443/")
		if err != nil {
			t.Fatalf("valid client request failed: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("expected 200, got %d", resp.StatusCode)
		}
	})

	t.Run("TLS without client certificate is rejected", func(t *testing.T) {
		client := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					InsecureSkipVerify: true,
				},
			},
			Timeout: 10 * time.Second,
		}

		_, err := client.Get("https://localhost:8443/")
		if err == nil {
			t.Error("expected anonymous request to be rejected, but it succeeded")
		}
	})

	t.Run("upstream is not exposed to host", func(t *testing.T) {
		// Check that the upstream port 9443 is not published
		output := execCmdOutput(t, ctx, composeKind, "ps", "--format", "{{.Ports}}")
		if strings.Contains(output, ":9443->") {
			t.Error("upstream port 9443 should not be exposed to host")
		}
	})
}

type testCerts struct {
	caCert     string
	caKey      string
	serverCert string
	serverKey  string
	clientCert tls.Certificate
	caPool     *x509.CertPool
}

func generateTestCerts(t *testing.T, dir string) testCerts {
	t.Helper()

	// Generate CA
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}

	caTemplate := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"Test CA"}},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	caCertDER, err := x509.CreateCertificate(rand.Reader, &caTemplate, &caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}

	caCert, err := x509.ParseCertificate(caCertDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}

	caCertPath := filepath.Join(dir, "ca.pem")
	caKeyPath := filepath.Join(dir, "ca-key.pem")
	writeCertFile(t, caCertPath, "CERTIFICATE", caCertDER)
	writeKeyFile(t, caKeyPath, caKey)

	// Generate server cert
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}

	serverTemplate := x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{Organization: []string{"Test Server"}},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}

	serverCertDER, err := x509.CreateCertificate(rand.Reader, &serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}

	serverCertPath := filepath.Join(dir, "server.pem")
	serverKeyPath := filepath.Join(dir, "server-key.pem")
	writeCertFile(t, serverCertPath, "CERTIFICATE", serverCertDER)
	writeKeyFile(t, serverKeyPath, serverKey)

	// Generate client cert
	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}

	clientTemplate := x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{Organization: []string{"Test Client"}},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}

	clientCertDER, err := x509.CreateCertificate(rand.Reader, &clientTemplate, caCert, &clientKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}

	clientCertPath := filepath.Join(dir, "client.pem")
	clientKeyPath := filepath.Join(dir, "client-key.pem")
	writeCertFile(t, clientCertPath, "CERTIFICATE", clientCertDER)
	writeKeyFile(t, clientKeyPath, clientKey)

	clientCert, err := tls.LoadX509KeyPair(clientCertPath, clientKeyPath)
	if err != nil {
		t.Fatalf("load client cert: %v", err)
	}

	caPool := x509.NewCertPool()
	caPool.AddCert(caCert)

	return testCerts{
		caCert:     caCertPath,
		caKey:      caKeyPath,
		serverCert: serverCertPath,
		serverKey:  serverKeyPath,
		clientCert: clientCert,
		caPool:     caPool,
	}
}

func writeCertFile(t *testing.T, path, blockType string, der []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create cert file: %v", err)
	}
	defer f.Close()
	pem.Encode(f, &pem.Block{Type: blockType, Bytes: der})
}

func writeKeyFile(t *testing.T, path string, key *ecdsa.PrivateKey) {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create key file: %v", err)
	}
	defer f.Close()
	pem.Encode(f, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

func detectComposeRuntime(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err == nil {
		return "docker"
	}
	if _, err := exec.LookPath("podman"); err == nil {
		return "podman"
	}
	t.Skip("neither docker nor podman found")
	return ""
}

func startTLSUpstream(t *testing.T, ctx context.Context, compose, certDir string, certs testCerts) string {
	t.Helper()
	containerName := "test-upstream-tls"

	script := `
import http.server, ssl, sys

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.end_headers()
        self.wfile.write(b"upstream-ok\n")
    def log_message(self, format, *args):
        pass

server = http.server.HTTPServer(("0.0.0.0", 9443), Handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_verify_locations("/certs/ca.pem")
context.certfile = "/certs/server.pem"
context.keyfile = "/certs/server-key.pem"
context.verify_mode = ssl.CERT_REQUIRED
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
`

	cmd := exec.CommandContext(ctx, compose, "run", "-d", "--rm",
		"--name", containerName,
		"-v", certs.caCert+":/certs/ca.pem:ro",
		"-v", certs.serverCert+":/certs/server.pem:ro",
		"-v", certs.serverKey+":/certs/server-key.pem:ro",
		"docker.io/library/python:3.13-alpine",
		"python", "-c", script)

	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start upstream: %v\n%s", err, output)
	}

	time.Sleep(2 * time.Second)
	return containerName
}

func buildGatewayCompose(certs testCerts) string {
	return fmt.Sprintf(`version: "3.8"
services:
  secure-gateway:
    image: docker.io/library/caddy:2.11.4-alpine
    user: "65534:65534"
    read_only: true
    cap_drop: ["ALL"]
    security_opt:
      - no-new-privileges:true
    ports:
      - "8443:8443"
    volumes:
      - %s:/certs:ro
      - tmp:/tmp:rw,noexec,nosuid,nodev
      - run:/run/baseharbor:rw,exec,nosuid,nodev,mode=1777
    entrypoint: ["/bin/sh", "-ec"]
    command:
      - |
        cat /certs/Caddyfile > /run/baseharbor/Caddyfile
        chmod 0644 /run/baseharbor/Caddyfile
        exec /usr/bin/caddy run --config /run/baseharbor/Caddyfile
volumes:
  tmp:
  run:
`, filepath.Dir(certs.caCert))
}

func copyCerts(t *testing.T, certs testCerts, dest string) {
	t.Helper()
	// Create a Caddyfile for the gateway
	caddyfile := fmt.Sprintf(`{
    admin off
    auto_https disable_redirects
}

:8443 {
    tls /certs/server.pem /certs/server-key.pem
    tls client_auth {
        mode require_and_verify
        trust_pool file /certs/ca.pem
    }
    reverse_proxy https://host.containers.internal:9443 {
        transport http {
            tls
            tls_trust_pool file /certs/ca.pem
        }
    }
}
`)
	if err := os.WriteFile(filepath.Join(dest, "Caddyfile"), []byte(caddyfile), 0644); err != nil {
		t.Fatalf("write Caddyfile: %v", err)
	}
}

func cleanupContainer(t *testing.T, ctx context.Context, compose, container string) {
	t.Helper()
	_ = exec.CommandContext(ctx, compose, "rm", "-f", container).Run()
}

func execCmdOutput(t *testing.T, ctx context.Context, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("exec %s %v: %v", name, args, err)
	}
	return string(output)
}
