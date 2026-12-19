package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
)

// withInMemoryPasswordFile exposes a backup password to fn through an
// owner-only temporary file, the native Darwin platform seam of the guided
// backup/restore password-file path (card 0429-027). Darwin has neither
// memfd nor procfs; the file is created 0600 in the user's temporary
// directory, and its content is zeroed and the file removed after fn
// returns. Cleanup is best effort and never replaces fn's result, so
// callers keep the original error.
func withInMemoryPasswordFile(password []byte, fn func(string) error) error {
	file, err := os.CreateTemp("", "baseharbor-backup-password-")
	if err != nil {
		return fmt.Errorf("create temporary backup password file: %w", err)
	}
	path := file.Name()
	closed := false
	cleanup := func() {
		if closed {
			return
		}
		closed = true
		// Best effort: zero the password bytes before removing the file.
		if _, zeroErr := file.WriteAt(bytes.Repeat([]byte{0}, len(password)), 0); zeroErr == nil {
			_ = file.Sync()
		}
		_ = file.Close()
		_ = os.Remove(path)
	}
	defer cleanup()
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("protect temporary backup password file: %w", err)
	}
	if _, err := file.Write(password); err != nil {
		return fmt.Errorf("write temporary backup password file: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind temporary backup password file: %w", err)
	}
	return fn(path)
}
