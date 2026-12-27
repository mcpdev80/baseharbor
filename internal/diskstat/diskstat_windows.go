//go:build windows

package diskstat

import (
	"fmt"
)

func availableBytes(path string) (uint64, error) {
	return 0, fmt.Errorf("syscall.Statfs not available on Windows")
}
