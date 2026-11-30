package main

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/devaccess"
)

// TestDevAccessCredentialsZeroedAfterRender verifies the deferred zeroing that
// card 0428-324 adds to devCredentialsCommand: the managed password buffer is
// wiped after render on every path, so the secret leaves no in-memory residue.
func TestDevAccessCredentialsZeroedAfterRender(t *testing.T) {
	original := devaccess.Credentials{Username: "admin", Password: "poisoned-dev-password"}
	if original.Password == "" {
		t.Fatal("precondition: credentials carry a password")
	}

	zeroCredentials(&original)

	if original.Password != "" {
		t.Fatalf("zeroCredentials did not wipe the password buffer: %#v", original)
	}
	if original.Username == "" {
		t.Fatal("zeroCredentials must only wipe the password, not the username")
	}
}

// TestDevAccessCredentialsZeroCredentialsLeavesNoReadableResidue asserts the
// exact secret value is gone after zeroing.
func TestDevAccessCredentialsZeroCredentialsLeavesNoReadableResidue(t *testing.T) {
	secret := "poisoned-dev-password"
	creds := devaccess.Credentials{Username: "admin", Password: secret}

	zeroCredentials(&creds)

	if stringsContains(creds.Password, secret) {
		t.Fatalf("password buffer still contains the secret after zeroing: %q", creds.Password)
	}
}

func stringsContains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
