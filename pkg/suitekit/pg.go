package suitekit

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var validAppSchemaRe = regexp.MustCompile(`^app_workspace_[a-z][a-z0-9_]{0,47}$`)

// ValidateAppSchemaName enforces the ADR-0003/ADR-0006 isolated workspace schema naming contract.
func ValidateAppSchemaName(schema string) error {
	if !validAppSchemaRe.MatchString(schema) {
		return fmt.Errorf("invalid isolated workspace schema name %q: expected app_workspace_<slug>", schema)
	}
	return nil
}

// EnvDatabaseDSN resolves the PostgreSQL DSN from L2-02 / sidecar environment variables
// in strict precedence order:
//  1. FDBASE_APP_SCHEMA_DSN (L2-02 isolated app_schema DSN)
//  2. FDBASE_PLUGIN_DATABASE_URL (Tier-2 supervisor memory-injected scoped DSN)
//  3. DATABASE_URL (standard Compose / standalone fallback)
func EnvDatabaseDSN() string {
	for _, key := range []string{
		"FDBASE_APP_SCHEMA_DSN",
		"FDBASE_PLUGIN_DATABASE_URL",
		"DATABASE_URL",
	} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

// ResolveDatabaseDSN returns an explicit flag DSN when set, otherwise falls back to EnvDatabaseDSN.
func ResolveDatabaseDSN(flagValue string) string {
	if v := strings.TrimSpace(flagValue); v != "" {
		return v
	}
	return EnvDatabaseDSN()
}

// ConfigureSchemaPool parses dsn and pins every pooled connection strictly to
// search_path=<schemaName> (never falling back to public) for L2-02 app_schema isolation
// and seamless compatibility with migrate-adopt-external tables.
func ConfigureSchemaPool(dsn, schemaName string) (*pgxpool.Config, error) {
	if err := ValidateAppSchemaName(schemaName); err != nil {
		return nil, err
	}
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, fmt.Errorf("database DSN is required for PGStore (%s)", schemaName)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse pg dsn: %w", err)
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string, 1)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schemaName

	schemaIdent := pgx.Identifier{schemaName}.Sanitize()
	prevAfterConnect := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if prevAfterConnect != nil {
			if err := prevAfterConnect(ctx, conn); err != nil {
				return err
			}
		}
		if _, err := conn.Exec(ctx, "SET search_path TO "+schemaIdent); err != nil {
			return fmt.Errorf("set search_path=%s: %w", schemaName, err)
		}
		return nil
	}
	return cfg, nil
}

// StripCreateSchemaSQL removes the leading CREATE SCHEMA IF NOT EXISTS <schemaName>; statement
// when the target isolated schema has already been provisioned by fdbase L2-02 or
// migrate-adopt-external under a least-privilege role_app_<slug> without database CREATE rights.
func StripCreateSchemaSQL(initSQL, schemaName string) string {
	if strings.TrimSpace(initSQL) == "" || strings.TrimSpace(schemaName) == "" {
		return initSQL
	}
	re := regexp.MustCompile(`(?im)^\s*CREATE\s+SCHEMA\s+IF\s+NOT\s+EXISTS\s+` + regexp.QuoteMeta(schemaName) + `\s*;\s*$`)
	return re.ReplaceAllString(initSQL, "")
}

// OpenPGPool creates a pgxpool.Pool pinned to search_path=<schemaName> and idempotently executes
// the plugin's isolated schema migration SQL (0001_init.sql), smoothly supporting both freshly
// created schemas and pre-provisioned / migrate-adopt-external schemas.
func OpenPGPool(ctx context.Context, dsn, schemaName, initSQL string) (*pgxpool.Pool, error) {
	cfg, err := ConfigureSchemaPool(dsn, schemaName)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pg pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pg (%s): %w", schemaName, err)
	}
	if sqlToRun := strings.TrimSpace(initSQL); sqlToRun != "" {
		var schemaExists bool
		if qErr := pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = $1)`,
			schemaName,
		).Scan(&schemaExists); qErr == nil && schemaExists {
			sqlToRun = strings.TrimSpace(StripCreateSchemaSQL(sqlToRun, schemaName))
		}
		if sqlToRun != "" {
			if _, err := pool.Exec(ctx, sqlToRun); err != nil {
				pool.Close()
				return nil, fmt.Errorf("apply isolated schema migration (%s): %w", schemaName, err)
			}
		}
	}
	return pool, nil
}
