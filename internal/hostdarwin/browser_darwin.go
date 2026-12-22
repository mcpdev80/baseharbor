//go:build darwin

package darwin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// OpenURL launches the darwin default browser with the given URL.
//
// It shells out to the native `open` launcher, which defers to the user's
// default browser without inventing one. A missing launcher is reported as a
// typed Unsupported diagnosis so callers can fall back to a copied URL.
func (h *HostAdapter) OpenURL(url string) error {
	path, err := exec.LookPath("open")
	if err != nil {
		return hostplatform.NewUnsupported(
			"browser.open",
			err.Error(),
			"install a macOS desktop session or provide the URL directly",
			"copy "+url+" into the default browser manually",
		)
	}
	cmd := exec.CommandContext(context.Background(), path, url)
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("launch darwin browser: %w: %s", err, string(out))
	}
	return nil
}

// Browser returns the darwin browser as the shared BrowserOpen contract.
func Browser() hostplatform.BrowserOpen {
	return NewHostAdapter()
}

// SecureMaterial implements temporary, securely-deleted materials on darwin.
type SecureMaterial struct {
	adapter *HostAdapter
}

// NewSecureMaterial returns a darwin secure-material holder.
func NewSecureMaterial() *SecureMaterial {
	return &SecureMaterial{adapter: NewHostAdapter()}
}

// NewSecureMaterialForAdapter returns a darwin secure-material holder bound to
// the given adapter, so its materials are written to the adapter's ephemeral
// directory. It is used by tests that isolate the working directory.
func NewSecureMaterialForAdapter(adapter *HostAdapter) *SecureMaterial {
	return &SecureMaterial{adapter: adapter}
}

// Create writes content to a fresh owned file and returns a handle for it.
func (m *SecureMaterial) Create(content []byte) (hostplatform.EphemeralHandle, error) {
	path, err := writeFileAtomically(m.adapter.ephemeralRoot(), content, 0o600)
	if err != nil {
		return nil, err
	}
	return &ephemeralHandle{path: path}, nil
}

// Revoke deletes the material behind a handle and clears the handle path.
func (m *SecureMaterial) Revoke(handle hostplatform.EphemeralHandle) error {
	ephemeral, ok := handle.(*ephemeralHandle)
	if !ok || ephemeral == nil {
		return errors.New("invalid ephemeral handle")
	}
	if ephemeral.path == "" {
		return nil
	}
	err := os.Remove(ephemeral.path)
	ephemeral.path = ""
	return err
}

// SecureMaterials returns the darwin secure-material holder as the shared
// SecureEphemeralMaterial contract.
func SecureMaterials() hostplatform.SecureEphemeralMaterial {
	return NewSecureMaterial()
}

type ephemeralHandle struct {
	path string
}

// ID returns the handle identifier.
func (e *ephemeralHandle) ID() string {
	if e == nil || e.path == "" {
		return ""
	}
	return baseName(e.path)
}
