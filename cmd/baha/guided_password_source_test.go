package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The guided password source is a private, operation-scoped in-memory
// authority (card 0429-007): repeated authorized reads serve the same
// validated bytes, revocation zeroes the owned buffer, and no global or
// cross-operation registry exists.

func TestGuidedPasswordOperationRepeatedAuthorizedReads(t *testing.T) {
	password := []byte("correct horse battery staple")
	op := newGuidedPasswordOperation(password)
	for readNumber := 1; readNumber <= 3; readNumber++ {
		got, err := op.read()
		if err != nil {
			t.Fatalf("guided password read %d: %v", readNumber, err)
		}
		if !bytes.Equal(got, password) {
			t.Fatalf("guided password content mismatch on read %d", readNumber)
		}
		// The returned copy is caller-owned: mutating and zeroing it must
		// not poison the operation source for later reads.
		got[0] ^= 0xFF
		zeroBytes(got)
	}
}

func TestGuidedPasswordOperationCopiesConstructionInput(t *testing.T) {
	secret := []byte("correct horse battery staple")
	op := newGuidedPasswordOperation(secret)
	secret[0] = 'X'
	got, err := op.read()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte("correct horse battery staple")) {
		t.Fatalf("operation source aliases the caller buffer: %q", got)
	}
	zeroBytes(got)
}

func TestGuidedPasswordOperationRevokeZeroesOwnedBuffer(t *testing.T) {
	op := newGuidedPasswordOperation([]byte("correct horse battery staple"))
	if _, err := op.read(); err != nil {
		t.Fatal(err)
	}
	op.revoke()
	for _, b := range op.password {
		if b != 0 {
			t.Fatal("revoked password buffer was not zeroed")
		}
	}
	if _, err := op.read(); err == nil {
		t.Fatal("read after revoke must fail")
	}
	op.revoke() // idempotent
}

func TestGuidedPasswordOperationPreservesPasswordValidation(t *testing.T) {
	if _, err := newGuidedPasswordOperation([]byte("short\n")).read(); err == nil {
		t.Fatal("short guided password must fail")
	}
	got, err := newGuidedPasswordOperation([]byte("correct horse battery staple\r\n")).read()
	if err != nil || string(got) != "correct horse battery staple" {
		t.Fatalf("guided password normalization: %q err=%v", got, err)
	}
	zeroBytes(got)
	if _, err := newGuidedPasswordOperation(bytes.Repeat([]byte("x"), maxBackupPasswordFileBytes+1)).read(); err == nil {
		t.Fatal("oversized guided password must fail")
	}
}

func TestGuidedPasswordOperationContextBinding(t *testing.T) {
	if _, ok := guidedPasswordOperationFromContext(context.Background()); ok {
		t.Fatal("empty context must not carry a password source")
	}
	if _, ok := guidedPasswordOperationFromContext(withGuidedPasswordOperation(context.Background(), nil)); ok {
		t.Fatal("nil password source must not bind")
	}
	op := newGuidedPasswordOperation([]byte("correct horse battery staple"))
	bound := withGuidedPasswordOperation(context.Background(), op)
	got, ok := guidedPasswordOperationFromContext(bound)
	if !ok || got != op {
		t.Fatal("bound password source lost")
	}
	// Operations never share sources: a stale or foreign context cannot
	// activate another operation's password.
	other := newGuidedPasswordOperation([]byte("another valid password"))
	otherCtx := withGuidedPasswordOperation(context.Background(), other)
	if foreign, ok := guidedPasswordOperationFromContext(otherCtx); !ok || foreign == op {
		t.Fatal("operations must not share password sources")
	}
	op.revoke()
	if _, err := op.read(); err == nil {
		t.Fatal("revoked source must fail")
	}
	if _, err := other.read(); err != nil {
		t.Fatalf("unrelated operation lost its source: %v", err)
	}
}

func TestReadGuidedBackupPasswordKeepsPublicChecks(t *testing.T) {
	// Public channel: owner-only regular file with unchanged validation.
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte("correct horse battery staple\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readGuidedBackupPassword(context.Background(), path)
	if err != nil {
		t.Fatalf("public password file: %v", err)
	}
	if string(got) != "correct horse battery staple" {
		t.Fatalf("public password file content = %q", got)
	}
	zeroBytes(got)

	if _, err := readGuidedBackupPassword(context.Background(), filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing password file must fail")
	}
	loose := filepath.Join(t.TempDir(), "loose")
	if err := os.WriteFile(loose, []byte("correct horse battery staple\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readGuidedBackupPassword(context.Background(), loose); err == nil {
		t.Fatal("group/world-accessible password file must fail")
	}

	// Guided channel: the operation source serves the in-process command
	// without any file involvement.
	op := newGuidedPasswordOperation([]byte("correct horse battery staple"))
	opCtx := withGuidedPasswordOperation(context.Background(), op)
	got, err = readGuidedBackupPassword(opCtx, "")
	if err != nil || string(got) != "correct horse battery staple" {
		t.Fatalf("operation password: %q err=%v", got, err)
	}
	zeroBytes(got)
	if _, err := readGuidedBackupPassword(opCtx, "/tmp/anything"); err == nil {
		t.Fatal("operation source combined with a password file must fail")
	}
}

func TestGuidedPasswordOperationSatisfiesParserRequirement(t *testing.T) {
	op := newGuidedPasswordOperation([]byte("correct horse battery staple"))
	opCtx := withGuidedPasswordOperation(context.Background(), op)

	// Without an operation source the public requirements stay unchanged.
	if _, _, _, err := parseAppBackupArgs(context.Background(), []string{"mailflow"}); err == nil {
		t.Fatal("public backup invocation must still require --password-file")
	}
	if _, _, _, err := parseAppRestoreArgs(context.Background(), []string{"backup.bhbackup"}); err == nil {
		t.Fatal("public restore invocation must still require --password-file")
	}

	// The in-process guided operation may omit the path; the bound source
	// carries the password instead.
	name, _, passwordPath, err := parseAppBackupArgs(opCtx, []string{"mailflow"})
	if err != nil || name != "mailflow" || passwordPath != "" {
		t.Fatalf("guided backup args: name=%q path=%q err=%v", name, passwordPath, err)
	}
	backupPath, _, passwordPath, err := parseAppRestoreArgs(opCtx, []string{"backup.bhbackup"})
	if err != nil || backupPath != "backup.bhbackup" || passwordPath != "" {
		t.Fatalf("guided restore args: backup=%q path=%q err=%v", backupPath, passwordPath, err)
	}
}
