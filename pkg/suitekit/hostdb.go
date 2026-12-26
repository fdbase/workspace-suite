package suitekit

import (
	"context"
	"errors"
	"strings"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/appkit"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

// HostDBPool wraps extsdk/appkit.DBClient to provide fail-closed, tenant-scoped SQL access
// over Wire v2 UDS (`host.db.{query,exec,tx_batch}`) backed by the host's managed AppPlanePool.
// Unlike TenantPool (direct PG17 MaxConns=3), HostDBPool carries zero database credentials
// and delegates role_app_<slug>, search_path, and FORCE RLS session scoping to the host kernel.
type HostDBPool struct {
	wire       *wireclient.Client
	client     *appkit.DBClient
	schemaName string
}

// NewHostDBPool constructs a fail-closed HostDBPool bound to schemaName and backed by wire.
func NewHostDBPool(wire *wireclient.Client, schemaName, runToken string) (*HostDBPool, error) {
	if wire == nil {
		return nil, errors.New("suitekit: host-db requires non-nil wireclient.Client")
	}
	if err := ValidateAppSchemaName(schemaName); err != nil {
		return nil, err
	}
	return &HostDBPool{
		wire:       wire,
		client:     appkit.NewDBClient(wire, strings.TrimSpace(runToken)),
		schemaName: schemaName,
	}, nil
}

// DBClient returns the underlying extsdk/appkit.DBClient.
func (p *HostDBPool) DBClient() *appkit.DBClient {
	if p == nil {
		return nil
	}
	return p.client
}

// SchemaName returns the isolated app_workspace_<slug> schema name associated with this pool.
func (p *HostDBPool) SchemaName() string {
	if p == nil {
		return ""
	}
	return p.schemaName
}

// StorageMode reports StorageModeHostDB.
func (p *HostDBPool) StorageMode() StorageMode {
	return StorageModeHostDB
}

func (p *HostDBPool) resolveScope(ctx context.Context) (appkit.TenantScope, error) {
	if p == nil || p.client == nil {
		return appkit.TenantScope{}, errors.New("suitekit: host-db pool is nil")
	}
	orgID, spaceID, ok := TenantFromContext(ctx)
	if !ok || strings.TrimSpace(orgID) == "" {
		return appkit.TenantScope{}, ErrMissingTenantOrgID
	}
	scope := appkit.TenantScope{
		OrgID:   strings.TrimSpace(orgID),
		SpaceID: strings.TrimSpace(spaceID),
	}
	if err := scope.Validate(); err != nil {
		return appkit.TenantScope{}, ErrMissingTenantOrgID
	}
	return scope, nil
}

// Ping verifies host-db readiness. When ctx carries a tenant org_id, it executes a lightweight
// `SELECT 1` probe via host.db.query; otherwise it checks that the Wire v2 session is ready.
func (p *HostDBPool) Ping(ctx context.Context) error {
	if p == nil || p.client == nil || p.wire == nil {
		return errors.New("suitekit: host-db pool is nil")
	}
	if orgID, _, ok := TenantFromContext(ctx); ok && strings.TrimSpace(orgID) != "" {
		_, err := p.Query(ctx, "SELECT 1")
		return err
	}
	select {
	case <-p.wire.Ready():
		return nil
	default:
		return wireclient.ErrNotConnected
	}
}

// Query executes a read query via Wire v2 `host.db.query`, failing closed with ErrMissingTenantOrgID
// when ctx does not carry an authoritative tenant org_id.
func (p *HostDBPool) Query(ctx context.Context, sqlText string, args ...any) (*extsdk.WireHostDBQueryResult, error) {
	scope, err := p.resolveScope(ctx)
	if err != nil {
		return nil, err
	}
	return p.client.Query(ctx, scope, sqlText, args...)
}

// HostDBQueryInto executes a fail-closed tenant-scoped `host.db.query` and decodes rows into []T.
func HostDBQueryInto[T any](ctx context.Context, p *HostDBPool, sqlText string, args ...any) ([]T, error) {
	scope, err := p.resolveScope(ctx)
	if err != nil {
		return nil, err
	}
	return appkit.QueryInto[T](ctx, p.client, scope, sqlText, args...)
}

// Exec executes a parameterized DML statement via Wire v2 `host.db.exec`, failing closed when
// ctx lacks a tenant org_id.
func (p *HostDBPool) Exec(ctx context.Context, sqlText string, args ...any) (int64, error) {
	scope, err := p.resolveScope(ctx)
	if err != nil {
		return 0, err
	}
	return p.client.Exec(ctx, scope, sqlText, args...)
}

// TxBatch executes multiple statements atomically via Wire v2 `host.db.tx_batch`, failing closed
// when ctx lacks a tenant org_id.
func (p *HostDBPool) TxBatch(ctx context.Context, stmts []extsdk.WireHostDBTxStatement) (*extsdk.WireHostDBTxBatchResult, error) {
	scope, err := p.resolveScope(ctx)
	if err != nil {
		return nil, err
	}
	return p.client.TxBatch(ctx, scope, stmts)
}

// WithTenantScope attaches a validated (orgID, spaceID) tenant scope to ctx and invokes fn.
// Fails closed with ErrMissingTenantOrgID when orgID is blank.
func (p *HostDBPool) WithTenantScope(ctx context.Context, orgID, spaceID string, fn func(context.Context, *HostDBPool) error) error {
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		return ErrMissingTenantOrgID
	}
	if p == nil || p.client == nil {
		return errors.New("suitekit: host-db pool is nil")
	}
	return fn(WithTenantContext(ctx, orgID, spaceID), p)
}
