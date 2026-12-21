package hostplatform

import (
	"os"
	"strings"
)

// osFilesystem implements Filesystem using the real OS.
type osFilesystem struct{}

// NewOSFilesystem creates a new Filesystem implementation that uses the real OS.
func NewOSFilesystem() Filesystem {
	return &osFilesystem{}
}

// ReadFile reads a file from the real filesystem.
func (fs *osFilesystem) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// WriteFile writes data to a file on the real filesystem.
func (fs *osFilesystem) WriteFile(path string, data []byte, perm uint32) error {
	return os.WriteFile(path, data, os.FileMode(perm))
}

// Stat returns metadata about a file or directory from the real filesystem.
func (fs *osFilesystem) Stat(path string) (FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return FileInfo{}, err
	}
	return FileInfo{
		Name:  info.Name(),
		Size:  info.Size(),
		Mode:  uint32(info.Mode()),
		IsDir: info.IsDir(),
	}, nil
}

// MkdirAll creates a directory and all parent directories on the real filesystem.
func (fs *osFilesystem) MkdirAll(path string, perm uint32) error {
	return os.MkdirAll(path, os.FileMode(perm))
}

// GetEnv retrieves an environment variable, falling back to default if not set.
// This is a helper for WSL2 detection that needs to read environment variables.
func GetEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// ContainsString checks if a string contains a substring (case-insensitive).
func ContainsString(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}
