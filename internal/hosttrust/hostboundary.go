package hosttrust

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// Capability names used by the typed host trust diagnostics. They follow the
// shared hostplatform vocabulary (for example "truststore.validate").
const (
	// TrustValidateCapability covers observing whether a certificate is
	// trusted by the host system trust store.
	TrustValidateCapability = "truststore.validate"
	// TrustInstallCapability covers automatic BaseHarbor-managed system
	// trust installation on this host.
	TrustInstallCapability = "truststore.install"
	// TrustBrowserCapability covers installing the managed public CA into
	// existing Linux browser certificate stores.
	TrustBrowserCapability = "truststore.browser"
)

// systemTrustVerifier is the package seam focused tests replace to observe
// trust verdicts without the real host pool. Production keeps the default
// host system trust verification.
var systemTrustVerifier = verifyHostSystemTrust

// SystemTrustStore adapts the host system trust store to the shared
// hostplatform.TrustStore boundary (card 0429-028). It is strictly
// read-only: it validates certificates against the host pool and observes
// root CAs, and never installs, removes or rewrites trust material. Every
// mutation stays an explicit, ownership-recorded operation in this package.
type SystemTrustStore struct{}

// Compile-time proof that the adapter satisfies the shared boundary.
var _ hostplatform.TrustStore = SystemTrustStore{}

// ValidateCertificate reports whether a PEM certificate is trusted by the
// host. A certificate the host does not trust is a normal verdict; a trust
// pool that cannot be observed fails closed with a typed capability
// diagnosis instead of silently claiming trust.
func (SystemTrustStore) ValidateCertificate(certPEM []byte) error {
	cert, _, err := ParseCA(certPEM)
	if err != nil {
		return err
	}
	trusted, err := systemTrustVerifier(cert)
	if err != nil {
		return hostplatform.NewUnsupported(TrustValidateCapability,
			"host system trust pool is unreadable: "+err.Error(),
			"restore read access to the host system trust store",
			"run 'baha system trust status' to inspect retained anchors, then retry")
	}
	if !trusted {
		return fmt.Errorf("certificate is not trusted by the host trust store")
	}
	return nil
}

// systemBundlePaths is the package seam focused tests replace to observe
// candidate system CA bundles without reading the real host files.
var systemBundlePaths = defaultSystemBundlePaths

// GetRootCAs observes the first readable system CA bundle as PEM
// certificates. It never mutates the store and reports no roots when no
// bundle is readable, which callers must treat as missing evidence.
func (SystemTrustStore) GetRootCAs() [][]byte {
	for _, path := range systemBundlePaths() {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if roots := decodeCertificateBundle(data); len(roots) > 0 {
			return roots
		}
	}
	return nil
}

func defaultSystemBundlePaths() []string {
	return []string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
		"/etc/ssl/cert.pem",
	}
}

func decodeCertificateBundle(data []byte) [][]byte {
	var roots [][]byte
	for rest := data; len(rest) > 0; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			roots = append(roots, pem.EncodeToMemory(block))
		}
	}
	return roots
}

// systemTrustBackendProbe is the package seam focused tests replace to
// observe install-capability detection without the real host tools.
var systemTrustBackendProbe = DetectSystemBackend

// SystemTrustCapability reports the typed capability verdict for automatic
// BaseHarbor-managed system trust installation on this host. Unsupported
// hosts receive an actionable cause, remediation and next action instead of
// a silent failure.
func SystemTrustCapability() hostplatform.Capability {
	if _, err := systemTrustBackendProbe(); err != nil {
		return hostplatform.NewUnsupported(TrustInstallCapability,
			"automatic host trust installation is unavailable on this host: "+err.Error(),
			"install a supported trust updater (update-ca-certificates or update-ca-trust) or prepare the platform trust tooling",
			"export the public CA with 'baha system trust export --output PATH', install it with the platform trust tooling, then verify with 'baha system trust status'").ToCapability()
	}
	return hostplatform.Capability{Name: TrustInstallCapability, Supported: true}
}

// browserTrustProbe is the package seam focused tests replace to observe
// browser trust support without the real host databases and tools.
var browserTrustProbe = observeBrowserTrust

// BrowserTrustCapability reports the typed capability verdict for installing
// the managed public CA into existing Linux browser certificate stores. It
// observes support read-only and never creates profiles or databases.
func BrowserTrustCapability() hostplatform.Capability {
	databases, certutilInstalled, err := browserTrustProbe()
	if err != nil {
		return hostplatform.NewUnsupported(TrustBrowserCapability,
			"host browser trust support cannot be observed: "+err.Error(),
			"restore read access to the user home directory",
			"run 'baha system trust status' and retry the trust installation").ToCapability()
	}
	switch {
	case len(databases) == 0:
		return hostplatform.NewUnsupported(TrustBrowserCapability,
			"no existing supported browser certificate database found",
			"use a supported existing browser profile, or import the exported public CA manually",
			"export the public CA with 'baha system trust export --output PATH' and import it in the browser").ToCapability()
	case !certutilInstalled:
		return hostplatform.NewUnsupported(TrustBrowserCapability,
			"NSS certutil is not installed",
			"install the NSS certificate tools (Debian/Ubuntu: libnss3-tools)",
			"retry 'baha system trust install --yes' after installing certutil").ToCapability()
	default:
		return hostplatform.Capability{Name: TrustBrowserCapability, Supported: true}
	}
}

// observeBrowserTrust reports the existing browser certificate databases and
// whether the NSS certificate tool is available. It never mutates anything.
func observeBrowserTrust() ([]string, bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, false, err
	}
	_, certutilErr := exec.LookPath("certutil")
	return browserNSSDatabases(home), certutilErr == nil, nil
}

// verifyHostSystemTrust observes the real host system trust pool. It is the
// production default behind the systemTrustVerifier seam.
func verifyHostSystemTrust(cert *x509.Certificate) (bool, error) {
	roots, err := x509.SystemCertPool()
	if err != nil {
		return false, fmt.Errorf("load system trust store: %w", err)
	}
	if roots == nil {
		return false, nil
	}
	_, err = cert.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err == nil {
		return true, nil
	}
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) {
		return false, nil
	}
	return false, nil
}
