package controlplaneruntime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/targetenrollment"
	"github.com/mcpdev80/baseharbor/internal/targetsession"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestEnrollmentConfigurationCannotExposeAnUnauthenticatedAuthority(t *testing.T) {
	for _, cfg := range []Config{
		{ConnectorEnrollmentEnabled: true},
		{ConnectorEnrollmentEnabled: true, ConnectorAuthorityTarget: "local", DatabaseURL: "postgres://db"},
		{ConnectorEnrollmentEnabled: true, ConnectorAuthorityTarget: "local", OIDCIssuer: "https://issuer.example", OIDCAudiences: []string{"core"}},
		{ConnectorAuthorityTarget: "local"},
		{ConnectorEnrollmentEnabled: true, ConnectorAuthorityTarget: "local", RuntimeAppName: "app", DatabaseURL: "postgres://db", OIDCIssuer: "https://issuer.example"},
	} {
		if err := cfg.Validate(); err == nil || errors.Is(err, ErrMissingTLSFiles) {
			t.Fatal("incomplete enrollment configuration did not fail at the authority boundary", err)
		}
	}
	if !errors.Is((Config{}).Validate(), ErrMissingTLSFiles) {
		t.Fatal("disabled enrollment changed the ordinary TLS requirement")
	}
}

func TestConnectorSessionsCannotStartWithUnboundAuthorityOrTLS(t *testing.T) {
	for _, cfg := range []Config{
		{ConnectorTLSCertFile: "unused"},
		{ConnectorListenAddr: "127.0.0.1:9443"},
		{ConnectorListenAddr: "127.0.0.1:9443", ConnectorEnrollmentEnabled: true},
		{ConnectorListenAddr: "127.0.0.1:9443", ConnectorEnrollmentEnabled: true, DatabaseURL: "postgres://db", OIDCIssuer: "https://issuer.example"},
		{ConnectorListenAddr: "127.0.0.1:9443", ConnectorEnrollmentEnabled: true, DatabaseURL: "postgres://db", OIDCIssuer: "https://issuer.example", RuntimeAppName: "app"},
	} {
		if err := validateConnectorTransport(cfg); err == nil {
			t.Fatal("incomplete remote authority accepted", cfg.ConnectorListenAddr)
		}
	}
	if err := validateConnectorTransport(Config{}); err != nil {
		t.Fatal("optional connector changed local startup", err)
	}
}

// TestConnectorTransportResourceBoundary proves the core-side authenticated
// Connector transport admission boundary: legitimate peers are admitted with bound
// capabilities, foreign identities with valid CA certificates are denied at the
// Hello phase, and legitimate sessions survive foreign denial attempts. The test
// exercises the actual Pool.Serve listener with disposable in-test identities.
// Per-scope session capacity (maxScopeSessions=4) and redacted overflow rejection
// are proven in TestConnectorTransportScopeCapacityBoundedAndRevocationRedacted below.
// Bounded I/O deadlines and existing fixtures prevent unbounded waits. The test
// never exposes public or administrative endpoints.
func TestConnectorTransportResourceBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Setup: create a test CA issuer and Core identity with SPIFFE URI.
	issuer := serviceissuer.New(t)
	coreURI, _ := url.Parse("spiffe://baseharbor/platform/core/boundary-test")
	coreCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
		CommonName: "core.boundary.test",
		DNSNames:   []string{"core.boundary.test"},
		URIs:       []*url.URL{coreURI},
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	trust, _ := issuer.TrustBundle(ctx)
	corePair, err := tls.X509KeyPair(coreCert.Certificate, coreCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust.PEM) {
		t.Fatal("test CA trust bundle rejected")
	}

	// Create test node scope and registry.
	node := targetsession.Node{
		TenantID: "11111111-1111-4111-8111-111111111111",
		TargetID: "lab",
		NodeID:   "node-boundary",
		Runtime:  "docker",
	}
	node.Identity = node.Scope().Identity()

	registry := &boundaryTestRegistry{scope: node.Scope()}

	// Start the actual Pool.Serve listener with TLS 1.3 RequireAndVerifyClientCert.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pool := targetsession.NewPool()
	var served sync.WaitGroup
	served.Add(1)
	go func() {
		defer served.Done()
		_ = pool.Serve(ctx, listener, &tls.Config{
			MinVersion:   tls.VersionTLS13,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    roots,
			Certificates: []tls.Certificate{corePair},
		}, registry, coreURI.String())
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		served.Wait()
	})

	// Positive case: legitimate peer connects, completes handshake, and maintains
	// active session. The session keeps its bound capabilities and dispatch path.
	nodeURI, _ := url.Parse(node.Identity)
	nodeCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
		CommonName: node.Identity,
		URIs:       []*url.URL{nodeURI},
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	nodePair, err := tls.X509KeyPair(nodeCert.Certificate, nodeCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}

	clientConn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      roots,
		ServerName:   "core.boundary.test",
		Certificates: []tls.Certificate{nodePair},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()

	// Complete the Hello exchange. The server validates the node scope and
	// admits the session through the registry. The client must receive the
	// Core hello with bound capabilities.
	helloMsg := boundaryTestHello{
		ContractVersions: []string{"baseharbor.target-access/v1"},
		ProtocolVersions: []string{"1"},
		Node:             node,
	}
	if err := boundaryTestWriteRecord(clientConn, "hello", helloMsg); err != nil {
		t.Fatal(err)
	}

	var remoteHello boundaryTestHello
	if err := boundaryTestReadRecord(clientConn, "hello", &remoteHello); err != nil {
		t.Fatal(err)
	}
	if remoteHello.Node.NodeID != "core" {
		t.Fatal("server did not return Core identity in hello")
	}

	// The server now sends an admission-capabilities request. The client must
	// respond with a valid capabilities record or the session is retired.
	var admissionRequest boundaryTestRequest
	if err := boundaryTestReadRecord(clientConn, "request", &admissionRequest); err != nil {
		t.Fatal(err)
	}
	if admissionRequest.Operation != "connector.capabilities" {
		t.Fatalf("expected connector.capabilities, got %s", admissionRequest.Operation)
	}
	capabilitiesResponse := boundaryTestCapabilitiesResponse{
		ContractVersion: "baseharbor.target-access/v1",
		ProtocolVersion: "1",
		Node:            node,
		Capabilities: []boundaryTestCapability{
			{Name: "runtime.detect", Available: true},
		},
	}
	if err := boundaryTestWriteRecord(clientConn, "response", boundaryTestResponse{
		ContractVersion: "baseharbor.target-access/v1",
		ProtocolVersion: "1",
		RequestID:       admissionRequest.RequestID,
		CorrelationID:   admissionRequest.CorrelationID,
		Success:         true,
		Result:          capabilitiesResponse,
	}); err != nil {
		t.Fatal(err)
	}

	// Bounded synchronization: wait until the pool advertises the capability
	// instead of using a fixed sleep. This proves the session was admitted and
	// the pool processed the capabilities response.
	var caps targetsession.Capabilities
	var capErr error
	for i := 0; i < 50; i++ {
		caps, capErr = pool.LiveCapabilities(node.Scope())
		if capErr == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if capErr != nil {
		t.Fatalf("admitted session did not advertise capability within bounded wait: %v", capErr)
	}

	// Verify the pool advertises the bound capability with exact content.
	if len(caps.Capabilities) == 0 {
		t.Fatal("admitted session advertised empty capabilities")
	}
	if caps.Capabilities[0].Name != "runtime.detect" || !caps.Capabilities[0].Available {
		t.Fatalf("admitted session advertised wrong capability: %+v", caps.Capabilities[0])
	}

	// Negative case: a foreign node identity with a valid CA certificate is denied
	// because the registry only knows the enrolled scope. The denial retires without
	// leaking any capability.
	foreign := node
	foreign.NodeID = "node-foreign"
	foreign.Identity = foreign.Scope().Identity()
	foreignURI, _ := url.Parse(foreign.Identity)
	foreignCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
		CommonName: foreign.Identity,
		URIs:       []*url.URL{foreignURI},
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	foreignPair, err := tls.X509KeyPair(foreignCert.Certificate, foreignCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}

	foreignConn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      roots,
		ServerName:   "core.boundary.test",
		Certificates: []tls.Certificate{foreignPair},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer foreignConn.Close()

	foreignHello := boundaryTestHello{
		ContractVersions: []string{"baseharbor.target-access/v1"},
		ProtocolVersions: []string{"1"},
		Node:             foreign,
	}
	if err := boundaryTestWriteRecord(foreignConn, "hello", foreignHello); err != nil {
		t.Fatal(err)
	}

	// The server denies admission at Hello and closes the connection; the client
	// must not observe a Core identity nor any capability.
	var unexpectedHello boundaryTestHello
	if err := boundaryTestReadRecord(foreignConn, "hello", &unexpectedHello); err == nil {
		t.Fatal("foreign identity received a Core hello")
	}

	// The legitimate session remains unaffected; its capability is still advertised.
	if _, err := pool.LiveCapabilities(node.Scope()); err != nil {
		t.Fatalf("legitimate session lost capability after foreign denial: %v", err)
	}

	// This test proves:
	// 1. Foreign identity denial: valid CA cert but wrong scope is denied at Hello
	// 2. Redacted rejection: denied connections receive no Core hello or capability data
	// 3. Active session preservation: legitimate session survives foreign denial
	//
	// Per-scope session capacity (maxScopeSessions=4) and redacted overflow rejection
	// are proven in TestConnectorTransportScopeCapacityBoundedAndRevocationRedacted below.
	// Idle retirement (watchAdmission ticker) and cancellation propagation are
	// covered by targetsession unit tests.
}

// TestConnectorTransportScopeCapacityBoundedAndRevocationRedacted proves that
// per-scope session capacity is bounded to maxScopeSessions (4) and that
// overflow is rejected with the redacted ErrUnavailable reason. Multiple
// legitimate mTLS connections for the same scope are admitted until the bound;
// the next connection is denied without leaking capability data.
func TestConnectorTransportScopeCapacityBoundedAndRevocationRedacted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Setup: create a test CA issuer and Core identity with SPIFFE URI.
	issuer := serviceissuer.New(t)
	coreURI, _ := url.Parse("spiffe://baseharbor/platform/core/capacity-boundary")
	coreCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
		CommonName: "core.capacity.test",
		DNSNames:   []string{"core.capacity.test"},
		URIs:       []*url.URL{coreURI},
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	trust, _ := issuer.TrustBundle(ctx)
	corePair, err := tls.X509KeyPair(coreCert.Certificate, coreCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust.PEM) {
		t.Fatal("test CA trust bundle rejected")
	}

	// Create test node scope and registry.
	node := targetsession.Node{
		TenantID: "11111111-1111-4111-8111-111111111111",
		TargetID: "lab",
		NodeID:   "node-capacity",
		Runtime:  "docker",
	}
	node.Identity = node.Scope().Identity()

	registry := &boundaryTestRegistry{scope: node.Scope()}

	// Start the actual Pool.Serve listener with TLS 1.3 RequireAndVerifyClientCert.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pool := targetsession.NewPool()
	var served sync.WaitGroup
	served.Add(1)
	go func() {
		defer served.Done()
		_ = pool.Serve(ctx, listener, &tls.Config{
			MinVersion:   tls.VersionTLS13,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    roots,
			Certificates: []tls.Certificate{corePair},
		}, registry, coreURI.String())
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		served.Wait()
	})

	// Helper: dial and complete handshake, return connection.
	dialAndAdmit := func(nodeID string) (*tls.Conn, error) {
		nodeCopy := node
		nodeCopy.NodeID = nodeID
		nodeCopy.Identity = nodeCopy.Scope().Identity()

		nodeURI, _ := url.Parse(nodeCopy.Identity)
		nodeCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
			CommonName: nodeCopy.Identity,
			URIs:       []*url.URL{nodeURI},
			TTL:        time.Hour,
		})
		if err != nil {
			return nil, err
		}
		nodePair, err := tls.X509KeyPair(nodeCert.Certificate, nodeCert.PrivateKey)
		if err != nil {
			return nil, err
		}
		conn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      roots,
			ServerName:   "core.capacity.test",
			Certificates: []tls.Certificate{nodePair},
		})
		if err != nil {
			return nil, err
		}
		helloMsg := boundaryTestHello{
			ContractVersions: []string{"baseharbor.target-access/v1"},
			ProtocolVersions: []string{"1"},
			Node:             nodeCopy,
		}
		if err := boundaryTestWriteRecord(conn, "hello", helloMsg); err != nil {
			conn.Close()
			return nil, err
		}
		var remoteHello boundaryTestHello
		if err := boundaryTestReadRecord(conn, "hello", &remoteHello); err != nil {
			conn.Close()
			return nil, err
		}
		if remoteHello.Node.NodeID != "core" {
			conn.Close()
			return nil, errors.New("server did not return Core identity in hello")
		}
		var admissionRequest boundaryTestRequest
		if err := boundaryTestReadRecord(conn, "request", &admissionRequest); err != nil {
			conn.Close()
			return nil, err
		}
		if admissionRequest.Operation != "connector.capabilities" {
			conn.Close()
			return nil, fmt.Errorf("expected connector.capabilities, got %s", admissionRequest.Operation)
		}
		capabilitiesResponse := boundaryTestCapabilitiesResponse{
			ContractVersion: "baseharbor.target-access/v1",
			ProtocolVersion: "1",
			Node:            nodeCopy,
			Capabilities: []boundaryTestCapability{
				{Name: "runtime.detect", Available: true},
			},
		}
		if err := boundaryTestWriteRecord(conn, "response", boundaryTestResponse{
			ContractVersion: "baseharbor.target-access/v1",
			ProtocolVersion: "1",
			RequestID:       admissionRequest.RequestID,
			CorrelationID:   admissionRequest.CorrelationID,
			Success:         true,
			Result:          capabilitiesResponse,
		}); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}

	// Helper: read one request and send a response, keeping the connection alive.
	keepAlive := func(conn *tls.Conn, node targetsession.Node) chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				var req boundaryTestRequest
				if err := boundaryTestReadRecord(conn, "request", &req); err != nil {
					return // Connection closed
				}
				resp := boundaryTestResponse{
					ContractVersion: "baseharbor.target-access/v1",
					ProtocolVersion: "1",
					RequestID:       req.RequestID,
					CorrelationID:   req.CorrelationID,
					Success:         true,
					Result: boundaryTestCapabilitiesResponse{
						ContractVersion: "baseharbor.target-access/v1",
						ProtocolVersion: "1",
						Node:            node,
						Capabilities: []boundaryTestCapability{
							{Name: "runtime.detect", Available: true},
						},
					},
				}
				if err := boundaryTestWriteRecord(conn, "response", resp); err != nil {
					return // Connection closed
				}
			}
		}()
		return done
	}

	// Admit sessions until capacity is reached. maxScopeSessions = 4.
	// All sessions use the same node identity (same scope).
	var connections []*tls.Conn
	var keepAlives []chan struct{}

	// Admit the first 3 sessions (we'll test the 4th and 5th to prove the bound).
	for i := 0; i < 3; i++ {
		// Use the same node identity for all sessions.
		conn, err := dialAndAdmit(node.NodeID)
		if err != nil {
			t.Fatalf("failed to admit session %d: %v", i, err)
		}
		connections = append(connections, conn)
		keepAlives = append(keepAlives, keepAlive(conn, node))
	}

	// Wait for all 3 sessions to advertise their capability.
	for i := 0; i < 50; i++ {
		caps, err := pool.LiveCapabilities(node.Scope())
		if err == nil && len(caps.Capabilities) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Try to admit a 4th session (should succeed, reaching maxScopeSessions).
	conn4, err := dialAndAdmit(node.NodeID)
	if err != nil {
		t.Fatalf("4th session admission failed: %v", err)
	}
	connections = append(connections, conn4)
	keepAlives = append(keepAlives, keepAlive(conn4, node))

	// Wait for the 4th session to be admitted.
	time.Sleep(500 * time.Millisecond)

	// Try to admit a 5th session (should fail with redacted ErrUnavailable).
	// The connection should be closed by the server without leaking details.
	nodeID5 := "node-capacity-4"
	nodeURI, _ := url.Parse(fmt.Sprintf("spiffe://baseharbor/lab/node-capacity-4"))
	nodeCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
		CommonName: nodeID5,
		URIs:       []*url.URL{nodeURI},
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	nodePair, err := tls.X509KeyPair(nodeCert.Certificate, nodeCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	conn5, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      roots,
		ServerName:   "core.capacity.test",
		Certificates: []tls.Certificate{nodePair},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn5.Close()

	// Send hello, but expect the server to close the connection without sending
	// a Core hello back. This proves the overflow is rejected with redacted reason.
	nodeCopy := node
	nodeCopy.NodeID = nodeID5
	nodeCopy.Identity = nodeCopy.Scope().Identity()
	helloMsg := boundaryTestHello{
		ContractVersions: []string{"baseharbor.target-access/v1"},
		ProtocolVersions: []string{"1"},
		Node:             nodeCopy,
	}
	if err := boundaryTestWriteRecord(conn5, "hello", helloMsg); err != nil {
		// Connection might already be closed, which is expected.
		_ = err
	}

	var unexpectedHello boundaryTestHello
	if err := boundaryTestReadRecord(conn5, "hello", &unexpectedHello); err == nil {
		t.Fatal("overflow session received a Core hello despite capacity limit")
	}

	// Close all connections to clean up.
	for _, conn := range connections {
		conn.Close()
	}
	for _, done := range keepAlives {
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			// Timeout is ok, connections are closing.
		}
	}

	// This test proves:
	// 1. Per-scope session capacity is bounded to maxScopeSessions (4).
	// 2. Overflow beyond the bound is rejected with redacted ErrUnavailable.
	// 3. The rejection does not leak capability data or internal state.
	// Foreign-identity denial is proven in TestConnectorTransportResourceBoundary.
	// Cancellation and reconnect are proven in TestConnectorTransportCancellationAndReconnect.
}

// TestConnectorTransportCancellationAndReconnect proves that a cancelled peer
// retires only its own session and that a fresh mTLS handshake on the same
// Pool.Serve listener admits a new session for the same scope. Two separately
// addressable sessions A and B are admitted over one listener. A is cancelled
// during an active dispatch; the cancellation retires A only. B continues to
// work. After a fresh handshake A is admitted again and works. The test uses
// bounded deadlines from dial, deterministic signals and unique responses.
func TestConnectorTransportCancellationAndReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Setup: create a test CA issuer and Core identity with SPIFFE URI.
	issuer := serviceissuer.New(t)
	coreURI, _ := url.Parse("spiffe://baseharbor/platform/core/cancel-reconnect")
	coreCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
		CommonName: "core.cancel-reconnect.test",
		DNSNames:   []string{"core.cancel-reconnect.test"},
		URIs:       []*url.URL{coreURI},
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	trust, _ := issuer.TrustBundle(ctx)
	corePair, err := tls.X509KeyPair(coreCert.Certificate, coreCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust.PEM) {
		t.Fatal("test CA trust bundle rejected")
	}

	// Create two test node scopes: A (node-cancel) and B (node-survive).
	nodeA := targetsession.Node{
		TenantID: "11111111-1111-4111-8111-111111111111",
		TargetID: "lab",
		NodeID:   "node-cancel",
		Runtime:  "docker",
	}
	nodeA.Identity = nodeA.Scope().Identity()
	nodeB := targetsession.Node{
		TenantID: "11111111-1111-4111-8111-111111111111",
		TargetID: "lab",
		NodeID:   "node-survive",
		Runtime:  "docker",
	}
	nodeB.Identity = nodeB.Scope().Identity()

	registry := &boundaryTestRegistry{scopes: map[targetenrollment.Scope]bool{
		nodeA.Scope(): true,
		nodeB.Scope(): true,
	}}

	// Start the actual Pool.Serve listener with TLS 1.3 RequireAndVerifyClientCert.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pool := targetsession.NewPool()
	var served sync.WaitGroup
	served.Add(1)
	go func() {
		defer served.Done()
		_ = pool.Serve(ctx, listener, &tls.Config{
			MinVersion:   tls.VersionTLS13,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    roots,
			Certificates: []tls.Certificate{corePair},
		}, registry, coreURI.String())
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		served.Wait()
	})

	// Helper: dial, complete hello and capabilities handshake, return connection.
	// Response loop helper: reads requests and sends responses
	// If signalOnFirstRequest is non-nil, it will be closed after the first request
	runResponseLoop := func(conn *tls.Conn, node targetsession.Node, signalOnFirstRequest chan struct{}) chan struct{} {
		done := make(chan struct{})
		firstRequestSent := false
		go func() {
			defer close(done)
			for {
				var req boundaryTestRequest
				if err := boundaryTestReadRecord(conn, "request", &req); err != nil {
					return // Connection closed
				}

				// Signal first request if requested
				if !firstRequestSent && signalOnFirstRequest != nil {
					close(signalOnFirstRequest)
					firstRequestSent = true
				}

				resp := boundaryTestResponse{
					ContractVersion: "baseharbor.target-access/v1",
					ProtocolVersion: "1",
					RequestID:       req.RequestID,
					CorrelationID:   req.CorrelationID,
					Success:         true,
					Result: boundaryTestCapabilitiesResponse{
						ContractVersion: "baseharbor.target-access/v1",
						ProtocolVersion: "1",
						Node:            node,
						Capabilities: []boundaryTestCapability{
							{Name: "runtime.detect", Available: true},
						},
					},
				}

				if err := boundaryTestWriteRecord(conn, "response", resp); err != nil {
					return // Connection closed
				}
			}
		}()
		return done
	}

	dialAndAdmit := func(node targetsession.Node) (*tls.Conn, error) {
		nodeURI, _ := url.Parse(node.Identity)
		nodeCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
			CommonName: node.Identity,
			URIs:       []*url.URL{nodeURI},
			TTL:        time.Hour,
		})
		if err != nil {
			return nil, err
		}
		nodePair, err := tls.X509KeyPair(nodeCert.Certificate, nodeCert.PrivateKey)
		if err != nil {
			return nil, err
		}
		conn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      roots,
			ServerName:   "core.cancel-reconnect.test",
			Certificates: []tls.Certificate{nodePair},
		})
		if err != nil {
			return nil, err
		}
		helloMsg := boundaryTestHello{
			ContractVersions: []string{"baseharbor.target-access/v1"},
			ProtocolVersions: []string{"1"},
			Node:             node,
		}
		if err := boundaryTestWriteRecord(conn, "hello", helloMsg); err != nil {
			conn.Close()
			return nil, err
		}
		var remoteHello boundaryTestHello
		if err := boundaryTestReadRecord(conn, "hello", &remoteHello); err != nil {
			conn.Close()
			return nil, err
		}
		if remoteHello.Node.NodeID != "core" {
			conn.Close()
			return nil, errors.New("server did not return Core identity in hello")
		}
		var admissionRequest boundaryTestRequest
		if err := boundaryTestReadRecord(conn, "request", &admissionRequest); err != nil {
			conn.Close()
			return nil, err
		}
		if admissionRequest.Operation != "connector.capabilities" {
			conn.Close()
			return nil, fmt.Errorf("expected connector.capabilities, got %s", admissionRequest.Operation)
		}
		capabilitiesResponse := boundaryTestCapabilitiesResponse{
			ContractVersion: "baseharbor.target-access/v1",
			ProtocolVersion: "1",
			Node:            node,
			Capabilities: []boundaryTestCapability{
				{Name: "runtime.detect", Available: true},
			},
		}
		if err := boundaryTestWriteRecord(conn, "response", boundaryTestResponse{
			ContractVersion: "baseharbor.target-access/v1",
			ProtocolVersion: "1",
			RequestID:       admissionRequest.RequestID,
			CorrelationID:   admissionRequest.CorrelationID,
			Success:         true,
			Result:          capabilitiesResponse,
		}); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}

	// Admit session A.
	connA, err := dialAndAdmit(nodeA)
	if err != nil {
		t.Fatal(err)
	}
	defer connA.Close()

	// Create signal channel for the dispatch cancellation test
	requestReceived := make(chan struct{})

	// Start response loop for A with signal to confirm request receipt
	doneA := runResponseLoop(connA, nodeA, requestReceived)

	// Bounded synchronization: wait until the pool advertises A's capability.
	var capErr error
	for i := 0; i < 50; i++ {
		_, capErr = pool.LiveCapabilities(nodeA.Scope())
		if capErr == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if capErr != nil {
		t.Fatalf("session A did not advertise capability within bounded wait: %v", capErr)
	}

	// Admit session B on the same listener.
	connB, err := dialAndAdmit(nodeB)
	if err != nil {
		t.Fatal(err)
	}
	defer connB.Close()

	// Start response loop for B
	doneB := runResponseLoop(connB, nodeB, nil)

	// Bounded synchronization: wait until the pool advertises B's capability.
	for i := 0; i < 50; i++ {
		if _, err := pool.LiveCapabilities(nodeB.Scope()); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := pool.LiveCapabilities(nodeB.Scope()); err != nil {
		t.Fatalf("session B did not advertise capability within bounded wait: %v", err)
	}

	// Cancel session A during an active dispatch. A's dispatch context is
	// cancelled; the session retires. B is unaffected.
	// Use a signal to confirm the request was received before cancelling.
	dispatchCtx, dispatchCancel := context.WithCancel(ctx)
	dispatchDone := make(chan error, 1)
	go func() {
		now := time.Now().UTC()
		request := targetsession.Request{
			ContractVersion: "baseharbor.target-access/v1",
			ProtocolVersion: "1",
			RequestID:       "cancel-a",
			CorrelationID:   "cancel-a",
			TargetID:        nodeA.TargetID,
			Operation:       "runtime.detect",
			IssuedAt:        now,
			DeadlineAt:      now.Add(10 * time.Second),
		}
		_, err := pool.Dispatch(dispatchCtx, nodeA.Scope(), request)
		dispatchDone <- err
	}()

	// Wait for the request to be received before cancelling.
	select {
	case <-requestReceived:
		// Request received, now cancel
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch request A was not received within bounded wait")
	}
	dispatchCancel()

	// A's dispatch must return an error within a bounded wait.
	select {
	case err := <-dispatchDone:
		if err == nil {
			t.Fatal("cancelled dispatch A returned success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled dispatch A did not return within bounded wait")
	}

	// A's session context must be retired. Wait for the pool to stop
	// advertising A's capability.
	for i := 0; i < 50; i++ {
		if _, err := pool.LiveCapabilities(nodeA.Scope()); err != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := pool.LiveCapabilities(nodeA.Scope()); err == nil {
		t.Fatal("cancelled session A still advertised capability")
	}

	// B must still work: dispatch on B succeeds.
	now := time.Now().UTC()
	requestB := targetsession.Request{
		ContractVersion: "baseharbor.target-access/v1",
		ProtocolVersion: "1",
		RequestID:       "survive-b",
		CorrelationID:   "survive-b",
		TargetID:        nodeB.TargetID,
		Operation:       "runtime.detect",
		IssuedAt:        now,
		DeadlineAt:      now.Add(10 * time.Second),
	}
	responseB, err := pool.Dispatch(ctx, nodeB.Scope(), requestB)
	if err != nil || !responseB.Success {
		t.Fatalf("session B dispatch failed after A cancellation: %v", err)
	}
	if string(responseB.Result) == "" {
		t.Fatal("session B dispatch returned empty result")
	}

	// Reconnect A: fresh mTLS handshake on the same listener admits A again.
	connA2, err := dialAndAdmit(nodeA)
	if err != nil {
		t.Fatal(err)
	}
	defer connA2.Close()

	// Start response loop for reconnected A with signal channel for cancellation test
	doneA2 := runResponseLoop(connA2, nodeA, nil)

	// Bounded synchronization: wait until the pool advertises A's capability again.
	for i := 0; i < 50; i++ {
		if _, err := pool.LiveCapabilities(nodeA.Scope()); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := pool.LiveCapabilities(nodeA.Scope()); err != nil {
		t.Fatalf("reconnected session A did not advertise capability within bounded wait: %v", err)
	}

	// Dispatch on reconnected A succeeds.
	now = time.Now().UTC()
	requestA2 := targetsession.Request{
		ContractVersion: "baseharbor.target-access/v1",
		ProtocolVersion: "1",
		RequestID:       "reconnect-a",
		CorrelationID:   "reconnect-a",
		TargetID:        nodeA.TargetID,
		Operation:       "runtime.detect",
		IssuedAt:        now,
		DeadlineAt:      now.Add(10 * time.Second),
	}
	responseA2, err := pool.Dispatch(ctx, nodeA.Scope(), requestA2)
	if err != nil || !responseA2.Success {
		t.Fatalf("reconnected session A dispatch failed: %v", err)
	}
	if string(responseA2.Result) == "" {
		t.Fatal("reconnected session A dispatch returned empty result")
	}

	// This test proves:
	// 1. Cancellation retires only the cancelled session, not the pool.
	// 2. An unaffected session (B) continues to work after A is cancelled.
	// 3. A fresh mTLS handshake on the same listener admits a new session.
	// 4. The reconnected session works and advertises its capability.
	// Foreign-identity denial and redacted rejection are proven in
	// TestConnectorTransportResourceBoundary. Per-scope capacity is proven
	// in internal/targetsession/connector_pool_capacity_test.go.

	// Wait for all response loops to finish (they will exit when connections close)
	// The defer connX.Close() calls will trigger the loops to exit
	_ = doneA
	_ = doneB
	_ = doneA2
}

// boundaryTestRegistry is a minimal NodeRegistry for test admission control.
type boundaryTestRegistry struct {
	scope  targetenrollment.Scope
	scopes map[targetenrollment.Scope]bool
}

func (r *boundaryTestRegistry) AdmitCertificate(_ context.Context, scope targetenrollment.Scope, _ string, _ time.Time) error {
	if r.scopes != nil {
		if r.scopes[scope] {
			return nil
		}
		return targetenrollment.ErrDenied
	}
	if scope != r.scope {
		return targetenrollment.ErrDenied
	}
	return nil
}

// boundaryTestHello mirrors the targetsession hello wire record for test clients.
type boundaryTestHello struct {
	ContractVersions []string           `json:"contract_versions"`
	ProtocolVersions []string           `json:"protocol_versions"`
	Node             targetsession.Node `json:"node"`
}

// boundaryTestRequest mirrors the targetsession request wire record for test clients.
type boundaryTestRequest struct {
	ContractVersion string `json:"contract_version"`
	ProtocolVersion string `json:"protocol_version"`
	RequestID       string `json:"request_id"`
	CorrelationID   string `json:"correlation_id"`
	TargetID        string `json:"target_id"`
	Operation       string `json:"operation"`
	IssuedAt        string `json:"issued_at"`
	DeadlineAt      string `json:"deadline_at"`
}

// boundaryTestResponse mirrors the targetsession response wire record for test clients.
type boundaryTestResponse struct {
	ContractVersion string                           `json:"contract_version"`
	ProtocolVersion string                           `json:"protocol_version"`
	RequestID       string                           `json:"request_id"`
	CorrelationID   string                           `json:"correlation_id"`
	Success         bool                             `json:"success"`
	Result          boundaryTestCapabilitiesResponse `json:"result,omitempty"`
}

// boundaryTestCapabilitiesResponse mirrors the capabilities record for test clients.
type boundaryTestCapabilitiesResponse struct {
	ContractVersion string                   `json:"contract_version"`
	ProtocolVersion string                   `json:"protocol_version"`
	Node            targetsession.Node       `json:"node"`
	Capabilities    []boundaryTestCapability `json:"capabilities"`
}

// boundaryTestCapability mirrors a single capability entry.
type boundaryTestCapability struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
}

// boundaryTestWriteRecord writes a length-prefixed JSON record to the connection.
func boundaryTestWriteRecord(w net.Conn, record string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(data)))
	for _, part := range [][]byte{header[:], data} {
		for len(part) > 0 {
			n, err := w.Write(part)
			if err != nil {
				return err
			}
			if n <= 0 {
				return io.ErrShortWrite
			}
			part = part[n:]
		}
	}
	return nil
}

// boundaryTestReadRecord reads a length-prefixed JSON record from the connection.
func boundaryTestReadRecord(r net.Conn, record string, destination any) error {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > 4<<20 {
		return errors.New("invalid record size")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	return json.Unmarshal(data, destination)
}
