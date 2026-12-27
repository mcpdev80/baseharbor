//go:build darwin

package darwin

import (
	"os"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// SupportsColor reports whether the darwin terminal supports color output.
//
// It honors the standard TERM and COLORTERM contract and falls back to a
// conservative no-color estimate when the environment is unset.
func (h *HostAdapter) SupportsColor() bool {
	if color := os.Getenv("COLORTERM"); color != "" {
		return color == "truecolor" || color == "24bit" || color == "256"
	}
	term := os.Getenv("TERM")
	if term == "" {
		return false
	}
	return term != "dumb" && term != "monochrome" && term != "curses"
}

// IsInteractive reports whether the darwin process runs in an interactive terminal.
func (h *HostAdapter) IsInteractive() bool {
	stdoutStat, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return stdoutStat.Mode()&os.ModeCharDevice != 0
}

// Size returns the current terminal width and height in columns and rows.
func (h *HostAdapter) Size() (int, int) {
	if width, height := terminalSize(); width > 0 && height > 0 {
		return width, height
	}
	// Fall back to a portable default when the size is unreadable.
	return 80, 24
}

// Terminal returns the darwin terminal as the shared TerminalCapabilities contract.
func Terminal() hostplatform.TerminalCapabilities {
	return NewHostAdapter()
}

// SetEphemeralDirForTest overrides the secure-material directory. It is
// intended for tests so ephemeral fixtures never touch the host temp dir.
func (h *HostAdapter) SetEphemeralDirForTest(dir string) {
	h.ephemeralDir = dir
}

// ReadOnlyTrust implements read-only trust status on darwin.
//
// It never mutates the Keychain or system trust store; it only reports whether
// a supplied certificate already resolves through the platform trust path.
type ReadOnlyTrust struct {
	adapter *HostAdapter
}

// NewReadOnlyTrust returns a darwin read-only trust observer.
func NewReadOnlyTrust() *ReadOnlyTrust {
	return &ReadOnlyTrust{adapter: NewHostAdapter()}
}

// ValidateCertificate reports whether the PEM certificate resolves through the
// darwin system trust store without mutating any anchor.
func (t *ReadOnlyTrust) ValidateCertificate(certPEM []byte) error {
	if len(certPEM) == 0 {
		return hostplatform.NewUnsupported(
			"truststore.validate",
			"no certificate was supplied",
			"pass a PEM-encoded certificate to inspect",
			"provide the issuer certificate before validating",
		)
	}
	trusted, err := resolveSystemTrust(certPEM)
	if err != nil {
		return hostplatform.NewUnsupported(
			"truststore.validate",
			err.Error(),
			"verify the certificate is PEM-encoded and the host trust tooling is available",
			"re-emit the certificate in PEM form and retry",
		)
	}
	if !trusted {
		return hostplatform.NewUnsupported(
			"truststore.validate",
			"the certificate is not trusted by the darwin system trust store",
			"install the issuer with the operator-approved manual trust step",
			"complete the manual Keychain trust step for this certificate",
		)
	}
	return nil
}

// GetRootCAs returns the darwin system root certificate authorities in PEM form.
func (t *ReadOnlyTrust) GetRootCAs() [][]byte {
	return systemRootCAsPEM()
}

// Trust returns the darwin read-only trust observer as the shared TrustStore contract.
func Trust() hostplatform.TrustStore {
	return NewReadOnlyTrust()
}
