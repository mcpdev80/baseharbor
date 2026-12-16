package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

func TestParseAppUpOptionsTreatsYesAsOption(t *testing.T) {
	opts, err := parseAppUpOptions([]string{"--yes"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.Yes {
		t.Fatal("--yes was not parsed")
	}
	if opts.Name != "" {
		t.Fatalf("--yes was interpreted as application name %q", opts.Name)
	}
}

func TestParseAppUpOptionsSupportsNameAndFlagsInEitherOrder(t *testing.T) {
	for _, args := range [][]string{
		{"demo", "--yes", "--skip-memory-preflight"},
		{"--yes", "--skip-memory-preflight", "demo"},
	} {
		opts, err := parseAppUpOptions(args)
		if err != nil {
			t.Fatalf("parse %v: %v", args, err)
		}
		if opts.Name != "demo" || !opts.Yes || !opts.SkipMemoryPreflight {
			t.Fatalf("parse %v = %#v", args, opts)
		}
	}
}

func TestParseAppUpOptionsRejectsUnknownOption(t *testing.T) {
	if _, err := parseAppUpOptions([]string{"--unknown-option"}); err == nil {
		t.Fatal("unknown option was accepted")
	}
}

func TestAssumeYesContext(t *testing.T) {
	ctx := withAssumeYes(context.Background(), true)
	if !assumeYes(ctx) {
		t.Fatal("assume-yes context was not preserved")
	}
}

func TestAssumeYesDoesNotBootstrapMissingOperatorAuth(t *testing.T) {
	target := configureTestTarget(t)
	t.Setenv("BASEHARBOR_OPERATOR_OIDC_ISSUER", "")
	t.Setenv("BASEHARBOR_OPERATOR_OIDC_CLIENT_ID", "")

	ctx := operatorauth.WithEnforcement(context.Background())
	ctx = withAssumeYes(ctx, true)
	_, err := resolveOperatorAuthBoundaryConfig(ctx, target.Name, "test")
	if !errors.Is(err, operatorauth.ErrConfigurationRequired) {
		t.Fatalf("error = %v, want ErrConfigurationRequired", err)
	}
}

func TestCLIAppUpAuthenticationErrorParity(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureIsolatedTestTarget(t)
	selection := minimalRepositorySelection(t)
	t.Chdir(selection.RepositoryRoot)
	manifest, err := os.ReadFile(selection.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	checkDenial := func(command []string, options ...string) {
		t.Helper()
		args := append(append([]string(nil), command...), options...)
		var out, diagnostics, human bytes.Buffer
		err := runWithIO(t.Context(), args, &out, &diagnostics)
		problem := machine.Classify(classifyMachineCLIError(err))
		if cli.ResolveProcessExitCode(err) != 1 || problem.Code != machine.ErrorAuthenticationFailed ||
			problem.CauseCode != "operator_oidc_configuration_required" || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("%v: unexpected denial %v (exit %d), stdout %q, stderr %q", args, err, cli.ResolveProcessExitCode(err), out.String(), diagnostics.String())
		}
		formatCLIErrorVerbose(&human, err, true)
		if strings.Count(human.String(), "What to do") != 1 || !strings.Contains(human.String(), problem.Next) {
			t.Fatalf("%v: human and machine remediation diverged: %q, %+v", args, human.String(), problem)
		}
	}
	checkDenial([]string{"app", "up"}, "--yes", "--plain")
	checkDenial([]string{"app", "up"}, "--no-input", "-o", "json")
	gotManifest, err := os.ReadFile(selection.ManifestPath)
	if err != nil || !bytes.Equal(manifest, gotManifest) {
		t.Fatalf("repository denial changed the authored manifest: %v", err)
	}
	if _, err := os.Stat(".baseharbor"); !os.IsNotExist(err) {
		t.Fatalf("repository denial wrote application state: %v", err)
	}

	registered, err := resolveRepositoryLifecycleIntent(testOperatorContext(t.Context()), target, selection, "init")
	if err != nil {
		t.Fatal(err)
	}
	record := registerTestDeployment(t, target, registered.Manifest, selection.RepositoryRoot, selection.ManifestPath)
	before, err := deployment.LoadDeploymentRecord(record.Identity)
	if err != nil {
		t.Fatal(err)
	}
	checkDenial([]string{"app", "up", registered.Manifest.Name}, "--yes", "--plain")
	checkDenial([]string{"app", "up", registered.Manifest.Name}, "--no-input", "--json")
	after, err := deployment.LoadDeploymentRecord(record.Identity)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("denied named up changed its deployment record: %v", err)
	}
	if err := runWithIO(t.Context(), []string{"app", "up", "--invalid-option"}, &bytes.Buffer{}, &bytes.Buffer{}); cli.ResolveProcessExitCode(err) != 2 {
		t.Fatalf("invalid flag did not produce a usage error: %v", err)
	}
}

func TestCLIAppUpDoesNotStartLoginInAutomation(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureIsolatedTestTarget(t)
	selection := minimalRepositorySelection(t)
	t.Chdir(selection.RepositoryRoot)
	var connections atomic.Int32
	issuer := httptest.NewUnstartedServer(http.NotFoundHandler())
	issuer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	issuer.StartTLS()
	defer issuer.Close()
	if err := persistOperatorAuthBoundary(target.Name, "dev", operatorauth.Config{
		Provider: "external-oidc", Issuer: issuer.URL, ClientID: "expired-client",
	}); err != nil {
		t.Fatal(err)
	}
	path, err := operatorauth.SessionPath(target.Name, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	session, err := json.Marshal(operatorauth.Session{
		Target: target.Name, Environment: "dev", Issuer: issuer.URL, ClientID: "expired-client",
		Subject: "fixture-owner", IDToken: "expired-fixture-token", ExpiresAt: time.Now().Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, session, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, options := range [][]string{{"--yes", "--plain"}, {"--no-input", "-o", "json"}} {
		var out, diagnostics, human bytes.Buffer
		err := runWithIO(t.Context(), append([]string{"app", "up"}, options...), &out, &diagnostics)
		problem := machine.Classify(classifyMachineCLIError(err))
		if cli.ResolveProcessExitCode(err) != 1 || !errors.Is(err, operatorauth.ErrAuthenticationRequired) ||
			problem.CauseCode != "operator_authentication_required" || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("%v: unexpected result: %v, stdout %q, stderr %q", options, err, out.String(), diagnostics.String())
		}
		formatCLIError(&human, err)
		if !strings.Contains(human.String(), machine.CanonicalAuthenticationNext()) || strings.Contains(human.String(), "expired-fixture-token") {
			t.Fatalf("%v: unsafe or incomplete session diagnostic: %q", options, human.String())
		}
	}
	if connections.Load() != 0 {
		t.Fatalf("automation started an implicit login: %d OIDC connections", connections.Load())
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(session, after) {
		t.Fatalf("denial changed the session: %v", err)
	}
}
