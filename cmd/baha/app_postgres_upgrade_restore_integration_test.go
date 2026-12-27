package main

// Card 0429-037 acceptance: PostgreSQL upgrade-and-restore for an adopted
// application repository. The journey proves, through the deterministic CLI
// and one selected native runtime, what happens to existing PostgreSQL data
// when the contract of a running app changes between two supported contract
// states of the same PostgreSQL provider realization:
//
//  1. The existing repository fixture is adopted without replacing application
//     code; the non-mutating plan is inspected before the baseline apply.
//  2. A baseline is started and known records are created through the real
//     workload HTTP API; a verified backup records the recovery point.
//  3. One documented supported contract change (an additive second SQL
//     instance under the same services.sql.instances grammar) is applied;
//     the original records, the real HTTP behavior and the reported status
//     are verified after the change.
//  4. An unsupported destructive contract change (removing the SQL capability
//     the running workload consumes) is refused with a structured approval
//     challenge before any runtime mutation, leaving the database and the
//     workload untouched.
//  5. The verified backup is restored into a separate recovery instance; the
//     original records and the real app response are verified, and the
//     post-change record plus the post-change contract are proven to fall
//     outside the recovery point.
//
// It runs on the existing native data-capabilities acceptance route (one
// runtime per job, no parallel CI) for exactly the versions and contract
// change exercised here. It proves no arbitrary migration support.
//
// Fixture stack note: the card names a Node/Express application as the
// canonical existing-app example. The native acceptance route is offline and
// deterministic (preloaded public images, GOPROXY=off module resolution) and
// ships no Node toolchain or npm cache, so the fixture is a small existing
// Go application repository (stdlib net/http plus the repository-pinned
// pgx) instead. The adoption, contract-change and recovery semantics proven
// here are stack-independent. The synthetic fixture repository is
// materialized by this test directly into an isolated temporary directory
// (see the fixture constants below); the repository carries no fixture tree.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

const (
	postgresUpgradeRestoreApp      = "upgrade-restore-ci"
	postgresUpgradeRestoreBaseline = "contract-baseline"
	postgresUpgradeRestorePost     = "contract-post-change"
	postgresUpgradeRestoreValue    = "record-0429-037"
)

func TestPostgresUpgradeRestoreContractChangeRecoveryInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_POSTGRES_UPGRADE_RESTORE_ACCEPTANCE") != "1" {
		t.Skip("PostgreSQL upgrade-and-restore acceptance is opt-in")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	ctx = testOperatorContext(ctx)

	root := t.TempDir()
	runtimeRoot := t.TempDir()
	// Resolve the repository root before the test changes directory so the
	// fixture module can pin the exact pgx version of the root go.mod.
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	t.Setenv("BASEHARBOR_STATE_DIR", filepath.Join(runtimeRoot, "platform-state"))
	t.Setenv("BASEHARBOR_PROVIDER_CHANGE_CONSENT", "")
	configurePostgresUpgradeRestoreTarget(t, filepath.Join(runtimeRoot, "config"), filepath.Join(runtimeRoot, "data"))
	target, err := effectiveTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, "dev", deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "cli-test",
	}); err != nil {
		t.Fatalf("configure isolated operator-auth boundary: %v", err)
	}
	// LIFO cleanup first executes the owned fixture's cleanup registered below,
	// then verifies the unrelated native volume before removing only that sentinel.
	registerBackupForeignVolumeSentinel(t, ctx)
	if err := runOwnedBackupCoreFixture(t, ctx,
		func(startCtx context.Context) error {
			return runtimeUpGuided(startCtx, strings.NewReader(""), io.Discard, runtimeUpOptions{Yes: true})
		},
		func(readyCtx context.Context) error {
			state, err := inspectManagedOpenBao(readyCtx)
			if err != nil {
				return err
			}
			if !state.Initialized || !state.Unsealed || !state.ManagerReady {
				return fmt.Errorf("guided Core OpenBao manager not ready: initialized=%t unsealed=%t manager=%t",
					state.Initialized, state.Unsealed, state.ManagerReady)
			}
			return nil
		},
		func(cleanupCtx context.Context) error {
			return approvedNativeFixtureCleanup(t, testOperatorContext(cleanupCtx), io.Discard)
		}); err != nil {
		t.Fatalf("guided Core start / authenticated OpenBao readiness: %v", err)
	}
	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect native compose runtime: %v", err)
	}

	appRepo := filepath.Join(root, "apprepo")
	baselineManifest, err := materializePostgresUpgradeRestoreFixture(t, repoRoot, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(appRepo); err != nil {
		t.Fatal(err)
	}

	// Phase 1: adopt the existing repository; inspect the non-mutating plan
	// before applying. The plan must not change anything.
	var output bytes.Buffer
	planCtx := withProviderChangeConsent(machineNoninteractiveContext(ctx), nil)
	output.Reset()
	if err := runWithIOAsTestOperator(planCtx, []string{"app", "plan"}, &output, &output); err != nil {
		t.Fatalf("app plan before baseline apply: %v\n%s", err, output.String())
	}
	planOutput := output.String()
	if !strings.Contains(planOutput, "Plan for "+postgresUpgradeRestoreApp+" (dev)") ||
		!strings.Contains(planOutput, "database.sql:default") ||
		!strings.Contains(planOutput, "No changes were made.") {
		t.Fatalf("baseline plan did not report the declared SQL capability as non-mutating:\n%s", planOutput)
	}

	// Phase 2: baseline apply through the real CLI; create known records via
	// the real workload HTTP API; take the verified backup.
	if err := runBackupFixtureWithConsent(ctx, "apply", func(callCtx context.Context) error {
		output.Reset()
		return runWithIOAsTestOperator(callCtx, []string{"app", "up"}, &output, &output)
	}); err != nil {
		t.Fatalf("baseline app up: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "workload") {
		t.Fatalf("baseline apply did not report workload readiness:\n%s", output.String())
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "upgrade-restore baseline verify")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyRepositoryFixtureState(resolved, []byte(baselineManifest)); err != nil {
		t.Fatal(err)
	}
	files, err := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	workload, found, err := application.MaterializeWorkload(appRepo, resolved.Manifest, files)
	if err != nil || !found {
		t.Fatalf("materialize baseline workload: found=%v err=%v", found, err)
	}
	composeFiles := []string{workload.Compose, workload.Override}

	running, err := compose.RunningServicesProjectFiles(ctx, workload.Project, appRepo, composeFiles...)
	if err != nil {
		t.Fatal(err)
	}
	if len(running) == 0 || !containsString(running, "api") {
		t.Fatalf("baseline workload service is not running: %v", running)
	}

	entryID := createUpgradeRestoreEntry(t, ctx, compose, workload.Project, appRepo, composeFiles,
		postgresUpgradeRestoreBaseline, postgresUpgradeRestoreValue)
	assertUpgradeRestoreHTTPStatus(t, ctx, compose, workload.Project, appRepo, composeFiles, "GET", "/healthz", "200")
	assertUpgradeRestoreSQLValue(t, ctx, resolved, "default",
		`SELECT count(*)::text FROM entries`, "1")
	serverVersion := assertUpgradeRestorePostgresMajor(t, ctx, resolved, "default")

	passwordPath := filepath.Join(runtimeRoot, "upgrade-restore-password")
	if err := os.WriteFile(passwordPath, []byte("correct horse battery staple\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(runtimeRoot, "upgrade-restore.bhbackup")
	output.Reset()
	if err := runWithIOAsTestOperator(ctx, []string{"app", "data", "backup", "--password-file", passwordPath, "--output", backupPath}, &output, &output); err != nil {
		t.Fatalf("app data backup: %v\n%s", err, output.String())
	}
	metadata, err := resolved.Store.LastBackup(resolved.Manifest.Name)
	if err != nil {
		t.Fatalf("load recorded backup metadata: %v", err)
	}
	if metadata.Application != resolved.Manifest.Name || metadata.Environment != resolved.Manifest.Environment ||
		metadata.CreatedAt.IsZero() || metadata.ArchivePath != backupPath ||
		len(metadata.PostgresResources) != 1 || metadata.PostgresResources[0] != "default" {
		t.Fatalf("unexpected recorded backup metadata: %#v", metadata)
	}
	output.Reset()
	if err := runWithIOAsTestOperator(ctx, []string{"app", "show"}, &output, &output); err != nil {
		t.Fatalf("app show after backup: %v\n%s", err, output.String())
	}
	showOutput := output.String()
	if !strings.Contains(showOutput, "Last backup") || !strings.Contains(showOutput, backupPath) {
		t.Fatalf("app show did not report last backup metadata:\n%s", showOutput)
	}

	// Phase 3: one documented supported contract change — an additive second
	// SQL instance under the same instances grammar. The existing workload
	// keeps consuming the preferred default instance; no application code
	// changes. Inspect the non-mutating plan first, then apply.
	changedManifest := strings.Replace(baselineManifest,
		"      default: {}\n",
		"      default: {}\n      reporting: {}\n", 1)
	if _, err := application.ParseYAML(changedManifest); err != nil {
		t.Fatalf("supported contract-change manifest must parse: %v", err)
	}
	if err := os.WriteFile("baseharbor.yaml", []byte(changedManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := runWithIOAsTestOperator(planCtx, []string{"app", "plan"}, &output, &output); err != nil {
		t.Fatalf("app plan before supported contract change: %v\n%s", err, output.String())
	}
	planOutput = output.String()
	if !strings.Contains(planOutput, "database.sql:reporting") || !strings.Contains(planOutput, "No changes were made.") {
		t.Fatalf("contract-change plan did not report the added SQL instance as non-mutating:\n%s", planOutput)
	}
	if err := runBackupFixtureWithConsent(ctx, "apply", func(callCtx context.Context) error {
		output.Reset()
		return runWithIOAsTestOperator(callCtx, []string{"app", "up"}, &output, &output)
	}); err != nil {
		t.Fatalf("supported contract-change app up: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "workload") {
		t.Fatalf("contract-change apply did not report workload readiness:\n%s", output.String())
	}
	resolved, err = resolveApplication(ctx, application.DefaultStore(), nil, "upgrade-restore contract-change verify")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyRepositoryFixtureState(resolved, []byte(changedManifest)); err != nil {
		t.Fatal(err)
	}
	files, err = application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	workload, found, err = application.MaterializeWorkload(appRepo, resolved.Manifest, files)
	if err != nil || !found {
		t.Fatalf("materialize contract-change workload: found=%v err=%v", found, err)
	}

	// The original record survives the supported contract change and the real
	// HTTP API keeps working; the new record is created after the change.
	assertUpgradeRestoreHTTPStatus(t, ctx, compose, workload.Project, appRepo, composeFiles, "GET", "/entries/"+entryID, "200")
	createUpgradeRestoreEntry(t, ctx, compose, workload.Project, appRepo, composeFiles,
		postgresUpgradeRestorePost, postgresUpgradeRestoreValue+"-post")
	assertUpgradeRestoreSQLValue(t, ctx, resolved, "default",
		`SELECT count(*)::text FROM entries`, "2")
	assertUpgradeRestoreSQLValue(t, ctx, resolved, "default",
		`SELECT entry_value FROM entries WHERE entry_key = '`+postgresUpgradeRestoreBaseline+`'`,
		postgresUpgradeRestoreValue)
	// Known data semantics: the workload keeps using the preferred default
	// instance; the added reporting database carries no workload schema.
	assertUpgradeRestoreSQLValue(t, ctx, resolved, "reporting",
		`SELECT count(*)::text FROM information_schema.tables WHERE table_name = 'entries'`, "0")
	if major := assertUpgradeRestorePostgresMajor(t, ctx, resolved, "default"); major != serverVersion {
		t.Fatalf("PostgreSQL major version changed across the supported contract change: %q -> %q", serverVersion, major)
	}
	output.Reset()
	if err := runWithIOAsTestOperator(ctx, []string{"app", "show"}, &output, &output); err != nil {
		t.Fatalf("app show after contract change: %v\n%s", err, output.String())
	}
	showOutput = output.String()
	if !strings.Contains(showOutput, "Status: READY") ||
		!strings.Contains(showOutput, "PostgreSQL default") ||
		!strings.Contains(showOutput, "PostgreSQL reporting") ||
		!strings.Contains(showOutput, "Workload") {
		t.Fatalf("reported status does not agree with the upgraded workload:\n%s", showOutput)
	}

	// Phase 4: the unsupported destructive contract change — removing the SQL
	// capability the running workload consumes — is refused before mutation.
	unsupportedManifest := strings.Replace(changedManifest,
		"  sql:\n    instances:\n      default: {}\n      reporting: {}\n",
		"", 1)
	if unsupportedManifest == changedManifest {
		t.Fatal("unsupported manifest edit did not remove the SQL capability")
	}
	if err := os.WriteFile("baseharbor.yaml", []byte(unsupportedManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := refuseUnsupportedPostgresContractChange(ctx, &output); err != nil {
		t.Fatalf("unsupported contract change was not refused before mutation: %v\n%s", err, output.String())
	}
	// Restore the repository to the last applied contract immediately: the
	// refusal must not leave an unsupported manifest on disk, and the
	// verification below resolves the manifest from the repository.
	if err := os.WriteFile("baseharbor.yaml", []byte(changedManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	// Nothing changed: the original record, the workload API, the second
	// instance boundary and the reported status are all untouched.
	assertUpgradeRestoreSQLValue(t, ctx, resolved, "default",
		`SELECT count(*)::text FROM entries`, "2")
	assertUpgradeRestoreHTTPStatus(t, ctx, compose, workload.Project, appRepo, composeFiles, "GET", "/entries/"+entryID, "200")
	output.Reset()
	if err := runWithIOAsTestOperator(ctx, []string{"app", "show"}, &output, &output); err != nil {
		t.Fatalf("app show after refused change: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "Status: READY") {
		t.Fatalf("refused change altered the reported status:\n%s", output.String())
	}
	// Phase 5: destroy the upgraded deployment, then restore the verified
	// backup into a separate recovery instance. The repository returns to the
	// backed-up contract state first because restore is fail-closed against a
	// repository whose manifest does not match the backup desired state.
	output.Reset()
	if err := runBackupFixtureWithConsent(ctx, "destroy", func(callCtx context.Context) error {
		output.Reset()
		return runWithIOAsTestOperator(callCtx, []string{"app", "setup", "destroy", "--yes"}, &output, &output)
	}); err != nil {
		t.Fatalf("app destroy: %v\n%s", err, output.String())
	}
	if err := os.WriteFile("baseharbor.yaml", []byte(baselineManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := runBackupFixtureWithConsent(ctx, "restore", func(callCtx context.Context) error {
		output.Reset()
		return runWithIOAsTestOperator(callCtx, []string{"app", "data", "restore", backupPath, "--password-file", passwordPath}, &output, &output)
	}); err != nil {
		t.Fatalf("app data restore: %v\n%s", err, output.String())
	}
	restoreOutput := output.String()
	if !strings.Contains(restoreOutput, "was restored and verified") || !strings.Contains(restoreOutput, "Status: READY") {
		t.Fatalf("restore did not report READY after verification:\n%s", restoreOutput)
	}

	resolved, err = resolveApplication(ctx, application.DefaultStore(), nil, "upgrade-restore recovery verify")
	if err != nil {
		t.Fatal(err)
	}
	recoveryMetadata, err := resolved.Store.LastRecovery(resolved.Manifest.Name)
	if err != nil {
		t.Fatalf("load recorded recovery metadata: %v", err)
	}
	if recoveryMetadata.Application != resolved.Manifest.Name || recoveryMetadata.Environment != resolved.Manifest.Environment ||
		recoveryMetadata.RestoredAt.IsZero() || recoveryMetadata.BackupCreatedAt != metadata.CreatedAt ||
		recoveryMetadata.ArchivePath != backupPath {
		t.Fatalf("unexpected recorded recovery metadata: %#v", recoveryMetadata)
	}
	output.Reset()
	if err := runWithIOAsTestOperator(ctx, []string{"app", "show"}, &output, &output); err != nil {
		t.Fatalf("app show after recovery: %v\n%s", err, output.String())
	}
	showOutput = output.String()
	if !strings.Contains(showOutput, "Last recovery") || !strings.Contains(showOutput, "verification         READY") ||
		!strings.Contains(showOutput, backupPath) {
		t.Fatalf("app show did not report verified recovery metadata:\n%s", showOutput)
	}
	files, err = application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	workload, found, err = application.MaterializeWorkload(appRepo, resolved.Manifest, files)
	if err != nil || !found {
		t.Fatalf("materialize recovery workload: found=%v err=%v", found, err)
	}
	// Destroy removed the baseline deployment state and restore initialized a
	// fresh deployment, so the recovery runtime lives in a new state directory;
	// rebuild the compose inputs from this materialization instead of keeping
	// the baseline-phase absolute override path.
	composeFiles = []string{workload.Compose, workload.Override}
	// The original records and the real app response are verified in the
	// recovery instance; the post-change record and the post-change contract
	// fall outside the recovery point.
	assertUpgradeRestoreSQLValue(t, ctx, resolved, "default",
		`SELECT entry_value FROM entries WHERE entry_key = '`+postgresUpgradeRestoreBaseline+`'`,
		postgresUpgradeRestoreValue)
	assertUpgradeRestoreSQLValue(t, ctx, resolved, "default",
		`SELECT count(*)::text FROM entries WHERE entry_key = '`+postgresUpgradeRestorePost+`'`, "0")
	if _, _, err := resolveAccessBinding(ctx, resolved.Store, resolved.Manifest.Name, "postgres", "reporting"); err == nil {
		t.Fatal("recovery instance still exposes the post-change reporting instance")
	}
	if major := assertUpgradeRestorePostgresMajor(t, ctx, resolved, "default"); major != serverVersion {
		t.Fatalf("recovery instance serves a different PostgreSQL major version: %q -> %q", serverVersion, major)
	}
	assertUpgradeRestoreHTTPStatus(t, ctx, compose, workload.Project, appRepo, composeFiles, "GET", "/healthz", "200")
	body := execUpgradeRestoreWorkloadHTTP(t, ctx, compose, workload.Project, appRepo, composeFiles, "GET", "/entries/"+entryID)
	// The workload HTTP client reports the status code on the first line,
	// followed by the response body; verify the status and parse the body.
	status, responseBody, hasBody := strings.Cut(body, "\n")
	if !hasBody || strings.TrimSpace(status) != "200" {
		t.Fatalf("recovery GET /entries/%s returned unexpected response: %q", entryID, body)
	}
	var recovered entryResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(responseBody)), &recovered); err != nil {
		t.Fatalf("recovery response is not JSON: %v (%q)", err, body)
	}
	if recovered.ID != entryID || recovered.Key != postgresUpgradeRestoreBaseline || recovered.Value != postgresUpgradeRestoreValue {
		t.Fatalf("recovery instance returned an unexpected record: %#v", recovered)
	}
}

type entryResponse struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	CreatedAt string `json:"created_at"`
}

// configurePostgresUpgradeRestoreTarget selects the isolated native Target for
// this acceptance journey. It mirrors the owned backup fixture Target so the
// journey exercises the same consent-checked owner seam on both runtimes.
func configurePostgresUpgradeRestoreTarget(t *testing.T, configRoot, dataRoot string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("XDG_DATA_HOME", dataRoot)
	t.Setenv("BASEHARBOR_TARGET", "")
	kind, err := backupFixtureRuntimeKind()
	if err != nil {
		t.Fatalf("native upgrade-restore fixture runtime selection: %v", err)
	}
	cfg := deployment.Config{
		Version:       deployment.ConfigVersion,
		DefaultTarget: "postgres-upgrade-restore-ci",
		Access: map[string]deployment.AccessDefinition{
			"local-upgrade-restore-ci": {Provider: "local", Reference: "local"},
		},
		Targets: map[string]deployment.TargetDefinition{
			"postgres-upgrade-restore-ci": {
				Runtime: deployment.RuntimeDefinition{Provider: string(kind)},
				Access:  deployment.TargetAccess{Reference: "local-upgrade-restore-ci"},
				Scope:   "local",
			},
		},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	target, err := effectiveTarget(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The owner seam requires an authoritative Core installation for a Core
	// target; register one so the journey exercises the real
	// single-installation-owner check.
	if err := registerInstallationForTarget(t, target.Name); err != nil {
		t.Fatal(err)
	}
	if target.Name != cfg.DefaultTarget || target.RuntimeProvider != string(kind) || target.AccessProvider != "local" {
		t.Fatalf("native upgrade-restore Target mismatch: got %q/%q/%q, want %q/%q/local",
			target.Name, target.RuntimeProvider, target.AccessProvider, cfg.DefaultTarget, kind)
	}
}

// The synthetic existing-application repository fixture of this journey is
// materialized directly into an isolated temporary directory by this test:
// the repository carries no fixture tree. The workload program source stores
// every Go backtick as ~BT~ so the source can live in a raw string literal;
// restoreFixtureBackticks converts the placeholder back before writing
// main.go.
const postgresUpgradeRestoreWorkloadSource = `// Command workload is the application workload of the small existing
// repository fixture used by the BaseHarbor PostgreSQL upgrade-and-restore
// acceptance journey (card 0429-037). BaseHarbor adopts the repository
// without replacing this application code: the workload persists entries
// through the BaseHarbor-injected DATABASE_URL binding of its declared SQL
// instance and serves them over HTTP.
//
// The binary also provides a bounded HTTP client subcommand ("workload http
// METHOD PATH [BODY]") so the acceptance journey can drive the real HTTP API
// from inside the workload container without publishing a host port.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	listenAddress = "0.0.0.0:8080"
	localAddress  = "127.0.0.1:8080"
	maxEntryBytes = 4096
)

type entry struct {
	ID        string ~BT~json:"id"~BT~
	Key       string ~BT~json:"key"~BT~
	Value     string ~BT~json:"value"~BT~
	CreatedAt string ~BT~json:"created_at"~BT~
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "http" {
		if err := clientSubcommand(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "workload http:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 && args[0] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: workload [serve | http METHOD PATH [BODY]]")
		os.Exit(2)
	}
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, "workload serve:", err)
		os.Exit(1)
	}
}

func serve() error {
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		return errors.New("DATABASE_URL is required; the workload consumes the BaseHarbor-managed SQL binding")
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("parse the BaseHarbor SQL binding: %w", err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		return fmt.Errorf("connect through the BaseHarbor SQL binding: %w", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), ~BT~CREATE TABLE IF NOT EXISTS entries (
		id text PRIMARY KEY,
		entry_key text NOT NULL,
		entry_value text NOT NULL,
		created_at timestamptz NOT NULL DEFAULT now()
	)~BT~); err != nil {
		return fmt.Errorf("ensure the workload schema: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /entries", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Key   string ~BT~json:"key"~BT~
			Value string ~BT~json:"value"~BT~
		}
		if err := decodeJSON(r, &payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(payload.Key) == "" || strings.TrimSpace(payload.Value) == "" ||
			len(payload.Key) > maxEntryBytes || len(payload.Value) > maxEntryBytes {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key and value must be non-empty and bounded"})
			return
		}
		id, err := newEntryID()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "identifier generation failed"})
			return
		}
		var created string
		// created_at is cast to text because pgx v5 delivers timestamptz in its
		// preferred binary format, which it cannot scan into a string; the text
		// representation scans cleanly and is what the JSON API reports.
		err = conn.QueryRow(r.Context(),
			~BT~INSERT INTO entries (id, entry_key, entry_value) VALUES ($1, $2, $3) RETURNING created_at::text~BT~,
			id, payload.Key, payload.Value).Scan(&created)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "entry persistence failed"})
			return
		}
		writeJSON(w, http.StatusCreated, entry{ID: id, Key: payload.Key, Value: payload.Value, CreatedAt: created})
	})
	mux.HandleFunc("GET /entries/{id}", func(w http.ResponseWriter, r *http.Request) {
		var found entry
		err := conn.QueryRow(r.Context(),
			~BT~SELECT id, entry_key, entry_value, created_at::text FROM entries WHERE id = $1~BT~,
			r.PathValue("id")).Scan(&found.ID, &found.Key, &found.Value, &found.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "entry read failed"})
			return
		}
		writeJSON(w, http.StatusOK, found)
	})
	server := &http.Server{
		Addr:              listenAddress,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return server.ListenAndServe()
}

// clientSubcommand drives the real HTTP API from inside the workload
// container. It prints the response status line followed by the response
// body so the acceptance journey can assert both.
func clientSubcommand(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: workload http METHOD PATH [BODY]")
	}
	method, path := strings.ToUpper(strings.TrimSpace(args[0])), "/"+strings.TrimPrefix(strings.TrimSpace(args[1]), "/")
	var body io.Reader
	if len(args) > 2 {
		body = strings.NewReader(args[2])
	}
	request, err := http.NewRequestWithContext(context.Background(), method, "http://"+localAddress+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	fmt.Printf("%d\n%s\n", response.StatusCode, strings.TrimRight(string(payload), "\n"))
	return nil
}

func decodeJSON(r *http.Request, target any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing bytes.Buffer
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON body: trailing content")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func newEntryID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}
`

const postgresUpgradeRestoreWorkloadGoMod = `module fixtureworkload

go 1.25.0

require github.com/jackc/pgx/v5 v5.13.0
`

const postgresUpgradeRestoreWorkloadCompose = `services:
  api:
    build:
      context: .
      dockerfile: Dockerfile
    healthcheck:
      test: ["CMD-SHELL", "wget -q -O /dev/null http://127.0.0.1:8080/healthz"]
      interval: 5s
      timeout: 3s
      retries: 10
      start_period: 10s
`

const postgresUpgradeRestoreWorkloadDockerfile = `# The acceptance journey pre-builds the workload binary from the fixture
# module context (pinned to the repository root pgx version) and places it at
# workload-bin before apply, keeping the container build free of external
# network access.
FROM alpine:3.22
COPY workload-bin /usr/local/bin/workload
ENTRYPOINT ["/usr/local/bin/workload", "serve"]
`

const postgresUpgradeRestoreWorkloadManifest = `version: 1
app:
  name: upgrade-restore-ci
  environment: dev
services:
  sql:
    instances:
      default: {}
  cache:
    enabled: false
  secrets:
    enabled: false
workload:
  components:
    - api
`

// restoreFixtureBackticks converts the ~BT~ placeholder back into real Go
// backticks in the workload fixture source.
func restoreFixtureBackticks(source string) string {
	return strings.ReplaceAll(source, "~BT~", "`")
}

// materializePostgresUpgradeRestoreFixture materializes the synthetic
// existing-application repository fixture directly into an isolated directory,
// pins its workload module to the exact pgx version of the repository root
// go.mod, resolves that module graph through the normal module protocol,
// pre-builds the workload binary offline (GOPROXY=off) so the container build
// stays network-free, and initializes the repository identity in the canonical
// owner store exactly like explicit initialization. It returns the baseline
// manifest bytes.
func materializePostgresUpgradeRestoreFixture(t *testing.T, repoRoot, appRepo string) (string, error) {
	t.Helper()
	if err := os.MkdirAll(appRepo, 0o755); err != nil {
		return "", err
	}
	fixtureFiles := []struct {
		name    string
		content string
	}{
		{"main.go", restoreFixtureBackticks(postgresUpgradeRestoreWorkloadSource)},
		{"go.mod", postgresUpgradeRestoreWorkloadGoMod},
		{"compose.yaml", postgresUpgradeRestoreWorkloadCompose},
		{"Dockerfile", postgresUpgradeRestoreWorkloadDockerfile},
		{"baseharbor.yaml", postgresUpgradeRestoreWorkloadManifest},
	}
	for _, fixture := range fixtureFiles {
		if err := os.WriteFile(filepath.Join(appRepo, fixture.name), []byte(fixture.content), 0o644); err != nil {
			return "", fmt.Errorf("materialize fixture %s: %w", fixture.name, err)
		}
	}
	rootGoMod, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("read repository go.mod: %w", err)
	}
	pgxVersion, err := parsePGXVersion(string(rootGoMod))
	if err != nil {
		return "", err
	}
	goModPath := filepath.Join(appRepo, "go.mod")
	goModData, err := os.ReadFile(goModPath)
	if err != nil {
		return "", err
	}
	pinned := strings.Replace(string(goModData), "github.com/jackc/pgx/v5 v5.13.0", "github.com/jackc/pgx/v5 "+pgxVersion, 1)
	if pinned == string(goModData) && !strings.Contains(pinned, "github.com/jackc/pgx/v5 "+pgxVersion) {
		return "", fmt.Errorf("fixture go.mod does not pin the expected pgx version (repo pins %s)", pgxVersion)
	}
	if err := os.WriteFile(goModPath, []byte(pinned), 0o644); err != nil {
		return "", err
	}
	// A cold CI module cache does not yet contain every transitive go.mod the
	// pinned pgx version needs (for example the historical test requirements
	// of pgpassfile), so resolve the fixture module graph through the normal
	// module protocol first; the workload build below then stays strictly
	// offline and deterministic.
	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir = appRepo
	tidy.Env = append(os.Environ(), "GOFLAGS=", "GOTOOLCHAIN=local")
	if tidyOutput, err := tidy.CombinedOutput(); err != nil {
		return "", fmt.Errorf("resolve fixture workload modules: %w\n%s", err, tidyOutput)
	}
	build := exec.Command("go", "build", "-o", "workload-bin", ".")
	build.Dir = appRepo
	build.Env = append(os.Environ(),
		"GOPROXY=off", "GOSUMDB=off", "GOFLAGS=-mod=mod", "CGO_ENABLED=0", "GOTOOLCHAIN=local")
	if buildOutput, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build fixture workload offline: %w\n%s", err, buildOutput)
	}
	// The fixture represents an existing application whose identity was already
	// initialized once: the authored manifest carries no system-owned ID, while
	// the canonical repository owner store holds the identity claim, exactly
	// like explicit initialization leaves it. Read commands such as app plan
	// then resolve the identity from the store instead of refusing to run.
	manifestPath := filepath.Join(appRepo, application.RepositoryManifestName)
	authoredManifest, err := application.LoadManifestFile(manifestPath)
	if err != nil {
		return "", err
	}
	authoredManifest.ApplicationID = application.MustNewApplicationID()
	owner := application.Store{Root: filepath.Join(appRepo, ".baseharbor", "apps")}
	if _, err := owner.Sync(authoredManifest); err != nil {
		return "", fmt.Errorf("initialize fixture repository identity: %w", err)
	}
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", err
	}
	return string(manifest), nil
}

func parsePGXVersion(rootGoMod string) (string, error) {
	for _, line := range strings.Split(rootGoMod, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "github.com/jackc/pgx/v5 ") {
			version := strings.TrimSpace(strings.TrimPrefix(line, "github.com/jackc/pgx/v5"))
			if version != "" {
				return version, nil
			}
		}
	}
	return "", errors.New("repository go.mod does not pin github.com/jackc/pgx/v5")
}

// refuseUnsupportedPostgresContractChange runs `app up` for the unsupported
// destructive manifest without granting any consent. It binds only exact
// candidate digests so the provider data-protection gate is reached, then
// requires the structured approval refusal. It never grants provider consent.
func refuseUnsupportedPostgresContractChange(ctx context.Context, output *bytes.Buffer) error {
	refuseCtx := withProviderChangeConsent(machineNoninteractiveContext(ctx), nil)
	for attempt := 0; attempt < 3; attempt++ {
		output.Reset()
		err := runWithIOAsTestOperator(refuseCtx, []string{"app", "up"}, output, output)
		if err == nil {
			return errors.New("the unsupported contract change was accepted without consent")
		}
		var failure *machine.Error
		if !errors.As(err, &failure) || failure.Code != machine.ErrorApprovalRequired {
			return fmt.Errorf("the unsupported contract change failed closed for an unexpected reason: %w", err)
		}
		// The failure must be the provider data-protection gate that stops the
		// SQL capability the running workload consumes. Only an impact-
		// confirmation or data-deletion consent challenge qualifies; any
		// other approval_required reason is a refused change for the wrong
		// reason and must surface here.
		if failure.CauseCode != "impact-confirmation-required" && failure.CauseCode != "data-deletion-consent-required" {
			return fmt.Errorf("the unsupported contract change refused for an unexpected cause code: %q", failure.CauseCode)
		}
		// Bind the exact repository candidate only when it is fresh: a digest
		// that already equals the last bound candidate override would prove
		// nothing, because the same candidate cannot authorize the destructive
		// change twice. Stale digests stop the loop at the real refusal instead
		// of retrying the identical submission (0429-037 F).
		if digest := backupFixtureCandidateConsentDigest(err); digest != "" &&
			digest != candidateConsentOverride(refuseCtx) {
			// Bind the exact repository candidate so the provider-level
			// data-protection gate is reached instead of a source-binding
			// challenge. The provider gate itself is never granted.
			refuseCtx = withCandidateConsentDigest(refuseCtx, digest)
			continue
		}
		// A structured approval refusal without a fresh candidate digest is
		// the provider data-protection gate refusing the destructive change.
		return nil
	}
	return errors.New("bounded approval challenges exceeded while proving the refusal")
}

func createUpgradeRestoreEntry(t *testing.T, ctx context.Context, compose runtimecontract.RuntimeProvider, project, workdir string, composeFiles []string, key, value string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"key": key, "value": value})
	if err != nil {
		t.Fatal(err)
	}
	body := execUpgradeRestoreWorkloadHTTP(t, ctx, compose, project, workdir, composeFiles, "POST", "/entries", string(payload))
	first, _, _ := strings.Cut(body, "\n")
	if strings.TrimSpace(first) != "201" {
		t.Fatalf("POST /entries returned %q (want 201): %s", strings.TrimSpace(first), body)
	}
	var created entryResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.SplitN(body, "\n", 2)[1])), &created); err != nil {
		t.Fatalf("POST /entries response is not JSON: %v (%q)", err, body)
	}
	if created.Key != key || created.Value != value || created.ID == "" {
		t.Fatalf("POST /entries returned an unexpected record: %#v", created)
	}
	return created.ID
}

func assertUpgradeRestoreHTTPStatus(t *testing.T, ctx context.Context, compose runtimecontract.RuntimeProvider, project, workdir string, composeFiles []string, method, path, wantStatus string) {
	t.Helper()
	body := execUpgradeRestoreWorkloadHTTP(t, ctx, compose, project, workdir, composeFiles, method, path)
	first, _, _ := strings.Cut(body, "\n")
	if strings.TrimSpace(first) != wantStatus {
		t.Fatalf("%s %s returned status %q (want %q): %s", method, path, strings.TrimSpace(first), wantStatus, body)
	}
}

func execUpgradeRestoreWorkloadHTTP(t *testing.T, ctx context.Context, compose runtimecontract.RuntimeProvider, project, workdir string, composeFiles []string, method, path string, extra ...string) string {
	t.Helper()
	args := append([]string{"/usr/local/bin/workload", "http", method, path}, extra...)
	out, err := compose.ExecProjectFiles(ctx, project, workdir, "api", composeFiles, args...)
	if err != nil {
		t.Fatalf("workload HTTP %s %s: %v", method, path, err)
	}
	return out
}

func assertUpgradeRestoreSQLValue(t *testing.T, ctx context.Context, resolved resolvedApplication, instance, query, want string) {
	t.Helper()
	got, err := upgradeRestoreSQLQuery(ctx, resolved, instance, query)
	if err != nil {
		t.Fatalf("postgres instance %q query %q: %v", instance, query, err)
	}
	if got != want {
		t.Fatalf("postgres instance %q query %q = %q (want %q)", instance, query, got, want)
	}
}

func assertUpgradeRestorePostgresMajor(t *testing.T, ctx context.Context, resolved resolvedApplication, instance string) string {
	t.Helper()
	setting, err := upgradeRestoreSQLQuery(ctx, resolved, instance,
		`SELECT setting FROM pg_settings WHERE name = 'server_version'`)
	if err != nil {
		t.Fatalf("read postgres server_version for instance %q: %v", instance, err)
	}
	major, _, _ := strings.Cut(setting, ".")
	if major == "" || major == setting {
		t.Fatalf("postgres server_version %q has no readable major version", setting)
	}
	t.Logf("postgres instance %q serves server_version %s", instance, setting)
	return major
}

// upgradeRestoreSQLQuery reads one value through the protected, verified-TLS
// consumer binding of the named SQL instance. It never guesses a physical
// provider project or a bootstrap role.
func upgradeRestoreSQLQuery(ctx context.Context, resolved resolvedApplication, instance, query string) (string, error) {
	_, binding, err := resolveAccessBinding(ctx, resolved.Store, resolved.Manifest.Name, "postgres", instance)
	if err != nil {
		return "", fmt.Errorf("postgres instance %q consumer binding unavailable", instance)
	}
	config, err := backupFixtureSQLConfig(binding)
	if err != nil {
		return "", err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return "", fmt.Errorf("protected SQL consumer connection for instance %q failed", instance)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	var out string
	if err := conn.QueryRow(ctx, query).Scan(&out); err != nil {
		return "", fmt.Errorf("query postgres instance %q: %w", instance, err)
	}
	return out, nil
}
