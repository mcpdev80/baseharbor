//go:build darwin

package darwin

import (
	"os/exec"
	"strconv"
	"strings"
)

// terminalSize returns the darwin terminal width and height.
//
// It asks the shell for the current window size through `stty size`, which is
// available on macOS without extra dependencies. A parse failure yields
// (0, 0) so the caller falls back to the portable default.
func terminalSize() (int, int) {
	out, err := exec.Command("stty", "size").Output()
	if err != nil {
		return 0, 0
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) < 2 {
		return 0, 0
	}
	rows, rowsErr := strconv.Atoi(fields[0])
	cols, colsErr := strconv.Atoi(fields[1])
	if rowsErr != nil || colsErr != nil {
		return 0, 0
	}
	return cols, rows
}
