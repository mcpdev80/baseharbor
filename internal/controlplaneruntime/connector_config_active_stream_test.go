package controlplaneruntime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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

// eventFor creates a streamEvent with the correct structure for testing.
func eventFor(open targetsession.StreamOpen, kind string, sequence uint64) targetsession.StreamEvent {
	return targetsession.StreamEvent{
		ContractVersion: "baseharbor.target-access/v1",
		ProtocolVersion: "1",
		StreamID:        open.StreamID,
		CorrelationID:   open.CorrelationID,
		Sequence:        sequence,
		ObservedAt:      time.Now().UTC(),
		Type:            kind,
	}
}

// readRecord and writeRecord are wrapper functions for the exported versions.
func readRecord(conn *tls.Conn, record string, destination any) error {
	return targetsession.ReadRecord(conn, record, destination)
}

func writeRecord(conn *tls.Conn, record string, value any) error {
	return targetsession.WriteRecord(conn, record, value)
}

// TestConnectorTransportActiveStreamPreservationDuringPeerCancellation proves that
// an already-active stream (opened via pool.OpenStream with a logs contract) survives
// the cancellation of another peer on the same listener. Session B opens a logs stream,
// confirms B-ready and first payload, then A is dispatched and cancelled. B's stream
// continues to deliver payload, proving that the already running stream survives peer cancellation.
func TestConnectorTransportActiveStreamPreservationDuringPeerCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Setup: create a test CA issuer and Core identity with SPIFFE URI.
	issuer := serviceissuer.New(t)
	coreURI, _ := url.Parse("spiffe://baseharbor/platform/core/active-stream-preserve")
	coreCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{
		CommonName: "core.active-stream.test",
		DNSNames:   []string{"core.active-stream.test"},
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

	// Create two test node scopes: A (node-cancel) and B (node-preserve).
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
		NodeID:   "node-preserve",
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
			ServerName:   "core.active-stream.test",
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
				{Name: "runtime.logs.read", Available: true},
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

	// Start response loop for A. Send signal when we receive the cancel-a request.
	aRequestReceived := make(chan struct{})
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		for {
			var req boundaryTestRequest
			if err := boundaryTestReadRecord(connA, "request", &req); err != nil {
				return
			}
			// Signal when we receive the cancel-a request.
			if req.RequestID == "cancel-a" {
				select {
				case aRequestReceived <- struct{}{}:
				default:
				}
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
					Node:            nodeA,
					Capabilities: []boundaryTestCapability{
						{Name: "runtime.detect", Available: true},
					},
				},
			}
			if err := boundaryTestWriteRecord(connA, "response", resp); err != nil {
				return
			}
		}
	}()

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

	// Start B's stream peer goroutine that handles the logs stream protocol.
	bStreamReady := make(chan struct{})
	bStreamFirstPayload := make(chan error, 1)
	bStreamSecondData := make(chan error, 1)
	bStreamDone := make(chan error, 1)

	go func() {
		// B's connector must handle the stream_open request.
		var streamOpen targetsession.StreamOpen
		if err := readRecord(connB, "stream_open", &streamOpen); err != nil {
			bStreamDone <- fmt.Errorf("failed to read stream_open: %w", err)
			return
		}

		// Send ready event.
		ready := eventFor(streamOpen, "ready", 1)
		if err := writeRecord(connB, "stream_event", ready); err != nil {
			bStreamDone <- fmt.Errorf("failed to write ready: %w", err)
			return
		}
		close(bStreamReady)

		// Send first data payload.
		data1 := eventFor(streamOpen, "data", 2)
		data1.Data = []byte("line-one\n")
		if err := writeRecord(connB, "stream_event", data1); err != nil {
			bStreamDone <- fmt.Errorf("failed to write first data: %w", err)
			return
		}
		bStreamFirstPayload <- nil

		// Wait for signal to send second data.
		select {
		case <-time.After(10 * time.Second):
			bStreamDone <- errors.New("timeout waiting for second data signal")
			return
		case <-bStreamSecondData:
			// Continue to send second data.
		}

		// Send second data payload.
		data2 := eventFor(streamOpen, "data", 3)
		data2.Data = []byte("line-two\n")
		if err := writeRecord(connB, "stream_event", data2); err != nil {
			bStreamDone <- fmt.Errorf("failed to write second data: %w", err)
			return
		}

		// Send end event.
		end := eventFor(streamOpen, "end", 4)
		if err := writeRecord(connB, "stream_event", end); err != nil {
			bStreamDone <- fmt.Errorf("failed to write end: %w", err)
			return
		}

		bStreamDone <- nil
	}()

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

	// KEY EVIDENCE: Open a real logs stream on B via pool.OpenStream.
	streamOpen := targetsession.StreamOpen{
		ContractVersion: "baseharbor.target-access/v1",
		ProtocolVersion: "1",
		StreamID:        "preserve-b-stream",
		CorrelationID:   "preserve-b-stream",
		TargetID:        nodeB.TargetID,
		ResourceID:      "preserve-b-resource",
		Kind:            "logs",
		DeadlineAt:      time.Now().UTC().Add(30 * time.Second),
		Logs: &targetsession.LogOptions{
			Tail:   10,
			Follow: true,
		},
	}
	stream, err := pool.OpenStream(ctx, nodeB.Scope(), streamOpen)
	if err != nil {
		t.Fatalf("failed to open logs stream on B: %v", err)
	}
	defer stream.Close()

	// Wait for B-ready.
	select {
	case <-bStreamReady:
	case <-time.After(10 * time.Second):
		t.Fatal("B stream did not become ready within bounded wait")
	}

	// Wait for first payload from B.
	select {
	case err := <-bStreamFirstPayload:
		if err != nil {
			t.Fatalf("B stream failed to send first payload: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("B stream did not deliver first payload within bounded wait")
	}

	// Read first payload from the stream.
	buf := make([]byte, 1024)
	n, err := stream.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("failed to read first payload from stream: %v", err)
	}
	if n == 0 && err == nil {
		t.Fatal("stream returned empty payload")
	}
	if string(buf[:n]) != "line-one\n" {
		t.Fatalf("unexpected first payload: %s", string(buf[:n]))
	}

	// Now start A's dispatch that will be cancelled.
	aDispatchCtx, aDispatchCancel := context.WithCancel(ctx)
	aDispatchDone := make(chan error, 1)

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
		_, err := pool.Dispatch(aDispatchCtx, nodeA.Scope(), request)
		aDispatchDone <- err
	}()

	// Wait for A's request to be received, then cancel A.
	select {
	case <-aRequestReceived:
		// A's request received, now cancel A.
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch request A was not received within bounded wait")
	}
	aDispatchCancel()

	// A's dispatch must return an error within a bounded wait.
	select {
	case err := <-aDispatchDone:
		if err == nil {
			t.Fatal("cancelled dispatch A returned success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled dispatch A did not return within bounded wait")
	}

	// A's session context must be retired.
	for i := 0; i < 50; i++ {
		if _, err := pool.LiveCapabilities(nodeA.Scope()); err != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := pool.LiveCapabilities(nodeA.Scope()); err == nil {
		t.Fatal("cancelled session A still advertised capability")
	}

	// Signal B to send second data payload.
	close(bStreamSecondData)

	// CRITICAL EVIDENCE: B's stream must still be alive after A's cancellation.
	// Read more payload from B's stream.
	buf2 := make([]byte, 1024)
	n2, err := stream.Read(buf2)
	if err != nil && err != io.EOF {
		t.Fatalf("B stream did not deliver payload after A cancellation: %v", err)
	}
	if n2 == 0 && err == nil {
		t.Fatal("stream returned empty payload after A cancellation")
	}
	if string(buf2[:n2]) != "line-two\n" {
		t.Fatalf("unexpected second payload: %s", string(buf2[:n2]))
	}

	// Wait for stream to end cleanly.
	select {
	case err := <-bStreamDone:
		if err != nil {
			t.Fatalf("B stream peer failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("B stream did not complete within bounded wait")
	}

	// Verify clean end with EOF.
	buf3 := make([]byte, 1024)
	_, err = stream.Read(buf3)
	if err != io.EOF {
		t.Fatalf("expected EOF after stream end, got: %v", err)
	}

	// Verify Wait returns successfully.
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	_, err = stream.Wait(waitCtx)
	if err != nil {
		t.Fatalf("stream.Wait failed: %v", err)
	}

	// This test proves:
	// 1. A session (B) with an already-active stream (opened via pool.OpenStream)
	//    is preserved when another peer (A) on the same listener is cancelled.
	// 2. B's stream was opened BEFORE A was cancelled and continues to deliver
	//    payload after A's cancellation, proving that the already running stream
	//    survives.
	// 3. A's cancellation retires only A's session, not B's active stream.
	// 4. The stream ends cleanly with EOF and successful Wait.
	// Fresh reconnect after cancellation is proven in
	// TestConnectorTransportCancellationAndReconnect.
	_ = doneA
}
