//go:build linux || darwin

package main

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func hideTerminalInput(fd int) (restore func(), err error) {
	original, err := unix.IoctlGetTermios(fd, terminalGetSettings)
	if err != nil {
		return nil, fmt.Errorf("inspect terminal settings for secure password entry: %w", err)
	}

	hidden := *original
	hidden.Lflag &^= unix.ECHO | unix.ICANON | unix.ISIG
	hidden.Iflag &^= unix.ICRNL | unix.IXON
	hidden.Cc[unix.VMIN] = 1
	hidden.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, terminalSetSettings, &hidden); err != nil {
		return nil, fmt.Errorf("disable terminal echo for secure password entry: %w", err)
	}

	return func() {
		// Preserve the result of reading the hidden input.
		_ = unix.IoctlSetTermios(fd, terminalSetSettings, original)
	}, nil
}
