package suitekit

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeBoolRow struct {
	val bool
	err error
}

func (r fakeBoolRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) == 1 {
		if b, ok := dest[0].(*bool); ok {
			*b = r.val
		}
	}
	return nil
}

type fakeAdoptedPGExec struct {
	schemaExists     bool
	existingTables   map[string]bool
	existingColumns  map[string]map[string]bool
	appliedChecksums map[string]bool
	executed         []string
	queriedColumns   []string
	execErrFn        func(stmt string) error
}

func (f *fakeAdoptedPGExec) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	f.executed = append(f.executed, sql)
	if f.execErrFn != nil {
		if err := f.execErrFn(sql); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	return pgconn.CommandTag{}, nil
}

func (f *fakeAdoptedPGExec) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "information_schema.schemata") {
		return fakeBoolRow{val: f.schemaExists}
	}
	if strings.Contains(sql, "schema_migrations") && len(args) >= 2 {
		sum, _ := args[1].(string)
		return fakeBoolRow{val: f.appliedChecksums[sum]}
	}
	if strings.Contains(sql, "information_schema.columns") && len(args) >= 3 {
		tbl, _ := args[1].(string)
		col, _ := args[2].(string)
		tbl = strings.ToLower(tbl)
		col = strings.ToLower(col)
		f.queriedColumns = append(f.queriedColumns, tbl+"."+col)
		return fakeBoolRow{val: f.existingColumns != nil && f.existingColumns[tbl] != nil && f.existingColumns[tbl][col]}
	}
	if strings.Contains(sql, "information_schema.tables") && len(args) >= 2 {
		tbl, _ := args[1].(string)
		return fakeBoolRow{val: f.existingTables[strings.ToLower(tbl)]}
	}
	return fakeBoolRow{val: false}
}

func TestSplitSQLStatements(t *testing.T) {
	script := `
-- Leading comment with semicolon;
CREATE SCHEMA IF NOT EXISTS app_workspace_calendar;

/* Block comment;
   spanning lines */
CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendars (
    id UUID PRIMARY KEY,
    note TEXT NOT NULL DEFAULT 'semi;colon''quoted'
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_ws_cal_x
    ON app_workspace_calendar.calendars (id);

DO $tag$
BEGIN
    PERFORM 1;
END
$tag$;
-- trailing comment only
`
	stmts := SplitSQLStatements(script)
	if len(stmts) != 4 {
		t.Fatalf("expected 4 SQL statements, got %d: %#v", len(stmts), stmts)
	}
	if !strings.Contains(stmts[1], "'semi;colon''quoted'") {
		t.Fatalf("single-quoted semicolon should not split statement: %s", stmts[1])
	}
	if !strings.Contains(stmts[3], "PERFORM 1;") {
		t.Fatalf("dollar-quoted semicolon should not split statement: %s", stmts[3])
	}
}

func TestApplyMigrationSQLAdoptedNonOwnerRole(t *testing.T) {
	migrationSQL := `
-- header comment
CREATE SCHEMA IF NOT EXISTS app_workspace_calendar;

CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendars (
    id UUID PRIMARY KEY
);

CREATE INDEX IF NOT EXISTS idx_ws_calendars_space_active
    ON app_workspace_calendar.calendars (id);

CREATE UNIQUE INDEX IF NOT EXISTS uq_ws_calendar_events_uid
    ON app_workspace_calendar.calendar_events (id);

ALTER TABLE app_workspace_calendar.calendars
    ADD COLUMN IF NOT EXISTS space_slug TEXT NOT NULL DEFAULT '';

ALTER TABLE app_workspace_calendar.calendars ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_workspace_calendar.calendars FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_ws_calendars_tenant ON app_workspace_calendar.calendars;
CREATE POLICY p_ws_calendars_tenant ON app_workspace_calendar.calendars USING (true);
`
	exec := &fakeAdoptedPGExec{
		schemaExists: true,
		existingTables: map[string]bool{
			"calendars":       true,
			"calendar_events": true,
		},
		existingColumns: map[string]map[string]bool{
			"calendars": {"space_slug": true},
		},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "CREATE INDEX") ||
				strings.Contains(stmt, "CREATE UNIQUE INDEX") ||
				strings.Contains(stmt, "ALTER TABLE") ||
				strings.Contains(stmt, "POLICY") ||
				strings.Contains(stmt, "schema_migrations") {
				return &pgconn.PgError{
					Code:    PGSQLStateInsufficientPrivilege,
					Message: "must be owner of table calendars",
				}
			}
			return nil
		},
	}

	if err := ApplyMigrationSQL(context.Background(), exec, "app_workspace_calendar", migrationSQL); err != nil {
		t.Fatalf("expected ApplyMigrationSQL to tolerate non-owner 42501 DDL on adopted tables, got: %v", err)
	}
	var sawLock, sawUnlock bool
	for _, stmt := range exec.executed {
		if strings.Contains(stmt, "CREATE SCHEMA") {
			t.Fatalf("CREATE SCHEMA must be skipped when schema already exists")
		}
		if strings.Contains(stmt, "pg_advisory_lock") {
			sawLock = true
		}
		if strings.Contains(stmt, "pg_advisory_unlock") {
			sawUnlock = true
		}
	}
	if !sawLock || !sawUnlock {
		t.Fatalf("expected pg_advisory_lock and pg_advisory_unlock around migration, got lock=%v unlock=%v", sawLock, sawUnlock)
	}
}

func TestConfigureSchemaPoolBoundsMaxConns(t *testing.T) {
	t.Setenv("FDBASE_PLUGIN_DB_MAX_CONNS", "")
	cfg, err := ConfigureSchemaPool("postgres://role_app_workspace_calendar:pw@pg:5432/fdbase?sslmode=disable", "app_workspace_calendar")
	if err != nil {
		t.Fatalf("ConfigureSchemaPool: %v", err)
	}
	if cfg.MaxConns != DefaultPGMaxConns || DefaultPGMaxConns != 3 {
		t.Fatalf("expected default MaxConns=3, got %d", cfg.MaxConns)
	}
	if cfg.MinConns != DefaultPGMinConns {
		t.Fatalf("expected default MinConns=%d, got %d", DefaultPGMinConns, cfg.MinConns)
	}

	t.Setenv("FDBASE_PLUGIN_DB_MAX_CONNS", "6")
	cfgEnv, err := ConfigureSchemaPool("postgres://role_app_workspace_calendar:pw@pg:5432/fdbase?sslmode=disable", "app_workspace_calendar")
	if err != nil {
		t.Fatalf("ConfigureSchemaPool with env override: %v", err)
	}
	if cfgEnv.MaxConns != 6 {
		t.Fatalf("expected env override MaxConns=6, got %d", cfgEnv.MaxConns)
	}
}

func TestApplyMigrationSQLSkipsWhenLedgerMatchesChecksum(t *testing.T) {
	migrationSQL := `CREATE TABLE IF NOT EXISTS app_workspace_projects.projects (id UUID PRIMARY KEY);`
	exec := &fakeAdoptedPGExec{
		schemaExists:     true,
		appliedChecksums: map[string]bool{MigrationChecksum(migrationSQL): true},
	}
	if err := ApplyMigrationSQL(context.Background(), exec, "app_workspace_projects", migrationSQL); err != nil {
		t.Fatalf("ApplyMigrationSQL: %v", err)
	}
	for _, stmt := range exec.executed {
		if strings.Contains(stmt, "CREATE TABLE IF NOT EXISTS app_workspace_projects.projects") {
			t.Fatalf("expected migration DDL to be skipped when checksum already recorded in schema_migrations")
		}
	}
}

func TestWithTenantTxAndTenantPoolFailClosedWithoutOrgID(t *testing.T) {
	if err := WithTenantTx(context.Background(), nil, "", "space-1", func(pgx.Tx) error { return nil }); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected WithTenantTx to reject blank orgID with ErrMissingTenantOrgID, got %v", err)
	}

	tp := NewTenantPool(nil)
	if _, err := tp.Exec(context.Background(), "SELECT 1"); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected TenantPool.Exec without tenant context to fail closed with ErrMissingTenantOrgID, got %v", err)
	}
	if _, err := tp.Query(context.Background(), "SELECT 1"); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected TenantPool.Query without tenant context to fail closed with ErrMissingTenantOrgID, got %v", err)
	}
	var dummy int
	if err := tp.QueryRow(context.Background(), "SELECT 1").Scan(&dummy); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected TenantPool.QueryRow without tenant context to fail closed with ErrMissingTenantOrgID, got %v", err)
	}
	if _, err := tp.Begin(context.Background()); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected TenantPool.Begin without tenant context to fail closed with ErrMissingTenantOrgID, got %v", err)
	}

	ctx := WithTenantContext(context.Background(), "org-123", "space-456")
	orgID, spaceID, ok := TenantFromContext(ctx)
	if !ok || orgID != "org-123" || spaceID != "space-456" {
		t.Fatalf("unexpected TenantFromContext: ok=%v org=%q space=%q", ok, orgID, spaceID)
	}
	// WithTenantContextIfMissing must never overwrite an already-bound orgID.
	ctx2 := WithTenantContextIfMissing(ctx, "org-attacker", "space-evil")
	orgID2, _, _ := TenantFromContext(ctx2)
	if orgID2 != "org-123" {
		t.Fatalf("WithTenantContextIfMissing must preserve existing orgID, got %q", orgID2)
	}
}

func TestApplyMigrationSQLFailsClosedOnMissingTableOrSyntaxError(t *testing.T) {
	// 1. 42501 on a non-existent table MUST fail closed.
	execMissing := &fakeAdoptedPGExec{
		schemaExists:   true,
		existingTables: map[string]bool{},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "pg_advisory_") {
				return nil
			}
			return &pgconn.PgError{
				Code:    PGSQLStateInsufficientPrivilege,
				Message: "permission denied for schema app_workspace_calendar",
			}
		},
	}
	err := ApplyMigrationSQL(context.Background(), execMissing, "app_workspace_calendar", `
CREATE TABLE IF NOT EXISTS app_workspace_calendar.calendars (id UUID PRIMARY KEY);
`)
	if err == nil || !IsPGInsufficientPrivilege(err) {
		t.Fatalf("expected 42501 error when table does not exist, got: %v", err)
	}

	// 2. Non-42501 SQL error MUST fail closed even if table exists.
	execSyntax := &fakeAdoptedPGExec{
		schemaExists:   true,
		existingTables: map[string]bool{"calendars": true},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "pg_advisory_") || strings.Contains(stmt, "schema_migrations") {
				return nil
			}
			return &pgconn.PgError{
				Code:    "42601",
				Message: "syntax error",
			}
		},
	}
	err = ApplyMigrationSQL(context.Background(), execSyntax, "app_workspace_calendar", `
CREATE INDEX IF NOT EXISTS idx_bad ON app_workspace_calendar.calendars (id);
`)
	if err == nil {
		t.Fatalf("expected non-42501 error to fail closed")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42601" {
		t.Fatalf("expected wrapped 42601 error, got %v", err)
	}
}

func TestApplyMigrationSQLAddColumn42501ChecksColumnExistence(t *testing.T) {
	newPermErr := func() error {
		return &pgconn.PgError{
			Code:    PGSQLStateInsufficientPrivilege,
			Message: "must be owner of table calendars",
		}
	}

	// 1. Table exists, but target column does NOT exist -> MUST fail closed with 42501 (IF NOT EXISTS).
	execMissingCol := &fakeAdoptedPGExec{
		schemaExists:    true,
		existingTables:  map[string]bool{"calendars": true},
		existingColumns: map[string]map[string]bool{"calendars": {"id": true}},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "ALTER TABLE") || strings.Contains(stmt, "schema_migrations") {
				return newPermErr()
			}
			return nil
		},
	}
	err := ApplyMigrationSQL(context.Background(), execMissingCol, "app_workspace_calendar", `
ALTER TABLE app_workspace_calendar.calendars ADD COLUMN IF NOT EXISTS new_required_col TEXT NOT NULL DEFAULT '';
`)
	if err == nil || !IsPGInsufficientPrivilege(err) {
		t.Fatalf("expected 42501 error when ADD COLUMN IF NOT EXISTS target column is missing, got: %v", err)
	}
	if len(execMissingCol.queriedColumns) != 1 || execMissingCol.queriedColumns[0] != "calendars.new_required_col" {
		t.Fatalf("expected information_schema.columns check for calendars.new_required_col, got: %v", execMissingCol.queriedColumns)
	}

	// 2. Table exists, ADD COLUMN without IF NOT EXISTS and column missing -> MUST fail closed with 42501.
	execMissingNoIFNE := &fakeAdoptedPGExec{
		schemaExists:    true,
		existingTables:  map[string]bool{"calendars": true},
		existingColumns: map[string]map[string]bool{"calendars": {"id": true}},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "ALTER TABLE") || strings.Contains(stmt, "schema_migrations") {
				return newPermErr()
			}
			return nil
		},
	}
	err = ApplyMigrationSQL(context.Background(), execMissingNoIFNE, "app_workspace_calendar", `
ALTER TABLE calendars ADD COLUMN missing_col TEXT;
`)
	if err == nil || !IsPGInsufficientPrivilege(err) {
		t.Fatalf("expected 42501 error when ADD COLUMN (without IF NOT EXISTS) target column is missing, got: %v", err)
	}

	// 3. Table exists and target column ALREADY exists -> safe to skip 42501.
	execExistingCol := &fakeAdoptedPGExec{
		schemaExists:    true,
		existingTables:  map[string]bool{"calendars": true},
		existingColumns: map[string]map[string]bool{"calendars": {"space_slug": true, "extra_col": true}},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "ALTER TABLE") || strings.Contains(stmt, "schema_migrations") {
				return newPermErr()
			}
			return nil
		},
	}
	err = ApplyMigrationSQL(context.Background(), execExistingCol, "app_workspace_calendar", `
ALTER TABLE app_workspace_calendar.calendars
    ADD COLUMN IF NOT EXISTS "space_slug" TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS extra_col INT;
`)
	if err != nil {
		t.Fatalf("expected 42501 ADD COLUMN to skip when all target columns exist, got: %v", err)
	}
	if len(execExistingCol.queriedColumns) != 2 {
		t.Fatalf("expected 2 information_schema.columns checks, got: %v", execExistingCol.queriedColumns)
	}

	// 4. Multi-column ALTER TABLE where second column is missing -> MUST fail closed.
	execPartialCols := &fakeAdoptedPGExec{
		schemaExists:    true,
		existingTables:  map[string]bool{"calendars": true},
		existingColumns: map[string]map[string]bool{"calendars": {"space_slug": true}},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "ALTER TABLE") || strings.Contains(stmt, "schema_migrations") {
				return newPermErr()
			}
			return nil
		},
	}
	err = ApplyMigrationSQL(context.Background(), execPartialCols, "app_workspace_calendar", `
ALTER TABLE app_workspace_calendar.calendars
    ADD COLUMN IF NOT EXISTS space_slug TEXT,
    ADD COLUMN IF NOT EXISTS missing_second_col TEXT;
`)
	if err == nil || !IsPGInsufficientPrivilege(err) {
		t.Fatalf("expected 42501 error when second ADD COLUMN target is missing, got: %v", err)
	}

	// 5. Explicitly annotated optional adopted columns (with runtime column probes) may skip on 42501 when table exists,
	//    while still failing closed when the table itself does not exist.
	err = ApplyMigrationSQL(context.Background(), execPartialCols, "app_workspace_calendar", `
-- fdbase:optional-adopted-columns
ALTER TABLE app_workspace_calendar.calendars
    ADD COLUMN IF NOT EXISTS space_slug TEXT,
    ADD COLUMN IF NOT EXISTS missing_second_col TEXT;
`)
	if err != nil {
		t.Fatalf("expected annotated optional-adopted-columns ADD COLUMN to skip when table exists, got: %v", err)
	}
	execMissingTable := &fakeAdoptedPGExec{
		schemaExists:    true,
		existingTables:  map[string]bool{},
		existingColumns: map[string]map[string]bool{},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "ALTER TABLE") || strings.Contains(stmt, "schema_migrations") {
				return newPermErr()
			}
			return nil
		},
	}
	err = ApplyMigrationSQL(context.Background(), execMissingTable, "app_workspace_calendar", `
-- fdbase:optional-adopted-columns
ALTER TABLE app_workspace_calendar.calendars
    ADD COLUMN IF NOT EXISTS missing_second_col TEXT;
`)
	if err == nil || !IsPGInsufficientPrivilege(err) {
		t.Fatalf("expected annotated optional-adopted-columns to fail closed when table is missing, got: %v", err)
	}
}

func TestSchemaColumnsAndCheckConstraintHelpers(t *testing.T) {
	var nilCols SchemaColumns
	if nilCols.Has("calendars", "space_slug") {
		t.Fatalf("nil SchemaColumns must return false")
	}

	cols := SchemaColumns{
		"calendars": {"id": true, "space_id": true},
	}
	if !cols.Has("CALENDARS", "SPACE_ID") {
		t.Fatalf("expected case-insensitive column hit")
	}
	if cols.Has("calendars", "space_slug") {
		t.Fatalf("expected missing space_slug to return false")
	}

	legacyDefs := []string{
		"CHECK ((size_bytes >= 0))",
		"CHECK ((kind = ANY (ARRAY['document'::text, 'transcript'::text, 'slides'::text, 'notes'::text])))",
	}
	if CheckConstraintDefsAllowValue(legacyDefs, "kind", "audio") {
		t.Fatalf("legacy meeting_attachments CHECK must report audio=false")
	}
	if !CheckConstraintDefsAllowValue(legacyDefs, "kind", "document") {
		t.Fatalf("legacy meeting_attachments CHECK must report document=true")
	}

	freshDefs := []string{
		"CHECK ((kind = ANY (ARRAY['document'::text, 'transcript'::text, 'slides'::text, 'notes'::text, 'audio'::text])))",
	}
	if !CheckConstraintDefsAllowValue(freshDefs, "kind", "audio") {
		t.Fatalf("fresh meeting_attachments CHECK must report audio=true")
	}
}

func TestStaticAssetCSPAllowsBlobMediaWithoutWeakeningIsolation(t *testing.T) {
	for _, want := range []string{
		"default-src 'self'",
		"script-src 'self'",
		"media-src 'self' blob:",
		"connect-src 'none'",
		"object-src 'none'",
		"sandbox allow-scripts allow-forms",
	} {
		if !strings.Contains(StaticAssetCSP, want) {
			t.Fatalf("StaticAssetCSP missing %q: %s", want, StaticAssetCSP)
		}
	}
	for _, forbidden := range []string{"unsafe-eval", "http:", "https:"} {
		if strings.Contains(StaticAssetCSP, forbidden) {
			t.Fatalf("StaticAssetCSP must not contain %q: %s", forbidden, StaticAssetCSP)
		}
	}
}
