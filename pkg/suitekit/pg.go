package suitekit

import (
	"context"
	"fmt"
	"regexp"
	"strings"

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

// OpenPGPool creates a pgxpool.Pool connected to PostgreSQL and idempotently executes
// the plugin's isolated schema migration SQL (0001_init.sql).
func OpenPGPool(ctx context.Context, dsn, schemaName, initSQL string) (*pgxpool.Pool, error) {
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
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pg pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pg (%s): %w", schemaName, err)
	}
	if strings.TrimSpace(initSQL) != "" {
		if _, err := pool.Exec(ctx, initSQL); err != nil {
			pool.Close()
			return nil, fmt.Errorf("apply isolated schema migration (%s): %w", schemaName, err)
		}
	}
	return pool, nil
}
