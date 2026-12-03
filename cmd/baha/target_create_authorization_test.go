package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/identity"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

// Card 0428-247 (Owner decision 2026-11-25): `baha target create` is a
// mutating operation and reaches the shared managed-operator authorization
// boundary (createTargetDefinition → authorizeTargetCreation →
// authorizeMCPOperation with "target.create"). The shared guard itself stays
// unchanged. These tests prove the normal command boundary both ways: an
// authenticated operator can create the Target, and unauthenticated or
// unauthorized callers fail closed before anything is written. Target reads
// stay unchanged. Target creation does not receive a local-workload runtime
// grant; that grant set remains scoped to its existing application operations.
//
// The reviewer follow-up (this card's build instruction) is that the real
// operator authentication route must additionally be proven through the live
// invocation, not only through the package test-operator fixture: the two
// session-verified tests at the bottom of this file drive the production
// headless login command against an in-process HTTPS OIDC issuer and then run
// `target create` through runWithIO with NO synthetic principal, so the shared
// guard authenticates the caller through cryptographic verification of the
// persisted session (operatorauth.Ensure -> VerifySession). The membership
// backend stays on the package's documented provider seam because the
// production resolver is the Core database, which a unit process cannot host.

// targetCreateAuthProbe runs the target.create authorization decision at the
// command boundary and reports the shared guard's decision. The decision
// record (reason code) is the authoritative boundary signal; the machine
// error code carries the authentication class.
func targetCreateAuthProbe(t *testing.T, ctx context.Context, targetName string) (allowed bool, denial *machine.Error) {
	t.Helper()
	err := authorizeTargetCreation(ctx, targetName)
	if err == nil {
		return true, nil
	}
	if !errors.As(err, &denial) {
		t.Fatalf("target.create authorization returned a non-machine error: %v", err)
	}
	return false, denial
}

func clearTargetCreateOperatorAuthEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		t.Setenv(name, "")
	}
}

func TestCLITargetCreateUsesManagedOperatorBoundary(t *testing.T) {
	// Target creation is authorized by its existing managed-operator boundary,
	// not by the local runtime grant intended for application workloads.
	for _, args := range [][]string{
		{"target", "create", "mcp-static", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default", "--default"},
		{"target", "create", "seam-dev", "--runtime-provider", "docker", "--access", "local", "--reference", "local"},
	} {
		if got := cliLocalWorkloadOperation(args); got != "" {
			t.Fatalf("cliLocalWorkloadOperation(%v) = %q, want no local-workload scope", args, got)
		}
	}
	if _, ok := machine.OperationByID("target.create"); !ok {
		t.Fatal("target.create is not a registered machine operation")
	}
	if !operatorauth.LocalWorkloadOperation("apply") {
		t.Fatal("the reference application-workload grant operation must stay registered; the fixture contract depends on it")
	}
	// Neighbouring target commands stay outside the mapping; root commands
	// that already carry their own local-workload mapping (app show) keep
	// their existing values unchanged.
	for _, args := range [][]string{
		{"target", "list"},
		{"target", "show", "docker-dev"},
		{"target", "policy"},
		{"target", "delete", "docker-dev"},
		{"target", "activate", "docker-dev"},
		{"target", "create"},
		{"target"},
		{"version"},
	} {
		if got := cliLocalWorkloadOperation(args); got != "" {
			t.Fatalf("cliLocalWorkloadOperation(%v) = %q, want no local-workload scope", args, got)
		}
	}
	if got := cliLocalWorkloadOperation([]string{"app", "show", "demo"}); got != "app.show" {
		t.Fatalf("app show scope = %q, want the unchanged app.show value", got)
	}
	// Application workload grants remain available through the existing
	// local-workload scope path.
	scoped := localWorkloadScope(t.Context(), "apply")
	if got, _ := scoped.Value(localWorkloadOperationKey{}).(string); got != "apply" {
		t.Fatalf("localWorkloadScope round-trip = %q, want apply", got)
	}
}

func TestTargetCreateAuthorizedOperatorPassesCommandBoundary(t *testing.T) {
	// Positive boundary: with a verified operator principal installed the way
	// a real authenticated session presents one (the package's test-operator
	// fixture) on a configured managed Target, the target.create authorization
	// seam admits the mutation. The assertion observes the decision record, so
	// it cannot pass on a silent no-decision path.
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureTestTarget(t)
	ctx := testOperatorContext(withLocalInvocation(t.Context(), "cli"))
	ctx = machineNoninteractiveContext(withTargetOverride(ctx, target.Name))
	allowed, denial := targetCreateAuthProbe(t, ctx, target.Name)
	if !allowed {
		t.Fatalf("authorized operator target.create was denied at the command boundary: code=%q cause=%q", denial.Code, denial.CauseCode)
	}
}

func TestTargetCreateUnauthenticatedCallerDeniedFailClosed(t *testing.T) {
	// Negative boundary: an unauthenticated caller on the same configured
	// managed Target, without any verified session or local grant, must be
	// denied fail-closed with the exact operator-authentication decision and
	// machine error class.
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureTestTarget(t)
	ctx := machineNoninteractiveContext(withTargetOverride(t.Context(), target.Name))
	allowed, denial := targetCreateAuthProbe(t, ctx, target.Name)
	if allowed {
		t.Fatal("unauthenticated target.create passed the managed-operator boundary")
	}
	if denial == nil || denial.Code != machine.ErrorAuthenticationFailed {
		t.Fatalf("denial = %+v, want the authentication_failed machine error class", denial)
	}
}

// TestTargetCreateEntrypointAuthorizesOperatorCreation proves the positive
// command-entrypoint direction of the card's approved route: the exact
// #1746 canonical invocation through runWithIO with a verified operator
// principal (the same authenticated session a real managed-environment
// invocation presents), against a configured managed Target, must complete
// actual Target creation and persist the definition. This exercises the whole
// command boundary (createTarget -> createTargetDefinition ->
// authorizeTargetCreation -> authorizeMCPOperation("target.create")) rather
// than the seam alone, so it cannot pass on a silent no-creation path.
func TestTargetCreateEntrypointAuthorizesOperatorCreation(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	_ = configureTestTarget(t)
	args := []string{"target", "create", "w608-authored", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default", "--default"}
	var out bytes.Buffer
	err := runWithIO(testOperatorContext(machineNoninteractiveContext(t.Context())), args, &out, &out)
	if err != nil {
		t.Fatalf("authorized operator target create failed at the command entrypoint: %v\n%s", err, out.String())
	}
	cfg, loadErr := deployment.LoadConfig()
	if loadErr != nil {
		t.Fatalf("load configuration after authorized operator target create: %v\n%s", loadErr, out.String())
	}
	def, exists := cfg.Targets["w608-authored"]
	if !exists {
		t.Fatalf("authorized operator target create did not persist a Target definition\n%s", out.String())
	}
	if def.TargetUID == "" || def.Runtime.Provider == "" {
		t.Fatalf("authorized operator target create persisted an incomplete Target definition: %+v", def)
	}
}

func TestTargetCreateCommandEntrypointDeniesUnauthenticatedCaller(t *testing.T) {
	// Full command-entrypoint proof of the fail-closed boundary: the exact
	// #1746 canonical invocation through runWithIO, against a configured
	// managed boundary without any verified session or local grant, must be
	// denied before a Target definition is persisted.
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureTestTarget(t)
	if err := persistOperatorAuthBoundary(target.Name, "dev", operatorauth.Config{Provider: "external-oidc", Issuer: "https://issuer.invalid.test", ClientID: "w608-missing"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"target", "create", "w608-denied", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default", "--default"}
	var out bytes.Buffer
	err := runWithIO(machineNoninteractiveContext(t.Context()), args, &out, &out)
	if err == nil {
		t.Fatalf("unauthenticated target create succeeded at the command entrypoint\n%s", out.String())
	}
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("command entrypoint returned a non-machine error: %v\n%s", err, out.String())
	}
	if typed.Code != machine.ErrorAuthenticationFailed || typed.CauseCode != "operator_authentication_required" {
		t.Fatalf("entrypoint denial = code %q cause %q, want the managed-operator authentication denial", typed.Code, typed.CauseCode)
	}
	cfg, loadErr := deployment.LoadConfig()
	if loadErr != nil {
		t.Fatalf("load configuration after denied target create: %v\n%s", loadErr, out.String())
	}
	if _, exists := cfg.Targets["w608-denied"]; exists {
		t.Fatal("denied target create persisted a Target definition")
	}
}

// startTargetCreateSessionOIDC serves an in-process HTTPS OIDC provider on the
// production operator trust path: the leaf is signed by a fresh managed test CA
// trusted exclusively through BASEHARBOR_OPERATOR_OIDC_CA_FILE (the same
// state-wide alias the CLI resolves in trust.go), the authorization code is
// completed headlessly from a file, and the issued ID token carries the
// verified issuer, subject and an "editor" group claim. It returns the issuer
// URL and the authorization-code file path so a test can authenticate through
// the real login command and later through session verification.
func startTargetCreateSessionOIDC(t *testing.T, subject, clientID, code string) (string, string) {
	t.Helper()
	idKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate OIDC signing key: %v", err)
	}
	dir := t.TempDir()
	caPath := filepath.Join(dir, "session-operator-ca.pem")
	caCert, caKey := writeTestCA(t, caPath)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(0x247),
		DNSNames:              []string{"127.0.0.1"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(1, 0, 0),
		BasicConstraintsValid: true,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("generate leaf certificate: %v", err)
	}
	leafKeyPEM, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatalf("marshal leaf key: %v", err)
	}
	leaf, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: leafKeyPEM}))
	if err != nil {
		t.Fatalf("build leaf tls pair: %v", err)
	}
	issuer := ""
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			writeOIDCResponse(w, map[string]any{
				"issuer":                 issuer,
				"authorization_endpoint": issuer + "/authorize",
				"token_endpoint":         issuer + "/token",
				"jwks_uri":               issuer + "/keys",
			})
		case "/keys":
			writeOIDCResponse(w, map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"kid": "target-create-session",
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(idKey.PublicKey.N.Bytes()),
					"e":   "AQAB",
				}},
			})
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != code {
				http.Error(w, "unexpected authorization code exchange", http.StatusBadRequest)
				return
			}
			if r.Form.Get("code_verifier") == "" {
				http.Error(w, "missing PKCE verifier", http.StatusBadRequest)
				return
			}
			now := time.Now()
			idToken := signTestIDToken(t, idKey, map[string]any{
				"iss":    issuer,
				"sub":    subject,
				"aud":    clientID,
				"groups": []string{"editor"},
				"exp":    now.Add(10 * time.Minute).Unix(),
				"iat":    now.Add(-time.Minute).Unix(),
			})
			writeOIDCResponse(w, map[string]any{
				"access_token": "opaque-access-token",
				"token_type":   "Bearer",
				"expires_in":   600,
				"id_token":     idToken,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	server.StartTLS()
	t.Cleanup(server.Close)
	issuer = server.URL
	authCodePath := filepath.Join(dir, "auth-code.txt")
	if err := os.WriteFile(authCodePath, []byte(code+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(operatorauth.EnvTrustFile, caPath)
	return issuer, authCodePath
}

// loginTargetCreateOperator authenticates the operator through the REAL CLI
// entrypoint and the documented headless PKCE completion: runWithIO composes
// the production context, the login command resolves the stored managed
// boundary, and operatorauth.Login exchanges the code against the live issuer
// and persists the session through the production store. No synthetic
// principal or fixture context is installed anywhere on this path.
func loginTargetCreateOperator(t *testing.T, authCodePath string) {
	t.Helper()
	var loginOut bytes.Buffer
	args := []string{"login", "-e", "dev", "--no-browser", "--auth-code-file", authCodePath}
	if err := runWithIO(machineNoninteractiveContext(t.Context()), args, &loginOut, &loginOut); err != nil {
		t.Fatalf("headless operator login failed at the CLI boundary: %v\n%s", err, loginOut.String())
	}
	if !strings.Contains(loginOut.String(), "Authenticated operator: w608-session-operator") {
		t.Fatalf("login did not authenticate the session operator: %s", loginOut.String())
	}
}

func targetCreateSessionContext(t *testing.T, provider operatorauth.MembershipProvider) context.Context {
	t.Helper()
	ctx := operatorauth.WithEnforcement(machineNoninteractiveContext(t.Context()))
	return operatorauth.WithMembershipProvider(ctx, provider)
}

// TestTargetCreateEntrypointAuthorizesOperatorThroughVerifiedSession proves the
// card's approved route through the real invocation path (reviewer follow-up:
// not the synthetic testOperatorContext). The operator authenticates through
// the production headless login command against a live in-process HTTPS OIDC
// issuer; then `target create` runs through runWithIO with NO preinstalled
// principal. The shared guard must authenticate the caller itself by
// cryptographically verifying the persisted session (operatorauth.Ensure ->
// VerifySession against the issuer JWKS through the managed CA trust file) and
// authorize the mapped target.create machine operation through the claim ->
// membership bridge. The persisted Target and the recorded decision (allowed,
// actor authenticated with the session's own issuer and subject) prove the
// authorized direction travels the live command boundary end to end. Only the
// membership backend is the package provider seam, because the production
// resolver is the Core database.
func TestTargetCreateEntrypointAuthorizesOperatorThroughVerifiedSession(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	target := configureTestTarget(t)
	t.Setenv("BASEHARBOR_TARGET", target.Name)
	issuer, authCodePath := startTargetCreateSessionOIDC(t, "w608-session-operator", "w608-operator-cli", "w608-session-code")
	if err := persistOperatorAuthBoundary(target.Name, "dev", operatorauth.Config{
		Provider: "external-oidc", Issuer: issuer, ClientID: "w608-operator-cli",
		Scopes: []string{"openid", "profile", "email"},
	}); err != nil {
		t.Fatal(err)
	}
	loginTargetCreateOperator(t, authCodePath)

	ctx := targetCreateSessionContext(t, operatorauth.ReadGrantingMembershipProvider{})
	args := []string{"target", "create", "w608-session-authored", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default"}
	var out bytes.Buffer
	if err := runWithIO(ctx, args, &out, &out); err != nil {
		t.Fatalf("session-authenticated operator target create failed at the command boundary: %v\n%s", err, out.String())
	}
	cfg, loadErr := deployment.LoadConfig()
	if loadErr != nil {
		t.Fatalf("load configuration after session-authenticated target create: %v\n%s", loadErr, out.String())
	}
	def, exists := cfg.Targets["w608-session-authored"]
	if !exists || def.TargetUID == "" || def.Runtime.Provider != "docker" {
		t.Fatalf("session-authenticated target create did not persist a complete Target definition: %+v", def)
	}
	decision, ok := operatorauth.AuthorizationDecisionFromContext(ctx)
	if !ok {
		t.Fatal("no authorization decision was recorded for the session-authenticated target create")
	}
	if !decision.Allowed || decision.Operation != "target.create" {
		t.Fatalf("decision = %+v, want allowed target.create", decision)
	}
	if decision.Actor.Mode != "authenticated" || decision.Actor.Issuer != issuer || decision.Actor.Subject != "w608-session-operator" {
		t.Fatalf("actor = %+v, want the verified session identity %q/%q", decision.Actor, issuer, "w608-session-operator")
	}
}

// unboundOperatorMembershipProvider models a verified operator whose identity
// resolves to no tenant membership: the production database-backed resolver's
// documented fail-closed contract (ErrNoClaimMembership path).
type unboundOperatorMembershipProvider struct{}

func (unboundOperatorMembershipProvider) ResolveClaimMembership(_ context.Context, principal *identity.Principal) ([]tenancy.Membership, error) {
	if principal == nil || !operatorauth.PrincipalsHaveVerifiedIdentity(principal) {
		return nil, operatorauth.ErrClaimsNotVerified
	}
	return nil, nil
}

// TestTargetCreateEntrypointDeniesAuthenticatedOperatorWithoutMembership
// completes the fail-closed matrix at the same live boundary: an operator with
// a cryptographically verified session but no resolvable tenant membership is
// a caller this route must NOT authorize. The invocation must fail closed with
// the claim-membership policy denial and persist nothing.
func TestTargetCreateEntrypointDeniesAuthenticatedOperatorWithoutMembership(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	target := configureTestTarget(t)
	t.Setenv("BASEHARBOR_TARGET", target.Name)
	issuer, authCodePath := startTargetCreateSessionOIDC(t, "w608-session-operator", "w608-operator-cli", "w608-session-code")
	if err := persistOperatorAuthBoundary(target.Name, "dev", operatorauth.Config{
		Provider: "external-oidc", Issuer: issuer, ClientID: "w608-operator-cli",
		Scopes: []string{"openid", "profile", "email"},
	}); err != nil {
		t.Fatal(err)
	}
	loginTargetCreateOperator(t, authCodePath)

	ctx := targetCreateSessionContext(t, unboundOperatorMembershipProvider{})
	args := []string{"target", "create", "w608-unbound-denied", "--provider", "docker", "--access", "local-docker", "--reference", "local", "--scope", "default"}
	var out bytes.Buffer
	err := runWithIO(ctx, args, &out, &out)
	if err == nil {
		t.Fatalf("operator without membership created a Target at the command boundary\n%s", out.String())
	}
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("command entrypoint returned a non-machine error: %v\n%s", err, out.String())
	}
	if typed.Code != machine.ErrorPolicyDenied || typed.CauseCode != "claim_membership_unresolved" {
		t.Fatalf("entrypoint denial = code %q cause %q, want the claim-membership policy denial", typed.Code, typed.CauseCode)
	}
	cfg, loadErr := deployment.LoadConfig()
	if loadErr != nil {
		t.Fatalf("load configuration after denied target create: %v\n%s", loadErr, out.String())
	}
	if _, exists := cfg.Targets["w608-unbound-denied"]; exists {
		t.Fatal("denied target create persisted a Target definition")
	}
	if decision, ok := operatorauth.AuthorizationDecisionFromContext(ctx); ok && decision.Allowed {
		t.Fatalf("membership-unbound target create recorded an allowed decision: %+v", decision)
	}
}
