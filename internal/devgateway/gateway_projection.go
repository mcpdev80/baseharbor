package devgateway

import (
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func projectReadable(source, target string) error {
	return projectReadableMode(source, target, 0o644)
}

func projectReadableMode(source, target string, mode os.FileMode) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("%s is empty", filepath.Base(source))
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func projectUpstreamClientIdentity(files Files, route Route, index int) (string, error) {
	cert, err := tls.LoadX509KeyPair(route.ClientCertificate, route.ClientKey)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(cert.Certificate[0])
	name := fmt.Sprintf("route-%03d-%x", index, digest[:8])
	dir := filepath.Join(filepath.Dir(files.Caddyfile), "upstream-clients")
	// This container-readable projection stays below the private Target state
	// directory. The credential source keeps the provider's original modes.
	if err := projectReadable(route.ClientCertificate, filepath.Join(dir, name+"-cert.pem")); err != nil {
		return "", err
	}
	if err := projectReadable(route.ClientKey, filepath.Join(dir, name+"-key.pem")); err != nil {
		return "", err
	}
	return name, nil
}

func removeUnusedUpstreamClientIdentities(files Files, routes []Route) error {
	dir := filepath.Join(filepath.Dir(files.Caddyfile), "upstream-clients")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	inUse := make(map[string]bool, len(routes)*2)
	for _, route := range routes {
		if name := route.projectedClientIdentity; name != "" {
			inUse[name+"-cert.pem"] = true
			inUse[name+"-key.pem"] = true
		}
	}
	for _, entry := range entries {
		if !inUse[entry.Name()] {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
