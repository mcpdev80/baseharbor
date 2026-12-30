package devgateway

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// writeAdaptProbeCertificate writes a self-signed certificate/key pair so the
// pinned Caddy binary can resolve the listener TLS material during adapt.
func writeGatewayAdaptProbeCertificate(t *testing.T, certPath, keyPath string) error {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "baseharbor-gateway-adapt-probe"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(keyPath, keyPEM, 0o600)
}

// runPinnedCaddyAdapt adapts the given Caddyfile with the pinned Caddy binary.
func runGatewayPinnedCaddyAdapt(t *testing.T, binary, path string) (string, error) {
	t.Helper()
	cmd := exec.Command(binary, "adapt", "--config", path, "--adapter", "caddyfile")
	output, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(output)), err
}
