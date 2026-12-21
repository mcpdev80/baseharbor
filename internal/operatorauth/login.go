package operatorauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/mcpdev80/baseharbor/internal/auth"
	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/identity"
	"golang.org/x/oauth2"
)

type Interactive struct {
	In     io.Reader
	Out    io.Writer
	ErrOut io.Writer
}

// callbackResult carries either a successful authorization code or an error
// from the OIDC loopback callback.
type callbackResult struct {
	code string
	err  error
}

type interactiveKey struct{}

func WithInteractive(ctx context.Context, in io.Reader, out, errOut io.Writer) context.Context {
	return context.WithValue(ctx, interactiveKey{}, Interactive{In: in, Out: out, ErrOut: errOut})
}

func InteractiveFromContext(ctx context.Context) (Interactive, bool) {
	value, ok := ctx.Value(interactiveKey{}).(Interactive)
	return value, ok && value.Out != nil
}

func interactiveFromContext(ctx context.Context) (Interactive, bool) {
	return InteractiveFromContext(ctx)
}

func Login(ctx context.Context, target, environment string, cfg Config, out io.Writer, opts TrustOptions) (*identity.Principal, error) {
	return LoginWithVerifiedSetup(ctx, target, environment, cfg, out, opts, nil)
}

// LoginWithVerifiedSetup runs first-owner setup after verifying the initial
// token and before persisting a session. Setup may request a freshly signed ID
// token after updating membership claims. The refresh token stays in memory.
func LoginWithVerifiedSetup(ctx context.Context, target, environment string, cfg Config, out io.Writer, opts TrustOptions, setup func(context.Context, *identity.Principal) (string, error)) (*identity.Principal, error) {
	dialerClient, err := discoveryClient(ctx, target, cfg, opts)
	if err != nil {
		return nil, err
	}
	if dialerClient != nil {
		ctx = oidc.ClientContext(ctx, dialerClient)
	}

	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("discover operator OIDC provider: %w", err)
	}

	listenAddr := "127.0.0.1:0"
	if cfg.CallbackPort > 0 {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", cfg.CallbackPort)
	}
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("open local OIDC callback: %w", err)
	}
	defer listener.Close()

	port := listener.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	oauthCfg := oauth2.Config{
		ClientID:    cfg.ClientID,
		Endpoint:    provider.Endpoint(),
		RedirectURL: redirectURI,
		Scopes:      append([]string(nil), cfg.Scopes...),
	}

	state, err := randomState()
	if err != nil {
		return nil, err
	}
	verifier := oauth2.GenerateVerifier()
	authURL := oauthCfg.AuthCodeURL(
		state,
		oauth2.AccessTypeOffline,
		oauth2.S256ChallengeOption(verifier),
	)

	resultCh := make(chan callbackResult, 1)
	reportCallback := func(result callbackResult) {
		select {
		case resultCh <- result:
		default:
		}
	}
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/callback" {
				http.NotFound(w, r)
				return
			}
			if r.URL.Query().Get("state") != state {
				http.Error(w, "Invalid OIDC state.", http.StatusBadRequest)
				reportCallback(callbackResult{err: errors.New("OIDC callback state mismatch")})
				return
			}
			if providerErr := strings.TrimSpace(r.URL.Query().Get("error")); providerErr != "" {
				http.Error(w, "OIDC login failed.", http.StatusBadRequest)
				reportCallback(callbackResult{err: errors.New("OIDC provider rejected the login")})
				return
			}
			code := strings.TrimSpace(r.URL.Query().Get("code"))
			if code == "" {
				http.Error(w, "OIDC authorization code missing.", http.StatusBadRequest)
				reportCallback(callbackResult{err: errors.New("OIDC authorization code missing")})
				return
			}
			_, _ = io.WriteString(w, "BaseHarbor login successful. You can close this window.")
			reportCallback(callbackResult{code: code})
		}),
	}
	go func() {
		_ = server.Serve(listener)
	}()
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
	}()
	codeFile := strings.TrimSpace(opts.AuthCodeFile)
	if codeFile == "" {
		codeFile = strings.TrimSpace(os.Getenv(envAuthCodeFile))
	}

	if out != nil {
		fmt.Fprintf(out, "Operator login authorization URL:\n%s\n", authURL)
		if cfg.CallbackPort > 0 {
			fmt.Fprintf(out, "Loopback callback bound to: %s\n", redirectURI)
		}
	}
	if codeFile == "" && !suppressBrowser(opts.NoBrowser) {
		_ = openBrowser(authURL)
	}

	callbackCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	code, err := waitForOperatorAuthorization(callbackCtx, resultCh, codeFile, redirectURI, state)
	if err != nil {
		return nil, err
	}

	token, err := oauthCfg.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("exchange operator OIDC authorization code failed; start a new operator login and use its authorization URL")
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || strings.TrimSpace(rawIDToken) == "" {
		return nil, errors.New("OIDC provider did not return an ID token")
	}

	oidcVerifier, err := auth.NewOIDCVerifier(ctx, auth.Config{Issuer: cfg.Issuer, Audiences: []string{cfg.ClientID}})
	if err != nil {
		return nil, err
	}
	principal, err := oidcVerifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, err
	}

	if setup != nil {
		requiredClaim, err := setup(ctx, principal)
		if err != nil {
			return nil, err
		}
		if requiredClaim != "" && !slices.Contains(principal.ClaimSets(), requiredClaim) {
			nextToken, nextIDToken, nextPrincipal, err := refreshVerifiedLogin(ctx, oauthCfg, oidcVerifier, token, principal)
			if err != nil {
				return nil, err
			}
			if !slices.Contains(nextPrincipal.ClaimSets(), requiredClaim) {
				return nil, errors.New("refreshed managed operator token does not carry the required tenant role")
			}
			token, rawIDToken, principal = nextToken, nextIDToken, nextPrincipal
		}
	}

	expiry := token.Expiry
	if expiry.IsZero() {
		expiry = time.Now().Add(10 * time.Minute)
	}
	session := Session{
		Target:      strings.TrimSpace(target),
		Environment: strings.TrimSpace(environment),
		Issuer:      principal.Issuer,
		Subject:     principal.Subject,
		ClientID:    cfg.ClientID,
		IDToken:     rawIDToken,
		ExpiresAt:   expiry,
	}
	if err := SaveSession(session); err != nil {
		return nil, err
	}
	return principal, nil
}

func refreshVerifiedLogin(ctx context.Context, config oauth2.Config, verifier *auth.OIDCVerifier, token *oauth2.Token, principal *identity.Principal) (*oauth2.Token, string, *identity.Principal, error) {
	if strings.TrimSpace(token.RefreshToken) == "" {
		return nil, "", nil, errors.New("managed operator setup did not receive a refresh token")
	}
	refreshed, err := config.TokenSource(ctx, &oauth2.Token{RefreshToken: token.RefreshToken}).Token()
	if err != nil {
		return nil, "", nil, errors.New("could not refresh the managed operator session after tenant setup")
	}
	raw, _ := refreshed.Extra("id_token").(string)
	verified, err := verifier.Verify(ctx, raw)
	if err != nil || verified == nil || verified.Issuer != principal.Issuer || verified.Subject != principal.Subject {
		return nil, "", nil, errors.New("refreshed managed operator token did not verify as the same identity")
	}
	return refreshed, raw, verified, nil
}

func Ensure(ctx context.Context, target, environment string, cfg Config) (context.Context, error) {
	if !EnforcementEnabled(ctx) || !ManagedEnvironment(environment) {
		return ctx, nil
	}
	if err := cfg.Validate(); err != nil {
		return ctx, err
	}
	principal, err := VerifySession(ctx, target, environment, cfg)
	if err == nil {
		setPrincipal(ctx, principal)
		return identity.WithPrincipal(ctx, principal), nil
	}
	if !errors.Is(err, ErrAuthenticationRequired) {
		return ctx, err
	}

	interactive, ok := interactiveFromContext(ctx)
	if !ok {
		return ctx, ErrAuthenticationRequired
	}
	principal, err = Login(ctx, target, environment, cfg, interactive.Out, TrustOptions{
		ExplicitCaFile: strings.TrimSpace(os.Getenv(EnvTrustFile)),
		AuthCodeFile:   strings.TrimSpace(os.Getenv(envAuthCodeFile)),
		NoBrowser:      noBrowserFromEnv(),
	})
	if err != nil {
		return ctx, err
	}
	setPrincipal(ctx, principal)
	return identity.WithPrincipal(ctx, principal), nil
}

// EnvTrustFile, envAuthCodeFile and the NoBrowser flag/env are the three
// environment gates that make the operator login headless on SSH/PTY hosts.
const envAuthCodeFile = "BASEHARBOR_OPERATOR_OIDC_AUTH_CODE_FILE"

func suppressBrowser(noBrowser bool) bool {
	if noBrowser {
		return true
	}
	if strings.TrimSpace(os.Getenv("BASEHARBOR_NO_BROWSER")) == "1" || strings.TrimSpace(os.Getenv("BASEHARBOR_NO_BROWSER")) == "true" {
		return true
	}
	return false
}

// noBrowserFromEnv resolves BASEHARBOR_NO_BROWSER into a bool so the Ensure
// bootstrap path can forward the environment alias into TrustOptions.NoBrowser.
func noBrowserFromEnv() bool {
	switch strings.TrimSpace(os.Getenv("BASEHARBOR_NO_BROWSER")) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func waitForOperatorAuthorization(ctx context.Context, callbacks <-chan callbackResult, codeFile, redirectURI, state string) (string, error) {
	var ticks <-chan time.Time
	if codeFile != "" {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case callback := <-callbacks:
			return callback.code, callback.err
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticks:
			if err := ctx.Err(); err != nil {
				return "", err
			}
			value, err := readAuthCodeFile(codeFile)
			if err != nil {
				return "", err
			}
			if value != "" {
				return parseAuthCode(value, redirectURI, state)
			}
		}
	}
}

func readAuthCodeFile(path string) (string, error) {
	const limit = 16 * 1024
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("open operator OIDC authorization code file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("inspect operator OIDC authorization code file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("operator OIDC authorization code file must be a private regular file (mode 0600)")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", fmt.Errorf("read operator OIDC authorization code file: %w", err)
	}
	if len(data) > limit {
		return "", errors.New("operator OIDC authorization code file is too large")
	}
	return strings.TrimSpace(string(data)), nil
}

func parseAuthCode(value, redirectURI, state string) (string, error) {
	if strings.Contains(value, "://") {
		callback, err := url.Parse(value)
		if err != nil || callback.User != nil || callback.Fragment != "" {
			return "", errors.New("invalid operator OIDC callback URL")
		}
		query, err := url.ParseQuery(callback.RawQuery)
		callback.RawQuery, callback.ForceQuery = "", false
		if err != nil || callback.String() != redirectURI || len(query["state"]) != 1 || query.Get("state") != state ||
			len(query["code"]) != 1 || query.Has("error") {
			return "", errors.New("operator OIDC callback does not match the live login")
		}
		value = query.Get("code")
	}
	if value == "" || value == state || strings.ContainsAny(value, " \t\r\n") {
		return "", errors.New("OIDC authorization code is invalid")
	}
	return value, nil
}

func randomState() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// openBrowser launches the operator login authorization URL in the host
// browser through the shared host platform boundary. It refuses non-HTTPS
// targets and uses exec.Start so the process is not waited on.
func openBrowser(target string) error {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" {
		return errors.New("refusing to open non-HTTPS OIDC authorization URL")
	}
	return hostplatform.NewDefaultBrowserOpen(func(ctx context.Context, command string, args []string) error {
		return exec.CommandContext(ctx, command, args...).Start()
	}).OpenURL(target)
}
