package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func TestGuidedHiddenTerminalLineRestoresSettings(t *testing.T) {
	const input = "synthetic-pty-input"
	readFailure := errors.New("synthetic read failure")
	for _, tc := range []struct {
		name      string
		keys      string
		wantLine  string
		wantError error
	}{
		{name: "complete", keys: input + "\n", wantLine: input},
		{name: "ctrl-c", keys: input + "\x03", wantError: context.Canceled},
		{name: "read error", wantError: readFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			master, slave, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			defer slave.Close()
			fd := int(slave.Fd())
			original, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			original.Lflag |= unix.ECHO | unix.ICANON | unix.ISIG
			if err := unix.IoctlSetTermios(fd, unix.TCSETS, original); err != nil {
				t.Fatal(err)
			}
			original, err = unix.IoctlGetTermios(fd, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}

			var source io.Reader = slave
			if tc.wantError == readFailure {
				source = iotest.ErrReader(readFailure)
			}
			out := terminalPromptWriter(func() {
				hidden, err := unix.IoctlGetTermios(fd, unix.TCGETS)
				if err != nil {
					t.Fatal(err)
				}
				if hidden.Lflag&(unix.ECHO|unix.ICANON|unix.ISIG) != 0 {
					t.Fatal("terminal still has echo, canonical processing or signals enabled")
				}
				if _, err := master.WriteString(tc.keys); err != nil {
					t.Fatal(err)
				}
			})
			line, err := readHiddenTerminalLineBuffered(slave, bufio.NewReader(source), out, "Hidden input: ")
			if err != tc.wantError || string(line) != tc.wantLine {
				t.Fatalf("unexpected hidden read result (length %d, error %v)", len(line), err)
			}

			restored, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			if *restored != *original {
				t.Fatal("original terminal settings were not restored")
			}

			events := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
			n, err := unix.Poll(events, 50)
			if err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatal("unexpected output from the PTY during hidden input")
			}
		})
	}
}

type terminalPromptWriter func()

func (w terminalPromptWriter) Write(p []byte) (int, error) {
	if string(p) == "Hidden input: " {
		w()
	}
	return len(p), nil
}
