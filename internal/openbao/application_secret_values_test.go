package openbao

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

type secretInputExecutor struct {
	args  []string
	input []byte
}

func (f *secretInputExecutor) ExecProject(context.Context, string, string, string, string, ...string) (string, error) {
	return "", nil
}

func (f *secretInputExecutor) ExecProjectInput(_ context.Context, _, _, _ string, input []byte, _ string, args ...string) (string, error) {
	f.args = append([]string(nil), args...)
	f.input = append([]byte(nil), input...)
	return "", nil
}

func TestValidateApplicationSecretKey(t *testing.T) {
	valid := []string{"API_TOKEN", "smtp.password", "key-1", "a"}
	for _, key := range valid {
		if err := validateApplicationSecretKey(key); err != nil {
			t.Fatalf("expected %q to be valid: %v", key, err)
		}
	}

	invalid := []string{"", "-bad", ".bad", "nested/key", "bad key", applicationSecretSentinel, "__baseharbor_probe", strings.Repeat("a", 129)}
	for _, key := range invalid {
		if err := validateApplicationSecretKey(key); err == nil {
			t.Fatalf("expected %q to be invalid", key)
		}
	}
}

func TestParseApplicationSecretKeyListFiltersSentinelAndSorts(t *testing.T) {
	keys, err := parseApplicationSecretKeyList(`["zeta","_baseharbor","Alpha","middle"]`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Alpha", "middle", "zeta"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("unexpected keys: got %#v want %#v", keys, want)
	}
}

func TestParseApplicationSecretKeyListRejectsUnexpectedNamespaceEntries(t *testing.T) {
	for _, input := range []string{
		`{"data":{"keys":["alpha"]}}`,
		`["nested/"]`,
		`["bad key"]`,
	} {
		if _, err := parseApplicationSecretKeyList(input); err == nil {
			t.Fatalf("expected input %s to be rejected", input)
		}
	}
}

func TestParseManagedApplicationSecretDocumentsAllowsOnlyMissingNamespace(t *testing.T) {
	keys, err := parseManagedApplicationSecretDocuments("{}", errors.New("exit status 2"))
	if err != nil || len(keys) != 0 {
		t.Fatalf("missing namespace = %#v, %v; want empty success", keys, err)
	}
	if _, err := parseManagedApplicationSecretDocuments("", errors.New("permission denied")); err == nil {
		t.Fatal("authorization failures must not be treated as an absent namespace")
	}
	keys, err = parseManagedApplicationSecretDocuments(`["_baseharbor","APP_SECRET"]`, nil)
	if err != nil || !reflect.DeepEqual(keys, []string{"_baseharbor", "APP_SECRET"}) {
		t.Fatalf("managed secret documents = %#v, %v", keys, err)
	}
}

func TestApplicationSecretKeyPathIsScoped(t *testing.T) {
	identity := ApplicationIdentity{Name: "mailflow", Environment: "prod"}
	if got := applicationSecretKeyPath(identity, "API_TOKEN"); got != "apps/mailflow/prod/API_TOKEN" {
		t.Fatalf("unexpected secret path %q", got)
	}
}

func TestExecWithTokenInputKeepsTokenAndSecretOutOfArguments(t *testing.T) {
	executor := &secretInputExecutor{}
	files := bhruntime.Files{Compose: "compose.yaml", Env: "runtime.env"}
	secret := []byte("super-sensitive-value\nwith-second-line")
	if _, err := execWithTokenInput(context.Background(), executor, files, "application-token", "exec bao kv put -mount=baseharbor apps/demo/dev/API_TOKEN value=-", secret); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(executor.args, " ")
	for _, sensitive := range []string{"application-token", "super-sensitive-value", "with-second-line"} {
		if strings.Contains(joined, sensitive) {
			t.Fatalf("sensitive value %q leaked into command arguments %q", sensitive, joined)
		}
	}
	wantInput := append([]byte("application-token\n"), secret...)
	if !bytes.Equal(executor.input, wantInput) {
		t.Fatal("sensitive stdin payload was changed before reaching the runtime boundary")
	}
}

type batchSecretExecutor struct {
	calls int
	args  []string
	input []byte
}

func (f *batchSecretExecutor) ExecProject(context.Context, string, string, string, string, ...string) (string, error) {
	return "", nil
}

func (f *batchSecretExecutor) ExecProjectInput(_ context.Context, _, _, _ string, input []byte, _ string, args ...string) (string, error) {
	f.calls++
	f.args = append([]string(nil), args...)
	f.input = append([]byte(nil), input...)
	return "{\"data\":{\"data\":{\"value\":\"alpha-value\"}}}\x1e{\"data\":{\"data\":{\"value\":\"beta-value\"}}}\x1e", nil
}

func TestReadApplicationSecretValuesUsesSingleExec(t *testing.T) {
	executor := &batchSecretExecutor{}
	files := bhruntime.Files{Compose: "compose.yaml", Env: "runtime.env"}
	identity := ApplicationIdentity{Name: "mailflow", Environment: "dev"}

	values, err := readApplicationSecretValues(context.Background(), executor, files, "application-token", identity, []string{"ALPHA", "BETA"})
	if err != nil {
		t.Fatal(err)
	}
	if executor.calls != 1 {
		t.Fatalf("exec calls = %d, want 1", executor.calls)
	}
	if string(values["ALPHA"]) != "alpha-value" || string(values["BETA"]) != "beta-value" {
		t.Fatalf("unexpected batch values: %#v", values)
	}
	joined := strings.Join(executor.args, " ")
	for _, sensitive := range []string{"application-token", "alpha-value", "beta-value"} {
		if strings.Contains(joined, sensitive) {
			t.Fatalf("sensitive value %q leaked into command arguments %q", sensitive, joined)
		}
	}
	if !bytes.HasPrefix(executor.input, []byte("application-token\n")) {
		t.Fatal("application token was not delivered through stdin")
	}
}

func TestApplicationSecretDocumentRetainsArbitraryCategoryAndLegacyValue(t *testing.T) {
	typed, err := decodeApplicationSecretDocument(`{"data":{"data":{"value":"fixture","category":"user-defined credential type"}}}`)
	if err != nil || typed.Value != "fixture" || typed.Category != "user-defined credential type" {
		t.Fatalf("typed record did not round-trip: %v", err)
	}
	legacy, err := decodeApplicationSecretDocument(`{"data":{"data":{"value":"legacy"}}}`)
	if err != nil || legacy.Value != "legacy" || legacy.Category != "" {
		t.Fatalf("legacy record did not retain its value: %v", err)
	}
}

func TestApplicationSecretBackupValidatesAllPayloadsBeforeRestore(t *testing.T) {
	for _, test := range []struct {
		name  string
		entry ApplicationSecretBackupEntry
		want  string
	}{
		{"category encoding", ApplicationSecretBackupEntry{Key: "SECOND", Value: []byte("fixture"), Category: "\xff"}, "category must be UTF-8"},
		{"category size", ApplicationSecretBackupEntry{Key: "SECOND", Value: []byte("fixture"), Category: strings.Repeat("x", maxApplicationSecretBytes)}, "category must be UTF-8"},
		{"blank category", ApplicationSecretBackupEntry{Key: "SECOND", Value: []byte("fixture"), Category: "  "}, "category must contain a label"},
		{"value encoding", ApplicationSecretBackupEntry{Key: "SECOND", Value: []byte{0xff}}, "value must be valid UTF-8"},
	} {
		t.Run(test.name, func(t *testing.T) {
			identity := ApplicationIdentity{Name: "mailflow", Environment: "dev"}
			backup := ApplicationSecretBackup{Identity: identity, Secrets: []ApplicationSecretBackupEntry{
				{Key: "FIRST", Value: []byte("fixture"), Category: "  Operator defined type  "},
				test.entry,
			}}
			err := RestoreApplicationSecrets(t.Context(), &secretInputExecutor{}, bhruntime.Files{}, identity, "", backup)
			if err == nil || !strings.Contains(err.Error(), "SECOND") || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected restore validation for SECOND, got %v", err)
			}
		})
	}
}
