package devgateway

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGatewayBodyBudgetLiveListener proves the request body budget on the
// regular HTTPS listener: a valid upload succeeds, an oversize upload is
// rejected by the gateway with 413, and a follow-up upload succeeds. This
// test runs Caddy 2.11.4 as a short-lived local process with a Go httptest
// upstream on loopback, using the production renderer and temporary TLS
// material. No nginx, no host-gateway mapping, no containers.
func TestGatewayBodyBudgetLiveListener(t *testing.T) {
	if os.Getenv("BASEHARBOR_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("gateway behavior acceptance requires BASEHARBOR_GATEWAY_ACCEPTANCE=1")
	}
	binary := strings.TrimSpace(os.Getenv("GATEWAY_CADDY_BIN"))
	if binary == "" {
		if os.Getenv("REQUIRE_GATEWAY_CADDY") == "1" {
			t.Fatal("the hosted continuity gate requires GATEWAY_CADDY_BIN to be set")
		}
		t.Skip("set GATEWAY_CADDY_BIN to run gateway body budget tests with the pinned Caddy")
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("GATEWAY_CADDY_BIN %q is not executable: %v", binary, err)
	}

	// Prepare isolated gateway directory with TLS material.
	gatewayDir := t.TempDir()
	certPath := filepath.Join(gatewayDir, "server.pem")
	keyPath := filepath.Join(gatewayDir, "server-key.pem")
	if err := writeGatewayAdaptProbeCertificate(t, certPath, keyPath); err != nil {
		t.Fatalf("generate gateway TLS certificate: %v", err)
	}

	// Find a free port for the gateway listener.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate gateway listener port: %v", err)
	}
	listenPort := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	// Start the Go httptest upstream on loopback.
	// The upstream counts bytes received but enforces no body budget itself.
	var upstreamBytesReceived int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		upstreamBytesReceived += int64(len(body))
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "upstream received %d bytes", len(body))
	}))
	defer upstream.Close()

	// Extract the upstream host and port for the Caddyfile.
	upstreamURL := strings.TrimPrefix(upstream.URL, "http://")
	upstreamHost, upstreamPortStr, err := net.SplitHostPort(upstreamURL)
	if err != nil {
		t.Fatalf("parse upstream address: %v", err)
	}

	// Render the Caddyfile using the production renderer.
	routes := []Route{{
		Owner:     "test-owner",
		Key:       "test/route",
		Host:      "test.baha.localhost",
		Upstream:  "http://" + upstreamHost + ":" + upstreamPortStr,
		Network:   "test-network",
		TrustFile: "/gateway/trust/route-000.pem",
	}}
	caddyfile := renderCaddyfile(routes, listenPort)

	// Relocate the /gateway paths to the temporary directory.
	caddyfile = strings.ReplaceAll(caddyfile, "/gateway/", gatewayDir+"/")

	// Write the Caddyfile.
	caddyfilePath := filepath.Join(gatewayDir, "Caddyfile")
	if err := os.WriteFile(caddyfilePath, []byte(caddyfile), 0o600); err != nil {
		t.Fatalf("write Caddyfile: %v", err)
	}

	t.Logf("rendered Caddyfile:\n%s", caddyfile)

	// Start Caddy as a short-lived local process.
	cmd := exec.Command(binary, "run", "--config", caddyfilePath, "--adapter", "caddyfile")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Caddy: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	// Wait for Caddy to become ready.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", listenPort), 2*time.Second)
		if err == nil {
			_ = conn.Close()
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Create a client with the gateway's self-signed certificate.
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // Self-signed certificate in test environment.
				MinVersion:         tls.VersionTLS12,
			},
		},
		Timeout: 30 * time.Second,
	}

	// Request 1: Valid upload within budget (1 MiB).
	payload1 := bytes.NewReader(make([]byte, 1<<20))
	resp1, err := client.Post("https://test.baha.localhost:"+fmt.Sprint(listenPort)+"/", "application/octet-stream", payload1)
	if err != nil {
		t.Fatalf("valid upload request: %v", err)
	}
	body1, _ := io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("valid upload status = %d, want 200; body %q", resp1.StatusCode, string(body1))
	}
	if !strings.Contains(string(body1), "upstream received 1048576 bytes") {
		t.Fatalf("valid upload did not deliver 1048576 bytes to upstream: %q", string(body1))
	}
	t.Logf("Request 1 (valid upload): status=%d, upstream received 1048576 bytes", resp1.StatusCode)

	// Request 2: Oversize upload exceeding budget (65 MiB > 64 MiB limit).
	// The gateway must reject with 413 before forwarding to upstream.
	payload2 := bytes.NewReader(make([]byte, 65<<20))
	resp2, err := client.Post("https://test.baha.localhost:"+fmt.Sprint(listenPort)+"/", "application/octet-stream", payload2)
	if err != nil {
		t.Fatalf("oversize upload request: %v", err)
	}
	body2, _ := io.ReadAll(io.LimitReader(resp2.Body, 8192))
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize upload status = %d, want 413; body %q", resp2.StatusCode, string(body2))
	}
	t.Logf("Request 2 (oversize upload): status=%d (rejected by gateway)", resp2.StatusCode)

	// Request 3: Follow-up valid upload (1 MiB) after the rejection.
	// The gateway must recover and serve the request normally.
	payload3 := bytes.NewReader(make([]byte, 1<<20))
	resp3, err := client.Post("https://test.baha.localhost:"+fmt.Sprint(listenPort)+"/", "application/octet-stream", payload3)
	if err != nil {
		t.Fatalf("follow-up upload request: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("follow-up upload status = %d, want 200; body %q", resp3.StatusCode, string(body3))
	}
	if !strings.Contains(string(body3), "upstream received 1048576 bytes") {
		t.Fatalf("follow-up upload did not deliver 1048576 bytes to upstream: %q", string(body3))
	}
	t.Logf("Request 3 (follow-up upload): status=%d, upstream received 1048576 bytes", resp3.StatusCode)

	// Verify the upstream received exactly 2 MiB total (two valid uploads).
	// The oversize upload must not have reached the upstream.
	expectedBytes := int64(2 << 20) // 2 MiB
	if upstreamBytesReceived != expectedBytes {
		t.Fatalf("upstream received %d bytes, want %d (the oversize upload must not reach upstream)", upstreamBytesReceived, expectedBytes)
	}
	t.Logf("Upstream verification: received exactly %d bytes (2 MiB), oversize upload was rejected at gateway", upstreamBytesReceived)
}
