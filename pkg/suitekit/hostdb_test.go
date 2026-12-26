package suitekit

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestHostDBPool_UDSRoundTripAndFailClosedTenantScope(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "ws-hostdb-*")
	if err != nil {
		t.Fatalf("create unix socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "hostdb.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer ln.Close()

	var (
		mu             sync.Mutex
		hostDBCalls    atomic.Int32
		seenQuery      extsdk.WireHostDBQueryParams
		seenExec       extsdk.WireHostDBExecParams
		seenTxBatch    extsdk.WireHostDBTxBatchParams
		seenRPCMethods []string
	)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tr := wireclient.NewUDSTransport(conn, 0, 5*time.Second)
		for {
			raw, err := tr.ReadFrame(context.Background())
			if err != nil {
				return
			}
			var f wireclient.Frame
			if err := json.Unmarshal(raw, &f); err != nil {
				return
			}
			resp := wireclient.Frame{
				JSONRPC: wireclient.JSONRPCVersion,
				ID:      f.ID,
			}
			switch f.Method {
			case wireclient.MethodPluginRegister:
				resp.Result = json.RawMessage(`{"accepted":true,"protocol_version":"2","plugin_slug":"workspace-calendar","session_id":"hostdb-uds-1"}`)
			case wireclient.MethodHostDBQuery:
				hostDBCalls.Add(1)
				var p extsdk.WireHostDBQueryParams
				_ = json.Unmarshal(f.Params, &p)
				mu.Lock()
				seenQuery = p
				seenRPCMethods = append(seenRPCMethods, f.Method)
				mu.Unlock()
				resp.Result = json.RawMessage(`{"columns":["id","title"],"rows":[{"id":"evt-1","title":"Launch Review"}]}`)
			case wireclient.MethodHostDBExec:
				hostDBCalls.Add(1)
				var p extsdk.WireHostDBExecParams
				_ = json.Unmarshal(f.Params, &p)
				mu.Lock()
				seenExec = p
				seenRPCMethods = append(seenRPCMethods, f.Method)
				mu.Unlock()
				resp.Result = json.RawMessage(`{"rows_affected":1}`)
			case wireclient.MethodHostDBTxBatch:
				hostDBCalls.Add(1)
				var p extsdk.WireHostDBTxBatchParams
				_ = json.Unmarshal(f.Params, &p)
				mu.Lock()
				seenTxBatch = p
				seenRPCMethods = append(seenRPCMethods, f.Method)
				mu.Unlock()
				resp.Result = json.RawMessage(`{"results":[{"rows_affected":1},{"rows_affected":2}]}`)
			default:
				resp.Result = json.RawMessage(`{}`)
			}
			out, _ := json.Marshal(resp)
			_ = tr.WriteFrame(context.Background(), out)
		}
	}()

	// Validation checks on constructor.
	if _, err := NewHostDBPool(nil, "app_workspace_calendar", "rt-1"); err == nil {
		t.Fatal("expected nil wireclient to be rejected")
	}
	wc := wireclient.New(wireclient.Config{
		Slug:              "workspace-calendar",
		Version:           "0.12.0",
		Transport:         string(extsdk.TransportUnixSocket),
		SocketPath:        sockPath,
		Token:             "hostdb-plugin-token",
		HeartbeatInterval: -1,
		DisableReconnect:  true,
	})
	if _, err := NewHostDBPool(wc, "public", "rt-1"); err == nil {
		t.Fatal("expected non-app_workspace_* schema name to be rejected")
	}

	pool, err := NewHostDBPool(wc, "app_workspace_calendar", "rt-hostdb-1")
	if err != nil {
		t.Fatalf("NewHostDBPool: %v", err)
	}
	if pool.SchemaName() != "app_workspace_calendar" || pool.StorageMode() != StorageModeHostDB || pool.DBClient() == nil {
		t.Fatalf("unexpected HostDBPool metadata: schema=%q mode=%q", pool.SchemaName(), pool.StorageMode())
	}

	// Before Wire UDS connects, Ping without tenant context reports ErrNotConnected.
	if err := pool.Ping(context.Background()); !errors.Is(err, wireclient.ErrNotConnected) {
		t.Fatalf("expected ErrNotConnected before connect, got %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- wc.Run(ctx) }()

	select {
	case <-wc.Ready():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for wireclient UDS handshake")
	}

	// 1. Fail-closed tenant scoping: missing org_id MUST fail with ErrMissingTenantOrgID
	//    and send ZERO host.db.* RPC frames to the host!
	if _, err := pool.Query(ctx, "SELECT id, title FROM events"); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID for Query without tenant ctx, got %v", err)
	}
	if _, err := HostDBQueryInto[map[string]any](ctx, pool, "SELECT id FROM events"); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID for HostDBQueryInto without tenant ctx, got %v", err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM events WHERE id=$1", "evt-1"); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID for Exec without tenant ctx, got %v", err)
	}
	if _, err := pool.TxBatch(ctx, []extsdk.WireHostDBTxStatement{{SQL: "INSERT INTO events VALUES ($1)", Args: []any{"evt-1"}}}); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID for TxBatch without tenant ctx, got %v", err)
	}
	if err := pool.WithTenantScope(ctx, "   ", "space-eng", func(context.Context, *HostDBPool) error { return nil }); !errors.Is(err, ErrMissingTenantOrgID) {
		t.Fatalf("expected ErrMissingTenantOrgID for blank org_id in WithTenantScope, got %v", err)
	}
	if calls := hostDBCalls.Load(); calls != 0 {
		t.Fatalf("fail-closed violation: expected 0 host.db.* wire calls without tenant scope, got %d", calls)
	}

	// 2. Ping over live UDS succeeds (both without tenant ctx via Ready check, and with tenant ctx via SELECT 1).
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("Ping(ready) failed: %v", err)
	}

	// 3. Tenant-scoped Query, HostDBQueryInto, Exec, and TxBatch round-trip cleanly over UDS.
	type eventRow struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	err = pool.WithTenantScope(ctx, "org-alpha", "space-eng", func(tctx context.Context, hdb *HostDBPool) error {
		rows, qErr := HostDBQueryInto[eventRow](tctx, hdb, "SELECT id, title FROM events WHERE space_id = $1", "space-eng")
		if qErr != nil {
			return qErr
		}
		if len(rows) != 1 || rows[0].ID != "evt-1" || rows[0].Title != "Launch Review" {
			t.Fatalf("unexpected QueryInto rows: %+v", rows)
		}

		affected, eErr := hdb.Exec(tctx, "UPDATE events SET title = $1 WHERE id = $2", "Updated Review", "evt-1")
		if eErr != nil {
			return eErr
		}
		if affected != 1 {
			t.Fatalf("expected 1 row affected, got %d", affected)
		}

		txRes, txErr := hdb.TxBatch(tctx, []extsdk.WireHostDBTxStatement{
			{SQL: "INSERT INTO events (id) VALUES ($1)", Args: []any{"evt-2"}},
			{SQL: "UPDATE calendars SET updated_at = now()"},
		})
		if txErr != nil {
			return txErr
		}
		if txRes == nil || len(txRes.Results) != 2 || txRes.Results[1].RowsAffected != 2 {
			t.Fatalf("unexpected TxBatch result: %+v", txRes)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTenantScope host.db.* round-trip failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if seenQuery.OrgID != "org-alpha" || seenQuery.SpaceID != "space-eng" || seenQuery.RunToken != "rt-hostdb-1" {
		t.Fatalf("unexpected host.db.query params: %+v", seenQuery)
	}
	if seenExec.OrgID != "org-alpha" || seenExec.SpaceID != "space-eng" || seenExec.RunToken != "rt-hostdb-1" {
		t.Fatalf("unexpected host.db.exec params: %+v", seenExec)
	}
	if seenTxBatch.OrgID != "org-alpha" || seenTxBatch.SpaceID != "space-eng" || len(seenTxBatch.Statements) != 2 {
		t.Fatalf("unexpected host.db.tx_batch params: %+v", seenTxBatch)
	}
	if len(seenRPCMethods) != 3 {
		t.Fatalf("expected 3 host.db.* RPCs, got %v", seenRPCMethods)
	}

	cancel()
	<-runDone
}
