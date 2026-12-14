//go:build linux

package main

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

func TestAppSecretListAuditsFailedAuthorizedRevealOnTerminal(t *testing.T) {
	target := configureTestTarget(t)
	manifest := application.New("sample", "test", true, false, false)
	registerTestDeployment(t, target, manifest, "", "")
	t.Setenv("PATH", t.TempDir())
	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer terminal.Close()
	previousInput := appSecretInput
	appSecretInput = terminal
	defer func() { appSecretInput = previousInput }()

	cmd := appSecretCommand(application.Store{})
	if err := cmd.Execute(testOperatorContext(t.Context()), []string{"list", "sample", "--reveal"}, terminal, io.Discard); err == nil {
		t.Fatal("reveal unexpectedly succeeded without a runtime")
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var outcomes []string
	for _, event := range events {
		if event.Operation == "secret.reveal" {
			outcomes = append(outcomes, event.Outcome)
			if event.Outcome == "failed" && (event.AuthorizationResult != "deny" || event.Detail != "could not list managed secrets") {
				t.Fatal("failed reveal must record the sanitized reason and a denied release")
			}
		}
	}
	if !slices.Equal(outcomes, []string{"authorized", "failed"}) {
		t.Fatalf("expected authorized and failed reveal events, got %v", outcomes)
	}
}

func TestAppSecretListRefusesForeignIssuerBeforeAuthorizingReveal(t *testing.T) {
	target := configureTestTarget(t)
	manifest := application.New("sample", "test", true, false, false)
	registerTestDeployment(t, target, manifest, "", "")
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, manifest.Environment, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer terminal.Close()
	previousInput := appSecretInput
	appSecretInput = terminal
	defer func() { appSecretInput = previousInput }()

	foreign := operatorauth.WithVerifiedTestOperatorPrincipal(t.Context(), operatorauth.TestPrincipal("https://foreign.test", "editor"))
	cmd := appSecretCommand(application.Store{})
	if err := cmd.Execute(foreign, []string{"list", "sample", "--reveal"}, terminal, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "configured issuer") {
		t.Fatalf("reveal did not stop at the configured issuer check: %v", err)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var outcomes []string
	for _, event := range events {
		if event.Operation == "secret.reveal" {
			outcomes = append(outcomes, event.Outcome)
			if event.AuthorizationResult != "deny" || event.Actor.Issuer != "https://foreign.test" {
				t.Fatalf("issuer refusal was not recorded as a denial: %+v", event)
			}
		}
		if event.Operation == "secret.list" {
			t.Fatal("foreign issuer reached the secret list operation")
		}
	}
	if !slices.Equal(outcomes, []string{"denied"}) {
		t.Fatalf("expected a single issuer denial, got %v", outcomes)
	}
}
