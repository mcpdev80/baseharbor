package devgateway

import (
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

	"golang.org/x/net/websocket"
)

// TestGatewayStreamingAndWebSocket proves that legitimate streaming responses
// and WebSocket connections work through the gateway without interference from
// the request body budget. This test runs Caddy 2.11.4 as a short-lived local
// process with a Go httptest upstream on loopback, using the production renderer
// and temporary TLS material.
func TestGatewayStreamingAndWebSocket(t *testing.T) {
	if os.Getenv("BASEHARBOR_GATEWAY_ACCEPTANCE") != "1" {
		t.Skip("gateway behavior acceptance requires BASEHARBOR_GATEWAY_ACCEPTANCE=1")
	}
	binary := strings.TrimSpace(os.Getenv("GATEWAY_CADDY_BIN"))
	if binary == "" {
		if os.Getenv("REQUIRE_GATEWAY_CADDY") == "1" {
			t.Fatal("the hosted continuity gate requires GATEWAY_CADDY_BIN to be set")
		}
		t.Skip("set GATEWAY_CADDY_BIN to run gateway streaming/websocket tests with the pinned Caddy")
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

	// Start the Go httptest upstream on loopback with streaming and WebSocket support.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// WebSocket upgrade path.
		if r.Header.Get("Upgrade") == "websocket" {
			websocket.Handler(func(ws *websocket.Conn) {
				defer ws.Close()
				// Echo server: read messages and send them back.
				buf := make([]byte, 1024)
				for {
					n, err := ws.Read(buf)
					if err != nil {
						return
					}
					if _, err := ws.Write(buf[:n]); err != nil {
						return
					}
				}
			}).ServeHTTP(w, r)
			return
		}

		// Streaming path: send chunked response with delays.
		if r.URL.Path == "/stream" {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "streaming unsupported", http.StatusInternalServerError)
				return
			}
			for i := 0; i < 3; i++ {
				fmt.Fprintf(w, "chunk %d\n", i)
				flusher.Flush()
				time.Sleep(10 * time.Millisecond)
			}
			return
		}

		// Default: simple OK response.
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "upstream OK")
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

	// Test 1: Streaming response with chunked transfer.
	// The gateway must forward the streaming response without buffering the entire body.
	streamURL := fmt.Sprintf("https://test.baha.localhost:%d/stream", listenPort)
	resp1, err := client.Get(streamURL)
	if err != nil {
		t.Fatalf("streaming request: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("streaming status = %d, want 200", resp1.StatusCode)
	}

	// Read chunks incrementally to prove streaming works.
	chunkCount := 0
	buf := make([]byte, 128)
	for {
		n, err := resp1.Body.Read(buf)
		if n > 0 {
			chunkCount++
			t.Logf("received streaming chunk %d: %q", chunkCount, string(buf[:n]))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("streaming read error: %v", err)
		}
	}
	if chunkCount < 2 {
		t.Fatalf("streaming delivered only %d chunks, expected at least 2", chunkCount)
	}
	t.Logf("Streaming test: received %d chunks", chunkCount)

	// Test 2: WebSocket upgrade and echo.
	// The gateway must forward the WebSocket upgrade headers and maintain the connection.
	wsURL := fmt.Sprintf("wss://test.baha.localhost:%d/", listenPort)
	origin, err := websocket.NewConfig(wsURL, "https://test.baha.localhost")
	if err != nil {
		t.Fatalf("create websocket config: %v", err)
	}

	// Use a custom dialer with explicit TLS config to skip verification
	// for the self-signed certificate. The default dialer fails with a nil
	// pointer dereference because the TLS config is not set.
	origin.Dial = func(network, addr string) (net.Conn, error) {
		tlsConn, err := tls.Dial(network, addr, &tls.Config{
			InsecureSkipVerify: true,
			MinVersion:         tls.VersionTLS12,
		})
		if err != nil {
			return nil, err
		}
		return tlsConn, nil
	}

	ws, err := websocket.DialConfig(origin)
	if err != nil {
		t.Fatalf("websocket dial: %v", err)
	}
	defer ws.Close()

	// Send a test message and verify echo.
	testMessage := "hello websocket"
	_, err = ws.Write([]byte(testMessage))
	if err != nil {
		t.Fatalf("websocket write: %v", err)
	}

	buf2 := make([]byte, 1024)
	n, err := ws.Read(buf2)
	if err != nil {
		t.Fatalf("websocket read: %v", err)
	}
	echoed := string(buf2[:n])
	if echoed != testMessage {
		t.Fatalf("websocket echo = %q, want %q", echoed, testMessage)
	}
	t.Logf("WebSocket test: sent and echoed %q", testMessage)

	// Test 3: Verify that a valid upload still works after streaming and WebSocket.
	payload := strings.NewReader("valid upload after streaming")
	resp3, err := client.Post(fmt.Sprintf("https://test.baha.localhost:%d/", listenPort), "text/plain", payload)
	if err != nil {
		t.Fatalf("post-streaming upload: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("post-streaming upload status = %d, want 200; body %q", resp3.StatusCode, string(body3))
	}
	t.Logf("Post-streaming upload: status=%d, body=%q", resp3.StatusCode, string(body3))
}
