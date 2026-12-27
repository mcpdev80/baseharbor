package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/cli"
)

func TestAppDownRejectsUnknownOptionsBeforeRuntime(t *testing.T) {
	for _, args := range [][]string{{"app", "down", "--yes", "--unknown"}} {
		var out bytes.Buffer
		err := runWithIOAsTestOperator(context.Background(), args, &out, &out)
		if err == nil {
			t.Fatalf("%v should fail", args)
		}
		var usage *cli.UsageError
		if !errors.As(err, &usage) || (!strings.Contains(usage.Message, "unknown option") && !strings.Contains(usage.Message, "unsupported remote application option")) {
			t.Fatalf("%v: want typed unknown option, got %v", args, err)
		}
	}
}

func TestRootDownDistinguishesUnknownOptionsFromPositionals(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct{ arg, want string }{{"--bogus", "unknown option --bogus"}, {"--yes", "down does not accept --yes"}, {"foo", "positional arguments"}} {
		var out bytes.Buffer
		err := runWithIOAsTestOperator(context.Background(), []string{"platform", "local", "down", tc.arg}, &out, &out)
		var usage *cli.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, tc.want) {
			t.Fatalf("%s: %v", tc.arg, err)
		}
	}
}

func TestHumanNewExplicitObjectKinds(t *testing.T) {
	for _, tc := range []struct {
		args []string
		next string
	}{
		{[]string{"target", "new"}, "target creation requires choices in non-interactive mode"},
		{[]string{"platform", "provider", "add"}, "endpoint and provider ID are required"},
		{[]string{"target", "bogus"}, "unknown command"},
	} {
		var out bytes.Buffer
		err := runWithIOAsTestOperator(context.Background(), append([]string{"--no-input"}, tc.args...), &out, &out)
		if err == nil || !strings.Contains(err.Error(), tc.next) {
			t.Fatalf("%v: want %q, got %v", tc.args, tc.next, err)
		}
	}
}

func TestHumanOpenFailsClosedBeforeBrowserInvocation(t *testing.T) {
	var out bytes.Buffer
	err := runWithIOAsTestOperator(context.Background(), []string{"app", "open", "--unknown"}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "unknown open option") {
		t.Fatalf("unrecognized open options must fail before target lookup: %v", err)
	}
	endpoint, err := verifiedApplicationOpenURL(t.Context(), resolvedApplication{})
	if err == nil || endpoint != "" || !strings.Contains(err.Error(), "no declared HTTP exposure") {
		t.Fatalf("undeclared exposure was opened: %q %v", endpoint, err)
	}
}

func TestTargetDeleteUnknownFlagIsNotNameError(t *testing.T) {
	var out bytes.Buffer
	err := runWithIOAsTestOperator(context.Background(), []string{"target", "remove", "example", "--bogus"}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "unknown target remove option --bogus") {
		t.Fatalf("target delete must reject undeclared options: %v", err)
	}
}
