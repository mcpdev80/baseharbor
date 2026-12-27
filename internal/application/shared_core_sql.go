package application

import (
	"context"
	"errors"
	"fmt"
	"strings"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// ensureCoreSharedPostgresBackupAuthority creates or aligns the server-side,
// database-scoped backup authority for one registered Core SQL database. The
// protected Core internal credential provisions it; the application runtime
// role is never involved, so the ordinary runtime role cannot become the
// backup principal. The authority only reads its bound database.
func ensureCoreSharedPostgresBackupAuthority(ctx context.Context, executor bhruntime.SQLConsumerExecutor, core bhruntime.Files, resource sharedPostgresResource, password string) error {
	backup := strings.TrimSpace(resource.BackupUsername)
	if backup == "" || strings.TrimSpace(password) == "" || strings.ContainsAny(password, "\r\n\x00") {
		return errors.New("shared SQL backup authority is incomplete or invalid")
	}
	cluster := fmt.Sprintf("SELECT format('CREATE ROLE %%I LOGIN PASSWORD %%L NOSUPERUSER NOCREATEDB NOCREATEROLE INHERIT NOREPLICATION NOBYPASSRLS', %s, %s) WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = %s)\\gexec\nALTER ROLE %s WITH LOGIN PASSWORD %s NOSUPERUSER NOCREATEDB NOCREATEROLE INHERIT NOREPLICATION NOBYPASSRLS;\nGRANT CONNECT ON DATABASE %s TO %s;\nGRANT pg_read_all_data TO %s;\n",
		quotePostgresLiteral(backup), quotePostgresLiteral(password), quotePostgresLiteral(backup),
		quotePostgresIdent(backup), quotePostgresLiteral(password),
		quotePostgresIdent(resource.Database), quotePostgresIdent(backup),
		quotePostgresIdent(backup))
	if _, err := sharedCoreSQLQuery(ctx, executor, core, "", "", "postgres", cluster); err != nil {
		return fmt.Errorf("provision shared SQL backup authority: %w", err)
	}
	schema := fmt.Sprintf("DO $$ DECLARE s record; BEGIN FOR s IN SELECT n.nspname FROM pg_namespace n WHERE n.nspname NOT IN ('pg_catalog', 'pg_toast', 'information_schema') AND n.nspname !~~ 'pg_temp_%%' AND n.nspname !~~ 'pg_toast_temp_%%' LOOP EXECUTE format('GRANT USAGE ON SCHEMA %%I TO %s', s.nspname); END LOOP; END $$;", quotePostgresIdent(backup))
	if _, err := sharedCoreSQLQuery(ctx, executor, core, "", "", resource.Database, schema); err != nil {
		return fmt.Errorf("provision shared SQL backup schema access for %s: %w", resource.Database, err)
	}
	return nil
}

func verifyCoreSharedPostgreSQL(ctx context.Context, executor bhruntime.SQLConsumerExecutor, shared SharedBackendFiles, state sharedBackendState, m Manifest) error {
	key := sharedBackendApplicationKey(m)
	if err := verifySharedPostgresStateOwnership(state, key); err != nil {
		return err
	}
	for _, resource := range state.Applications[key].SQL {
		password, err := readSharedBackendCredential(shared.Dir, resource.CredentialReference)
		if err != nil {
			return err
		}
		out, err := sharedCoreSQLQuery(ctx, executor, *state.CoreSQL, resource.Username, password, resource.Database, "SELECT 1;")
		if err != nil || out != "1" {
			return errors.New("shared application SQL authentication/readiness is not verified")
		}
		if err := verifyCoreSQLResourceOwnership(ctx, executor, state, resource); err != nil {
			return err
		}
		denied := []string{"postgres", "template1", "openbao", "baseharbor_identity"}
		for otherKey, app := range state.Applications {
			if otherKey != key {
				for _, other := range app.SQL {
					denied = append(denied, other.Database)
				}
			}
		}
		for _, database := range denied {
			if _, err := sharedCoreSQLQuery(ctx, executor, *state.CoreSQL, resource.Username, password, database, "SELECT 1;"); err == nil {
				return errors.New("shared application SQL can access another consumer or provider database")
			}
		}
		// The server-side backup authority is read-only and database-scoped:
		// it must never reach the provider administration databases or a
		// sibling application database.
		backupUsername := strings.TrimSpace(resource.BackupUsername)
		if backupUsername != "" && strings.TrimSpace(resource.BackupCredentialReference) != "" {
			backupPassword, err := readSharedBackendCredential(shared.Dir, resource.BackupCredentialReference)
			if err != nil {
				return err
			}
			for _, database := range denied {
				if _, err := sharedCoreSQLQuery(ctx, executor, *state.CoreSQL, backupUsername, backupPassword, database, "SELECT 1;"); err == nil {
					return errors.New("shared SQL backup authority can access another consumer or provider database")
				}
			}
		}
	}
	return nil
}

func verifyCoreSQLResourceOwnership(ctx context.Context, executor bhruntime.SQLConsumerExecutor, state sharedBackendState, resource sharedPostgresResource) error {
	owner := ""
	for key, app := range state.Applications {
		for _, candidate := range app.SQL {
			if candidate.Database == resource.Database && candidate.Username == resource.Username {
				if owner != "" {
					return errors.New("shared SQL resource has ambiguous ownership")
				}
				owner = "baseharbor:shared:application:" + key + ":" + resource.Database
			}
		}
	}
	if owner == "" {
		return errors.New("shared SQL resource is not registered")
	}
	query := fmt.Sprintf("SELECT r.rolname FROM pg_database d JOIN pg_roles r ON r.oid=d.datdba WHERE d.datname=%s AND r.rolname=%s AND NOT r.rolsuper AND NOT r.rolcreatedb AND NOT r.rolcreaterole AND NOT r.rolreplication AND NOT r.rolbypassrls AND shobj_description(d.oid, 'pg_database')=%s AND shobj_description(r.oid, 'pg_authid')=%s;", quotePostgresLiteral(resource.Database), quotePostgresLiteral(resource.Username), quotePostgresLiteral(owner), quotePostgresLiteral(owner))
	out, err := sharedCoreSQLQuery(ctx, executor, *state.CoreSQL, "", "", "postgres", query)
	if err != nil || out != resource.Username {
		return errors.New("shared SQL database/role ownership is not verified; Core and foreign data are retained")
	}
	return nil
}
