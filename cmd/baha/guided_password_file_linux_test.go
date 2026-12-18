package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// Linux platform seam regression for the guided backup/restore password
// file (card 0429-027): the memfd path stays an owner-only, non-disk
// in-memory file. Moved verbatim from the platform-neutral guided test
// file because its assertions are Linux-specific.
func TestWithInMemoryPasswordFileUsesOwnerOnlyNonDiskFile(t *testing.T) {
	password := []byte("correct horse battery staple")
	err := withInMemoryPasswordFile(password, func(path string) error {
		if !strings.HasPrefix(path, "/proc/self/fd/") {
			t.Fatalf("password path %q is not an in-memory fd path", path)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("password memfd mode=%o want 600", info.Mode().Perm())
		}
		for readNumber := 1; readNumber <= 2; readNumber++ {
			got, err := readBackupPasswordFile(path)
			if err != nil {
				t.Fatalf("password memfd read %d: %v", readNumber, err)
			}
			if !bytes.Equal(got, password) {
				zeroBytes(got)
				t.Fatalf("password memfd content mismatch on read %d", readNumber)
			}
			zeroBytes(got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
