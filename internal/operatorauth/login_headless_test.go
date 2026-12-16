package operatorauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// TestLoginHeadlessCompletionViaCodeFile drives the full operator login with a
// non-browser session: the authorization code is supplied through a file
// (--auth-code-file / AuthCodeFile) instead of the loopback callback. This is
// the documented headless path for SSH/TTY-less hosts.
func TestLoginHeadlessCompletionViaCodeFile(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	var issuer string
	var issuedChallenge atomic.Pointer[string]
	issuedCode, err := randomState()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			writeOperatorAuthJSON(t, w, map[string]any{
				"issuer":                 issuer,
				"authorization_endpoint": issuer + "/authorize",
				"token_endpoint":         issuer + "/token",
				"jwks_uri":               issuer + "/keys",
			})
		case "/keys":
			writeOperatorAuthJSON(t, w, map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"kid": "operator-test",
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
					"e":   "AQAB",
				}},
			})
		case "/authorize":
			query := r.URL.Query()
			challenge := query.Get("code_challenge")
			if query.Get("state") == "" || query.Get("code_challenge_method") != "S256" || challenge == "" {
				http.Error(w, "missing fresh authorization challenge", http.StatusBadRequest)
				return
			}
			issuedChallenge.Store(&challenge)
			_, _ = io.WriteString(w, issuedCode)
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			digest := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			challenge := issuedChallenge.Load()
			if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != issuedCode ||
				challenge == nil || *challenge != base64.RawURLEncoding.EncodeToString(digest[:]) ||
				!issuedChallenge.CompareAndSwap(challenge, nil) {
				http.Error(w, "authorization code is not valid for this PKCE challenge", http.StatusBadRequest)
				return
			}
			now := time.Now()
			idToken := signOperatorAuthIDToken(t, key, map[string]any{
				"iss": issuer,
				"sub": "headless-operator",
				"aud": "baseharbor-cli",
				"exp": now.Add(10 * time.Minute).Unix(),
				"iat": now.Add(-time.Minute).Unix(),
			})
			writeOperatorAuthJSON(t, w, map[string]any{
				"access_token": "opaque-access-token",
				"token_type":   "Bearer",
				"expires_in":   600,
				"id_token":     idToken,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	server.StartTLS()
	defer server.Close()
	issuer = server.URL

	authCodePath := filepath.Join(t.TempDir(), "auth-code.txt")

	runtimeDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = oidc.ClientContext(ctx, server.Client())

	cfg := Config{
		Issuer:       issuer,
		ClientID:     "baseharbor-cli",
		Scopes:       []string{"openid", "profile"},
		CallbackPort: 0, // random loopback port (browser not used headless)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate test OIDC config: %v", err)
	}

	out := &synchronizedBuffer{}
	resultCh := make(chan error, 1)
	go func() {
		_, err := Login(ctx, "local", "test", cfg, out, TrustOptions{AuthCodeFile: authCodePath})
		resultCh <- err
	}()

	var authURL string
	deadline := time.Now().Add(5 * time.Second)
	for authURL == "" && time.Now().Before(deadline) {
		for _, field := range strings.Fields(out.String()) {
			if strings.HasPrefix(field, issuer+"/authorize?") {
				authURL = field
				break
			}
		}
		if authURL == "" {
			select {
			case err := <-resultCh:
				t.Fatalf("login ended before publishing the authorization URL: %v", err)
			default:
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if authURL == "" {
		t.Fatalf("authorization URL was not emitted: %q", out.String())
	}

	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" {
		t.Fatalf("headless authorization request does not use PKCE S256: %s", authURL)
	}
	if query.Get("state") == "" {
		t.Fatalf("headless authorization request missing state: %s", authURL)
	}
	response, err := server.Client().Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	code, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("authorize from the live URL: HTTP %d, %v", response.StatusCode, err)
	}
	if err := os.WriteFile(authCodePath, code, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := <-resultCh; err != nil {
		t.Fatalf("headless operator OIDC login: %v", err)
	}

	if issuedChallenge.Load() != nil {
		t.Fatal("the challenge-bound authorization code was not consumed")
	}

	session, err := LoadSession("local", "test")
	if err != nil {
		t.Fatalf("load persisted operator session: %v", err)
	}
	if session.Subject != "headless-operator" {
		t.Fatalf("headless session subject = %q", session.Subject)
	}
}

func TestLoginHeadlessCodeFileRejectsInvalidInput(t *testing.T) {
	const redirect = "http://127.0.0.1:18080/callback"
	for _, value := range []string{
		"expected-state",
		redirect + "?state=wrong&code=valid-looking",
		redirect + "?state=expected-state&state=duplicate&code=valid-looking",
		"http://127.0.0.1:18081/callback?state=expected-state&code=valid-looking",
	} {
		if _, err := parseAuthCode(value, redirect, "expected-state"); err == nil {
			t.Errorf("unexpectedly accepted invalid input %q", value)
		}
	}
	if got, err := parseAuthCode(redirect+"?state=expected-state&code=valid-looking", redirect, "expected-state"); err != nil || got != "valid-looking" {
		t.Fatalf("matching callback = %q, %v", got, err)
	}
	file := filepath.Join(t.TempDir(), "code")
	if err := os.WriteFile(file, []byte("valid-looking"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readAuthCodeFile(file); err == nil {
		t.Fatal("accepted an authorization file readable by other users")
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, file+"-symlink"); err != nil {
		t.Fatal(err)
	}
	if _, err := readAuthCodeFile(file + "-symlink"); err == nil {
		t.Fatal("accepted a symlink as the authorization file")
	}
}

func TestLoginHeadlessCodeFileCancellation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "code")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := waitForOperatorAuthorization(ctx, nil, file, "", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled login = %v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 125*time.Millisecond)
	defer cancel()
	if _, err := waitForOperatorAuthorization(ctx, nil, file, "", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("empty-file login = %v", err)
	}
}
