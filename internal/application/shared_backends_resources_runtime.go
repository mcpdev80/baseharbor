package application

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/provideroperation"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

func SharedPostgresResourcesAt(dataDir, namespace string, m Manifest) ([]SharedPostgresResourceObservation, error) {
	if !UsesSharedPostgreSQL(m) {
		return nil, nil
	}
	shared := SharedBackendFilesAt(dataDir, namespace, m.Environment)
	state, err := loadSharedBackendState(shared.State, m.Environment)
	if err != nil {
		return nil, err
	}
	appKey := sharedBackendApplicationKey(m)
	app, ok := state.Applications[appKey]
	if !ok {
		return nil, fmt.Errorf("shared PostgreSQL application registration is missing")
	}
	if err := verifySharedPostgresStateOwnership(state, appKey); err != nil {
		return nil, err
	}
	instances := make([]string, 0, len(app.SQL))
	for instance := range app.SQL {
		instances = append(instances, instance)
	}
	sort.Strings(instances)
	out := make([]SharedPostgresResourceObservation, 0, len(instances))
	for _, instance := range instances {
		resource := app.SQL[instance]
		out = append(out, SharedPostgresResourceObservation{
			Instance:        instance,
			Database:        resource.Database,
			Role:            resource.Username,
			Owner:           app.Application + "/" + app.Environment,
			ProviderScope:   string(capability.ScopeShared),
			CredentialScope: "application",
			Members:         sharedPostgresMemberCount(state),
			HA:              sharedPostgresMemberCount(state) > 1,
		})
	}
	return out, nil
}

func VerifySharedPostgreSQL(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, m Manifest) error {
	if !UsesSharedPostgreSQL(m) {
		return nil
	}
	shared := SharedBackendFilesAt(dataDir, namespace, m.Environment)
	state, err := loadSharedBackendState(shared.State, m.Environment)
	if err != nil {
		return err
	}
	if state.CoreSQL != nil {
		return verifyCoreSharedPostgreSQL(ctx, compose, shared, state, m)
	}
	appKey := sharedBackendApplicationKey(m)
	app, ok := state.Applications[appKey]
	if !ok {
		return fmt.Errorf("shared PostgreSQL application registration is missing")
	}
	if err := verifySharedPostgresStateOwnership(state, appKey); err != nil {
		return err
	}
	for instance, resource := range app.SQL {
		password, err := readSharedBackendCredential(shared.Dir, resource.CredentialReference)
		if err != nil {
			return fmt.Errorf("load shared PostgreSQL credential %s: %w", instance, err)
		}
		script := fmt.Sprintf("PGPASSWORD=%s psql -h postgres-access -U %s -d %s -tAc 'SELECT 1'", shellQuote(password), shellQuote(resource.Username), shellQuote(resource.Database))
		out, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "sh", "-ec", script)
		if err != nil {
			return fmt.Errorf("verify shared PostgreSQL %s with application credential: %w", instance, err)
		}
		if strings.TrimSpace(out) != "1" {
			return fmt.Errorf("verify shared PostgreSQL %s: unexpected query result %q", instance, strings.TrimSpace(out))
		}
		if err := verifySharedPostgresDatabaseOwnership(ctx, compose, shared, app.Environment, resource); err != nil {
			return fmt.Errorf("verify shared PostgreSQL %s ownership: %w", instance, err)
		}
		adminDBDeny := fmt.Sprintf("PGPASSWORD=%s psql -h postgres-access -U %s -d postgres -tAc 'SELECT 1'", shellQuote(password), shellQuote(resource.Username))
		if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "sh", "-ec", adminDBDeny); err == nil {
			return fmt.Errorf("shared PostgreSQL isolation failed: %s/%s can connect to provider administration database postgres", app.Application, instance)
		}
		for otherKey, otherApp := range state.Applications {
			if otherKey == appKey {
				continue
			}
			for otherInstance, other := range otherApp.SQL {
				deny := fmt.Sprintf("PGPASSWORD=%s psql -h postgres-access -U %s -d %s -tAc 'SELECT 1'", shellQuote(password), shellQuote(resource.Username), shellQuote(other.Database))
				if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "sh", "-ec", deny); err == nil {
					return fmt.Errorf("shared PostgreSQL isolation failed: %s/%s can connect to %s/%s database %s", app.Application, instance, otherApp.Application, otherInstance, other.Database)
				}
			}
		}
		// The server-side backup authority is read-only and database-scoped:
		// it must never reach the provider administration database or a sibling
		// application database.
		backupUsername := strings.TrimSpace(resource.BackupUsername)
		backupReference := strings.TrimSpace(resource.BackupCredentialReference)
		if backupUsername != "" && backupReference != "" {
			backupPassword, err := readSharedBackendCredential(shared.Dir, backupReference)
			if err != nil {
				return fmt.Errorf("load shared PostgreSQL backup credential %s: %w", instance, err)
			}
			backupAdminDeny := fmt.Sprintf("PGPASSWORD=%s psql -h postgres-access -U %s -d postgres -tAc 'SELECT 1'", shellQuote(backupPassword), shellQuote(backupUsername))
			if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "sh", "-ec", backupAdminDeny); err == nil {
				return fmt.Errorf("shared PostgreSQL isolation failed: backup authority %s can connect to provider administration database postgres", backupUsername)
			}
			for otherKey, otherApp := range state.Applications {
				if otherKey == appKey {
					continue
				}
				for otherInstance, other := range otherApp.SQL {
					backupDeny := fmt.Sprintf("PGPASSWORD=%s psql -h postgres-access -U %s -d %s -tAc 'SELECT 1'", shellQuote(backupPassword), shellQuote(backupUsername), shellQuote(other.Database))
					if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "sh", "-ec", backupDeny); err == nil {
						return fmt.Errorf("shared PostgreSQL isolation failed: backup authority %s can connect to %s/%s database %s", backupUsername, otherApp.Application, otherInstance, other.Database)
					}
				}
			}
		}
	}
	return nil
}

func verifySharedPostgresStateOwnership(state sharedBackendState, ownerKey string) error {
	app, ok := state.Applications[ownerKey]
	if !ok {
		return fmt.Errorf("shared PostgreSQL owner %q is not registered", ownerKey)
	}
	adminCredential := strings.TrimSpace(state.PostgresAdminCredential)
	if adminCredential == "" && state.CoreSQL == nil {
		return errors.New("shared PostgreSQL provider administrator credential reference is missing")
	}
	seenDB := map[string]string{}
	seenRole := map[string]string{}
	seenBackupRole := map[string]string{}
	seenBackupCredential := map[string]string{}
	for key, registered := range state.Applications {
		for instance, resource := range registered.SQL {
			resourceKey := key + "/" + instance
			database := strings.TrimSpace(resource.Database)
			username := strings.TrimSpace(resource.Username)
			credential := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(resource.CredentialReference))))
			if state.CoreSQL != nil {
				manifest := Manifest{Name: registered.Application, Environment: registered.Environment}
				if key != sharedBackendApplicationKey(manifest) || database != sharedPostgresDatabaseName(manifest, instance) || username != sharedPostgresRoleName(manifest, instance) {
					return errors.New("shared SQL resource does not match its canonical consumer identity")
				}
			}
			if database == "" || username == "" || credential == "" || credential == "." {
				return fmt.Errorf("shared PostgreSQL resource %s has incomplete ownership metadata", resourceKey)
			}
			if username == "baseharbor_admin" {
				return fmt.Errorf("shared PostgreSQL resource %s illegally references provider administrator role", resourceKey)
			}
			if database == "postgres" || database == "template0" || database == "template1" || database == "openbao" || database == "baseharbor_identity" {
				return fmt.Errorf("shared PostgreSQL resource %s illegally references provider database %q", resourceKey, database)
			}
			if credential == filepath.ToSlash(filepath.Clean(filepath.FromSlash(adminCredential))) {
				return fmt.Errorf("shared PostgreSQL resource %s illegally references provider administrator credential", resourceKey)
			}
			if !strings.HasPrefix(credential, "credentials/postgres/") || strings.HasPrefix(credential, "../") || filepath.IsAbs(filepath.FromSlash(credential)) {
				return fmt.Errorf("shared PostgreSQL resource %s has invalid application credential reference %q", resourceKey, resource.CredentialReference)
			}
			if len(database) > 63 || len(username) > 63 {
				return fmt.Errorf("shared PostgreSQL resource %s exceeds PostgreSQL identifier limit", resourceKey)
			}
			if previous, exists := seenDB[database]; exists && previous != resourceKey {
				return fmt.Errorf("shared PostgreSQL database %q has ambiguous owners %s and %s", database, previous, resourceKey)
			}
			seenDB[database] = resourceKey
			if previous, exists := seenRole[username]; exists && previous != resourceKey {
				return fmt.Errorf("shared PostgreSQL role %q has ambiguous owners %s and %s", username, previous, resourceKey)
			}
			seenRole[username] = resourceKey
			// The backup authority must be a distinct, server-side principal:
			// never the provider administrator, never the ordinary runtime role,
			// and never sharing the application or administrator credential.
			// States written before the authority existed carry neither field
			// and remain valid here; consumers fail closed at use time.
			backupUsername := strings.TrimSpace(resource.BackupUsername)
			backupCredential := ""
			if strings.TrimSpace(resource.BackupCredentialReference) != "" {
				backupCredential = filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(resource.BackupCredentialReference))))
			}
			if (backupUsername == "") != (backupCredential == "") {
				return fmt.Errorf("shared PostgreSQL resource %s has an incomplete backup authority registration", resourceKey)
			}
			if backupUsername != "" {
				if backupUsername == "baseharbor_admin" {
					return fmt.Errorf("shared PostgreSQL resource %s illegally references provider administrator role as backup authority", resourceKey)
				}
				if backupUsername == username {
					return fmt.Errorf("shared PostgreSQL resource %s illegally uses the application runtime role as backup authority", resourceKey)
				}
				if state.CoreSQL != nil {
					manifest := Manifest{Name: registered.Application, Environment: registered.Environment}
					if backupUsername != sharedPostgresBackupRoleName(manifest, instance) {
						return errors.New("shared SQL backup authority does not match its canonical identity")
					}
				}
				if len(backupUsername) > 63 {
					return fmt.Errorf("shared PostgreSQL resource %s backup authority exceeds PostgreSQL identifier limit", resourceKey)
				}
				if backupCredential == "." || !strings.HasPrefix(backupCredential, "credentials/postgres/") || strings.HasPrefix(backupCredential, "../") || filepath.IsAbs(filepath.FromSlash(backupCredential)) {
					return fmt.Errorf("shared PostgreSQL resource %s has invalid backup credential reference %q", resourceKey, resource.BackupCredentialReference)
				}
				if backupCredential == credential || backupCredential == filepath.ToSlash(filepath.Clean(filepath.FromSlash(adminCredential))) {
					return fmt.Errorf("shared PostgreSQL resource %s backup authority illegally shares the application or administrator credential", resourceKey)
				}
				if previous, exists := seenBackupRole[backupUsername]; exists && previous != resourceKey {
					return fmt.Errorf("shared PostgreSQL backup authority %q has ambiguous owners %s and %s", backupUsername, previous, resourceKey)
				}
				seenBackupRole[backupUsername] = resourceKey
				if previous, exists := seenBackupCredential[backupCredential]; exists && previous != resourceKey {
					return fmt.Errorf("shared PostgreSQL backup credential has ambiguous owners %s and %s", previous, resourceKey)
				}
				seenBackupCredential[backupCredential] = resourceKey
			}
		}
	}
	if len(app.SQL) == 0 {
		return errors.New("shared PostgreSQL owner registration contains no SQL resources")
	}
	return nil
}

type sharedPostgresExecRuntime interface {
	ExecProject(ctx context.Context, project, composeFile, envFile, service string, args ...string) (string, error)
}

func verifySharedPostgresDatabaseOwnership(ctx context.Context, compose sharedPostgresExecRuntime, shared SharedBackendFiles, environment string, resource sharedPostgresResource) error {
	state, err := loadSharedBackendState(shared.State, environment)
	if err != nil {
		return err
	}
	if state.CoreSQL != nil {
		executor, ok := compose.(bhruntime.SQLConsumerExecutor)
		if !ok {
			return errors.New("shared SQL ownership requires protected native execution")
		}
		return verifyCoreSQLResourceOwnership(ctx, executor, state, resource)
	}
	query := fmt.Sprintf("SELECT r.rolname FROM pg_database d JOIN pg_roles r ON r.oid=d.datdba WHERE d.datname=%s", quotePostgresLiteral(resource.Database))
	out, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "psql", "-h", sharedPostgresAlias(), "-U", "baseharbor_admin", "-d", "postgres", "-tAc", query)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != resource.Username {
		return fmt.Errorf("database %q owner is %q, expected %q", resource.Database, strings.TrimSpace(out), resource.Username)
	}
	roleQuery := fmt.Sprintf("SELECT r.rolname FROM pg_roles r WHERE r.rolname=%s AND r.rolsuper=false AND r.rolcreatedb=false AND r.rolcreaterole=false AND r.rolreplication=false AND r.rolbypassrls=false AND r.rolinherit=false AND NOT EXISTS (SELECT 1 FROM pg_auth_members am WHERE am.member=r.oid OR am.roleid=r.oid)", quotePostgresLiteral(resource.Username))
	role, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "psql", "-h", sharedPostgresAlias(), "-U", "baseharbor_admin", "-d", "postgres", "-tAc", roleQuery)
	if err != nil {
		return err
	}
	if strings.TrimSpace(role) != resource.Username {
		return fmt.Errorf("application role %q is missing or has elevated privileges", resource.Username)
	}
	return nil
}

// dropSharedPostgresBackupRoleStatement removes the server-side backup
// authority if it still exists. The auxiliary authority is dropped
// tolerantly so a partial destroy retry converges even when the role was
// already removed; the registered runtime role stays strict.
func dropSharedPostgresBackupRoleStatement(backupUsername string) string {
	backupUsername = strings.TrimSpace(backupUsername)
	if backupUsername == "" {
		return ""
	}
	literal := quotePostgresLiteral(backupUsername)
	return fmt.Sprintf("DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = %s) THEN EXECUTE format('DROP ROLE %%I', %s); END IF; END $$;", literal, literal)
}

func VerifySharedValkey(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, m Manifest) error {
	if !UsesSharedValkey(m) {
		return nil
	}
	shared := SharedBackendFilesAt(dataDir, namespace, m.Environment)
	state, err := loadSharedBackendState(shared.State, m.Environment)
	if err != nil {
		return err
	}
	if state.ValkeyAdminCredential != "" {
		return verifyCoreSharedValkey(ctx, provideroperation.New(compose, shared.Project, shared.Compose, shared.Env), shared, state, m)
	}
	app, ok := state.Applications[sharedBackendApplicationKey(m)]
	if !ok {
		return fmt.Errorf("shared Valkey application registration is missing")
	}
	op := provideroperation.New(compose, shared.Project, shared.Compose, shared.Env)
	appKey := sharedBackendApplicationKey(m)
	for instance, resource := range app.Cache {
		password, err := readSharedBackendCredential(shared.Dir, resource.CredentialReference)
		if err != nil {
			return fmt.Errorf("load shared Valkey credential %s: %w", instance, err)
		}
		primary := sharedValkeyMemberServiceName(app, instance, 0)
		if sharedValkeyMemberCount(resource) > 1 {
			masterCount := 0
			for ordinal := 0; ordinal < sharedValkeyMemberCount(resource); ordinal++ {
				service := sharedValkeyMemberServiceName(app, instance, ordinal)
				script := "IFS= read -r password; export VALKEYCLI_AUTH=\"$password\"; exec valkey-cli -h 127.0.0.1 -p 6379 info replication"
				out, probeErr := op.RunSensitive(ctx, service, []byte(password+"\n"), "sh", "-ec", script)
				if probeErr != nil {
					return fmt.Errorf("inspect shared Valkey HA member %s: %w", service, probeErr)
				}
				role := parseValkeyReplicationRole(out)
				if role == "master" {
					masterCount++
					primary = service
				} else if role != "slave" && role != "replica" {
					return fmt.Errorf("shared Valkey member %s reported unsupported role %q", service, role)
				}
			}
			if masterCount != 1 {
				return fmt.Errorf("shared Valkey %s has %d masters, require exactly one", instance, masterCount)
			}
			for ordinal := 0; ordinal < 3; ordinal++ {
				sentinel := sharedValkeySentinelServiceName(app, instance, ordinal)
				out, sentinelErr := op.Run(ctx, sentinel, "valkey-cli", "-p", "26379", "SENTINEL", "get-master-addr-by-name", valkeySentinelMasterName)
				if sentinelErr != nil {
					return fmt.Errorf("inspect shared Valkey Sentinel %s: %w", sentinel, sentinelErr)
				}
				lines := nonEmptyLines(out)
				if len(lines) < 2 || lines[0] != primary || lines[1] != "6379" {
					return fmt.Errorf("shared Valkey Sentinel %s does not agree on primary %s", sentinel, primary)
				}
			}
		}
		pingScript := "IFS= read -r password; export VALKEYCLI_AUTH=\"$password\"; exec valkey-cli -h 127.0.0.1 -p 6379 ping"
		out, err := op.RunSensitive(ctx, primary, []byte(password+"\n"), "sh", "-ec", pingScript)
		if err != nil {
			return fmt.Errorf("verify shared Valkey %s: %w", instance, err)
		}
		if strings.TrimSpace(out) != "PONG" {
			return fmt.Errorf("verify shared Valkey %s: unexpected PING result %q", instance, strings.TrimSpace(out))
		}
		for _, durableInstance := range KeyValueInstanceNames(m) {
			if durableInstance != instance {
				continue
			}
			writeRead := "IFS= read -r password; export VALKEYCLI_AUTH=\"$password\"; valkey-cli -h 127.0.0.1 -p 6379 set __baseharbor_verify__ durable >/dev/null && valkey-cli -h 127.0.0.1 -p 6379 get __baseharbor_verify__ && valkey-cli -h 127.0.0.1 -p 6379 del __baseharbor_verify__ >/dev/null"
			value, verifyErr := op.RunSensitive(ctx, primary, []byte(password+"\n"), "sh", "-ec", writeRead)
			if verifyErr != nil {
				return fmt.Errorf("verify durable shared Valkey %s: %w", instance, verifyErr)
			}
			if strings.TrimSpace(value) != "durable" {
				return fmt.Errorf("verify durable shared Valkey %s: unexpected write/read result %q", instance, strings.TrimSpace(value))
			}
		}
		for otherKey, otherApp := range state.Applications {
			if otherKey == appKey {
				continue
			}
			for otherInstance := range otherApp.Cache {
				otherService := sharedValkeyMemberServiceName(otherApp, otherInstance, 0)
				denyScript := "IFS= read -r password; export VALKEYCLI_AUTH=\"$password\"; exec valkey-cli -h " + shellQuote(otherService) + " -p 6379 ping"
				if denyOut, denyErr := op.RunSensitive(ctx, primary, []byte(password+"\n"), "sh", "-ec", denyScript); denyErr == nil && strings.TrimSpace(denyOut) == "PONG" {
					return fmt.Errorf("shared Valkey isolation failed: %s/%s can authenticate to %s/%s", app.Application, instance, otherApp.Application, otherInstance)
				}
			}
		}
	}
	return nil
}

func VerifySharedManagementUIChecks(ctx context.Context, dataDir, namespace string, m Manifest) []ManagementUICheckResult {
	shared := SharedBackendFilesAt(dataDir, namespace, m.Environment)
	state, err := loadSharedBackendState(shared.State, m.Environment)
	if err != nil {
		var results []ManagementUICheckResult
		if m.Services.SQLManagementUI && UsesSharedPostgreSQL(m) {
			results = append(results, ManagementUICheckResult{Name: "pgadmin", Err: err})
		}
		if m.Services.CacheManagementUI && UsesSharedValkey(m) {
			results = append(results, ManagementUICheckResult{Name: "redis-commander", Err: err})
		}
		return results
	}
	checks := []struct {
		enabled bool
		name    string
		port    int
		dir     string
		path    string
	}{
		{m.Services.SQLManagementUI && UsesSharedPostgreSQL(m), "pgadmin", state.PostgresUIHostPort, filepath.Join(shared.Dir, "management-ui", "postgres", "pki"), "/misc/ping"},
		{m.Services.CacheManagementUI && UsesSharedValkey(m), "redis-commander", state.CacheUIHostPort, filepath.Join(shared.Dir, "management-ui", "cache", "pki"), "/"},
	}
	var results []ManagementUICheckResult
	for _, check := range checks {
		if !check.enabled {
			continue
		}
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		checkErr := func() error {
			if check.port < 1 || check.port > 65535 {
				return fmt.Errorf("%s shared management UI has invalid host port", check.name)
			}
			policy, err := serviceaccess.Resolve(m.Environment, check.name, serviceaccess.AuthenticationNative)
			if err != nil {
				return err
			}
			material, err := serviceaccess.ExistingTLSMaterial(policy, check.dir)
			if err != nil {
				return fmt.Errorf("inspect shared %s management UI TLS: %w", check.name, err)
			}
			client, err := serviceaccess.NewHTTPClient(material, false)
			if err != nil {
				return err
			}
			endpoint, err := serviceaccess.LoopbackHTTPSURL(check.port)
			if err != nil {
				return err
			}
			if err := serviceaccess.WaitHTTPS(checkCtx, client, endpoint, check.path); err != nil {
				return fmt.Errorf("shared %s management UI is not ready: %w", check.name, err)
			}
			return nil
		}()
		cancel()
		results = append(results, ManagementUICheckResult{Name: check.name, Err: checkErr})
	}
	return results
}

func VerifySharedBackends(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, m Manifest) error {
	if err := VerifySharedPostgreSQL(ctx, compose, dataDir, namespace, m); err != nil {
		return err
	}
	return VerifySharedValkey(ctx, compose, dataDir, namespace, m)
}

func DestroyAllSharedBackendsAt(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string) error {
	return destroyAllSharedBackendsAt(ctx, compose, dataDir, namespace, observability.PrunePlatformSourcesAtBoundary)
}

type sharedPlatformSourcePruner func(capability.ProviderKind, observability.SourceClass, capability.ProviderScope, string, map[string]struct{}) error

func destroyAllSharedBackendsAt(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, prune sharedPlatformSourcePruner) error {
	root := filepath.Join(filepath.Clean(dataDir), "providers", "shared-backends")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var result error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		environment := entry.Name()
		files := SharedBackendFilesAt(dataDir, namespace, environment)
		if _, statErr := os.Stat(files.Compose); statErr == nil {
			if err := compose.DestroyProjectRemoveOrphans(ctx, files.Project, files.Compose, files.Env); err != nil {
				result = errors.Join(result, fmt.Errorf("destroy shared backend provider %s: %w", environment, err))
				continue
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			result = errors.Join(result, statErr)
			continue
		}
		if err := prune(capability.ProviderPostgreSQL, observability.SourcePlatformProvider, capability.ScopeShared, "environment:"+environment, nil); err != nil {
			result = errors.Join(result, err)
			continue
		}
		if err := prune(capability.ProviderValkey, observability.SourcePlatformProvider, capability.ScopeShared, "environment:"+environment, nil); err != nil {
			result = errors.Join(result, err)
			continue
		}
		// Keep the environment identity on disk until both registry prunes
		// succeed. Pruning is idempotent, so a failure between providers can be
		// retried while this directory still maps the stale source to its owner.
		if err := os.RemoveAll(files.Dir); err != nil {
			result = errors.Join(result, err)
		}
	}
	if result != nil {
		return result
	}
	return os.RemoveAll(root)
}

func ReleaseSharedBackendApplication(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, m Manifest) error {
	return releaseSharedBackendApplication(ctx, compose, dataDir, namespace, m, nil)
}

func releaseSharedBackendApplication(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, m Manifest, keepIDs map[string]struct{}) error {
	postgresPlacement, postgresFound, err := RegisteredProviderPlacementAt(dataDir, m, capability.ProviderPostgreSQL)
	if err != nil {
		return fmt.Errorf("inspect registered PostgreSQL placement before shared release: %w", err)
	}
	valkeyPlacement, valkeyFound, err := RegisteredProviderPlacementAt(dataDir, m, capability.ProviderValkey)
	if err != nil {
		return fmt.Errorf("inspect registered Valkey placement before shared release: %w", err)
	}
	registeredShared := (postgresFound && postgresPlacement.Scope == capability.ScopeShared) ||
		(valkeyFound && valkeyPlacement.Scope == capability.ScopeShared)
	if !registeredShared {
		return nil
	}

	shared := SharedBackendFilesAt(dataDir, namespace, m.Environment)
	unlock, err := coreinstallation.AcquireLifecycleLock(shared.Dir)
	if err != nil {
		return fmt.Errorf("shared provider lifecycle is already active: %w", err)
	}
	defer unlock()
	state, err := loadSharedBackendState(shared.State, m.Environment)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("refuse shared backend destroy: protected shared provider state is missing")
	}
	if err != nil {
		return err
	}
	key := sharedBackendApplicationKey(m)
	app, ok := state.Applications[key]
	if !ok {
		// The protected consumer record is the only source of the exact database,
		// role, cache namespace, and credential references that may be removed.
		// If it is already absent, leave shared provider data untouched and let
		// application destroy continue with independently verified resources.
		return nil
	}
	if strings.TrimSpace(app.Application) == "" || app.Application != m.Name || app.Environment != m.Environment {
		return errors.New("refuse shared backend destroy: protected consumer identity does not match the application and environment")
	}
	for otherKey, other := range state.Applications {
		if otherKey != key && other.Application == app.Application && other.Environment == app.Environment {
			return errors.New("refuse shared backend destroy: protected consumer identity is ambiguous")
		}
	}
	if len(app.SQL) > 0 {
		placement, found, err := RegisteredProviderPlacementAt(dataDir, m, capability.ProviderPostgreSQL)
		if err != nil {
			return fmt.Errorf("verify shared PostgreSQL provider ownership: %w", err)
		}
		if !found || placement.Scope != capability.ScopeShared || placement.Ownership != capability.OwnershipBaseHarbor {
			return fmt.Errorf("refuse shared PostgreSQL destroy: registered provider ownership is missing or not BaseHarbor-shared")
		}
	}
	if len(app.Cache) > 0 {
		placement, found, err := RegisteredProviderPlacementAt(dataDir, m, capability.ProviderValkey)
		if err != nil {
			return fmt.Errorf("verify shared Valkey provider ownership: %w", err)
		}
		if !found || placement.Scope != capability.ScopeShared || placement.Ownership != capability.OwnershipBaseHarbor {
			return fmt.Errorf("refuse shared Valkey destroy: registered provider ownership is missing or not BaseHarbor-shared")
		}
	}
	instances := make([]string, 0, len(app.SQL))
	if len(app.SQL) > 0 {
		if err := verifySharedPostgresStateOwnership(state, key); err != nil {
			return fmt.Errorf("refuse shared PostgreSQL destroy: %w", err)
		}
		for instance := range app.SQL {
			instances = append(instances, instance)
		}
		sort.Strings(instances)
		for _, instance := range instances {
			resource := app.SQL[instance]
			if err := verifySharedPostgresDatabaseOwnership(ctx, compose, shared, m.Environment, resource); err != nil {
				return fmt.Errorf("refuse shared PostgreSQL destroy for %s: %w", instance, err)
			}
		}
	}
	// Keep the verified consumer record until pruning succeeds so a retry can
	// prove ownership from the same state.
	boundary := "environment:" + app.Environment
	for _, provider := range []capability.ProviderKind{capability.ProviderPostgreSQL, capability.ProviderValkey} {
		if err := observability.PruneOwnedPlatformSources(provider, observability.SourcePlatformProvider, capability.ScopeShared, boundary, app.Application, keepIDs); err != nil {
			return err
		}
	}
	if len(instances) > 0 {
		for _, instance := range instances {
			resource := app.SQL[instance]
			if state.CoreSQL != nil {
				query := fmt.Sprintf("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=%s AND pid <> pg_backend_pid();\nDROP DATABASE %s;\nDROP ROLE %s;\n%s", quotePostgresLiteral(resource.Database), quotePostgresIdent(resource.Database), quotePostgresIdent(resource.Username), dropSharedPostgresBackupRoleStatement(resource.BackupUsername))
				if _, err := sharedCoreSQLQuery(ctx, compose, *state.CoreSQL, "", "", "postgres", query); err != nil {
					return err
				}
				if err := removeSharedBackendCredential(shared.Dir, resource.CredentialReference); err != nil {
					return err
				}
				if strings.TrimSpace(resource.BackupCredentialReference) != "" {
					if err := removeSharedBackendCredential(shared.Dir, resource.BackupCredentialReference); err != nil {
						return fmt.Errorf("remove shared SQL backup credential for %s: %w", instance, err)
					}
				}
				continue
			}
			terminate := fmt.Sprintf("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=%s AND pid <> pg_backend_pid()", quotePostgresLiteral(resource.Database))
			if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "psql", "-h", sharedPostgresAlias(), "-U", "baseharbor_admin", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-c", terminate); err != nil {
				return fmt.Errorf("terminate shared PostgreSQL connections for %s: %w", instance, err)
			}
			dropDB := fmt.Sprintf("DROP DATABASE %s", quotePostgresIdent(resource.Database))
			if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "psql", "-h", sharedPostgresAlias(), "-U", "baseharbor_admin", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-c", dropDB); err != nil {
				return fmt.Errorf("drop shared PostgreSQL database for %s: %w", instance, err)
			}
			dropRole := fmt.Sprintf("DROP ROLE %s", quotePostgresIdent(resource.Username))
			if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "psql", "-h", sharedPostgresAlias(), "-U", "baseharbor_admin", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-c", dropRole); err != nil {
				return fmt.Errorf("drop shared PostgreSQL role for %s: %w", instance, err)
			}
			if dropBackup := dropSharedPostgresBackupRoleStatement(resource.BackupUsername); dropBackup != "" {
				if _, err := compose.ExecProject(ctx, shared.Project, shared.Compose, shared.Env, sharedPostgresService(state.Environment), "psql", "-h", sharedPostgresAlias(), "-U", "baseharbor_admin", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-c", dropBackup); err != nil {
					return fmt.Errorf("drop shared PostgreSQL backup authority for %s: %w", instance, err)
				}
			}
			if err := removeSharedBackendCredential(shared.Dir, resource.CredentialReference); err != nil {
				return fmt.Errorf("remove shared PostgreSQL credential for %s: %w", instance, err)
			}
			if strings.TrimSpace(resource.BackupCredentialReference) != "" {
				if err := removeSharedBackendCredential(shared.Dir, resource.BackupCredentialReference); err != nil {
					return fmt.Errorf("remove shared PostgreSQL backup credential for %s: %w", instance, err)
				}
			}
		}
	}
	if state.ValkeyAdminCredential != "" {
		if err := releaseCoreSharedValkey(ctx, provideroperation.New(compose, shared.Project, shared.Compose, shared.Env), shared, state, app); err != nil {
			return err
		}
	} else if err := destroySharedValkeyApplicationRuntime(ctx, compose, shared, app); err != nil {
		return err
	}
	for instance, resource := range app.Cache {
		if err := removeSharedBackendCredential(shared.Dir, resource.CredentialReference); err != nil {
			return fmt.Errorf("remove shared Valkey credential for %s: %w", instance, err)
		}
	}
	delete(state.Applications, key)
	if sharedBackendPostgresUIRequested(state) {
		if err := refreshSharedPostgresManagementUIConfig(shared, state); err != nil {
			return err
		}
	}
	if sharedBackendCacheUIRequested(state) {
		if err := refreshSharedCacheManagementUIConfig(shared, state); err != nil {
			return err
		}
	}
	if err := writeSharedBackendState(shared.State, state); err != nil {
		return err
	}
	if err := renderSharedBackendRuntime(shared, state); err != nil {
		return err
	}
	if !sharedBackendHasRuntimeServices(state) {
		return nil
	}
	if err := compose.UpProject(ctx, shared.Project, shared.Compose, shared.Env); err != nil {
		return err
	}
	return reconcileCoreSharedValkeyACL(ctx, compose, shared, state)
}

func destroySharedValkeyApplicationRuntime(ctx context.Context, compose bhruntime.RuntimeProvider, shared SharedBackendFiles, app sharedBackendAppState) error {
	if len(app.Cache) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("services:\n")
	instances := make([]string, 0, len(app.Cache))
	for instance := range app.Cache {
		instances = append(instances, instance)
	}
	sort.Strings(instances)
	for _, instance := range instances {
		writeSharedValkeyCompose(&b, app, instance)
	}
	b.WriteString("volumes:\n")
	for _, instance := range instances {
		service := sharedValkeyServiceFor(app.Application, app.Environment, instance)
		fmt.Fprintf(&b, "  %s-data:\n    name: %s-%s-%s-data\n", service, shared.ResourceProject, sharedBackendToken(app.Environment), service)
	}
	b.WriteString("networks:\n  shared-backend:\n    external: true\n")
	fmt.Fprintf(&b, "    name: %s\n", shared.Network)
	path := filepath.Join(shared.Dir, ".release-"+sharedBackendToken(app.Application)+"-"+sharedBackendToken(app.Environment)+".yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return err
	}
	defer os.Remove(path)
	if err := compose.DestroyProject(ctx, shared.Project, path, shared.Env); err != nil {
		return fmt.Errorf("destroy shared Valkey resources for %s/%s: %w", app.Application, app.Environment, err)
	}
	return nil
}

// A standalone SQL/PKI binding stays independent of the management installation.
// Only its transport joins an already materialized, protected Core network.
// The persisted binding keeps that network out of shared-backend retirement.
func bindSharedBackendNetwork(ctx context.Context, provider bhruntime.RuntimeProvider, dataDir string, files SharedBackendFiles, state *sharedBackendState) error {
	if state.CoreSQL != nil {
		return nil // The existing Core SQL dependency already owns this binding.
	}
	root := filepath.Join(dataDir, "runtime")
	core, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, files.Project)
	if errors.Is(err, os.ErrNotExist) && !state.NetworkExternal {
		if _, rootErr := os.Lstat(root); errors.Is(rootErr, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("verify shared backend Core network owner: %w", err)
	}
	if core.Files.Project != files.Project || core.Files.ResourceProject != files.ResourceProject {
		return errors.New("shared backend network differs from its protected Core Target")
	}
	network := bhruntime.ProjectResource{Kind: "network", Name: files.Network}
	if !slices.Contains(core.Resources, network) {
		if state.NetworkExternal {
			return errors.New("shared backend external network has no protected Core owner")
		}
		return nil // Core itself joins the existing standalone shared network.
	}
	actual, err := provider.InspectProjectResources(ctx, files.Project, []bhruntime.ProjectResource{network})
	if err != nil {
		return fmt.Errorf("verify native shared backend Core network authority: %w", err)
	}
	if len(actual) != 1 || actual[0] != network {
		return errors.New("Core-owned shared network is not materialized; converge its owning installation before retrying")
	}
	state.NetworkExternal = true
	return nil
}
