//go:build darwin

package darwin

import (
	"os"
	"path/filepath"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// dirOf returns the parent directory of a path.
func dirOf(path string) string {
	return filepath.Dir(path)
}

// ReadFile reads a file from the darwin host filesystem.
func (h *HostAdapter) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// WriteFile writes data to a fresh owned file on the darwin host filesystem.
//
// The write is atomic: data lands in a temporary file that is renamed into
// place, so a partially written file never lingers at the destination.
func (h *HostAdapter) WriteFile(path string, data []byte, perm uint32) error {
	dir := dirOf(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".baha-write-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(permToOS(perm)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// Stat returns metadata about a darwin host filesystem entry.
func (h *HostAdapter) Stat(path string) (hostplatform.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return hostplatform.FileInfo{}, err
	}
	return fileInfoFrom(info), nil
}

// MkdirAll creates a directory and all parents on the darwin host filesystem.
func (h *HostAdapter) MkdirAll(path string, perm uint32) error {
	return os.MkdirAll(path, permToOS(perm))
}

func permToOS(perm uint32) os.FileMode {
	if perm == 0 {
		// A caller that omits an explicit permission still receives a
		// private file rather than a group-readable one.
		return 0o600
	}
	return os.FileMode(perm & 0o777)
}

func fileInfoFrom(info os.FileInfo) hostplatform.FileInfo {
	return hostplatform.FileInfo{
		Name:    info.Name(),
		Size:    info.Size(),
		Mode:    uint32(info.Mode()),
		IsDir:   info.IsDir(),
		ModTime: info.ModTime().Unix(),
	}
}
