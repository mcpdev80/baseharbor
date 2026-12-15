package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

type devCredentialRenderWriter struct {
	bytes.Buffer
	password []byte
	fail     bool
}

type devCredentialWriteFailure struct{}

func (devCredentialWriteFailure) Write([]byte) (int, error) {
	return 0, errors.New("synthetic JSON writer failure")
}

func (w *devCredentialRenderWriter) Write(p []byte) (int, error) {
	if bytes.Equal(p, w.password) {
		w.password = p
		if w.fail {
			return 0, errors.New("synthetic writer failure")
		}
	}
	return w.Buffer.Write(p)
}

func requireClearedDevCredentialBuffer(t *testing.T, password []byte) {
	t.Helper()
	for i, value := range password {
		if value != 0 {
			t.Fatalf("owned render buffer byte %d was not cleared: %x", i, value)
		}
	}
}

func TestDevAccessHumanRevealClearsOwnedRenderBuffer(t *testing.T) {
	const secret = "synthetic-dev-password-0428-324"
	password := []byte(secret)
	writer := &devCredentialRenderWriter{password: password}
	if err := writeDeveloperCredentials(writer, outputHuman, "admin", "test-target", password, false, false, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(writer.String(), "Password  "+secret) {
		t.Fatalf("explicit human reveal was not preserved: %q", writer.String())
	}
	if len(writer.password) == 0 {
		t.Fatal("human renderer did not write the owned password buffer directly")
	}
	requireClearedDevCredentialBuffer(t, writer.password)
}

func TestDevAccessJSONOmitsPasswordAndClearsOwnedRenderBuffer(t *testing.T) {
	const secret = "synthetic-dev-password-0428-324"
	password := []byte(secret)
	var output bytes.Buffer
	if err := writeDeveloperCredentials(&output, outputJSON, "admin", "test-target", password, false, false, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), secret) || strings.Contains(output.String(), `"password"`) {
		t.Fatalf("JSON exposed the password: %s", output.String())
	}
	requireClearedDevCredentialBuffer(t, password)
}

func TestDevAccessJSONWriterErrorClearsOwnedRenderBuffer(t *testing.T) {
	const secret = "synthetic-dev-password-0428-324"
	password := []byte(secret)
	err := writeDeveloperCredentials(devCredentialWriteFailure{}, outputJSON, "admin", "test-target", password, false, false, false)
	if err == nil || !strings.Contains(err.Error(), "synthetic JSON writer failure") {
		t.Fatalf("JSON write error = %v, want synthetic writer failure", err)
	}
	requireClearedDevCredentialBuffer(t, password)
}

func TestDevAccessHumanRenderErrorClearsOwnedRenderBuffer(t *testing.T) {
	const secret = "synthetic-dev-password-0428-324"
	password := []byte(secret)
	writer := &devCredentialRenderWriter{password: password, fail: true}
	err := writeDeveloperCredentials(writer, outputHuman, "admin", "test-target", password, false, false, false)
	if err == nil || !strings.Contains(err.Error(), "synthetic writer failure") {
		t.Fatalf("write error = %v, want synthetic writer failure", err)
	}
	requireClearedDevCredentialBuffer(t, writer.password)
}
