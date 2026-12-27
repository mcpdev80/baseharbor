//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// The Linux guided password source keeps the previous memfd behavior
// byte-for-byte (card 0429-007): the password lives only in the anonymous
// in-memory file, fn receives its /proc/self/fd path, and the handle closes
// when the operation returns.

func TestGuidedBackupPasswordLinuxUsesOwnerOnlyMemfd(t *testing.T) {
	password := []byte("correct horse battery staple")
	err := withGuidedBackupPassword(context.Background(), password, func(_ context.Context, path string) error {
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

func TestGuidedBackupPasswordLinuxRemovesHandleAfterOperation(t *testing.T) {
	password := []byte("correct horse battery staple")
	var captured string
	err := withGuidedBackupPassword(context.Background(), password, func(_ context.Context, path string) error {
		captured = path
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if captured == "" {
		t.Fatal("linux guided operation did not receive a memfd path")
	}
	// The deferred Close must have removed the handle; the fd number may be
	// reused only after the close, so the previous path no longer resolves.
	if _, err := os.Stat(captured); err == nil {
		t.Fatalf("password memfd handle %q survived the operation", captured)
	}
}

func TestGuidedBackupPasswordLinuxPreservesOperationResult(t *testing.T) {
	sentinel := errors.New("operation failed")
	var captured string
	err := withGuidedBackupPassword(context.Background(), []byte("correct horse battery staple"), func(_ context.Context, path string) error {
		captured = path
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("cleanup replaced the operation result: %v", err)
	}
	if captured == "" {
		t.Fatal("linux guided operation did not receive a memfd path")
	}
	if _, err := os.Stat(captured); err == nil {
		t.Fatalf("password memfd handle %q survived a failed operation", captured)
	}
}
