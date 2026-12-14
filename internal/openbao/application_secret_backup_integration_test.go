package openbao

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

func TestApplicationSecretBackupRestoreRealOpenBao(t *testing.T) {
	if os.Getenv("BASEHARBOR_OPENBAO_BACKUP_ACCEPTANCE") != "true" {
		t.Skip("OpenBao backup acceptance is opt-in")
	}

	root := t.TempDir()
	files, err := bhruntime.EnsureFilesForProject(filepath.Join(root, ".baseharbor", "runtime"), "baseharbor-openbao-backup-ci", bhruntime.Ports{Postgres: 35442, OpenBao: 38210})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if err := compose.DestroyProject(cleanupCtx, files.Project, files.Compose, files.Env); err != nil {
			t.Errorf("clean up isolated OpenBao backup fixture: %v", err)
		}
	}()
	if err := compose.UpProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		t.Fatal(err)
	}

	var state State
	for ctx.Err() == nil {
		state, err = Inspect(ctx, compose, files)
		if err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("OpenBao did not become reachable: %v", err)
	}
	if state.Initialized {
		t.Fatal("integration OpenBao unexpectedly started initialized")
	}
	if err := Bootstrap(ctx, compose, files, filepath.Join(root, "recovery", "openbao.json")); err != nil {
		t.Fatal(err)
	}

	alpha := ApplicationIdentity{Name: "backup-alpha", Environment: "dev"}
	beta := ApplicationIdentity{Name: "backup-beta", Environment: "dev"}
	alphaCreds := filepath.Join(root, "apps", alpha.Name, "runtime", "openbao.env")
	betaCreds := filepath.Join(root, "apps", beta.Name, "runtime", "openbao.env")
	if err := EnsureApplicationScope(ctx, compose, files, alpha, alphaCreds); err != nil {
		t.Fatal(err)
	}
	if err := EnsureApplicationScope(ctx, compose, files, beta, betaCreds); err != nil {
		t.Fatal(err)
	}

	const dynamicKey = "dyn-0123456789abcdef0123456789abcdef"
	const category = "  operator-defined credential type  "
	if err := SetApplicationSecretWithCategory(ctx, compose, files, alpha, alphaCreds, "API_TOKEN", []byte("static-v1"), category); err != nil {
		t.Fatal(err)
	}
	if err := SetApplicationSecret(ctx, compose, files, alpha, alphaCreds, dynamicKey, []byte("dynamic-v1")); err != nil {
		t.Fatal(err)
	}
	backup, err := ExportApplicationSecrets(ctx, compose, files, alpha, alphaCreds)
	if err != nil {
		t.Fatal(err)
	}
	if len(backup.Secrets) != 2 {
		t.Fatalf("exported secrets = %d, want 2", len(backup.Secrets))
	}
	if backup.Secrets[0].Key != "API_TOKEN" || backup.Secrets[0].Category != category || backup.Secrets[1].Category != "" {
		t.Fatal("OpenBao export did not distinguish typed and legacy secrets")
	}
	oldCredentials, err := loadApplicationCredentials(alphaCreds)
	if err != nil {
		t.Fatal(err)
	}

	if err := RestoreApplicationSecrets(ctx, compose, files, beta, betaCreds, backup); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("expected cross-application restore rejection, got %v", err)
	}
	betaKeys, err := ListApplicationSecretKeys(ctx, compose, files, beta, betaCreds)
	if err != nil {
		t.Fatal(err)
	}
	if len(betaKeys) != 0 {
		t.Fatalf("cross-application restore mutated beta: %v", betaKeys)
	}

	if err := DestroyApplicationScope(ctx, compose, files, alpha); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alphaCreds); err != nil {
		t.Fatal(err)
	}
	if err := EnsureApplicationScope(ctx, compose, files, alpha, alphaCreds); err != nil {
		t.Fatal(err)
	}
	newCredentials, err := loadApplicationCredentials(alphaCreds)
	if err != nil {
		t.Fatal(err)
	}
	if newCredentials.SecretID == oldCredentials.SecretID {
		t.Fatal("application SecretID was reused across scope recreation")
	}
	invalid := ApplicationSecretBackup{Identity: alpha, Secrets: append([]ApplicationSecretBackupEntry(nil), backup.Secrets...)}
	invalid.Secrets[1].Category = "  "
	if err := RestoreApplicationSecrets(ctx, compose, files, alpha, alphaCreds, invalid); err == nil || !strings.Contains(err.Error(), "category must contain a label") {
		t.Fatalf("expected an invalid category to fail backup validation, got %v", err)
	}
	if keys, err := ListApplicationSecretKeys(ctx, compose, files, alpha, alphaCreds); err != nil || len(keys) != 0 {
		t.Fatalf("invalid backup must leave the recreated scope empty: keys=%v err=%v", keys, err)
	}
	if err := RestoreApplicationSecrets(ctx, compose, files, alpha, alphaCreds, backup); err != nil {
		t.Fatal(err)
	}

	metadata, err := InspectRequiredApplicationSecrets(ctx, compose, files, alpha, alphaCreds, []string{"API_TOKEN"})
	if err != nil || len(metadata) != 1 || metadata[0].Category != category {
		t.Fatalf("restored OpenBao metadata did not retain the category: %v", err)
	}

	staticValue, staticCategory, err := GetApplicationSecretWithCategory(ctx, compose, files, alpha, alphaCreds, "API_TOKEN")
	if err != nil || !bytes.Equal(staticValue, []byte("static-v1")) || staticCategory != category {
		t.Fatalf("restored static secret and its category did not match the same managed version: %v", err)
	}
	dynamicValue, err := GetApplicationSecret(ctx, compose, files, alpha, alphaCreds, dynamicKey)
	if err != nil || !bytes.Equal(dynamicValue, []byte("dynamic-v1")) {
		t.Fatalf("restored dynamic secret = %q err=%v", dynamicValue, err)
	}
	keys, err := ListApplicationSecretKeys(ctx, compose, files, alpha, alphaCreds)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != "API_TOKEN" || keys[1] != dynamicKey {
		t.Fatalf("restored keys = %v", keys)
	}
}
