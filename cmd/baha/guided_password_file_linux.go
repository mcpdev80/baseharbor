package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// withGuidedBackupPassword runs one guided backup/restore operation with the
// Linux memfd password source (card 0429-007). The password lives only in the
// anonymous in-memory file and fn receives its /proc/self/fd path for the
// same-process command call; this is the previous Linux behavior, preserved
// byte-for-byte. The handle closes when the operation returns, so success,
// failure and cancellation all remove it without replacing the operation
// result. The public --password-file checks stay unchanged for user-supplied
// files; this seam only carries the in-process guided password.
func withGuidedBackupPassword(ctx context.Context, password []byte, fn func(context.Context, string) error) error {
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
	return fn(ctx, path)
}
