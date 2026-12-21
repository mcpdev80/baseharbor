//go:build darwin

package darwin

import (
	"os"
	"path/filepath"
)

// writeFileAtomically writes data to a fresh owned file and reports its path.
func writeFileAtomically(dir string, data []byte, perm uint32) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	handle, err := os.CreateTemp(dir, "baha-ephemeral-*")
	if err != nil {
		return "", err
	}
	path := handle.Name()
	if err := handle.Chmod(permToOS(perm)); err != nil {
		_ = handle.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := handle.Write(data); err != nil {
		_ = handle.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := handle.Sync(); err != nil {
		_ = handle.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := handle.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// baseName returns the final path element without path separators.
func baseName(path string) string {
	return filepath.Base(path)
}
