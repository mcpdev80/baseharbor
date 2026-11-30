package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/preflight"
)

func renderPreflightUX(term *cli.Terminal, results []preflight.Result) {
	term.Section("Preflight")
	for _, result := range results {
		if result.OK {
			detail := ""
			if term.Verbose() {
				detail = result.Detail
			}
			term.Success(result.Name, detail)
			continue
		}
		term.Fail(result.Name, result.Detail)
	}
}

type applicationPhaseReporterKey struct{}

func reportApplicationPhase(ctx context.Context, label string) {
	if report, ok := ctx.Value(applicationPhaseReporterKey{}).(func(string)); ok {
		report(label)
	}
}

func activity(ctx context.Context, term *cli.Terminal, label string, fn func(io.Writer) error) error {
	reportApplicationPhase(ctx, label)
	if err := term.Activity(ctx, label, fn); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func progress(ctx context.Context, term *cli.Terminal, label string, fn func(io.Writer) error) error {
	if err := term.Progress(ctx, label, fn); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func noInput(ctx context.Context) bool {
	return cli.OutputOptionsFromContext(ctx).NonInteractive
}

func unknownOptionUsage(command, value string, candidates ...string) error {
	hint := "Run '" + command + " --help' for usage."
	if suggestion := cli.SuggestClosest(value, candidates); suggestion != "" {
		hint = "Did you mean '" + suggestion + "'?\n  Run '" + command + " --help' for usage."
	}
	return usageError("unknown option "+value, strings.TrimSpace(hint))
}
