//go:build darwin

package main

import (
	"bytes"
	"context"
	"testing"
)

// Darwin has no memfd and no procfs, so the guided operation binds the
// private, operation-scoped in-memory source to its context instead of a
// password file path (card 0429-007, Variant A). This wiring test compiles
// and runs in the native Darwin lane; the exact-host build/vet gate guards
// compilation on every PR.

func TestGuidedBackupPasswordDarwinBindsOperationSource(t *testing.T) {
	password := []byte("correct horse battery staple")
	var bound *guidedPasswordOperation
	err := withGuidedBackupPassword(context.Background(), password, func(ctx context.Context, passwordPath string) error {
		if passwordPath != "" {
			t.Fatalf("darwin guided operation must not receive a password file path, got %q", passwordPath)
		}
		op, ok := guidedPasswordOperationFromContext(ctx)
		if !ok {
			t.Fatal("darwin guided operation lost its private password source")
		}
		bound = op
		for readNumber := 1; readNumber <= 2; readNumber++ {
			got, err := op.read()
			if err != nil {
				t.Fatalf("darwin password read %d: %v", readNumber, err)
			}
			if !bytes.Equal(got, password) {
				zeroBytes(got)
				t.Fatalf("darwin password content mismatch on read %d", readNumber)
			}
			zeroBytes(got)
		}
		// The in-process command resolves the password through the bound
		// source; no file is created or read.
		resolved, err := readGuidedBackupPassword(ctx, "")
		if err != nil {
			t.Fatalf("darwin operation password resolution: %v", err)
		}
		zeroBytes(resolved)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if bound == nil {
		t.Fatal("darwin guided operation never bound its password source")
	}
	// After the operation the source is revoked and its buffer zeroed.
	if _, err := bound.read(); err == nil {
		t.Fatal("darwin password source must be revoked after the operation")
	}
	for _, b := range bound.password {
		if b != 0 {
			t.Fatal("darwin password buffer was not zeroed after the operation")
		}
	}
}
