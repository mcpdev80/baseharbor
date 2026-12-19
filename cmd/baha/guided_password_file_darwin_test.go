package main

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

// Focused Darwin adapter test for the guided backup/restore password file
// (card 0429-027): Darwin has no memfd/procfs, so the native seam uses an
// owner-only temporary file. The file must be a regular owner-only file
// while fn runs, its content must be exactly the password bytes, and the
// file must be removed after fn returns. The test stays self-contained
// (stdlib only) so it compiles and runs as a focused Darwin adapter test
// without the wider CLI package; the Linux seam keeps its own regression.
func TestWithInMemoryPasswordFileUsesOwnerOnlyNativeTempFile(t *testing.T) {
	password := []byte("correct horse battery staple")
	seenPath := ""
	err := withInMemoryPasswordFile(password, func(path string) error {
		seenPath = path
		if seenPath == "" {
			t.Fatal("password path is empty")
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() {
			t.Fatalf("password file %q is not a regular file", path)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("password file mode=%o want 600", info.Mode().Perm())
		}
		for readNumber := 1; readNumber <= 2; readNumber++ {
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("password file read %d: %v", readNumber, err)
			}
			if !bytes.Equal(got, password) {
				t.Fatalf("password file content mismatch on read %d", readNumber)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(seenPath); !os.IsNotExist(err) {
		t.Fatalf("password file %q survived the guided call: %v", seenPath, err)
	}
}

// The Darwin seam must not replace the caller's original error, mirroring
// the Linux memfd seam contract.
func TestWithInMemoryPasswordFilePreservesCallerError(t *testing.T) {
	sentinel := errors.New("synthetic caller failure")
	seenPath := ""
	err := withInMemoryPasswordFile([]byte("correct horse battery staple"), func(path string) error {
		seenPath = path
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("caller error was replaced: %v", err)
	}
	if _, err := os.Stat(seenPath); !os.IsNotExist(err) {
		t.Fatalf("password file %q survived the failed guided call: %v", seenPath, err)
	}
}
