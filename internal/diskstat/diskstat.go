// Package diskstat provides platform-specific disk capacity observations.
package diskstat

// AvailableBytes returns available disk space in bytes for the given path.
func AvailableBytes(path string) (uint64, error) {
	return availableBytes(path)
}
