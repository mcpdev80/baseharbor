package application

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

const sharedBackendStateVersion = 3

// SharedBackendStateVersionMismatch is returned when a retained shared-backend
// state file carries a version other than the supported sharedBackendStateVersion.
// It is the owner's fail-closed verdict on an upgrade-from-outside state: the
// file is neither migrated nor discarded, only reported. Callers use
// IsSharedBackendStateVersionMismatch to tell this from an unreadable or corrupt
// state file, which is a different failure class.
type SharedBackendStateVersionMismatch struct {
	Found    int
	Expected int
}

func (e *SharedBackendStateVersionMismatch) Error() string {
	if e == nil {
		return "shared backend state version error"
	}
	return fmt.Sprintf(
		"shared backend state version %d is not supported; the supported version is %d. This is an upgrade-from-outside state: do not migrate or rewrite it, upgrade the shared backend provider to a release that writes version %d first",
		e.Found, e.Expected, e.Expected)
}

func (e *SharedBackendStateVersionMismatch) Unwrap() error { return nil }

// IsSharedBackendStateVersionMismatch reports whether err (or any error in its
// chain) is the authoritative unsupported-shared-backend-state-version verdict.
func IsSharedBackendStateVersionMismatch(err error) bool {
	if err == nil {
		return false
	}
	var mismatch *SharedBackendStateVersionMismatch
	return errors.As(err, &mismatch)
}

type sharedBackendState struct {
	NetworkExternal               bool                             `json:"network_external,omitempty"`
	CoreSQL                       *bhruntime.Files                 `json:"core_sql,omitempty"`
	ValkeyAdminCredential         string                           `json:"valkey_admin_credential,omitempty"`
	ValkeyMembers                 int                              `json:"valkey_members,omitempty"`
	ValkeyHostPort                int                              `json:"valkey_host_port,omitempty"`
	Version                       int                              `json:"version"`
	Environment                   string                           `json:"environment"`
	PostgresMembers               int                              `json:"postgres_members,omitempty"`
	PostgresAdminCredential       string                           `json:"postgres_admin_credential,omitempty"`
	PostgresSuperuserCredential   string                           `json:"postgres_superuser_credential,omitempty"`
	PostgresReplicationCredential string                           `json:"postgres_replication_credential,omitempty"`
	PostgresHostPort              int                              `json:"postgres_host_port,omitempty"`
	PostgresUIHostPort            int                              `json:"postgres_ui_host_port,omitempty"`
	CacheUIHostPort               int                              `json:"cache_ui_host_port,omitempty"`
	ManagementUsername            string                           `json:"management_username,omitempty"`
	ManagementPassword            string                           `json:"management_password,omitempty"`
	Applications                  map[string]sharedBackendAppState `json:"applications"`
}

type sharedBackendAppState struct {
	Application       string                            `json:"application"`
	Environment       string                            `json:"environment"`
	SQLManagementUI   bool                              `json:"sql_management_ui,omitempty"`
	CacheManagementUI bool                              `json:"cache_management_ui,omitempty"`
	SQL               map[string]sharedPostgresResource `json:"sql,omitempty"`
	Cache             map[string]sharedValkeyResource   `json:"cache,omitempty"`
}

type sharedPostgresResource struct {
	Database            string `json:"database"`
	Username            string `json:"username"`
	CredentialReference string `json:"credential_reference"`
	// BackupUsername and BackupCredentialReference identify the server-side,
	// database-scoped backup authority for this registered database. The
	// ordinary runtime role above must never become the backup principal:
	// backup reads go through this restricted authority, which holds only
	// read access to its bound database. Both fields are absent in state
	// written before this authority existed; consumers must fail closed and
	// require a reconcile instead of falling back to the runtime role.
	BackupUsername            string `json:"backup_username,omitempty"`
	BackupCredentialReference string `json:"backup_credential_reference,omitempty"`
}

type SharedPostgresResourceObservation struct {
	Instance        string `json:"instance"`
	Database        string `json:"database"`
	Role            string `json:"role"`
	Owner           string `json:"owner"`
	ProviderScope   string `json:"provider_scope"`
	CredentialScope string `json:"credential_scope"`
	Members         int    `json:"members"`
	HA              bool   `json:"ha"`
}

type sharedValkeyResource struct {
	Username            string `json:"username,omitempty"`
	KeyPrefix           string `json:"key_prefix,omitempty"`
	CredentialReference string `json:"credential_reference"`
	HostPort            int    `json:"host_port"`
	Instances           int    `json:"instances,omitempty"`
}

type SharedBackendFiles struct {
	Dir             string
	Compose         string
	Env             string
	State           string
	Project         string
	ResourceProject string
	Network         string
}

func SharedBackendNetworkName(namespace, environment string) string {
	return bhruntime.ControlPlaneNetworkName(bhruntime.SharedResourceProjectName(namespace))
}

func SharedBackendFilesAt(dataDir, namespace, environment string) SharedBackendFiles {
	env := "core"
	dir := filepath.Join(filepath.Clean(dataDir), "providers", "shared-backends", env)
	network := SharedBackendNetworkName(namespace, environment)
	// Retained bindings remain readable for backup and authorized cleanup.
	// Reconciliation rejects their implicit conversion before any mutation.
	if _, err := os.Lstat(filepath.Join(dir, "state.json")); errors.Is(err, os.ErrNotExist) {
		legacy := sharedBackendToken(environment)
		legacyDir := filepath.Join(filepath.Dir(dir), legacy)
		if legacy != "" && legacy != "core" {
			if _, err := os.Lstat(filepath.Join(legacyDir, "state.json")); err == nil {
				dir = legacyDir
				network = bhruntime.SharedResourceProjectName(namespace) + "-" + legacy + "-backends"
			}
		}
	}
	return SharedBackendFiles{
		Dir:             dir,
		Compose:         filepath.Join(dir, "compose.yaml"),
		Env:             filepath.Join(dir, "provider.env"),
		State:           filepath.Join(dir, "state.json"),
		Project:         bhruntime.SharedProjectName(namespace),
		ResourceProject: bhruntime.SharedResourceProjectName(namespace),
		Network:         network,
	}
}

func SharedCoreSQLFilesAt(dataDir, namespace string, m Manifest) (bhruntime.Files, bool, error) {
	if !UsesSharedPostgreSQL(m) {
		return bhruntime.Files{}, false, nil
	}
	files := SharedBackendFilesAt(dataDir, namespace, m.Environment)
	state, err := loadSharedBackendState(files.State, m.Environment)
	if err != nil {
		return bhruntime.Files{}, false, err
	}
	if state.CoreSQL == nil {
		return bhruntime.Files{}, false, nil
	}
	return *state.CoreSQL, true, nil
}

func UsesSharedPostgreSQL(m Manifest) bool {
	placement, err := ResolveProviderPlacement(m, capability.ProviderPostgreSQL)
	return err == nil && placement.Scope == capability.ScopeShared && len(SQLInstanceNames(m)) > 0
}

func UsesSharedValkey(m Manifest) bool {
	placement, err := ResolveProviderPlacement(m, capability.ProviderValkey)
	return err == nil && placement.Scope == capability.ScopeShared && len(ValkeyInstanceNames(m)) > 0
}

func HasSharedBackends(m Manifest) bool {
	return UsesSharedPostgreSQL(m) || UsesSharedValkey(m)
}

func HasApplicationScopedRuntimeServices(m Manifest) bool {
	if len(SQLInstanceNames(m)) > 0 && !UsesSharedPostgreSQL(m) {
		return true
	}
	if len(ValkeyInstanceNames(m)) > 0 && !UsesSharedValkey(m) {
		return true
	}
	if len(RabbitMQInstanceNames(m)) > 0 {
		return true
	}
	if len(DocumentDatabaseInstanceNames(m)) > 0 {
		return true
	}
	return false
}

func ReconcileSharedBackends(ctx context.Context, compose bhruntime.RuntimeProvider, issuer serviceaccess.Issuer, dataDir, namespace string, m Manifest, files RuntimeFiles, plans ...ProviderPlan) (bool, error) {
	if !HasSharedBackends(m) {
		return false, nil
	}
	shared := SharedBackendFilesAt(dataDir, namespace, m.Environment)
	if err := rejectLegacySharedBackends(dataDir); err != nil {
		return false, err
	}
	if err := os.MkdirAll(shared.Dir, 0700); err != nil {
		return false, err
	}
	unlock, err := coreinstallation.AcquireLifecycleLock(shared.Dir)
	if err != nil {
		return false, fmt.Errorf("shared provider lifecycle is already active: %w", err)
	}
	defer unlock()
	if len(plans) > 1 {
		return false, errors.New("shared backend reconciliation accepts one resolved consumer plan")
	}
	if len(plans) == 1 {
		if _, err := os.Lstat(shared.State); err == nil {
			if _, err := ExistingSharedBackendInventoryAt(dataDir, namespace, m.Environment); err != nil {
				return false, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	state, err := loadSharedBackendState(shared.State, m.Environment)
	if err != nil {
		return false, err
	}
	// The shared backend owner directory is canonical and environment-agnostic
	// ("shared-backends/core", or a retained per-environment legacy directory).
	// Its state.Environment identity must match the directory basename, never the
	// transient caller environment: writing the caller env here would drift against
	// the canonical owner directory on every subsequent reconcile (e.g. a fresh
	// GitHub-hosted runner apply persists "dev", then the next update reads the
	// "core" owner directory and fails closed). Keep the caller env only for the
	// per-application entry below; the shared backend identity stays canonical.
	state.Environment = filepath.Base(shared.Dir)
	core, err := selectSharedBackendDependency(&state, m, issuer, namespace)
	if err != nil {
		return false, err
	}
	if err := bindSharedBackendNetwork(ctx, compose, dataDir, shared, &state); err != nil {
		return false, err
	}
	if err := os.MkdirAll(shared.Dir, 0o700); err != nil {
		return false, fmt.Errorf("create shared backend state: %w", err)
	}
	values, err := readRuntimeEnv(files.Env)
	if err != nil {
		return false, err
	}
	appKey := sharedBackendApplicationKey(m)
	app := state.Applications[appKey]
	app.Application = m.Name
	app.Environment = m.Environment
	app.SQLManagementUI = m.Services.SQLManagementUI && UsesSharedPostgreSQL(m)
	app.CacheManagementUI = (m.Services.CacheManagementUI || m.Services.KeyValueManagementUI) && UsesSharedValkey(m)
	if app.SQL == nil {
		app.SQL = map[string]sharedPostgresResource{}
	}
	if app.Cache == nil {
		app.Cache = map[string]sharedValkeyResource{}
	}

	if err := reconcileSharedPostgresConfig(ctx, compose, core, m, shared.Dir, &state, &app, values); err != nil {
		return false, err
	}

	if err := bindSharedValkeyApplication(&state, shared, m, &app, values); err != nil {
		return false, err
	}

	state.Applications[appKey] = app

	if err := ensureSharedManagementUIState(&state, m, values); err != nil {
		return false, err
	}
	if err := ensureSharedBackendTLS(ctx, issuer, shared, m, &state, files, values); err != nil {
		return false, err
	}
	if err := ensureSharedManagementUIs(ctx, issuer, shared, m, state, values); err != nil {
		return false, err
	}
	if err := writeRuntimeEnv(files.Env, m, values); err != nil {
		return false, err
	}
	if err := writeSharedBackendState(shared.State, state); err != nil {
		return false, err
	}
	if err := renderSharedBackendRuntime(shared, state); err != nil {
		return false, err
	}
	if sharedBackendHasRuntimeServices(state) {
		if err := compose.ConfigProject(ctx, shared.Project, shared.Compose, shared.Env); err != nil {
			return false, fmt.Errorf("validate shared backend runtime: %w", err)
		}
		if err := startSharedBackendRuntime(ctx, compose, dataDir, namespace, m, shared, plans); err != nil {
			return false, fmt.Errorf("start shared backend runtime: %w", err)
		}
	}
	if UsesSharedPostgreSQL(m) {
		if state.CoreSQL != nil {
			for _, resource := range app.SQL {
				password, err := readSharedBackendCredential(shared.Dir, resource.CredentialReference)
				if err != nil {
					return false, err
				}
				if err := bhruntime.EnsureCoreSQLConsumer(ctx, compose, core, resource.Database, resource.Username, password, "baseharbor:shared:application:"+appKey+":"+resource.Database); err != nil {
					return false, err
				}
				backupPassword, err := readSharedBackendCredential(shared.Dir, resource.BackupCredentialReference)
				if err != nil {
					return false, fmt.Errorf("load shared SQL backup credential for %s: %w", resource.Database, err)
				}
				if err := ensureCoreSharedPostgresBackupAuthority(ctx, compose, core, resource, backupPassword); err != nil {
					return false, err
				}
			}
		} else {
			if err := waitSharedPostgresReady(ctx, compose, shared, state.Environment); err != nil {
				return false, err
			}
			if err := ensureSharedPostgresAdminIdentity(ctx, compose, shared, state.Environment); err != nil {
				return false, err
			}
			if err := reconcileSharedPostgresApplication(ctx, compose, shared, app); err != nil {
				return false, err
			}
		}
	}
	if UsesSharedValkey(m) {
		if err := reconcileCoreSharedValkeyACL(ctx, compose, shared, state); err != nil {
			return false, err
		}
		if err := waitSharedValkeyReady(ctx, compose, shared, m); err != nil {
			return false, err
		}
	}
	if _, err := EnsureRuntimeContract(m, files); err != nil {
		return false, fmt.Errorf("refresh application contract for shared backends: %w", err)
	}
	return true, nil
}

func reconcileSharedPostgresConfig(ctx context.Context, compose bhruntime.RuntimeProvider, core bhruntime.Files, m Manifest, dir string, state *sharedBackendState, app *sharedBackendAppState, values map[string]string) error {
	if !UsesSharedPostgreSQL(m) {
		return nil
	}
	if state.CoreSQL == nil {
		if state.PostgresAdminCredential == "" {
			ref, err := ensureSharedPostgresCredential(dir, "provider-admin", "")
			if err != nil {
				return err
			}
			state.PostgresAdminCredential = ref
		}
		if state.PostgresSuperuserCredential == "" {
			ref, err := ensureSharedPostgresCredential(dir, "provider-superuser", "")
			if err != nil {
				return err
			}
			state.PostgresSuperuserCredential = ref
		}
		if state.PostgresMembers > 1 && state.PostgresReplicationCredential == "" {
			ref, err := ensureSharedPostgresCredential(dir, "provider-replication", "")
			if err != nil {
				return err
			}
			state.PostgresReplicationCredential = ref
		}
		if state.PostgresHostPort == 0 {
			var err error
			state.PostgresHostPort, err = allocateLoopbackPort(nil)
			if err != nil {
				return err
			}
		}
	} else {
		coreValues, err := bhruntime.RuntimeEnvironment(core)
		if err != nil {
			return err
		}
		state.PostgresHostPort, err = strconv.Atoi(coreValues["BASEHARBOR_POSTGRES_PORT"])
		if err != nil {
			return errors.New("shared Core SQL endpoint is invalid")
		}
	}
	for _, instance := range SQLInstanceNames(m) {
		database := sharedPostgresDatabaseName(m, instance)
		username := sharedPostgresRoleName(m, instance)
		ref, err := ensureSharedPostgresCredential(dir, sharedBackendApplicationKey(m), instance)
		if err != nil {
			return err
		}
		password, err := readSharedBackendCredential(dir, ref)
		if err != nil {
			return err
		}
		// The backup authority is a separate server-side principal for this
		// database only. Its credential stays in the protected shared backend
		// state directory and never enters the application runtime values: the
		// ordinary runtime role must not become the backup principal.
		backupRef, err := ensureSharedPostgresCredential(dir, sharedBackendApplicationKey(m)+"-backup", instance)
		if err != nil {
			return err
		}
		resource := sharedPostgresResource{
			Database:                  database,
			Username:                  username,
			CredentialReference:       ref,
			BackupUsername:            sharedPostgresBackupRoleName(m, instance),
			BackupCredentialReference: backupRef,
		}
		app.SQL[instance] = resource
		values[postgresRuntimeKey(instance, "DB")] = database
		values[postgresRuntimeKey(instance, "USER")] = username
		values[postgresRuntimeKey(instance, "PASSWORD")] = password
		values[postgresRuntimeKey(instance, "HOST_PORT")] = strconv.Itoa(state.PostgresHostPort)
		values[postgresContainerHostKey(instance)] = "postgres"
		if state.CoreSQL == nil {
			values[postgresContainerHostKey(instance)] = sharedPostgresAlias()
		}
	}
	return nil
}

func bindSharedValkeyApplication(state *sharedBackendState, shared SharedBackendFiles, m Manifest, app *sharedBackendAppState, values map[string]string) error {
	if UsesSharedValkey(m) {
		if err := selectCoreSharedValkey(state, shared, m); err != nil {
			return err
		}
		for _, instance := range ValkeyInstanceNames(m) {
			port := state.ValkeyHostPort
			ref, err := ensureSharedValkeyCredential(shared.Dir, sharedBackendApplicationKey(m), instance)
			if err != nil {
				return err
			}
			password, err := readSharedBackendCredential(shared.Dir, ref)
			if err != nil {
				return err
			}
			app.Cache[instance] = sharedValkeyResource{
				Username:            sharedValkeyConsumerName(m, instance),
				KeyPrefix:           sharedValkeyConsumerPrefix(m, instance),
				CredentialReference: ref,
				HostPort:            port,
				Instances:           valkeyMemberCount(m, instance),
			}
			values[valkeyRuntimeKey(instance, "PASSWORD")] = password
			values[valkeyRuntimeKey(instance, "USER")] = app.Cache[instance].Username
			values[valkeyRuntimeKey(instance, "KEY_PREFIX")] = app.Cache[instance].KeyPrefix
			values[valkeyRuntimeKey(instance, "HOST_PORT")] = strconv.Itoa(port)
			values[valkeyContainerHostKey(instance)] = coreSharedValkeyAccessAlias()
		}
	}
	return nil
}
