package application

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/capability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestSharedPostgresTwoApplicationIsolationBackupRestoreDestroy(t *testing.T) {
	if os.Getenv("BASEHARBOR_SHARED_POSTGRES_INTEGRATION") != "1" {
		t.Skip("set BASEHARBOR_SHARED_POSTGRES_INTEGRATION=1 to run shared PostgreSQL integration")
	}
	t.Setenv(ProviderScopeEnv(capability.ProviderPostgreSQL), "shared")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("DetectCompose() error = %v", err)
	}

	root := t.TempDir()
	dataDir := filepath.Join(root, "target-state")
	store := Store{Root: filepath.Join(root, "apps"), Namespace: "shared-pg-it"}
	issuer := serviceissuer.New(t)

	appA := WithSQLInstances(New("app-a", "dev", true, false, false), "default", "analytics")
	appB := WithSQLInstances(New("app-b", "dev", true, false, false), "default")
	for _, m := range []Manifest{appA, appB} {
		if _, err := store.Create(m); err != nil {
			t.Fatalf("Store.Create(%s) error = %v", m.Name, err)
		}
	}

	for _, m := range []Manifest{appA, appB} {
		if err := ReconcileReferenceProviderRegistryAt(dataDir, m); err != nil {
			t.Fatalf("ReconcileReferenceProviderRegistryAt(%s) error = %v", m.Name, err)
		}
	}

	filesA, err := EnsureRuntime(ctx, issuer, store, appA)
	if err != nil {
		t.Fatalf("EnsureRuntime(appA) error = %v", err)
	}
	filesB, err := EnsureRuntime(ctx, issuer, store, appB)
	if err != nil {
		t.Fatalf("EnsureRuntime(appB) error = %v", err)
	}
	if _, err := ReconcileSharedBackends(ctx, compose, issuer, dataDir, store.Namespace, appA, filesA); err != nil {
		t.Fatalf("ReconcileSharedBackends(appA) error = %v", err)
	}
	defer func() { _ = DestroyAllSharedBackendsAt(context.Background(), compose, dataDir, store.Namespace) }()
	if _, err := ReconcileSharedBackends(ctx, compose, issuer, dataDir, store.Namespace, appB, filesB); err != nil {
		t.Fatalf("ReconcileSharedBackends(appB) error = %v", err)
	}

	if err := VerifySharedPostgreSQL(ctx, compose, dataDir, store.Namespace, appA); err != nil {
		t.Fatalf("VerifySharedPostgreSQL(appA) error = %v", err)
	}
	if err := VerifySharedPostgreSQL(ctx, compose, dataDir, store.Namespace, appB); err != nil {
		t.Fatalf("VerifySharedPostgreSQL(appB) error = %v", err)
	}

	shared := SharedBackendFilesAt(dataDir, store.Namespace, "dev")
	state, err := loadSharedBackendState(shared.State, "dev")
	if err != nil {
		t.Fatalf("loadSharedBackendState() error = %v", err)
	}
	if state.PostgresMembers != 1 {
		t.Fatalf("default shared PostgreSQL unexpectedly selected %d members", state.PostgresMembers)
	}
	if state.Environment != "core" {
		t.Fatalf("shared PostgreSQL must use the physical core owner, got %q", state.Environment)
	}
	running, err := compose.RunningServicesProject(ctx, shared.Project, shared.Compose, shared.Env)
	if err != nil || len(running) != 1 || running[0] != sharedPostgresService(state.Environment) {
		t.Fatalf("non-HA provider must run exactly one native PostgreSQL service: %v, %v", running, err)
	}
	aState := state.Applications[sharedBackendApplicationKey(appA)]
	bState := state.Applications[sharedBackendApplicationKey(appB)]

	adminSecret, err := readSharedBackendCredential(shared.Dir, state.PostgresAdminCredential)
	if err != nil {
		t.Fatalf("read provider admin credential: %v", err)
	}
	for label, files := range map[string]RuntimeFiles{"appA": filesA, "appB": filesB} {
		envData, err := os.ReadFile(files.Env)
		if err != nil {
			t.Fatalf("read %s runtime env: %v", label, err)
		}
		if strings.Contains(string(envData), adminSecret) || strings.Contains(string(envData), "baseharbor_admin") {
			t.Fatalf("%s application runtime env leaked provider admin identity", label)
		}
		err = filepath.WalkDir(files.Bindings, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if strings.Contains(string(data), adminSecret) || strings.Contains(string(data), "baseharbor_admin") {
				return fmt.Errorf("provider admin identity leaked into binding %s", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s binding isolation: %v", label, err)
		}
	}

	for instance, value := range map[string]string{"default": "A-ONLY", "analytics": "A-ANALYTICS"} {
		seedSharedPostgresSentinel(t, ctx, compose, shared, aState.SQL[instance], value)
	}
	seedSharedPostgresSentinel(t, ctx, compose, shared, bState.SQL["default"], "B-ONLY")

	backupsA, err := DumpPostgresInstancesAt(ctx, compose, appA, filesA, dataDir, store.Namespace)
	if err != nil {
		t.Fatalf("DumpPostgresInstancesAt(appA) error = %v", err)
	}
	if len(backupsA) != 2 {
		t.Fatalf("appA backup count = %d, want 2", len(backupsA))
	}
	for _, backup := range backupsA {
		if strings.Contains(string(backup.SQL), "B-ONLY") {
			t.Fatalf("appA backup %s contains appB sentinel", backup.Instance)
		}
	}

	setSharedPostgresSentinel(t, ctx, compose, shared, aState.SQL["default"], "A-MUTATED")
	if err := RestorePostgresInstancesAt(ctx, compose, appA, filesA, dataDir, store.Namespace, backupsA); err != nil {
		t.Fatalf("RestorePostgresInstancesAt(appA) error = %v", err)
	}
	if got := readSharedPostgresSentinel(t, ctx, compose, shared, aState.SQL["default"]); got != "A-ONLY" {
		t.Fatalf("appA sentinel after restore = %q, want A-ONLY", got)
	}
	if got := readSharedPostgresSentinel(t, ctx, compose, shared, aState.SQL["analytics"]); got != "A-ANALYTICS" {
		t.Fatalf("appA analytics sentinel after restore = %q, want A-ANALYTICS", got)
	}
	if got := readSharedPostgresSentinel(t, ctx, compose, shared, bState.SQL["default"]); got != "B-ONLY" {
		t.Fatalf("appB sentinel changed during appA restore: %q", got)
	}

	if err := ReleaseSharedBackendApplication(ctx, compose, dataDir, store.Namespace, appA); err != nil {
		t.Fatalf("ReleaseSharedBackendApplication(appA) error = %v", err)
	}
	if err := ReleaseApplicationProviderRegistryAt(dataDir, appA); err != nil {
		t.Fatalf("ReleaseApplicationProviderRegistryAt(appA) error = %v", err)
	}
	state, err = loadSharedBackendState(shared.State, "dev")
	if err != nil {
		t.Fatalf("load state after appA destroy: %v", err)
	}
	if _, exists := state.Applications[sharedBackendApplicationKey(appA)]; exists {
		t.Fatalf("appA registration remains after destroy")
	}
	if _, exists := state.Applications[sharedBackendApplicationKey(appB)]; !exists {
		t.Fatalf("appB registration was removed by appA destroy")
	}
	if err := VerifySharedPostgreSQL(ctx, compose, dataDir, store.Namespace, appB); err != nil {
		t.Fatalf("appB not usable after appA destroy: %v", err)
	}
	if got := readSharedPostgresSentinel(t, ctx, compose, shared, bState.SQL["default"]); got != "B-ONLY" {
		t.Fatalf("appB sentinel after appA destroy = %q, want B-ONLY", got)
	}
	if out, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresIntegrationService(t, shared), "psql", "-U", "baseharbor_admin", "-d", "postgres", "-tAc", "SELECT current_user"); err != nil {
		t.Fatalf("baseharbor_admin missing after appA destroy: %v", err)
	} else if strings.TrimSpace(out) != "baseharbor_admin" {
		t.Fatalf("provider admin after appA destroy = %q", strings.TrimSpace(out))
	}

	if err := ReleaseSharedBackendApplication(ctx, compose, dataDir, store.Namespace, appB); err != nil {
		t.Fatalf("ReleaseSharedBackendApplication(appB) error = %v", err)
	}
	if err := ReleaseApplicationProviderRegistryAt(dataDir, appB); err != nil {
		t.Fatalf("ReleaseApplicationProviderRegistryAt(appB) error = %v", err)
	}
	state, err = loadSharedBackendState(shared.State, "dev")
	if err != nil {
		t.Fatalf("load state after last consumer destroy: %v", err)
	}
	if len(state.Applications) != 0 {
		t.Fatalf("shared provider applications after last consumer destroy = %d, want 0", len(state.Applications))
	}
	if state.PostgresAdminCredential == "" {
		t.Fatal("shared PostgreSQL provider admin credential was removed with last application")
	}
	if out, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresIntegrationService(t, shared), "psql", "-U", "baseharbor_admin", "-d", "postgres", "-tAc", "SELECT current_user"); err != nil {
		t.Fatalf("shared PostgreSQL provider stopped after last application destroy: %v", err)
	} else if strings.TrimSpace(out) != "baseharbor_admin" {
		t.Fatalf("provider admin after last application destroy = %q", strings.TrimSpace(out))
	}
}

func sharedPostgresIntegrationService(t *testing.T, shared SharedBackendFiles) string {
	t.Helper()
	data, err := os.ReadFile(shared.State)
	if err != nil {
		t.Fatalf("read shared PostgreSQL owner state: %v", err)
	}
	state, err := decodeSharedBackendState(data)
	if err != nil || state.Environment != "core" {
		t.Fatalf("shared PostgreSQL physical owner state invalid: environment=%q error=%v", state.Environment, err)
	}
	return sharedPostgresService(state.Environment)
}

func seedSharedPostgresSentinel(t *testing.T, ctx context.Context, compose bhruntime.RuntimeProvider, shared SharedBackendFiles, resource sharedPostgresResource, value string) {
	t.Helper()
	sql := "CREATE TABLE isolation_probe (value text NOT NULL); INSERT INTO isolation_probe VALUES (" + quotePostgresLiteral(value) + ");"
	execSharedPostgresAsApp(t, ctx, compose, shared, resource, sql)
}

func setSharedPostgresSentinel(t *testing.T, ctx context.Context, compose bhruntime.RuntimeProvider, shared SharedBackendFiles, resource sharedPostgresResource, value string) {
	t.Helper()
	sql := "UPDATE isolation_probe SET value=" + quotePostgresLiteral(value)
	execSharedPostgresAsApp(t, ctx, compose, shared, resource, sql)
}

func readSharedPostgresSentinel(t *testing.T, ctx context.Context, compose bhruntime.RuntimeProvider, shared SharedBackendFiles, resource sharedPostgresResource) string {
	t.Helper()
	password, err := readSharedBackendCredential(shared.Dir, resource.CredentialReference)
	if err != nil {
		t.Fatalf("read app credential: %v", err)
	}
	command := "IFS= read -r PGPASSWORD; export PGPASSWORD; exec psql -h 127.0.0.1 -U " + shellQuote(resource.Username) + " -d " + shellQuote(resource.Database) + " -tAc 'SELECT value FROM isolation_probe'"
	out, err := compose.ExecProjectInput(ctx, shared.Project, shared.Compose, shared.Env, []byte(password+"\n"), sharedPostgresIntegrationService(t, shared), "sh", "-ec", command)
	if err != nil {
		t.Fatalf("read sentinel from %s: %v", resource.Database, err)
	}
	return strings.TrimSpace(out)
}

func execSharedPostgresAsApp(t *testing.T, ctx context.Context, compose bhruntime.RuntimeProvider, shared SharedBackendFiles, resource sharedPostgresResource, sql string) {
	t.Helper()
	password, err := readSharedBackendCredential(shared.Dir, resource.CredentialReference)
	if err != nil {
		t.Fatalf("read app credential: %v", err)
	}
	command := "IFS= read -r PGPASSWORD; export PGPASSWORD; exec psql -h 127.0.0.1 -U " + shellQuote(resource.Username) + " -d " + shellQuote(resource.Database) + " -v ON_ERROR_STOP=1 -c " + shellQuote(sql)
	if _, err := compose.ExecProjectInput(ctx, shared.Project, shared.Compose, shared.Env, []byte(password+"\n"), sharedPostgresIntegrationService(t, shared), "sh", "-ec", command); err != nil {
		t.Fatalf("execute as %s on %s: %v", resource.Username, resource.Database, err)
	}
}

// TestSharedPostgresScopedBackupAuthorityWorkloadRecovery is the native
// acceptance journey for the scoped PostgreSQL backup authority: the native
// backup of a bound shared database runs as a server-side scoped principal
// (never the application runtime role and never the provider administrator),
// captures operator-owned audit objects with an identity sequence, restores
// into a freshly provisioned separate database, and the re-established
// workload keeps audit append and view reads working while runtime updates
// and deletes remain denied. The backup authority cannot export an unrelated
// database, and no credential material reaches the backup payload or the
// application runtime environment.
func TestSharedPostgresScopedBackupAuthorityWorkloadRecovery(t *testing.T) {
	if os.Getenv("BASEHARBOR_SHARED_POSTGRES_INTEGRATION") != "1" {
		t.Skip("set BASEHARBOR_SHARED_POSTGRES_INTEGRATION=1 to run shared PostgreSQL integration")
	}
	t.Setenv(ProviderScopeEnv(capability.ProviderPostgreSQL), "shared")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("DetectCompose() error = %v", err)
	}

	root := t.TempDir()
	dataDir := filepath.Join(root, "target-state")
	store := Store{Root: filepath.Join(root, "apps"), Namespace: "shared-pg-backup-it"}
	issuer := serviceissuer.New(t)

	appA := WithSQLInstances(New("app-a", "dev", true, false, false), "default")
	appB := WithSQLInstances(New("app-b", "dev", true, false, false), "default")
	for _, m := range []Manifest{appA, appB} {
		if _, err := store.Create(m); err != nil {
			t.Fatalf("Store.Create(%s) error = %v", m.Name, err)
		}
		if err := ReconcileReferenceProviderRegistryAt(dataDir, m); err != nil {
			t.Fatalf("ReconcileReferenceProviderRegistryAt(%s) error = %v", m.Name, err)
		}
	}

	filesA, err := EnsureRuntime(ctx, issuer, store, appA)
	if err != nil {
		t.Fatalf("EnsureRuntime(appA) error = %v", err)
	}
	filesB, err := EnsureRuntime(ctx, issuer, store, appB)
	if err != nil {
		t.Fatalf("EnsureRuntime(appB) error = %v", err)
	}
	if _, err := ReconcileSharedBackends(ctx, compose, issuer, dataDir, store.Namespace, appA, filesA); err != nil {
		t.Fatalf("ReconcileSharedBackends(appA) error = %v", err)
	}
	t.Cleanup(func() { _ = DestroyAllSharedBackendsAt(context.Background(), compose, dataDir, store.Namespace) })
	if _, err := ReconcileSharedBackends(ctx, compose, issuer, dataDir, store.Namespace, appB, filesB); err != nil {
		t.Fatalf("ReconcileSharedBackends(appB) error = %v", err)
	}
	if err := VerifySharedPostgreSQL(ctx, compose, dataDir, store.Namespace, appA); err != nil {
		t.Fatalf("VerifySharedPostgreSQL(appA) error = %v", err)
	}
	if err := VerifySharedPostgreSQL(ctx, compose, dataDir, store.Namespace, appB); err != nil {
		t.Fatalf("VerifySharedPostgreSQL(appB) error = %v", err)
	}

	shared := SharedBackendFilesAt(dataDir, store.Namespace, "dev")
	state, err := loadSharedBackendState(shared.State, "dev")
	if err != nil {
		t.Fatalf("loadSharedBackendState() error = %v", err)
	}
	source := state.Applications[sharedBackendApplicationKey(appA)].SQL["default"]
	sibling := state.Applications[sharedBackendApplicationKey(appB)].SQL["default"]
	adminSecret, err := readSharedBackendCredential(shared.Dir, state.PostgresAdminCredential)
	if err != nil {
		t.Fatalf("read provider admin credential: %v", err)
	}
	backupSecret, err := readSharedBackendCredential(shared.Dir, source.BackupCredentialReference)
	if err != nil {
		t.Fatalf("read scoped backup credential: %v", err)
	}
	runtimeSecret, err := readSharedBackendCredential(shared.Dir, source.CredentialReference)
	if err != nil {
		t.Fatalf("read application runtime credential: %v", err)
	}

	execAsAdmin := func(database, sql string) (string, error) {
		return compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresIntegrationService(t, shared), "psql", "-U", "baseharbor_admin", "-d", database, "-v", "ON_ERROR_STOP=1", "-tAc", sql)
	}
	execAsApp := func(resource sharedPostgresResource, sql string) (string, error) {
		password, err := readSharedBackendCredential(shared.Dir, resource.CredentialReference)
		if err != nil {
			return "", err
		}
		command := "IFS= read -r PGPASSWORD; export PGPASSWORD; exec psql -h 127.0.0.1 -U " + shellQuote(resource.Username) + " -d " + shellQuote(resource.Database) + " -v ON_ERROR_STOP=1 -tAc " + shellQuote(sql)
		return compose.ExecProjectInput(ctx, shared.Project, shared.Compose, shared.Env, []byte(password+"\n"), sharedPostgresIntegrationService(t, shared), "sh", "-ec", command)
	}
	execAsAppMustSucceed := func(resource sharedPostgresResource, sql string) string {
		t.Helper()
		out, err := execAsApp(resource, sql)
		if err != nil {
			t.Fatalf("workload statement as %s on %s must succeed: %v\nsql: %s", resource.Username, resource.Database, err, sql)
		}
		return strings.TrimSpace(out)
	}
	execAsAppMustBeDenied := func(resource sharedPostgresResource, sql string) {
		t.Helper()
		if out, err := execAsApp(resource, sql); err == nil {
			t.Fatalf("workload statement as %s on %s must stay denied, got %q\nsql: %s", resource.Username, resource.Database, out, sql)
		}
	}

	// Operator-owned audit objects with an identity sequence and a read view.
	// The application runtime role may append and read through the view but
	// must never update or delete audit records.
	if _, err := execAsAdmin(source.Database, "CREATE TABLE audit_events (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, actor text NOT NULL, action text NOT NULL);"+
		" INSERT INTO audit_events (actor, action) VALUES ('operator', 'seed-a'), ('operator', 'seed-b');"+
		" CREATE VIEW audit_actor_summary AS SELECT actor, count(*) AS events FROM audit_events GROUP BY actor;"+
		" GRANT INSERT ON TABLE audit_events TO "+quotePostgresIdent(source.Username)+";"+
		" GRANT USAGE, SELECT ON SEQUENCE audit_events_id_seq TO "+quotePostgresIdent(source.Username)+";"+
		" GRANT SELECT ON TABLE audit_events TO "+quotePostgresIdent(source.Username)+";"+
		" GRANT SELECT ON audit_actor_summary TO "+quotePostgresIdent(source.Username)+";"); err != nil {
		t.Fatalf("provision operator audit objects: %v", err)
	}
	// Ordinary business data written by the runtime role.
	execAsAppMustSucceed(source, "CREATE TABLE workload_probe (value text NOT NULL); INSERT INTO workload_probe VALUES ('before-disaster');")

	// Pre-disaster workload shape: append and view reads succeed, updates and
	// deletes stay denied.
	if _, err := execAsApp(source, "INSERT INTO audit_events (actor, action) VALUES ('app', 'append-pre')"); err != nil {
		t.Fatalf("pre-disaster audit append must succeed: %v", err)
	}
	if got := execAsAppMustSucceed(source, "SELECT count(*) FROM audit_actor_summary"); got != "2" {
		t.Fatalf("pre-disaster view read = %q, want 2 actors", got)
	}
	execAsAppMustBeDenied(source, "UPDATE audit_events SET action = 'tampered' WHERE actor = 'operator'")
	execAsAppMustBeDenied(source, "DELETE FROM audit_events WHERE actor = 'app'")

	// Native backup through the scoped backup authority.
	backups, err := DumpPostgresInstancesAt(ctx, compose, appA, filesA, dataDir, store.Namespace)
	if err != nil {
		t.Fatalf("DumpPostgresInstancesAt(appA) error = %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("appA backup count = %d, want 1", len(backups))
	}
	payload := string(backups[0].SQL)
	for _, want := range []string{"seed-a", "append-pre", "before-disaster", "audit_events", "audit_actor_summary", "GENERATED ALWAYS AS IDENTITY"} {
		if !strings.Contains(payload, want) {
			t.Fatalf("backup payload lost %q", want)
		}
	}
	// No credential material reaches the backup evidence, and the scoped
	// backup credential never enters the application runtime environment.
	for label, secret := range map[string]string{"provider admin": adminSecret, "scoped backup": backupSecret, "runtime": runtimeSecret} {
		if strings.Contains(payload, secret) {
			t.Fatalf("backup payload leaked the %s credential", label)
		}
	}
	envData, err := os.ReadFile(filesA.Env)
	if err != nil {
		t.Fatalf("read appA runtime env: %v", err)
	}
	if strings.Contains(string(envData), backupSecret) || strings.Contains(string(envData), adminSecret) {
		t.Fatal("appA runtime env leaked provider admin or scoped backup credential")
	}

	// The scoped authority exports only its own database: the sibling
	// database and the provider administration database stay unreachable,
	// while its own database remains exportable.
	dumpAsBackup := func(database string) error {
		command := "IFS= read -r PGPASSWORD; export PGPASSWORD; exec pg_dump -h 127.0.0.1 -U " + shellQuote(source.BackupUsername) + " -d " + shellQuote(database) + " -s > /dev/null"
		_, err := compose.ExecProjectInput(ctx, shared.Project, shared.Compose, shared.Env, []byte(backupSecret+"\n"), sharedPostgresIntegrationService(t, shared), "sh", "-ec", command)
		return err
	}
	if err := dumpAsBackup(source.Database); err != nil {
		t.Fatalf("scoped backup authority must export its own database: %v", err)
	}
	if err := dumpAsBackup(sibling.Database); err == nil {
		t.Fatalf("scoped backup authority exported unrelated database %s", sibling.Database)
	}
	if err := dumpAsBackup("postgres"); err == nil {
		t.Fatal("scoped backup authority exported the provider administration database")
	}

	// Disaster: destroy the bound database and provision a separate fresh
	// database for the same application, then restore the backup into it.
	if err := ReleaseSharedBackendApplication(ctx, compose, dataDir, store.Namespace, appA); err != nil {
		t.Fatalf("ReleaseSharedBackendApplication(appA) error = %v", err)
	}
	if err := ReleaseApplicationProviderRegistryAt(dataDir, appA); err != nil {
		t.Fatalf("ReleaseApplicationProviderRegistryAt(appA) error = %v", err)
	}
	if err := ReconcileReferenceProviderRegistryAt(dataDir, appA); err != nil {
		t.Fatalf("ReconcileReferenceProviderRegistryAt(appA) re-registration error = %v", err)
	}
	if _, err := ReconcileSharedBackends(ctx, compose, issuer, dataDir, store.Namespace, appA, filesA); err != nil {
		t.Fatalf("ReconcileSharedBackends(appA) recovery error = %v", err)
	}
	if err := VerifySharedPostgreSQL(ctx, compose, dataDir, store.Namespace, appA); err != nil {
		t.Fatalf("VerifySharedPostgreSQL(appA) after recovery error = %v", err)
	}
	state, err = loadSharedBackendState(shared.State, "dev")
	if err != nil {
		t.Fatalf("load state after recovery: %v", err)
	}
	recovered := state.Applications[sharedBackendApplicationKey(appA)].SQL["default"]
	if recovered.BackupUsername == "" || recovered.BackupCredentialReference == "" {
		t.Fatal("recovery lost the scoped backup authority registration")
	}
	recoveredSecret, err := readSharedBackendCredential(shared.Dir, recovered.BackupCredentialReference)
	if err != nil {
		t.Fatalf("read recovered scoped backup credential: %v", err)
	}
	if recoveredSecret == backupSecret {
		t.Fatal("recovery reused the pre-disaster scoped backup credential")
	}
	// The fresh database must not carry any pre-disaster inventory.
	execAsAppMustBeDenied(recovered, "SELECT value FROM workload_probe")

	if err := RestorePostgresInstancesAt(ctx, compose, appA, filesA, dataDir, store.Namespace, backups); err != nil {
		t.Fatalf("RestorePostgresInstancesAt(appA) error = %v", err)
	}
	if got := execAsAppMustSucceed(recovered, "SELECT value FROM workload_probe"); got != "before-disaster" {
		t.Fatalf("restored workload value = %q, want before-disaster", got)
	}
	if got := execAsAppMustSucceed(recovered, "SELECT count(*) FROM audit_events WHERE action IN ('seed-a', 'seed-b', 'append-pre')"); got != "3" {
		t.Fatalf("restored audit rows = %q, want 3", got)
	}

	// The operator re-establishes the audit boundary in the recovered
	// database: audit objects stay operator-owned, the workload keeps append
	// and view reads, and updates and deletes remain denied.
	if _, err := execAsAdmin(recovered.Database, "ALTER TABLE audit_events OWNER TO baseharbor_admin;"+
		" ALTER VIEW audit_actor_summary OWNER TO baseharbor_admin;"+
		" GRANT INSERT ON TABLE audit_events TO "+quotePostgresIdent(recovered.Username)+";"+
		" GRANT USAGE, SELECT ON SEQUENCE audit_events_id_seq TO "+quotePostgresIdent(recovered.Username)+";"+
		" GRANT SELECT ON TABLE audit_events TO "+quotePostgresIdent(recovered.Username)+";"+
		" GRANT SELECT ON audit_actor_summary TO "+quotePostgresIdent(recovered.Username)+";"); err != nil {
		t.Fatalf("re-establish operator audit boundary: %v", err)
	}
	maxID, err := strconv.Atoi(execAsAppMustSucceed(recovered, "SELECT max(id) FROM audit_events"))
	if err != nil {
		t.Fatalf("parse restored audit identity maximum: %v", err)
	}
	// psql 18+ appends the command tag ("INSERT 0 1") after a RETURNING row
	// even in -tAc script mode, so append without RETURNING and read the
	// assigned identity back with a plain SELECT instead of parsing tags.
	if _, err := execAsApp(recovered, "INSERT INTO audit_events (actor, action) VALUES ('app', 'append-post')"); err != nil {
		t.Fatalf("post-recovery audit append must succeed as the workload role: %v", err)
	}
	newID, err := strconv.Atoi(execAsAppMustSucceed(recovered, "SELECT id FROM audit_events WHERE action = 'append-post'"))
	if err != nil {
		t.Fatalf("post-recovery audit append must continue the identity sequence: %v", err)
	}
	if newID <= maxID {
		t.Fatalf("post-recovery audit identity %d did not continue past %d", newID, maxID)
	}
	if got := execAsAppMustSucceed(recovered, "SELECT count(*) FROM audit_actor_summary"); got != "2" {
		t.Fatalf("post-recovery view read = %q, want 2 actors", got)
	}
	execAsAppMustBeDenied(recovered, "UPDATE audit_events SET action = 'tampered' WHERE actor = 'operator'")
	execAsAppMustBeDenied(recovered, "DELETE FROM audit_events WHERE actor = 'app'")
}
