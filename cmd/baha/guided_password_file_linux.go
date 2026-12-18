package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// withInMemoryPasswordFile exposes a backup password to fn through an
// anonymous in-memory file (memfd) reached via /proc/self/fd, the Linux
// platform seam of the guided backup/restore password-file path (card
// 0429-027). The handle is owner-only, is closed after fn returns, and fn's
// result is returned unchanged so callers keep the original error.
func withInMemoryPasswordFile(password []byte, fn func(string) error) error {
	fd, err := unix.MemfdCreate("baseharbor-backup-password", unix.MFD_CLOEXEC)
	if err != nil {
		return fmt.Errorf("create in-memory backup password file: %w", err)
	}
	file := os.NewFile(uintptr(fd), "baseharbor-backup-password")
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("create in-memory backup password file handle")
	}
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("protect in-memory backup password file: %w", err)
	}
	if _, err := file.Write(password); err != nil {
		return fmt.Errorf("write in-memory backup password file: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind in-memory backup password file: %w", err)
	}
	path := fmt.Sprintf("/proc/self/fd/%d", fd)
	return fn(path)
}
