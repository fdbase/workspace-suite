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
	schemaExists   bool
	existingTables map[string]bool
	executed       []string
	execErrFn      func(stmt string) error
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
`
	exec := &fakeAdoptedPGExec{
		schemaExists: true,
		existingTables: map[string]bool{
			"calendars":       true,
			"calendar_events": true,
		},
		execErrFn: func(stmt string) error {
			if strings.Contains(stmt, "CREATE INDEX") || strings.Contains(stmt, "CREATE UNIQUE INDEX") || strings.Contains(stmt, "ALTER TABLE") {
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
	for _, stmt := range exec.executed {
		if strings.Contains(stmt, "CREATE SCHEMA") {
			t.Fatalf("CREATE SCHEMA must be skipped when schema already exists")
		}
	}
	if len(exec.executed) != 4 {
		t.Fatalf("expected 4 statements executed (CREATE TABLE + 2 CREATE INDEX + ALTER TABLE), got %d", len(exec.executed))
	}
}

func TestApplyMigrationSQLFailsClosedOnMissingTableOrSyntaxError(t *testing.T) {
	// 1. 42501 on a non-existent table MUST fail closed.
	execMissing := &fakeAdoptedPGExec{
		schemaExists:   true,
		existingTables: map[string]bool{},
		execErrFn: func(stmt string) error {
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
