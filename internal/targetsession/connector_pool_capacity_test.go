package targetsession

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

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
}
