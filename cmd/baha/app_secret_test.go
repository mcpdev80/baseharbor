package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

func TestParseSecretSetArgsSupportsInteractiveOrExplicitInput(t *testing.T) {
	name, key, err := parseSecretSetArgs([]string{"demo", "API_TOKEN", "--stdin"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "demo" || key != "API_TOKEN" {
		t.Fatalf("unexpected parsed values %q %q", name, key)
	}
	name, key, err = parseSecretSetArgs([]string{"demo", "API_TOKEN"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "demo" || key != "API_TOKEN" {
		t.Fatalf("unexpected interactive parsed values %q %q", name, key)
	}
	if _, _, err := parseSecretSetArgs([]string{"demo", "API_TOKEN", "--stdin", "--file", "secret.txt"}); err == nil {
		t.Fatal("expected multiple input sources to fail")
	}
	if _, _, err := parseSecretSetArgs([]string{"demo", "API_TOKEN", "secret-on-command-line"}); err == nil {
		t.Fatal("expected an extra positional secret value to fail")
	}
}

func TestParseSecretSetArgsSupportsFileInput(t *testing.T) {
	name, key, err := parseSecretSetArgs([]string{"demo", "TLS_KEY_FILE", "--file", "/tmp/key.pem"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "demo" || key != "TLS_KEY_FILE" {
		t.Fatalf("unexpected parsed values %q %q", name, key)
	}
	if got := secretSetFilePath([]string{"TLS_KEY_FILE", "--file=/tmp/key.pem"}); got != "/tmp/key.pem" {
		t.Fatalf("unexpected file path %q", got)
	}
}

func TestParseSecretSetArgsSupportsRepositoryShorthand(t *testing.T) {
	name, key, err := parseSecretSetArgs([]string{"API_TOKEN", "--stdin"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "" || key != "API_TOKEN" {
		t.Fatalf("unexpected repository shorthand values %q %q", name, key)
	}
}

func TestParseSecretDeleteArgsDefaultsToPreview(t *testing.T) {
	name, key, yes, err := parseSecretDeleteArgs([]string{"demo", "API_TOKEN"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "demo" || key != "API_TOKEN" || yes {
		t.Fatalf("unexpected preview parse result: %q %q %v", name, key, yes)
	}
	_, _, yes, err = parseSecretDeleteArgs([]string{"demo", "API_TOKEN", "--yes"})
	if err != nil {
		t.Fatal(err)
	}
	if !yes {
		t.Fatal("expected --yes to enable confirmed deletion")
	}
}

func TestParseSecretDeleteArgsSupportsRepositoryShorthand(t *testing.T) {
	name, key, yes, err := parseSecretDeleteArgs([]string{"API_TOKEN", "--yes"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "" || key != "API_TOKEN" || !yes {
		t.Fatalf("unexpected repository shorthand values: %q %q %v", name, key, yes)
	}
}

func TestReadSecretValuePreservesInputExactly(t *testing.T) {
	input := []byte("line one\nline two\n")
	got, err := readSecretValue(bytes.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, input) {
		t.Fatalf("secret input changed: got %q want %q", got, input)
	}
}

func TestReadSecretSetValueReadsFileExactly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secret.pem")
	want := []byte("-----BEGIN TEST-----\nabc\n-----END TEST-----\n")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readSecretSetValue([]string{"TLS_CERT_FILE", "--file", path}, strings.NewReader("ignored"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("file secret input changed: got %q want %q", got, want)
	}
}

func TestReadSecretValueRejectsEmptyAndOversizedInput(t *testing.T) {
	if _, err := readSecretValue(strings.NewReader("")); err == nil {
		t.Fatal("expected empty input to fail")
	}
	if _, err := readSecretValue(strings.NewReader(strings.Repeat("x", (1<<20)+1))); err == nil {
		t.Fatal("expected oversized input to fail")
	}
}

func TestReadSecretSetValueInteractiveUsesHiddenPromptWithoutPrintingValue(t *testing.T) {
	oldInput := appSecretInput
	oldHidden := appSecretReadHidden
	oldTerminal := appSecretIsTerminal
	appSecretInput = os.Stdin
	appSecretIsTerminal = func(io.Reader) bool { return true }
	appSecretReadHidden = func(input io.Reader, out io.Writer, key string) ([]byte, error) {
		if key != "API_TOKEN" {
			t.Fatalf("key = %q", key)
		}
		fmt.Fprint(out, "API_TOKEN value: ")
		return []byte("super-secret"), nil
	}
	t.Cleanup(func() {
		appSecretInput = oldInput
		appSecretReadHidden = oldHidden
		appSecretIsTerminal = oldTerminal
	})

	var out bytes.Buffer
	value, err := readSecretSetValueInteractive(context.Background(), []string{"API_TOKEN"}, appSecretInput, &out, "API_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	defer zeroBytes(value)
	if string(value) != "super-secret" {
		t.Fatal("hidden prompt did not return expected value")
	}
	if strings.Contains(out.String(), "super-secret") {
		t.Fatalf("secret value leaked to output: %s", out.String())
	}
}

func TestReadSecretSetValueInteractiveNoInputRequiresExplicitSource(t *testing.T) {
	ctx := cli.WithOutputOptions(context.Background(), cli.OutputOptions{NonInteractive: true})
	_, err := readSecretSetValueInteractive(ctx, []string{"API_TOKEN"}, strings.NewReader("secret"), &bytes.Buffer{}, "API_TOKEN")
	if err == nil {
		t.Fatal("expected deterministic no-input remediation")
	}
	var usage *cli.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Hint, "--stdin") {
		t.Fatalf("expected --stdin remediation hint, got %#v", err)
	}
}

func TestParseSecretListArgsKeepsApplicationAndSecretSelectionDistinct(t *testing.T) {
	name, key, reveal, err := parseSecretListArgs([]string{"example", "--key", "API_TOKEN", "--reveal"})
	if err != nil || name != "example" || key != "API_TOKEN" || !reveal {
		t.Fatalf("unexpected selection: name=%q key=%q reveal=%t err=%v", name, key, reveal, err)
	}
	for _, args := range [][]string{{"--key"}, {"--key="}, {"--key", "--reveal"}, {"--key=a", "--key=b"}, {"one", "two"}} {
		if _, _, _, err := parseSecretListArgs(args); err == nil {
			t.Errorf("should reject ambiguous or invalid selection %q", args)
		}
	}
}

func TestAppSecretListRefusesRevealBeforeResolvingApplicationOnNonterminalOutput(t *testing.T) {
	for _, args := range [][]string{{"--reveal"}, {"--reveal", "--json"}} {
		command := appSecretCommand(application.Store{})
		var list *cli.Command
		for _, child := range command.Children {
			if child.Name == "list" {
				list = child
				break
			}
		}
		if list == nil {
			t.Fatal("secret list command is missing")
		}
		var out, diagnostics bytes.Buffer
		err := list.Run(t.Context(), args, &out, &diagnostics)
		if err == nil || !strings.Contains(err.Error(), "interactive terminal output") || out.Len() != 0 {
			t.Fatalf("nonterminal reveal should fail without output: err=%v output=%q", err, out.String())
		}
	}
}

func TestSplitSecretSetCategoryPreservesArbitraryLabelAndInputFile(t *testing.T) {
	category, filtered, err := splitSecretSetCategory([]string{"example", "API_TOKEN", "--category", "  operator defined type  ", "--file", "input"})
	if err != nil || category != "  operator defined type  " || strings.Join(filtered, " ") != "example API_TOKEN --file input" {
		t.Fatalf("unexpected category split: %q %q %v", category, filtered, err)
	}
	for _, args := range [][]string{{"--category"}, {"--category="}, {"--category=  "}, {"--category=a", "--category=b"}} {
		if _, _, err := splitSecretSetCategory(args); err == nil {
			t.Errorf("should reject invalid category flags %q", args)
		}
	}
}

func TestSetApplicationSecretRefusesForeignIssuerBeforeReadingInput(t *testing.T) {
	target := configureTestTarget(t)
	manifest := application.New("sample", "test", true, false, false)
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, manifest.Environment, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	foreign := operatorauth.WithVerifiedTestOperatorPrincipal(t.Context(), operatorauth.TestPrincipal("https://foreign.test", "editor"))
	resolved := resolvedApplication{Target: target, Manifest: manifest}
	read := false
	_, err := setApplicationSecretWithCategory(foreign, resolved, "API_TOKEN", "operator defined", func() ([]byte, error) {
		read = true
		return nil, errors.New("unverified input read")
	})
	if err == nil || !strings.Contains(err.Error(), "configured issuer") || read {
		t.Fatalf("secret set did not stop at the scoped issuer check: %v, input read = %t", err, read)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Outcome != "denial" || events[0].AuthorizationResult != "deny" ||
		events[0].Operation != "secret.set" || events[0].Actor.Issuer != "https://foreign.test" {
		t.Fatalf("issuer refusal was not recorded as a set denial: %+v", events)
	}
}
