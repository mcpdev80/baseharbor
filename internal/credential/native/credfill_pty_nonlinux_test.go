//go:build !linux

package native_test

import (
	"os/exec"
	"testing"
)

// attachControllingPTY exists only for Linux, where the controlling-terminal
// witness attaches a real PTY (credfill_pty_linux_test.go). This stub keeps
// the portable witness file compiling on every other platform; the witness
// skips itself there through its runtime.GOOS guard before the hook could be
// used, so the stub never replaces a real terminal witness.
func attachControllingPTY(t *testing.T) func(*exec.Cmd) {
	t.Helper()
	return func(*exec.Cmd) {}
}
