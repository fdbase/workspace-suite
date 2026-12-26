package suitekit

import (
	"context"
	"encoding/json"
	"flag"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/fdbase/server/pkg/extsdk/wireclient"
)

func TestResolveRuntimeTier2SupervisorEnv(t *testing.T) {
	env := map[string]string{
		EnvPluginDatabaseURL: "postgres://role_app_workspace_calendar:pw@127.0.0.1:5435/fdbase?search_path=app_workspace_calendar",
		EnvDatabaseURL:       "postgres://ambient_should_not_win@127.0.0.1:5435/fdbase",
		EnvWireSocket:        "/var/run/fdbase/wire.sock",
		EnvWireEndpoint:      "/var/run/fdbase/wire.sock",
		EnvWireTransport:     "unix_socket",
		EnvPluginToken:       "fdb_scoped_tok_1234",
	}
	lookup := func(k string) string { return env[k] }

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	rf := registerRuntimeFlagsWithEnv(fs, string(extsdk.TransportUnixSocket), "app_workspace_calendar", lookup)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	cfg, err := rf.resolveWithEnv(lookup)
	if err != nil {
		t.Fatalf("resolve runtime: %v", err)
	}
	if cfg.DatabaseURL != env[EnvPluginDatabaseURL] || cfg.DatabaseSource != EnvPluginDatabaseURL {
		t.Fatalf("expected FDBASE_PLUGIN_DATABASE_URL to win, got url=%q source=%q", cfg.DatabaseURL, cfg.DatabaseSource)
	}
	if cfg.UseMemoryStore {
		t.Fatalf("expected PGStore mode, got UseMemoryStore=true")
	}
	if cfg.Transport != string(extsdk.TransportUnixSocket) {
		t.Fatalf("expected unix_socket transport, got %q", cfg.Transport)
	}
	if cfg.SocketPath != "/var/run/fdbase/wire.sock" {
		t.Fatalf("expected socket path /var/run/fdbase/wire.sock, got %q", cfg.SocketPath)
	}
	if cfg.Endpoint != "" {
		t.Fatalf("expected empty manifest-safe endpoint for bare UDS socket path, got %q", cfg.Endpoint)
	}
	if cfg.Token != "fdb_scoped_tok_1234" {
		t.Fatalf("unexpected token %q", cfg.Token)
	}
}

func TestResolveRuntimeDatabaseFallbackAndFailFast(t *testing.T) {
	// 1. Fails fast when neither DSN nor --memory is set
	_, err := ResolveRuntime(ResolveRuntimeInput{
		DefaultTransport: string(extsdk.TransportUnixSocket),
		Getenv:           func(string) string { return "" },
	})
	if err == nil || !strings.Contains(err.Error(), "FDBASE_PLUGIN_DATABASE_URL") {
		t.Fatalf("expected fail-fast error when DSN absent without --memory, got %v", err)
	}

	// 2. Explicit --memory allows ephemeral mode cleanly
	memCfg, err := ResolveRuntime(ResolveRuntimeInput{
		FlagMemory:       true,
		FlagMemorySet:    true,
		DefaultTransport: string(extsdk.TransportUnixSocket),
		Getenv:           func(string) string { return "" },
	})
	if err != nil || !memCfg.UseMemoryStore || memCfg.DatabaseSource != "memory" {
		t.Fatalf("expected --memory mode, got cfg=%+v err=%v", memCfg, err)
	}

	// 3. Combining --memory with explicit --database-url fails closed
	if _, err := ResolveRuntime(ResolveRuntimeInput{
		FlagMemory:         true,
		FlagMemorySet:      true,
		FlagDatabaseURL:    "postgres://x@localhost/db",
		FlagDatabaseURLSet: true,
		Getenv:             func(string) string { return "" },
	}); err == nil {
		t.Fatalf("expected error when combining --memory with explicit --database-url")
	}

	// 4. Container fallback to DATABASE_URL when FDBASE_PLUGIN_DATABASE_URL is absent
	envContainer := map[string]string{
		EnvDatabaseURL:   "postgres://container@pg:5432/fdbase",
		EnvWireEndpoint:  "ws://fdbase:8080/api/v1/ext/wire/ws",
		EnvWireTransport: "reverse_ws",
	}
	cCfg, err := ResolveRuntime(ResolveRuntimeInput{
		DefaultTransport: string(extsdk.TransportUnixSocket),
		Getenv:           func(k string) string { return envContainer[k] },
	})
	if err != nil {
		t.Fatalf("container fallback resolve: %v", err)
	}
	if cCfg.DatabaseURL != envContainer[EnvDatabaseURL] || cCfg.DatabaseSource != EnvDatabaseURL {
		t.Fatalf("expected DATABASE_URL fallback, got %+v", cCfg)
	}
	if cCfg.Transport != string(extsdk.TransportReverseWS) || cCfg.Endpoint != envContainer[EnvWireEndpoint] {
		t.Fatalf("expected reverse_ws endpoint, got %+v", cCfg)
	}

	// 5. Explicit CLI --database-url overrides FDBASE_PLUGIN_DATABASE_URL
	fs := flag.NewFlagSet("override", flag.ContinueOnError)
	envOverride := map[string]string{
		EnvPluginDatabaseURL: "postgres://env@pg:5432/fdbase",
		EnvWireURL:           "wss://control.example.com/api/v1/ext/wire/ws",
	}
	lookup := func(k string) string { return envOverride[k] }
	rf := registerRuntimeFlagsWithEnv(fs, string(extsdk.TransportUnixSocket), "app_workspace_projects", lookup)
	if err := fs.Parse([]string{"-database-url", "postgres://cli@pg:5432/fdbase"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	oCfg, err := rf.resolveWithEnv(lookup)
	if err != nil {
		t.Fatalf("resolve override: %v", err)
	}
	if oCfg.DatabaseURL != "postgres://cli@pg:5432/fdbase" || oCfg.DatabaseSource != "flag" {
		t.Fatalf("expected CLI --database-url override, got %+v", oCfg)
	}
	if oCfg.Transport != string(extsdk.TransportReverseWS) || oCfg.Endpoint != envOverride[EnvWireURL] {
		t.Fatalf("expected reverse_ws inferred from FDBASE_WIRE_URL, got %+v", oCfg)
	}

	// 6. Healthcheck probe skips DSN requirement
	probeCfg, err := ResolveRuntime(ResolveRuntimeInput{
		HealthProbeURL: "http://127.0.0.1:18101/healthz",
		Getenv:         func(string) string { return "" },
	})
	if err != nil || probeCfg.HealthProbeURL != "http://127.0.0.1:18101/healthz" {
		t.Fatalf("expected health probe to bypass DSN check, got cfg=%+v err=%v", probeCfg, err)
	}

	// 7. L2-02 FDBASE_APP_SCHEMA_DSN takes precedence over FDBASE_PLUGIN_DATABASE_URL and FDBASE_GATEWAY_URL derives reverse_ws endpoint
	envL2 := map[string]string{
		EnvAppSchemaDSN:      "postgres://role_l2@pg:5432/fdbase",
		EnvPluginDatabaseURL: "postgres://role_t2@pg:5432/fdbase",
		EnvDatabaseURL:       "postgres://fallback@pg:5432/fdbase",
		EnvGatewayURL:        "http://fdbase:8080",
	}
	l2Cfg, err := ResolveRuntime(ResolveRuntimeInput{
		DefaultTransport: string(extsdk.TransportUnixSocket),
		Getenv:           func(k string) string { return envL2[k] },
	})
	if err != nil {
		t.Fatalf("resolve L2 env: %v", err)
	}
	if l2Cfg.DatabaseURL != envL2[EnvAppSchemaDSN] || l2Cfg.DatabaseSource != EnvAppSchemaDSN {
		t.Fatalf("expected FDBASE_APP_SCHEMA_DSN to win, got %+v", l2Cfg)
	}
	if l2Cfg.Transport != string(extsdk.TransportReverseWS) || l2Cfg.Endpoint != "ws://fdbase:8080/api/v1/ext/wire/ws" {
		t.Fatalf("expected reverse_ws derived from FDBASE_GATEWAY_URL, got %+v", l2Cfg)
	}
}

func TestResolveRuntimeStorageModeHostDB(t *testing.T) {
	// 1. FDBASE_APP_STORAGE_MODE=host-db requires zero DATABASE_URL and ignores ambient DATABASE_URL.
	envHostDB := map[string]string{
		EnvAppStorageMode: "host-db",
		EnvDatabaseURL:    "postgres://should_be_ignored@pg:5432/fdbase",
		EnvWireSocket:     "/var/run/fdbase/wire.sock",
		EnvPluginToken:    "tok-hostdb",
	}
	cfg, err := ResolveRuntime(ResolveRuntimeInput{
		DefaultTransport: string(extsdk.TransportUnixSocket),
		Getenv:           func(k string) string { return envHostDB[k] },
	})
	if err != nil {
		t.Fatalf("resolve host-db env: %v", err)
	}
	if cfg.StorageMode != StorageModeHostDB || !cfg.IsHostDB() {
		t.Fatalf("expected StorageModeHostDB, got %+v", cfg)
	}
	if cfg.DatabaseURL != "" || cfg.DatabaseSource != "host-db" || cfg.UseMemoryStore {
		t.Fatalf("expected zero raw DSN in host-db mode, got %+v", cfg)
	}

	// 2. CLI --storage-mode=host-db via RegisterRuntimeFlags.
	fs := flag.NewFlagSet("hostdb-flag", flag.ContinueOnError)
	lookupEmpty := func(string) string { return "" }
	rf := registerRuntimeFlagsWithEnv(fs, string(extsdk.TransportUnixSocket), "app_workspace_calendar", lookupEmpty)
	if err := fs.Parse([]string{"-storage-mode", "host-db", "-socket", "/tmp/w.sock"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	flagCfg, err := rf.resolveWithEnv(lookupEmpty)
	if err != nil {
		t.Fatalf("resolve flag host-db: %v", err)
	}
	if !flagCfg.IsHostDB() || flagCfg.DatabaseSource != "host-db" || flagCfg.SocketPath != "/tmp/w.sock" {
		t.Fatalf("unexpected host-db flag config: %+v", flagCfg)
	}

	// 3. Reject conflicting --memory + --storage-mode=host-db and --database-url + --storage-mode=host-db.
	if _, err := ResolveRuntime(ResolveRuntimeInput{
		FlagMemory:         true,
		FlagMemorySet:      true,
		FlagStorageMode:    "host-db",
		FlagStorageModeSet: true,
		Getenv:             lookupEmpty,
	}); err == nil {
		t.Fatal("expected error when combining --memory with --storage-mode=host-db")
	}
	if _, err := ResolveRuntime(ResolveRuntimeInput{
		FlagStorageMode:    "host-db",
		FlagStorageModeSet: true,
		FlagDatabaseURL:    "postgres://x@localhost/db",
		FlagDatabaseURLSet: true,
		Getenv:             lookupEmpty,
	}); err == nil {
		t.Fatal("expected error when combining --storage-mode=host-db with explicit --database-url")
	}

	// 4. Reject unknown storage mode fail-closed.
	if _, err := ResolveRuntime(ResolveRuntimeInput{
		FlagStorageMode:    "sqlite-hack",
		FlagStorageModeSet: true,
		Getenv:             lookupEmpty,
	}); err == nil {
		t.Fatal("expected unknown storage mode to fail closed")
	}
}

func TestResolveRuntimeTransportInferenceAndManifestValidation(t *testing.T) {
	// Bare socket path in FDBASE_WIRE_ENDPOINT infers unix_socket and clears invalid non-URI manifest endpoint
	cfg, err := ResolveRuntime(ResolveRuntimeInput{
		FlagMemory: true,
		Getenv: func(k string) string {
			if k == EnvWireEndpoint {
				return "/tmp/fdbase-wire.sock"
			}
			return ""
		},
	})
	if err != nil {
		t.Fatalf("resolve bare socket endpoint: %v", err)
	}
	if cfg.Transport != string(extsdk.TransportUnixSocket) || cfg.SocketPath != "/tmp/fdbase-wire.sock" || cfg.Endpoint != "" {
		t.Fatalf("unexpected UDS resolution: %+v", cfg)
	}

	// Verify ApplyRuntimeOverrides produces a valid ManifestV2 for both unix_socket and reverse_ws
	base := &extsdk.ManifestV2{
		SchemaVersion: extsdk.SchemaVersionV2,
		ID:            "fdbase.test-sidecar",
		Slug:          "test-sidecar",
		Version:       "0.9.1",
		Name:          map[string]string{"en": "Test", "zh-CN": "测试"},
		Description:   map[string]string{"en": "Test", "zh-CN": "测试"},
		License:       "Apache-2.0",
		Runtime: extsdk.RuntimeSpec{
			Tier:        extsdk.TierSidecar,
			Transport:   extsdk.TransportUnixSocket,
			Healthcheck: "/healthz",
		},
		Provides: []string{"fdb.tool.provider"},
	}

	udsManifest := ApplyRuntimeOverrides(base, "", "", "unix_socket", "/tmp/bare.sock")
	if err := udsManifest.Validate(); err != nil {
		t.Fatalf("unix_socket manifest validation failed: %v", err)
	}
	if udsManifest.Runtime.Transport != extsdk.TransportUnixSocket || udsManifest.Runtime.Endpoint != "" {
		t.Fatalf("unexpected unix_socket manifest runtime: %+v", udsManifest.Runtime)
	}

	wsManifest := ApplyRuntimeOverrides(base, "", "", "reverse_ws", "ws://fdbase:8080/api/v1/ext/wire/ws")
	if err := wsManifest.Validate(); err != nil {
		t.Fatalf("reverse_ws manifest validation failed: %v", err)
	}
	if wsManifest.Runtime.Transport != extsdk.TransportReverseWS || wsManifest.Runtime.Endpoint != "ws://fdbase:8080/api/v1/ext/wire/ws" {
		t.Fatalf("unexpected reverse_ws manifest runtime: %+v", wsManifest.Runtime)
	}

	// Empty transport preserves manifest's default unix_socket transport
	preserved := ApplyRuntimeOverrides(base, "", "", "", "")
	if preserved.Runtime.Transport != extsdk.TransportUnixSocket {
		t.Fatalf("expected empty transport to preserve unix_socket, got %q", preserved.Runtime.Transport)
	}
}

func TestWireClientRealUnixSocketHandshake(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "ws-uds-*")
	if err != nil {
		t.Fatalf("create short unix socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "w.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer ln.Close()

	helloReceived := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tr := wireclient.NewUDSTransport(conn, 0, 5*time.Second)
		frame, err := tr.ReadFrame(context.Background())
		if err != nil {
			return
		}
		var req struct {
			ID     uint64 `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(frame, &req) == nil {
			helloReceived <- req.Method
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocol_version": wireclient.WireProtocolVersion,
					"session_id":       "uds-test-session",
				},
			})
			_ = tr.WriteFrame(context.Background(), resp)
		}
	}()

	tr, ep, sock := "", "", sockPath
	NormalizePluginTransport(&tr, &ep, &sock, extsdk.TransportUnixSocket)
	client := wireclient.New(wireclient.Config{
		Slug:       "workspace-uds-test",
		Version:    "0.9.1",
		Transport:  tr,
		Endpoint:   ep,
		SocketPath: sock,
		Token:      "uds-test-token",
		Reconnect:  false,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()

	select {
	case method := <-helloReceived:
		if method != wireclient.MethodPluginRegister {
			t.Fatalf("expected %s handshake frame over UDS, got %q", wireclient.MethodPluginRegister, method)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for plugin.register over unix_socket")
	}
	cancel()
	<-done
}
