//go:build darwin

package darwin_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// terminalProbeSize returns the current terminal size through stty.
func terminalProbeSize() (int, int, error) {
	out, err := exec.Command("stty", "size").Output()
	if err != nil {
		return 0, 0, err
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) < 2 {
		return 0, 0, err
	}
	cols, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, err
	}
	rows, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, 0, err
	}
	return cols, rows, nil
}

// testNow and testMaxAge provide a fixed reference for freshness checks.
func testNow() time.Time {
	return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
}

func testMaxAge() time.Duration {
	return time.Minute
}

// generateSelfSignedPEM returns a short-lived self-signed certificate. The
// certificate is deliberately not installed into the system trust store, so
// the darwin read-only trust observer must reject it.
func generateSelfSignedPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate darwin test key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatalf("generate darwin test serial: %v", err)
	}
	template := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "darwin-conformance-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create darwin test certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
