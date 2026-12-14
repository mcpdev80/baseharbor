package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"maps"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/openbao"
)

func TestParseTLSSetArgs(t *testing.T) {
	name, cert, key, chain, err := parseTLSSetArgs([]string{"demo", "--cert-file", "cert.pem", "--key-file=key.pem", "--chain-file", "chain.pem"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "demo" || cert != "cert.pem" || key != "key.pem" || chain != "chain.pem" {
		t.Fatalf("unexpected parse result: %q %q %q %q", name, cert, key, chain)
	}
	if _, _, _, _, err := parseTLSSetArgs([]string{"--cert-file", "cert.pem"}); err == nil {
		t.Fatal("expected missing key file to fail")
	}
}

func TestNormalizeCertificateInputSupportsPEMAndDER(t *testing.T) {
	certPEM, _, certDER := testTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	for _, input := range [][]byte{certPEM, certDER} {
		normalized, leaf, err := normalizeCertificateInput(input)
		if err != nil {
			t.Fatal(err)
		}
		if leaf == nil || len(normalized) == 0 {
			t.Fatal("certificate normalization returned empty material")
		}
		block, _ := pem.Decode(normalized)
		if block == nil || block.Type != "CERTIFICATE" {
			t.Fatal("normalized certificate is not PEM")
		}
	}
}

func TestTLSMaterialPairMatchesAndValidityIsInspectable(t *testing.T) {
	certPEM, keyPEM, _ := testTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	_, leaf, err := normalizeCertificateInput(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	if time.Now().Before(leaf.NotBefore) || !time.Now().Before(leaf.NotAfter) {
		t.Fatal("generated test certificate is unexpectedly outside its validity window")
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("generated certificate/key pair does not match: %v", err)
	}

	_, wrongKey, _ := testTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if _, err := tls.X509KeyPair(certPEM, wrongKey); err == nil {
		t.Fatal("expected mismatched private key to fail")
	}
}

// TestValidateTLSMaterialDeniesInvalidPairs the fail-closed TLS denial
// seam: a mismatched key, an expired leaf and a not-yet-valid leaf are all
// refused before any secret is stored, while a valid matching pair passes.
func TestValidateTLSMaterialDeniesInvalidPairs(t *testing.T) {
	validCert, validKey, _ := testTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	_, wrongKey, _ := testTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	expiredCert, expiredKey, _ := testTLSMaterial(t, time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour))
	futureCert, futureKey, _ := testTLSMaterial(t, time.Now().Add(time.Hour), time.Now().Add(2*time.Hour))

	if _, err := validateTLSMaterial(validCert, validKey, "", readSecretFile); err != nil {
		t.Fatalf("valid matching pair was refused: %v", err)
	}
	if _, err := validateTLSMaterial(validCert, wrongKey, "", readSecretFile); err == nil {
		t.Fatal("expected mismatched private key to be denied")
	} else if !strings.Contains(err.Error(), "do not match") {
		t.Fatalf("expected a pair-mismatch denial, got %v", err)
	}
	if _, err := validateTLSMaterial(expiredCert, expiredKey, "", readSecretFile); err == nil {
		t.Fatal("expected an expired certificate to be denied")
	} else if !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected an expiry denial, got %v", err)
	}
	if _, err := validateTLSMaterial(futureCert, futureKey, "", readSecretFile); err == nil {
		t.Fatal("expected a not-yet-valid certificate to be denied")
	} else if !strings.Contains(err.Error(), "not valid before") {
		t.Fatalf("expected a not-before denial, got %v", err)
	}
}

func testTLSMaterial(t *testing.T, notBefore, notAfter time.Time) (certPEM, keyPEM, certDER []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	certDER, err = x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, certDER
}

func TestStoreTLSMaterialRestoresPreviousStateOnPrivateKeyFailure(t *testing.T) {
	writeFailure := errors.New("private key write failed")
	for _, test := range []struct {
		name   string
		before map[string]string
	}{
		{name: "existing pair", before: map[string]string{defaultTLSCertSecret: "previous certificate", defaultTLSKeySecret: "previous key"}},
		{name: "new pair", before: map[string]string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &tlsRollbackStore{values: maps.Clone(test.before), failedKey: defaultTLSKeySecret, failWrite: writeFailure}
			err := storeTLSMaterial(t.Context(), store, "example", []byte("new certificate"), []byte("new key"))
			if !errors.Is(err, writeFailure) {
				t.Fatalf("wanted private key write failure, got %v", err)
			}
			if !maps.Equal(store.values, test.before) {
				t.Fatal("the failed TLS update changed stored secret state")
			}
		})
	}
}

func TestStoreTLSMaterialRollsBackOnUnacknowledgedOrCancelledWrite(t *testing.T) {
	for _, key := range []string{defaultTLSCertSecret, defaultTLSKeySecret} {
		t.Run(key, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			previous := map[string]string{defaultTLSCertSecret: "previous certificate", defaultTLSKeySecret: "previous key"}
			categories := map[string]string{defaultTLSCertSecret: "certificate", defaultTLSKeySecret: "private key"}
			store := &tlsRollbackStore{
				values: maps.Clone(previous), categories: maps.Clone(categories), failedKey: key, failWrite: context.Canceled, onFailure: cancel,
			}
			err := storeTLSMaterial(ctx, store, "example", []byte("new certificate"), []byte("new key"))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected the original cancellation, got %v", err)
			}
			if !maps.Equal(store.values, previous) || !maps.Equal(store.categories, categories) {
				t.Fatal("an unacknowledged TLS write changed stored secret state")
			}
		})
	}
}

func TestStoreTLSMaterialLeavesObservedConcurrentValueInPlace(t *testing.T) {
	writeFailure := errors.New("private key write failed")
	store := &tlsRollbackStore{
		values:    map[string]string{defaultTLSCertSecret: "previous certificate", defaultTLSKeySecret: "previous key"},
		failedKey: defaultTLSKeySecret, failWrite: writeFailure,
	}
	store.onFailure = func() { store.values[defaultTLSCertSecret] = "replacement from another writer" }
	err := storeTLSMaterial(t.Context(), store, "example", []byte("new certificate"), []byte("new key"))
	if !errors.Is(err, writeFailure) || !strings.Contains(err.Error(), "TLS_CERT_FILE changed during the TLS update") {
		t.Fatalf("expected the write error and a rollback conflict, got %v", err)
	}
	if store.values[defaultTLSCertSecret] != "replacement from another writer" || store.values[defaultTLSKeySecret] != "previous key" {
		t.Fatal("rollback changed an observed concurrent value or left the attempted private key")
	}
}

type tlsRollbackStore struct {
	values     map[string]string
	categories map[string]string
	failedKey  string
	failWrite  error
	onFailure  func()
}

func (s *tlsRollbackStore) GetWithCategory(_ context.Context, _, key string) ([]byte, string, error) {
	value, exists := s.values[key]
	if !exists {
		return nil, "", openbao.ErrApplicationSecretNotFound
	}
	return []byte(value), s.categories[key], nil
}

func (s *tlsRollbackStore) SetWithCategory(ctx context.Context, _, key string, value []byte, category string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Model an unsuccessful acknowledgement that can follow a persisted write.
	s.values[key] = string(value)
	if s.categories != nil {
		s.categories[key] = category
	}
	if key == s.failedKey && s.failWrite != nil {
		err := s.failWrite
		s.failWrite = nil
		if s.onFailure != nil {
			s.onFailure()
		}
		return err
	}
	return nil
}

func (s *tlsRollbackStore) Delete(_ context.Context, _, key string) error {
	delete(s.values, key)
	delete(s.categories, key)
	return nil
}
