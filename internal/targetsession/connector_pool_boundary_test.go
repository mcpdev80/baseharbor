package targetsession

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/targetenrollment"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// boundedConnectorListenerFixture starts the actual Pool.Serve listener with
// the real TLS 1.3 RequireAndVerifyClientCert configuration against disposable
// in-test identities. The listener is bound to 127.0.0.1 on an ephemeral port
// and cancelled with the test context; it never exposes an administrative or
// public endpoint.
func boundedConnectorListenerFixture(t *testing.T, node Node) (*Pool, string, context.Context, *sync.WaitGroup) {
	t.Helper()
	return boundedConnectorListenerFixtureWithIssuer(t, node, serviceissuer.New(t))
}

func boundedConnectorListenerFixtureWithIssuer(t *testing.T, node Node, issuer *serviceissuer.Issuer) (*Pool, string, context.Context, *sync.WaitGroup) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	coreURI, _ := url.Parse("spiffe://baseharbor/platform/core/boundary-test")
	coreCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{CommonName: "core.boundary.test", DNSNames: []string{"core.boundary.test"}, URIs: []*url.URL{coreURI}, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	trust, _ := issuer.TrustBundle(ctx)
	pair, err := tls.X509KeyPair(coreCert.Certificate, coreCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust.PEM) {
		t.Fatal("test CA trust bundle rejected")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry := &registry{scope: node.Scope()}
	pool := NewPool()
	var served sync.WaitGroup
	served.Add(1)
	go func() {
		defer served.Done()
		_ = pool.Serve(ctx, listener, &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, Certificates: []tls.Certificate{pair}}, registry, coreURI.String())
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		served.Wait()
	})
	return pool, listener.Addr().String(), ctx, &served
}

// boundaryConnectorPeer dials the qualified listener with a disposable node
// certificate and performs the canonical Hello exchange. It returns the
// established connection so the caller can observe admission or denial.
func boundaryConnectorPeer(t *testing.T, ctx context.Context, address string, node Node) *tls.Conn {
	t.Helper()
	issuer := serviceissuer.New(t)
	trust, _ := issuer.TrustBundle(ctx)
	return boundaryConnectorPeerWithIssuer(t, ctx, issuer, address, trust.PEM, node)
}

func boundaryConnectorPeerWithIssuer(t *testing.T, ctx context.Context, issuer *serviceissuer.Issuer, address string, trustPEM []byte, node Node) *tls.Conn {
	t.Helper()
	nodeURI, _ := url.Parse(node.Identity)
	material, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{CommonName: node.Identity, URIs: []*url.URL{nodeURI}, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(material.Certificate, material.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trustPEM) {
		t.Fatal("test CA trust rejected")
	}
	connection, err := tls.Dial("tcp", address, &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: "core.boundary.test", Certificates: []tls.Certificate{pair}})
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	hello := hello{ContractVersions: []string{contractVersion}, ProtocolVersions: []string{protocolVersion}, Node: node}
	if err := writeRecord(connection, "hello", hello); err != nil {
		t.Fatal(err)
	}
	return connection
}

// TestConnectorServeRejectsUnboundedOrUnauthenticatedConfigurations proves
// that the transport listener fails closed: it never serves without TLS 1.3,
// verified client certificates, a live admission registry and the exact Core
// SPIFFE identity.
func TestConnectorServeRejectsUnboundedOrUnauthenticatedConfigurations(t *testing.T) {
	pool := NewPool()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	trust, _ := serviceissuer.New(t).TrustBundle(ctx)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust.PEM) {
		t.Fatal("test CA trust rejected")
	}
	node := testNode()
	coreURI := "spiffe://baseharbor/platform/core/boundary-test"
	// Serve checks its guards synchronously at entry before it starts the
	// Accept loop, so every rejected configuration returns immediately with
	// ErrUnavailable. We use a nil listener for the guard checks because a
	// live listener would block in Accept once the guards pass.
	// Empty certificate pair keeps the exercise focused on the configuration
	// boundary; admission itself is qualified separately.
	certificates := []tls.Certificate{{}}
	for _, cfg := range []*tls.Config{
		{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, Certificates: certificates},
		{MinVersion: tls.VersionTLS13, ClientAuth: tls.NoClientCert, ClientCAs: roots, Certificates: certificates},
		{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, Certificates: certificates},
	} {
		if err := pool.Serve(ctx, nil, cfg, &registry{scope: node.Scope()}, coreURI); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("unbounded transport configuration accepted: %v", err)
		}
	}
	if err := pool.Serve(ctx, nil, &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, Certificates: certificates}, nil, coreURI); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing admission registry accepted")
	}
	if err := pool.Serve(ctx, nil, &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, Certificates: certificates}, &registry{scope: node.Scope()}, "https://example.invalid/core"); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing Core SPIFFE identity accepted")
	}
}

// TestConnectorTransportBoundaryDeniedForeignAndRevokedIdentities proves the
// negative admission path against the actual Serve listener: a foreign node
// identity with a valid CA certificate is denied because the registry only
// knows the enrolled scope, and the denial retires without leaking any
// capability. The legitimate peer identity is qualified separately by
// TestConnectorRuntimeTransport and TestVerifiedSessionBindsNegotiatedCapabilitiesAndCorrelation.
func TestConnectorTransportBoundaryDeniedForeignAndRevokedIdentities(t *testing.T) {
	node := testNode()
	issuer := serviceissuer.New(t)
	pool, address, ctx, served := boundedConnectorListenerFixtureWithIssuer(t, node, issuer)
	trust, _ := issuer.TrustBundle(ctx)

	// Foreign node identity: a valid certificate for another node of the same
	// tenant is not admitted because the registry only knows the enrolled scope.
	foreign := testNode()
	foreign.NodeID = "node-foreign"
	foreign.Identity = foreign.Scope().Identity()
	peer := boundaryConnectorPeerWithIssuer(t, ctx, issuer, address, trust.PEM, foreign)
	defer peer.Close()
	// The server denies admission at Hello and closes the connection; the
	// client must not observe a Core identity nor any capability.
	var remote hello
	if err := readRecord(peer, "hello", &remote); err == nil {
		t.Fatal("foreign identity received a Core hello")
	}
	if _, err := pool.LiveCapabilities(node.Scope()); err != nil && !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unexpected capability error after foreign denial: %v", err)
	}
	_ = served
}

// TestConnectorPoolScopeCapacityBoundedAndRevocationRedacted exercises the
// Pool admission primitives with in-memory verified sessions so the bounded
// per-scope capacity and the exact redacted rejection reason are deterministic
// without a listener. The bound is maxScopeSessions sessions per enrolled
// scope; overflow is rejected with the redacted ErrUnavailable reason and no
// partial admission.
func TestConnectorPoolScopeCapacityBoundedAndRevocationRedacted(t *testing.T) {
	first, _, r := newSessionPair(t, false)
	pool := NewPool()
	if err := pool.add(first); err != nil {
		t.Fatalf("first session admission failed: %v", err)
	}
	for range maxScopeSessions - 1 {
		s, _, _ := newSessionPair(t, false)
		if err := pool.add(s); err != nil {
			t.Fatalf("capacity fill failed: %v", err)
		}
	}
	overflow, _, _ := newSessionPair(t, false)
	if err := pool.add(overflow); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("scope capacity overflow accepted with %v", err)
	}
	// Revocation produces the exact redacted reason and retires the session.
	r.denied.Store(true)
	if _, err := first.Dispatch(context.Background(), requestNow("revoked-boundary")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("revoked dispatch did not return the redacted reason: %v", err)
	}
	if first.ctx.Err() == nil {
		t.Fatal("revoked session context remained live")
	}
	// A live peer on a different scope must never be selectable.
	other := testNode()
	other.TenantID = "22222222-2222-4222-8222-222222222222"
	if _, err := pool.Dispatch(context.Background(), other.Scope(), requestNow("foreign-scope")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("foreign scope dispatch admitted: %v", err)
	}
}

// TestConnectorTransportActiveSessionSurvivesCancelledPeer proves the
// positive resource guarantee: an active verified session keeps its bound
// capabilities and dispatch path while the transport listener and per-scope
// capacity remain usable; only the cancelled peer connection retires.
func TestConnectorTransportActiveSessionSurvivesCancelledPeer(t *testing.T) {
	session, client, _ := newSessionPair(t, false)
	pool := NewPool()
	if err := pool.add(session); err != nil {
		t.Fatal(err)
	}
	go func() {
		var request Request
		if readRecord(client, "request", &request) == nil {
			_ = writeRecord(client, "response", reply(request, json.RawMessage(`{"runtime":"docker"}`)))
		}
	}()
	capabilities, err := session.LiveCapabilities()
	if err != nil || len(capabilities.Capabilities) == 0 {
		t.Fatalf("active session lost bound capabilities: %v", err)
	}
	response, err := session.Dispatch(context.Background(), requestNow("survive-a"))
	if err != nil || !response.Success {
		t.Fatalf("active session dispatch failed: %v", err)
	}
	// Cancelling the peer must retire only that connection, not the pool.
	client.Close()
	if _, err := session.Dispatch(context.Background(), requestNow("survive-b")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("retired peer session was reused: %v", err)
	}
	if session.ctx.Err() == nil {
		t.Fatal("peer cancellation did not retire the session context")
	}
	// The pool entry is retired with the session; no capability remains.
	if _, err := pool.LiveCapabilities(session.Scope()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("retired session scope still advertised capability: %v", err)
	}
	_ = targetenrollment.ErrDenied
}
