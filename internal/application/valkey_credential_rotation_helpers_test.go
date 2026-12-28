package application

import (
	"strings"
	"testing"
)

// TestValkeyMemberCLIArgsSingle verifies that a single-instance Valkey
// (count==1) receives native TLS connection arguments with the CA cert.
func TestValkeyMemberCLIArgsSingle(t *testing.T) {
	m := New("cache", "dev", false, true, false)
	instance := ValkeyInstanceNames(m)[0]
	if valkeyMemberCount(m, instance) != 1 {
		t.Fatalf("test requires single instance (count==1), got count=%d", valkeyMemberCount(m, instance))
	}
	args := valkeyMemberCLIArgs(m, instance)
	if !strings.Contains(args, "--tls") || !strings.Contains(args, "--cacert") {
		t.Errorf("single-instance CLI args missing native TLS flags: %q", args)
	}
	if !strings.Contains(args, "/run/baseharbor/tls/ca.pem") {
		t.Errorf("single-instance CLI args missing CA cert path: %q", args)
	}
	if !strings.Contains(args, "-h localhost -p 6379") {
		t.Errorf("single-instance CLI args missing host/port: %q", args)
	}
}

// TestValkeyMemberCLIArgsHA verifies that HA Valkey members (count>1) receive
// plaintext connection arguments because the HAProxy gateway terminates TLS
// externally; the internal member transport stays plaintext.
func TestValkeyMemberCLIArgsHA(t *testing.T) {
	m := New("cache", "dev", false, true, false)
	ha := true
	m = WithAvailabilityOverride(m, "cache", &ha, 3)
	instance := ValkeyInstanceNames(m)[0]
	if valkeyMemberCount(m, instance) <= 1 {
		t.Fatalf("test requires HA (count>1), got count=%d", valkeyMemberCount(m, instance))
	}
	args := valkeyMemberCLIArgs(m, instance)
	if strings.Contains(args, "--tls") || strings.Contains(args, "--cacert") {
		t.Errorf("HA member CLI args must not contain native TLS flags (plaintext internal): %q", args)
	}
	if !strings.Contains(args, "-h localhost -p 6379") {
		t.Errorf("HA member CLI args missing host/port: %q", args)
	}
}

// TestValkeyMemberCLIArgsKeySingle verifies the decision for a KeyValue single
// instance, matching the app-local single realization path used by the card.
func TestValkeyMemberCLIArgsKeySingle(t *testing.T) {
	m := New("cache", "dev", false, true, false)
	m = WithKeyValueInstances(m, "store")
	instance := "store"
	if valkeyMemberCount(m, instance) != 1 {
		t.Fatalf("test requires single KeyValue instance (count==1), got count=%d", valkeyMemberCount(m, instance))
	}
	args := valkeyMemberCLIArgs(m, instance)
	if !strings.Contains(args, "--tls") || !strings.Contains(args, "--cacert") {
		t.Errorf("single KeyValue CLI args missing native TLS flags: %q", args)
	}
}

// TestValkeyMemberCLIArgsKeyHA verifies the decision for a KeyValue HA instance.
func TestValkeyMemberCLIArgsKeyHA(t *testing.T) {
	m := New("cache", "dev", false, true, false)
	m = WithKeyValueInstances(m, "store")
	ha := true
	m = WithAvailabilityOverride(m, "key_value", &ha, 3)
	instance := "store"
	if valkeyMemberCount(m, instance) <= 1 {
		t.Fatalf("test requires HA KeyValue (count>1), got count=%d", valkeyMemberCount(m, instance))
	}
	args := valkeyMemberCLIArgs(m, instance)
	if strings.Contains(args, "--tls") || strings.Contains(args, "--cacert") {
		t.Errorf("HA KeyValue member CLI args must not contain native TLS flags: %q", args)
	}
}
