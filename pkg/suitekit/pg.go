package suitekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrMissingTenantOrgID is returned fail-closed whenever an RLS-scoped PostgreSQL query or
// transaction is attempted without a non-empty tenant org_id.
var ErrMissingTenantOrgID = errors.New("suitekit: tenant org_id is required for RLS-scoped PostgreSQL access")

type tenantContextKey struct{}

type tenantScope struct {
	orgID   string
	spaceID string
}

// WithTenantContext attaches the authoritative tenant org_id (and optional space_id) to ctx so
// TenantPool automatically scopes every transaction with PostgreSQL RLS session GUCs.
func WithTenantContext(ctx context.Context, orgID, spaceID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, tenantContextKey{}, tenantScope{
		orgID:   strings.TrimSpace(orgID),
		spaceID: strings.TrimSpace(spaceID),
	})
}

// WithTenantContextIfMissing attaches orgID/spaceID only when ctx does not already carry a non-empty org_id.
func WithTenantContextIfMissing(ctx context.Context, orgID, spaceID string) context.Context {
	if existingOrg, _, ok := TenantFromContext(ctx); ok && existingOrg != "" {
		return ctx
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return ctx
	}
	return WithTenantContext(ctx, orgID, spaceID)
}

// TenantFromContext extracts the tenant org_id and optional space_id attached to ctx.
func TenantFromContext(ctx context.Context) (orgID, spaceID string, ok bool) {
	if ctx == nil {
		return "", "", false
	}
	sc, ok := ctx.Value(tenantContextKey{}).(tenantScope)
	if !ok || sc.orgID == "" {
		return "", "", false
	}
	return sc.orgID, sc.spaceID, true
}

// ExtractOrgIDFromEvent returns the organization UUID/ID from a CloudEvent envelope or JSON payload.
func ExtractOrgIDFromEvent(evt *extsdk.DomainEvent) string {
	if evt == nil {
		return ""
	}
	if len(evt.Data) > 0 {
		var payload struct {
			OrgID string `json:"org_id"`
		}
		if json.Unmarshal(evt.Data, &payload) == nil {
			if id := strings.TrimSpace(payload.OrgID); id != "" {
				return id
			}
		}
	}
	return ""
}

const (
	// PGSQLStateInsufficientPrivilege is PostgreSQL SQLSTATE 42501 (insufficient_privilege / must be owner).
	PGSQLStateInsufficientPrivilege = "42501"
	// DefaultPGMaxConns bounds each workspace sidecar pool to 3 connections so 4+ plugins never exhaust PG17 max_connections=100.
	DefaultPGMaxConns int32 = 3
	// DefaultPGMinConns keeps idle workspace sidecar pools at zero resident PG connections.
	DefaultPGMinConns int32 = 0
	// DefaultMigrationVersion is the baseline ledger key recorded in <schema>.schema_migrations.
	DefaultMigrationVersion = "baseline"
)

var (
	validAppSchemaRe = regexp.MustCompile(`^app_workspace_[a-z][a-z0-9_]{0,47}$`)

	createIndexIFNERe       = regexp.MustCompile(`(?is)^CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?IF\s+NOT\s+EXISTS\s+\S+\s+ON\s+(?:ONLY\s+)?(?:([a-zA-Z0-9_"]+)\.)?([a-zA-Z0-9_"]+)`)
	createTableIFNERe       = regexp.MustCompile(`(?is)^CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS\s+(?:([a-zA-Z0-9_"]+)\.)?([a-zA-Z0-9_"]+)`)
	alterTableAddColRe      = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(?:([a-zA-Z0-9_"]+)\.)?([a-zA-Z0-9_"]+)\s+ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-zA-Z0-9_"]+)`)
	alterTableExtraAddColRe = regexp.MustCompile(`(?is),\s*ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-zA-Z0-9_"]+)`)
	alterTableRLSRe         = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(?:([a-zA-Z0-9_"]+)\.)?([a-zA-Z0-9_"]+)\s+(?:ENABLE|FORCE)\s+ROW\s+LEVEL\s+SECURITY\b`)
	dropOrCreatePolRe       = regexp.MustCompile(`(?is)^(?:DROP\s+POLICY\s+IF\s+EXISTS|CREATE\s+POLICY)\s+\S+\s+ON\s+(?:([a-zA-Z0-9_"]+)\.)?([a-zA-Z0-9_"]+)`)
)

// PGMigrationExecutor is the minimal pgx surface needed to apply idempotent schema migrations.
type PGMigrationExecutor interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// SchemaColumns maps lowercase table_name -> lowercase column_name -> exists for an app_workspace_* schema.
type SchemaColumns map[string]map[string]bool

// Has reports whether table.column exists in the inspected schema.
func (sc SchemaColumns) Has(table, column string) bool {
	if sc == nil {
		return false
	}
	cols := sc[strings.ToLower(strings.TrimSpace(table))]
	if cols == nil {
		return false
	}
	return cols[strings.ToLower(strings.TrimSpace(column))]
}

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
	// Bound per-sidecar pool size (default MaxConns=3, MinConns=0) unless explicitly set in DSN.
	if !strings.Contains(strings.ToLower(dsn), "pool_max_conns") {
		maxConns := DefaultPGMaxConns
		if rawMax := strings.TrimSpace(os.Getenv("FDBASE_PLUGIN_DB_MAX_CONNS")); rawMax != "" {
			if parsed, convErr := strconv.Atoi(rawMax); convErr == nil && parsed >= 1 && parsed <= 32 {
				maxConns = int32(parsed)
			}
		}
		cfg.MaxConns = maxConns
	}
	if !strings.Contains(strings.ToLower(dsn), "pool_min_conns") {
		cfg.MinConns = DefaultPGMinConns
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

// IsPGInsufficientPrivilege reports whether err wraps a PostgreSQL SQLSTATE 42501 error
// (e.g. "must be owner of table" when a least-privilege role runs CREATE INDEX IF NOT EXISTS
// against a table adopted via migrate-adopt-external).
func IsPGInsufficientPrivilege(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == PGSQLStateInsufficientPrivilege
}

// SplitSQLStatements splits a multi-statement PostgreSQL script into trimmed executable statements,
// respecting single-quoted strings, double-quoted identifiers, dollar-quoted blocks, and SQL comments.
func SplitSQLStatements(sql string) []string {
	var out []string
	var cur strings.Builder

	inSingle := false
	inDouble := false
	inLineComment := false
	inBlockComment := false
	dollarTag := ""

	flush := func() {
		stmt := strings.TrimSpace(cur.String())
		cur.Reset()
		if stripLeadingSQLComments(stmt) != "" {
			out = append(out, stmt)
		}
	}

	n := len(sql)
	for i := 0; i < n; i++ {
		ch := sql[i]

		if inLineComment {
			cur.WriteByte(ch)
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			cur.WriteByte(ch)
			if ch == '*' && i+1 < n && sql[i+1] == '/' {
				cur.WriteByte('/')
				i++
				inBlockComment = false
			}
			continue
		}
		if dollarTag != "" {
			if strings.HasPrefix(sql[i:], dollarTag) {
				cur.WriteString(dollarTag)
				i += len(dollarTag) - 1
				dollarTag = ""
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if inSingle {
			cur.WriteByte(ch)
			if ch == '\'' {
				if i+1 < n && sql[i+1] == '\'' {
					cur.WriteByte('\'')
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			cur.WriteByte(ch)
			if ch == '"' {
				if i+1 < n && sql[i+1] == '"' {
					cur.WriteByte('"')
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}

		// Outside quoted/comment states.
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			inLineComment = true
			cur.WriteString("--")
			i++
			continue
		}
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			inBlockComment = true
			cur.WriteString("/*")
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '$' {
			if tag, ok := matchDollarQuoteTag(sql[i:]); ok {
				dollarTag = tag
				cur.WriteString(tag)
				i += len(tag) - 1
				continue
			}
		}
		if ch == ';' {
			flush()
			continue
		}
		cur.WriteByte(ch)
	}
	flush()
	return out
}

func matchDollarQuoteTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1], true
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return "", false
		}
	}
	return "", false
}

func stripLeadingSQLComments(stmt string) string {
	s := stmt
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "--") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = s[idx+1:]
				continue
			}
			return ""
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s[2:], "*/"); idx >= 0 {
				s = s[2+idx+2:]
				continue
			}
			return ""
		}
		return s
	}
}

func isCreateSchemaStatement(stmt, schemaName string) bool {
	core := stripLeadingSQLComments(stmt)
	re := regexp.MustCompile(`(?is)^CREATE\s+SCHEMA\s+IF\s+NOT\s+EXISTS\s+` + regexp.QuoteMeta(schemaName) + `$`)
	return re.MatchString(strings.TrimSuffix(strings.TrimSpace(core), ";"))
}

func hasOptionalAdoptedColumnsDirective(stmt string) bool {
	s := strings.TrimSpace(stmt)
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "--") {
			line := s
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				line = s[:idx]
				s = s[idx+1:]
			} else {
				s = ""
			}
			if strings.Contains(strings.ToLower(line), "fdbase:optional-adopted-columns") {
				return true
			}
			continue
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s[2:], "*/"); idx >= 0 {
				block := s[2 : 2+idx]
				if strings.Contains(strings.ToLower(block), "fdbase:optional-adopted-columns") {
					return true
				}
				s = s[2+idx+2:]
				continue
			}
			return false
		}
		return false
	}
}

func parseAdoptedSafeAddColumnTargets(stmt, defaultSchema string) (schema string, table string, columns []string, ok bool) {
	core := stripLeadingSQLComments(stmt)
	m := alterTableAddColRe.FindStringSubmatch(core)
	if len(m) != 4 {
		return "", "", nil, false
	}
	sch := strings.Trim(m[1], `"`)
	if sch == "" {
		sch = defaultSchema
	}
	cols := []string{strings.ToLower(strings.Trim(m[3], `"`))}
	for _, extra := range alterTableExtraAddColRe.FindAllStringSubmatch(core[len(m[0]):], -1) {
		if len(extra) == 2 {
			cols = append(cols, strings.ToLower(strings.Trim(extra[1], `"`)))
		}
	}
	return strings.ToLower(sch), strings.ToLower(strings.Trim(m[2], `"`)), cols, true
}

func parseAdoptedSafeDDLTargetTable(stmt, defaultSchema string) (schema string, table string, ok bool) {
	core := stripLeadingSQLComments(stmt)
	if m := createIndexIFNERe.FindStringSubmatch(core); len(m) == 3 {
		sch := strings.Trim(m[1], `"`)
		if sch == "" {
			sch = defaultSchema
		}
		return strings.ToLower(sch), strings.ToLower(strings.Trim(m[2], `"`)), true
	}
	if m := createTableIFNERe.FindStringSubmatch(core); len(m) == 3 {
		sch := strings.Trim(m[1], `"`)
		if sch == "" {
			sch = defaultSchema
		}
		return strings.ToLower(sch), strings.ToLower(strings.Trim(m[2], `"`)), true
	}
	if m := alterTableRLSRe.FindStringSubmatch(core); len(m) == 3 {
		sch := strings.Trim(m[1], `"`)
		if sch == "" {
			sch = defaultSchema
		}
		return strings.ToLower(sch), strings.ToLower(strings.Trim(m[2], `"`)), true
	}
	if m := dropOrCreatePolRe.FindStringSubmatch(core); len(m) == 3 {
		sch := strings.Trim(m[1], `"`)
		if sch == "" {
			sch = defaultSchema
		}
		return strings.ToLower(sch), strings.ToLower(strings.Trim(m[2], `"`)), true
	}
	return "", "", false
}

// MigrationChecksum returns the deterministic lowercase SHA-256 hex digest of initSQL.
func MigrationChecksum(initSQL string) string {
	sum := sha256.Sum256([]byte(initSQL))
	return hex.EncodeToString(sum[:])
}

// ApplyMigrationSQL executes initSQL statement-by-statement in schemaName under a schema-scoped
// PostgreSQL advisory lock and records the applied checksum in <schemaName>.schema_migrations.
// It safely skips:
//   - redundant DDL when the exact migration checksum is already recorded in schema_migrations,
//   - CREATE SCHEMA IF NOT EXISTS <schemaName> when the schema is already provisioned, and
//   - non-owner DDL (SQLSTATE 42501) on CREATE [UNIQUE] INDEX / CREATE TABLE / ALTER TABLE / POLICY
//     statements when the target table already exists in schemaName (migrate-adopt-external).
//
// Any other error or permission failure against a non-existent table fails closed.
func ApplyMigrationSQL(ctx context.Context, exec PGMigrationExecutor, schemaName, initSQL string) error {
	if strings.TrimSpace(initSQL) == "" {
		return nil
	}
	if err := ValidateAppSchemaName(schemaName); err != nil {
		return err
	}

	// Serialize concurrent startup migrations for this isolated schema across replicas.
	if _, err := exec.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, schemaName); err != nil {
		return fmt.Errorf("acquire migration advisory lock (%s): %w", schemaName, err)
	}
	defer func() {
		_, _ = exec.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext($1))`, schemaName)
	}()

	var schemaExists bool
	_ = exec.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = $1)`,
		schemaName,
	).Scan(&schemaExists)

	schemaIdent := pgx.Identifier{schemaName}.Sanitize()
	checksum := MigrationChecksum(initSQL)
	ledgerAvailable := false

	// Ensure schema exists before attempting to create schema_migrations when starting fresh.
	if !schemaExists {
		if _, err := exec.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+schemaIdent); err != nil {
			if !IsPGInsufficientPrivilege(err) {
				return fmt.Errorf("create isolated schema (%s): %w", schemaName, err)
			}
		} else {
			schemaExists = true
		}
	}

	ledgerDDL := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.schema_migrations (
    version    TEXT PRIMARY KEY,
    checksum   TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`, schemaIdent)
	if _, err := exec.Exec(ctx, ledgerDDL); err == nil {
		ledgerAvailable = true
	} else if !IsPGInsufficientPrivilege(err) {
		return fmt.Errorf("ensure schema_migrations ledger (%s): %w", schemaName, err)
	}

	if ledgerAvailable {
		var alreadyApplied bool
		qErr := exec.QueryRow(ctx,
			fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s.schema_migrations WHERE version = $1 AND checksum = $2)`, schemaIdent),
			DefaultMigrationVersion,
			checksum,
		).Scan(&alreadyApplied)
		if qErr == nil && alreadyApplied {
			return nil
		}
	}

	stmts := SplitSQLStatements(initSQL)
	for _, stmt := range stmts {
		if schemaExists && isCreateSchemaStatement(stmt, schemaName) {
			continue
		}
		if _, err := exec.Exec(ctx, stmt); err != nil {
			if IsPGInsufficientPrivilege(err) {
				if isCreateSchemaStatement(stmt, schemaName) && schemaExists {
					continue
				}
				if targetSchema, targetTable, targetCols, ok := parseAdoptedSafeAddColumnTargets(stmt, schemaName); ok && targetSchema == strings.ToLower(schemaName) {
					allColsExist := len(targetCols) > 0
					for _, targetCol := range targetCols {
						var colExists bool
						qErr := exec.QueryRow(ctx,
							`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 AND column_name = $3)`,
							targetSchema, targetTable, targetCol,
						).Scan(&colExists)
						if qErr != nil || !colExists {
							allColsExist = false
							break
						}
					}
					if allColsExist {
						continue
					}
					if hasOptionalAdoptedColumnsDirective(stmt) {
						var tableExists bool
						qErr := exec.QueryRow(ctx,
							`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2)`,
							targetSchema, targetTable,
						).Scan(&tableExists)
						if qErr == nil && tableExists {
							continue
						}
					}
				} else if targetSchema, targetTable, ok := parseAdoptedSafeDDLTargetTable(stmt, schemaName); ok && targetSchema == strings.ToLower(schemaName) {
					var tableExists bool
					qErr := exec.QueryRow(ctx,
						`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2)`,
						targetSchema, targetTable,
					).Scan(&tableExists)
					if qErr == nil && tableExists {
						continue
					}
				}
			}
			return fmt.Errorf("apply isolated schema migration (%s): %w", schemaName, err)
		}
	}

	if ledgerAvailable {
		upsertSQL := fmt.Sprintf(`INSERT INTO %s.schema_migrations (version, checksum, applied_at)
VALUES ($1, $2, now())
ON CONFLICT (version) DO UPDATE SET checksum = EXCLUDED.checksum, applied_at = EXCLUDED.applied_at`, schemaIdent)
		if _, err := exec.Exec(ctx, upsertSQL, DefaultMigrationVersion, checksum); err != nil && !IsPGInsufficientPrivilege(err) {
			return fmt.Errorf("record schema_migrations ledger (%s): %w", schemaName, err)
		}
	}
	return nil
}

// WithTenantTx runs fn inside a transaction with transaction-local fdbase.org_id and fdbase.space_id
// settings populated so PostgreSQL FORCE ROW LEVEL SECURITY policies strictly isolate tenant rows.
// Fails closed with ErrMissingTenantOrgID if orgID is blank.
func WithTenantTx(ctx context.Context, pool *pgxpool.Pool, orgID, spaceID string, fn func(pgx.Tx) error) error {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return ErrMissingTenantOrgID
	}
	if pool == nil {
		return errors.New("pg pool is nil")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tenant tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx,
		`SELECT set_config('fdbase.org_id', $1, true), set_config('fdbase.space_id', $2, true)`,
		orgID,
		strings.TrimSpace(spaceID),
	); err != nil {
		return fmt.Errorf("set tenant rls context: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TenantPool wraps a *pgxpool.Pool so every Exec, Query, QueryRow, Begin, and BeginTx call
// enforces fail-closed tenant RLS context via transaction-local set_config('fdbase.org_id', ...)
// and optional set_config('fdbase.space_id', ...).
type TenantPool struct {
	pool *pgxpool.Pool
}

// NewTenantPool wraps pool in a fail-closed RLS-enforcing TenantPool.
func NewTenantPool(pool *pgxpool.Pool) *TenantPool {
	return &TenantPool{pool: pool}
}

// RawPool returns the underlying *pgxpool.Pool for non-tenant infrastructure operations
// (e.g. LISTEN/NOTIFY or catalog introspection).
func (tp *TenantPool) RawPool() *pgxpool.Pool {
	if tp == nil {
		return nil
	}
	return tp.pool
}

// Ping verifies database connectivity.
func (tp *TenantPool) Ping(ctx context.Context) error {
	if tp == nil || tp.pool == nil {
		return errors.New("pg pool is nil")
	}
	return tp.pool.Ping(ctx)
}

// Close closes the underlying connection pool.
func (tp *TenantPool) Close() {
	if tp != nil && tp.pool != nil {
		tp.pool.Close()
	}
}

// WithTenantTx delegates to suitekit.WithTenantTx on the underlying pool.
func (tp *TenantPool) WithTenantTx(ctx context.Context, orgID, spaceID string, fn func(pgx.Tx) error) error {
	if tp == nil || tp.pool == nil {
		return errors.New("pg pool is nil")
	}
	return WithTenantTx(ctx, tp.pool, orgID, spaceID, fn)
}

func (tp *TenantPool) resolveScope(ctx context.Context) (string, string, error) {
	orgID, spaceID, ok := TenantFromContext(ctx)
	if !ok || orgID == "" {
		return "", "", ErrMissingTenantOrgID
	}
	if tp == nil || tp.pool == nil {
		return "", "", errors.New("pg pool is nil")
	}
	return orgID, spaceID, nil
}

// Begin opens a transaction with transaction-local fdbase.org_id / fdbase.space_id GUCs set.
func (tp *TenantPool) Begin(ctx context.Context) (pgx.Tx, error) {
	return tp.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx opens a transaction with txOptions and transaction-local fdbase.org_id / fdbase.space_id GUCs set.
func (tp *TenantPool) BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error) {
	orgID, spaceID, err := tp.resolveScope(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := tp.pool.BeginTx(ctx, txOptions)
	if err != nil {
		return nil, fmt.Errorf("begin tenant tx: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`SELECT set_config('fdbase.org_id', $1, true), set_config('fdbase.space_id', $2, true)`,
		orgID,
		spaceID,
	); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("set tenant rls context: %w", err)
	}
	return tx, nil
}

// Exec executes a statement inside a fail-closed tenant RLS transaction via WithTenantTx.
func (tp *TenantPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	orgID, spaceID, err := tp.resolveScope(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	var tag pgconn.CommandTag
	err = WithTenantTx(ctx, tp.pool, orgID, spaceID, func(tx pgx.Tx) error {
		var execErr error
		tag, execErr = tx.Exec(ctx, sql, args...)
		return execErr
	})
	return tag, err
}

// Query executes a query inside a fail-closed tenant RLS transaction; closing or exhausting the
// returned pgx.Rows deterministically commits/rolls back the transaction and releases the conn.
func (tp *TenantPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx, err := tp.Begin(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return &tenantRows{Rows: rows, ctx: ctx, tx: tx}, nil
}

// QueryRow executes a single-row query inside a fail-closed tenant RLS transaction; Scan commits
// or rolls back the transaction deterministically.
func (tp *TenantPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx, err := tp.Begin(ctx)
	if err != nil {
		return errRow{err: err}
	}
	return &tenantRow{
		row: tx.QueryRow(ctx, sql, args...),
		ctx: ctx,
		tx:  tx,
	}
}

type errRow struct{ err error }

func (r errRow) Scan(_ ...any) error { return r.err }

type tenantRow struct {
	row pgx.Row
	ctx context.Context
	tx  pgx.Tx
}

func (r *tenantRow) Scan(dest ...any) error {
	err := r.row.Scan(dest...)
	if err != nil {
		_ = r.tx.Rollback(context.WithoutCancel(r.ctx))
		return err
	}
	return r.tx.Commit(context.WithoutCancel(r.ctx))
}

type tenantRows struct {
	pgx.Rows
	ctx    context.Context
	tx     pgx.Tx
	closed bool
}

func (r *tenantRows) finish() {
	if r.closed {
		return
	}
	r.closed = true
	r.Rows.Close()
	if r.Rows.Err() != nil {
		_ = r.tx.Rollback(context.WithoutCancel(r.ctx))
		return
	}
	_ = r.tx.Commit(context.WithoutCancel(r.ctx))
}

func (r *tenantRows) Next() bool {
	if r.closed {
		return false
	}
	if r.Rows.Next() {
		return true
	}
	r.finish()
	return false
}

func (r *tenantRows) Close() {
	r.finish()
}

// InspectSchemaColumns queries information_schema.columns for all tables visible to the connected
// role in schemaName. Used by PGStore implementations to smoothly support both freshly migrated
// tables (with space_slug) and legacy tables adopted via fdbase migrate-adopt-external.
func InspectSchemaColumns(ctx context.Context, pool *pgxpool.Pool, schemaName string) (SchemaColumns, error) {
	if err := ValidateAppSchemaName(schemaName); err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx,
		`SELECT lower(table_name), lower(column_name) FROM information_schema.columns WHERE table_schema = $1`,
		schemaName,
	)
	if err != nil {
		return nil, fmt.Errorf("inspect schema columns (%s): %w", schemaName, err)
	}
	defer rows.Close()

	cols := make(SchemaColumns)
	for rows.Next() {
		var tbl, col string
		if err := rows.Scan(&tbl, &col); err != nil {
			return nil, fmt.Errorf("scan schema column (%s): %w", schemaName, err)
		}
		if cols[tbl] == nil {
			cols[tbl] = make(map[string]bool)
		}
		cols[tbl][col] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate schema columns (%s): %w", schemaName, err)
	}
	return cols, nil
}

// TableCheckConstraintAllows inspects pg_catalog.pg_constraint for CHECK constraints on
// schemaName.tableName mentioning columnName and reports whether value is allowed.
func TableCheckConstraintAllows(ctx context.Context, pool *pgxpool.Pool, schemaName, tableName, columnName, value string) (bool, error) {
	if err := ValidateAppSchemaName(schemaName); err != nil {
		return false, err
	}
	rows, err := pool.Query(ctx, `
SELECT pg_get_constraintdef(c.oid)
FROM pg_catalog.pg_constraint c
JOIN pg_catalog.pg_class cl ON cl.oid = c.conrelid
JOIN pg_catalog.pg_namespace n ON n.oid = cl.relnamespace
WHERE n.nspname = $1 AND cl.relname = $2 AND c.contype = 'c'`,
		schemaName, tableName,
	)
	if err != nil {
		return false, fmt.Errorf("inspect check constraints (%s.%s): %w", schemaName, tableName, err)
	}
	defer rows.Close()

	var defs []string
	for rows.Next() {
		var def string
		if err := rows.Scan(&def); err != nil {
			return false, err
		}
		defs = append(defs, def)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return CheckConstraintDefsAllowValue(defs, columnName, value), nil
}

// CheckConstraintDefsAllowValue evaluates PostgreSQL CHECK constraint definitions for columnName
// and returns false if any constraint restricting columnName omits the literal value.
func CheckConstraintDefsAllowValue(defs []string, columnName, value string) bool {
	col := strings.ToLower(strings.TrimSpace(columnName))
	val := strings.ToLower(strings.TrimSpace(value))
	if col == "" || val == "" {
		return true
	}
	colRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(col) + `\b`)
	quotedVal := "'" + val + "'"
	for _, def := range defs {
		low := strings.ToLower(def)
		if !colRe.MatchString(low) {
			continue
		}
		if !strings.Contains(low, quotedVal) {
			return false
		}
	}
	return true
}

// OpenPGPool creates a pgxpool.Pool pinned to search_path=<schemaName> and idempotently executes
// the plugin's isolated schema migration SQL (0001_init.sql), smoothly supporting both freshly
// created schemas and pre-provisioned / migrate-adopt-external schemas under least-privilege roles.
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
	// Pin migration advisory lock + DDL to a single pooled session connection.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("acquire migration conn (%s): %w", schemaName, err)
	}
	migErr := ApplyMigrationSQL(ctx, conn, schemaName, initSQL)
	conn.Release()
	if migErr != nil {
		pool.Close()
		return nil, migErr
	}
	return pool, nil
}
