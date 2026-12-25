package logs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestJournalProviderRelabelMatchesComposeContainerNames(t *testing.T) {
	registration := Registration{Application: "demo", Environment: "test"}
	source := observability.SignalSource{
		Class:            observability.SourceApplicationProvider,
		Provider:         capability.ProviderPostgreSQL,
		OwnerApplication: "demo",
		Target:           observability.RuntimeTarget("bh.demo", "postgres"),
	}
	config := alloyJournalConfig([]Registration{registration}, []observability.SignalSource{source})
	_, rules, ok := strings.Cut(config, `loki.relabel "application_provider_0" {`)
	if !ok {
		t.Fatalf("provider relabel rule missing from config:\n%s", config)
	}
	var pattern string
	for _, line := range strings.Split(rules, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if found && strings.TrimSpace(key) == "regex" {
			var err error
			pattern, err = strconv.Unquote(strings.TrimSpace(value))
			if err != nil {
				t.Fatalf("invalid rendered Alloy regex: %v", err)
			}
			break
		}
	}
	if pattern == "" {
		t.Fatal("provider relabel regex missing")
	}
	match, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("compile rendered Alloy regex: %v", err)
	}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"bh.demo-postgres-1", true},
		{"bh.demo-postgres-12", true},
		{"bh.demo_postgres_1", true},
		{"bh.demo-postgres", true},
		{"bh.demo-postgres1", false},
		{"bh.demo-postgres-", false},
		{"bhXdemo-postgres-1", false},
		{"bh.demo-postgres-backup-1", false},
		{"other-bh.demo-postgres-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := match.MatchString(tc.name); got != tc.want {
				t.Errorf("rendered regex %q matched %q = %v, want %v", pattern, tc.name, got, tc.want)
			}
		})
	}
}

func TestJournaldGIDDelegationProblemBranches(t *testing.T) {
	writeSubgid := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "subgid")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	identity := journaldDelegationIdentity{userName: "marcel", uid: "1000"}

	t.Run("exact delegation", func(t *testing.T) {
		path := writeSubgid(t, "other:100000:65536\nmarcel:999:1\n")
		if err := journaldGIDDelegationProblem("999", identity, path); err != nil {
			t.Fatalf("delegated GID rejected: %v", err)
		}
	})
	t.Run("range delegation", func(t *testing.T) {
		path := writeSubgid(t, "marcel:100000:65536\n")
		if err := journaldGIDDelegationProblem("100473", identity, path); err != nil {
			t.Fatalf("range-delegated GID rejected: %v", err)
		}
		if err := journaldGIDDelegationProblem("165536", identity, path); err == nil {
			t.Fatal("GID beyond the delegated range accepted")
		}
	})
	t.Run("missing range length delegates one GID", func(t *testing.T) {
		path := writeSubgid(t, "marcel:999\n")
		if err := journaldGIDDelegationProblem("999", identity, path); err != nil {
			t.Fatalf("single-GID delegation rejected: %v", err)
		}
	})
	t.Run("comments and malformed lines tolerated", func(t *testing.T) {
		path := writeSubgid(t, "# comment\n\nbroken-line\nmarcel:notanumber:1\nmarcel:999:1\n")
		if err := journaldGIDDelegationProblem("999", identity, path); err != nil {
			t.Fatalf("valid delegation behind malformed lines rejected: %v", err)
		}
	})
	t.Run("undelegated GID reports the exact cause", func(t *testing.T) {
		path := writeSubgid(t, "marcel:100000:65536\n")
		err := journaldGIDDelegationProblem("998", identity, path)
		if err == nil {
			t.Fatal("undelegated GID accepted")
		}
		for _, want := range []string{"998", "marcel", path, "delegated"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q lacks %q", err, want)
			}
		}
	})
	t.Run("GID delegated to another user reports the conflict", func(t *testing.T) {
		path := writeSubgid(t, "other:999:1\n")
		err := journaldGIDDelegationProblem("999", identity, path)
		if err == nil || !strings.Contains(err.Error(), "another user") {
			t.Fatalf("conflict not reported: %v", err)
		}
	})
	t.Run("root needs no delegation", func(t *testing.T) {
		path := writeSubgid(t, "other:100000:65536\n")
		if err := journaldGIDDelegationProblem("998", journaldDelegationIdentity{userName: "root", uid: "0"}, path); err != nil {
			t.Fatalf("root rejected: %v", err)
		}
	})
	t.Run("unreadable subordinate file reports the read cause", func(t *testing.T) {
		err := journaldGIDDelegationProblem("999", identity, filepath.Join(t.TempDir(), "missing"))
		if err == nil || !strings.Contains(err.Error(), "read") || !strings.Contains(err.Error(), "999") {
			t.Fatalf("read failure not reported: %v", err)
		}
	})
}

type startFailureRuntime struct {
	err    error
	detail string
}

func (*startFailureRuntime) ConfigProject(context.Context, string, string, string) error { return nil }
func (r *startFailureRuntime) UpProject(context.Context, string, string, string) error {
	return r.err
}
func (*startFailureRuntime) StopProject(context.Context, string, string, string) error    { return nil }
func (*startFailureRuntime) DestroyProject(context.Context, string, string, string) error { return nil }
func (r *startFailureRuntime) DiagnosticsProject(context.Context, string, string, string) string {
	return r.detail
}

type plainStartFailureRuntime struct{ err error }

func (*plainStartFailureRuntime) ConfigProject(context.Context, string, string, string) error {
	return nil
}
func (r *plainStartFailureRuntime) UpProject(context.Context, string, string, string) error {
	return r.err
}
func (*plainStartFailureRuntime) StopProject(context.Context, string, string, string) error {
	return nil
}
func (*plainStartFailureRuntime) DestroyProject(context.Context, string, string, string) error {
	return nil
}

func TestLokiStartFailurePreservesUnderlyingCause(t *testing.T) {
	cause := errors.New("quadlet start: parent ID GID 998 is not mapped/delegated")
	detail := "Quadlet unit bh-local-shared-alloy.service:\n   Active: failed (Result: exit-code)"
	placement := Placement{Project: "bh-local-shared"}
	files := ProviderFiles{Compose: "compose.yaml", Env: "runtime.env"}

	journald := &runtimeLokiRealization{runtime: &startFailureRuntime{err: cause, detail: detail}, mode: bhruntime.LogCollectionJournald}
	err := journald.startProvider(context.Background(), placement, files)
	if err == nil || !strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("start error lost the underlying cause: %v", err)
	}
	if !strings.Contains(err.Error(), "Active: failed") {
		t.Fatalf("start error lost the Quadlet unit state: %v", err)
	}
	if !strings.Contains(err.Error(), "start Loki provider:") {
		t.Fatalf("start error lost its phase label: %v", err)
	}

	plain := &runtimeLokiRealization{runtime: &plainStartFailureRuntime{err: cause}, mode: bhruntime.LogCollectionJournald}
	if err := plain.startProvider(context.Background(), placement, files); err == nil || !strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("runtime without diagnostics changed the wrapped cause: %v", err)
	}

	syslog := &runtimeLokiRealization{runtime: &startFailureRuntime{err: cause, detail: detail}, mode: bhruntime.LogCollectionSyslog}
	if err := syslog.startProvider(context.Background(), placement, files); err == nil || strings.Contains(err.Error(), "Active: failed") {
		t.Fatalf("syslog start error gained journald diagnostics: %v", err)
	}
}
