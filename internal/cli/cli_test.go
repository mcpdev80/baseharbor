package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestNestedHelp(t *testing.T) {
	root := &Command{Name: "baha", Usage: "baha <command>", Children: []*Command{{Name: "app", Summary: "Manage apps", Usage: "baha app <command>", Children: []*Command{{Name: "create", Summary: "Create app", Usage: "baha app create NAME"}}}}}
	var out bytes.Buffer
	if err := root.Execute(context.Background(), []string{"app", "create", "--help"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "baha app create NAME") || !strings.Contains(got, "Create app") {
		t.Fatalf("unexpected help output: %s", got)
	}
}

func TestUnknownCommandIsUsageError(t *testing.T) {
	root := &Command{Name: "baha", Children: []*Command{{Name: "app"}}}
	err := root.Execute(context.Background(), []string{"nope"}, &bytes.Buffer{}, &bytes.Buffer{})
	var usage *UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError, got %T: %v", err, err)
	}
	if ExitCode(err) != 2 {
		t.Fatalf("expected exit code 2, got %d", ExitCode(err))
	}
}

func TestRuntimeErrorExitCode(t *testing.T) {
	if got := ExitCode(errors.New("boom")); got != 1 {
		t.Fatalf("expected exit code 1, got %d", got)
	}
}

func TestExitCodeErrorPreservesWrappedProcessStatus(t *testing.T) {
	err := WithExitCode(7, Presented(errors.New("workload command exited with status 7")))
	if got := ExitCode(err); got != 7 {
		t.Fatalf("expected child process status 7, got %d", got)
	}
	var presented *PresentedError
	if !errors.As(err, &presented) {
		t.Fatalf("the typed status must preserve the presented-error marker: %T", err)
	}
	if got := ExitCode(WithExitCode(256, errors.New("invalid status"))); got != 1 {
		t.Fatalf("out-of-range process status must fall back to runtime failure, got %d", got)
	}
}

func TestUnknownCommandUnderRunnableParentFailsExit2(t *testing.T) {
	// Unknown subcommands under a plain namespace must fail with exit code 2 and a
	// runnable-parent guidance hint.
	root := &Command{
		Name:  "baha",
		Usage: "baha <command>",
		Children: []*Command{
			{Name: "status", Summary: "Show status"},
			{Name: "doctor", Summary: "Inspect"},
		},
	}
	var out bytes.Buffer
	err := root.Execute(context.Background(), []string{"statsu"}, &out, &out)
	var usage *UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError, got %T: %v", err, err)
	}
	if ExitCode(err) != 2 {
		t.Fatalf("expected exit code 2 for unknown command under runnable parent, got %d", ExitCode(err))
	}
	if !strings.Contains(usage.Hint, "status") {
		t.Fatalf("expected status suggestion in hint, got %q", usage.Hint)
	}
}

// TestRunnableParentGuardIsExecutableRegression asserts the runnable-parent
// guard as an executable regression: a parent carrying both children and a Run
// func must fail an unknown subcommand with a UsageError (exit 2) plus a
// spelling suggestion. Removing or downgrading the guard to a bare error (or a
// direct Run dispatch) breaks this test, so it pins the contract that the card
// guarantees rather than merely documenting it.
func TestRunnableParentGuardIsExecutableRegression(t *testing.T) {
	var runCalled bool
	root := &Command{
		Name:  "baha",
		Usage: "baha <command>",
		Run:   func(context.Context, []string, io.Writer, io.Writer) error { runCalled = true; return nil },
		Children: []*Command{
			{Name: "status", Summary: "Show status"},
			{Name: "doctor", Summary: "Inspect"},
		},
	}
	var out bytes.Buffer
	err := root.Execute(context.Background(), []string{"statsu"}, &out, &out)
	var usage *UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError (exit 2 + suggestion), got %T: %v", err, err)
	}
	if ExitCode(err) != 2 {
		t.Fatalf("expected exit code 2 for unknown subcommand under runnable parent, got %d", ExitCode(err))
	}
	if runCalled {
		t.Fatalf("runnable parent dispatched an unknown subcommand through its Run func")
	}
	if !strings.Contains(usage.Hint, "status") {
		t.Fatalf("expected status suggestion in hint, got %q", usage.Hint)
	}
}

// TestSuggestClosestSharesDistanceAndOrdering pins the shared hint contract:
// every hint site (unknown subcommand, helpPath, unknown flag) must route
// through SuggestClosest with identical distance/ordering behaviour.
func TestSuggestClosestSharesDistanceAndOrdering(t *testing.T) {
	if got := SuggestClosest("statsu", []string{"status", "doctor"}); got != "status" {
		t.Fatalf("SuggestClosest did not return the nearest match, got %q", got)
	}
	if got := SuggestClosest("cat", []string{"bat", "hat"}); got != "bat" {
		t.Fatalf("SuggestClosest should resolve equal-distance matches deterministically, got %q", got)
	}
	if got := SuggestClosest("cat", []string{"hat", "bat"}); got != "bat" {
		t.Fatalf("SuggestClosest changed its equal-distance choice with candidate order, got %q", got)
	}
	if got := SuggestClosest("zzzzz", []string{"status", "doctor"}); got != "" {
		t.Fatalf("SuggestClosest must return empty for no close match, got %q", got)
	}
	if got := FormatSuggestionHint("status", "baha status", "for details"); got != "Did you mean 'status'?\n  Run 'baha status --help' for details." {
		t.Fatalf("unexpected shared suggestion hint: %q", got)
	}
}

func TestUnknownCommandAliasSuggestionUsesCanonicalChild(t *testing.T) {
	root := &Command{Name: "baha", Children: []*Command{{Name: "application", Aliases: []string{"app"}}}}
	err := root.Execute(context.Background(), []string{"apx"}, &bytes.Buffer{}, &bytes.Buffer{})
	var usage *UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError, got %T: %v", err, err)
	}
	if !strings.Contains(usage.Hint, "Did you mean 'application'?") {
		t.Fatalf("alias match should suggest the canonical child name, got %q", usage.Hint)
	}
	if strings.Contains(usage.Hint, "Did you mean 'app'?") {
		t.Fatalf("alias should not be emitted as the canonical command, got %q", usage.Hint)
	}
}

func TestDecorateUsageErrorKeepsThreeEditFlagSuggestions(t *testing.T) {
	command := &Command{
		Name:  "baha",
		Usage: "baha --abcdefgh",
		Run: func(context.Context, []string, io.Writer, io.Writer) error {
			return &UsageError{Message: "unknown flag"}
		},
	}
	err := command.Execute(context.Background(), []string{"--xyzdefgh"}, &bytes.Buffer{}, &bytes.Buffer{})
	var usage *UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError, got %T: %v", err, err)
	}
	if !strings.Contains(usage.Hint, "Did you mean '--abcdefgh'?") {
		t.Fatalf("three-edit flag typo should retain a suggestion, got %q", usage.Hint)
	}
	if !strings.Contains(usage.Hint, "Run 'baha --help' for usage.") {
		t.Fatalf("flag suggestion should use the shared help formatter, got %q", usage.Hint)
	}
}

func TestUnknownCommandSuggestsNearestMatch(t *testing.T) {
	root := &Command{Name: "baha", Children: []*Command{{Name: "status"}, {Name: "doctor"}}}
	err := root.Execute(context.Background(), []string{"statsu"}, &bytes.Buffer{}, &bytes.Buffer{})
	var usage *UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError, got %T: %v", err, err)
	}
	if !strings.Contains(usage.Hint, "status") {
		t.Fatalf("expected status suggestion, got %q", usage.Hint)
	}
}

func TestHelpWrapsLongDescriptionsAtConfiguredWidth(t *testing.T) {
	t.Setenv("COLUMNS", "50")
	root := &Command{
		Name:  "baha",
		Usage: "baha <command>",
		Children: []*Command{{
			Name:    "status",
			Summary: "Show a deliberately long application status description that should wrap cleanly on narrow terminals",
		}},
	}
	var out bytes.Buffer
	root.Help(&out)
	if !strings.Contains(out.String(), "\n          ") {
		t.Fatalf("expected wrapped continuation indentation, got:\n%s", out.String())
	}
}
