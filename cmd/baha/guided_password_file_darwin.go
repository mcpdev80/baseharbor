package main

import (
	"context"
)

// withGuidedBackupPassword runs one guided backup/restore operation on Darwin
// (card 0429-007, Variant A). Darwin has neither memfd nor procfs, and the
// public --password-file checks keep requiring a real owner-only regular
// file, so the password never becomes a generated file, an argv value or an
// environment entry. Instead the private, operation-scoped in-memory source
// is bound to this operation's context: the guided wrapper invokes the
// backup/restore command in the same process, repeated authorized reads
// return the same validated bytes, and revocation after the operation zeroes
// the owned buffer. There is no disk-backed fallback and no global secret
// registry; cleanup never replaces the operation result.
func withGuidedBackupPassword(ctx context.Context, password []byte, fn func(context.Context, string) error) error {
	op := newGuidedPasswordOperation(password)
	defer op.revoke()
	return fn(withGuidedPasswordOperation(ctx, op), "")
}
