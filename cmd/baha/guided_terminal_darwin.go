package main

import "golang.org/x/sys/unix"

const (
	terminalGetSettings = unix.TIOCGETA
	terminalSetSettings = unix.TIOCSETA
)
