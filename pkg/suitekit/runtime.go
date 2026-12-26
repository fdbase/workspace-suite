package suitekit

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	// DefaultWireEndpoint is the default local FDBase control plane Reverse WS URL.
	DefaultWireEndpoint = "ws://127.0.0.1:8080/api/v1/ext/wire/ws"

	// Canonical Tier-2 PluginProcessSupervisor & L2-02 environment variable keys.
	EnvAppSchemaDSN      = "FDBASE_APP_SCHEMA_DSN"
	EnvAppStorageMode    = "FDBASE_APP_STORAGE_MODE"
	EnvPluginDatabaseURL = "FDBASE_PLUGIN_DATABASE_URL"
	EnvDatabaseURL       = "DATABASE_URL"
	EnvPluginToken       = "FDBASE_PLUGIN_TOKEN"
	EnvWireTransport     = "FDBASE_WIRE_TRANSPORT"
	EnvWireURL           = "FDBASE_WIRE_URL"
	EnvWireEndpoint      = "FDBASE_WIRE_ENDPOINT"
	EnvGatewayURL        = "FDBASE_GATEWAY_URL"
	EnvWireSocket        = "FDBASE_WIRE_SOCKET"
	EnvWireHeartbeat     = "FDBASE_WIRE_HEARTBEAT"
	EnvHealthAddr        = "WORKSPACE_HEALTH_ADDR"
)

// StorageMode selects how a workspace-suite sidecar accesses its isolated schema.
type StorageMode string

const (
	// StorageModeDirectPG connects directly to PostgreSQL 17 using a bounded TenantPool (MaxConns=3).
	StorageModeDirectPG StorageMode = "direct-pg"
	// StorageModeHostDB routes tenant-scoped SQL over Wire v2 UDS (`host.db.{query,exec,tx_batch}`)
	// through the host's managed AppPlanePool with zero plugin DB credentials.
	StorageModeHostDB StorageMode = "host-db"
	// StorageModeMemory opts into an ephemeral in-memory store for tests or local previews.
	StorageModeMemory StorageMode = "memory"
)

// ParseStorageMode normalizes a CLI/environment storage mode selector.
func ParseStorageMode(raw string) (StorageMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "direct-pg", "direct_pg", "pg", "postgres":
		return StorageModeDirectPG, nil
	case "host-db", "host_db", "hostdb", "app-plane":
		return StorageModeHostDB, nil
	case "memory", "mem":
		return StorageModeMemory, nil
	default:
		return "", fmt.Errorf("unsupported storage mode %q (expected direct-pg, host-db, or memory)", raw)
	}
}

// RuntimeConfig holds the resolved CLI/environment runtime parameters for a workspace-suite sidecar.
type RuntimeConfig struct {
	HealthProbeURL    string
	Transport         string
	Endpoint          string
	SocketPath        string
	Token             string
	HeartbeatInterval time.Duration
	StorageMode       StorageMode
	DatabaseURL       string
	DatabaseSource    string // "flag" | "FDBASE_APP_SCHEMA_DSN" | "FDBASE_PLUGIN_DATABASE_URL" | "DATABASE_URL" | "host-db" | "memory"
	UseMemoryStore    bool
	HealthAddr        string
}

// IsHostDB reports whether the resolved storage mode uses the host AppPlanePool over Wire v2 host.db.*.
func (c RuntimeConfig) IsHostDB() bool {
	return c.StorageMode == StorageModeHostDB
}

// RuntimeFlags binds standard sidecar CLI flags onto a flag.FlagSet and resolves them
// against Tier-2 PluginProcessSupervisor and Tier-3 container environment variables.
type RuntimeFlags struct {
	fs               *flag.FlagSet
	defaultTransport string
	schemaName       string

	healthProbeURL string
	transport      string
	endpoint       string
	socket         string
	token          string
	heartbeat   time.Duration
	storageMode string
	databaseURL string
	memory      bool
	healthAddr  string
}

// RegisterRuntimeFlags registers standard workspace-suite sidecar flags on fs.
func RegisterRuntimeFlags(fs *flag.FlagSet, defaultTransport, schemaName string) *RuntimeFlags {
	if fs == nil {
		fs = flag.CommandLine
	}
	return registerRuntimeFlagsWithEnv(fs, defaultTransport, schemaName, os.Getenv)
}

func registerRuntimeFlagsWithEnv(fs *flag.FlagSet, defaultTransport, schemaName string, getenv func(string) string) *RuntimeFlags {
	if getenv == nil {
		getenv = os.Getenv
	}
	preview, _ := ResolveRuntime(ResolveRuntimeInput{
		DefaultTransport: defaultTransport,
		AllowEmptyDSN:    true,
		Getenv:           getenv,
	})
	f := &RuntimeFlags{
		fs:               fs,
		defaultTransport: defaultTransport,
		schemaName:       schemaName,
	}
	fs.StringVar(&f.healthProbeURL, "healthcheck-url", "", "optional one-shot HTTP GET probe URL for scratch container healthchecks")
	fs.StringVar(&f.transport, "transport", preview.Transport, "wire v2 transport: unix_socket | reverse_ws | streamable_http (env: FDBASE_WIRE_TRANSPORT)")
	fs.StringVar(&f.endpoint, "endpoint", preview.Endpoint, "host wire v2 endpoint (env: FDBASE_WIRE_URL, FDBASE_WIRE_ENDPOINT, FDBASE_GATEWAY_URL)")
	fs.StringVar(&f.socket, "socket", preview.SocketPath, "host Unix Domain Socket path (env: FDBASE_WIRE_SOCKET)")
	fs.StringVar(&f.token, "token", strings.TrimSpace(getenv(EnvPluginToken)), "X-FDBase-Plugin-Token bearer secret (env: FDBASE_PLUGIN_TOKEN)")
	fs.DurationVar(&f.heartbeat, "heartbeat", envDurationWithLookup(getenv, EnvWireHeartbeat, DefaultHeartbeatInterval), "plugin.health heartbeat interval (env: FDBASE_WIRE_HEARTBEAT)")
	fs.StringVar(&f.storageMode, "storage-mode", string(preview.StorageMode), "storage backend mode: direct-pg | host-db | memory (env: FDBASE_APP_STORAGE_MODE)")
	fs.StringVar(&f.databaseURL, "database-url", preview.DatabaseURL, fmt.Sprintf("PostgreSQL DSN for %s (env: FDBASE_APP_SCHEMA_DSN, FDBASE_PLUGIN_DATABASE_URL, DATABASE_URL)", schemaName))
	fs.BoolVar(&f.memory, "memory", false, "explicitly opt into ephemeral in-memory store when no PostgreSQL DSN is configured")
	fs.StringVar(&f.healthAddr, "health-addr", strings.TrimSpace(getenv(EnvHealthAddr)), "optional local HTTP address serving /healthz (env: WORKSPACE_HEALTH_ADDR)")
	return f
}

// Resolve computes the final RuntimeConfig after fs.Parse() has been called.
func (f *RuntimeFlags) Resolve() (RuntimeConfig, error) {
	return f.resolveWithEnv(os.Getenv)
}

func (f *RuntimeFlags) resolveWithEnv(getenv func(string) string) (RuntimeConfig, error) {
	in := ResolveRuntimeInput{
		HealthProbeURL:   f.healthProbeURL,
		Token:            f.token,
		Heartbeat:        f.heartbeat,
		HealthAddr:       f.healthAddr,
		DefaultTransport: f.defaultTransport,
		Getenv:           getenv,
	}
	f.fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "transport":
			in.FlagTransport = f.transport
			in.FlagTransportSet = true
		case "endpoint":
			in.FlagEndpoint = f.endpoint
			in.FlagEndpointSet = true
		case "socket":
			in.FlagSocket = f.socket
			in.FlagSocketSet = true
		case "storage-mode":
			in.FlagStorageMode = f.storageMode
			in.FlagStorageModeSet = true
		case "database-url":
			in.FlagDatabaseURL = f.databaseURL
			in.FlagDatabaseURLSet = true
		case "memory":
			in.FlagMemory = f.memory
			in.FlagMemorySet = true
		}
	})
	return ResolveRuntime(in)
}

// ResolveRuntimeInput holds explicit CLI flags, environment lookup, and fallback defaults.
type ResolveRuntimeInput struct {
	HealthProbeURL     string
	FlagTransport      string
	FlagTransportSet   bool
	FlagEndpoint       string
	FlagEndpointSet    bool
	FlagSocket         string
	FlagSocketSet      bool
	FlagStorageMode    string
	FlagStorageModeSet bool
	FlagDatabaseURL    string
	FlagDatabaseURLSet bool
	FlagMemory         bool
	FlagMemorySet      bool
	Token              string
	Heartbeat          time.Duration
	HealthAddr         string
	DefaultTransport   string
	AllowEmptyDSN      bool
	Getenv             func(string) string
}

// ResolveRuntime deterministically resolves wire v2 transport/endpoint/socket and database DSN.
//
// Database DSN precedence:
//  1. Explicit CLI --database-url flag
//  2. FDBASE_PLUGIN_DATABASE_URL (Tier-2 PluginProcessSupervisor scoped role_app_<slug> DSN)
//  3. DATABASE_URL (Tier-3 container / Docker Compose fallback)
//
// When no DSN is present and --memory is not explicitly set, ResolveRuntime fails fast
// so Tier-2 sidecars never silently fall back to an ephemeral MemoryStore.
func ResolveRuntime(in ResolveRuntimeInput) (RuntimeConfig, error) {
	getenv := in.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	probe := strings.TrimSpace(in.HealthProbeURL)
	if probe != "" {
		return RuntimeConfig{HealthProbeURL: probe}, nil
	}

	envURL := strings.TrimSpace(getenv(EnvWireURL))
	envEndpoint := strings.TrimSpace(getenv(EnvWireEndpoint))
	envGateway := DeriveWireEndpointFromGateway(getenv(EnvGatewayURL))
	envTransport := strings.TrimSpace(getenv(EnvWireTransport))
	envSocket := strings.TrimSpace(getenv(EnvWireSocket))

	// 1. Endpoint candidate: CLI --endpoint > FDBASE_WIRE_URL > FDBASE_WIRE_ENDPOINT > FDBASE_GATEWAY_URL.
	rawEndpoint := ""
	switch {
	case in.FlagEndpointSet && strings.TrimSpace(in.FlagEndpoint) != "":
		rawEndpoint = strings.TrimSpace(in.FlagEndpoint)
	case envURL != "":
		rawEndpoint = envURL
	case envEndpoint != "":
		rawEndpoint = envEndpoint
	case envGateway != "":
		rawEndpoint = envGateway
	}

	// 2. SocketPath candidate: CLI --socket > FDBASE_WIRE_SOCKET.
	socketPath := envSocket
	if in.FlagSocketSet {
		socketPath = strings.TrimSpace(in.FlagSocket)
	}

	// 3. Transport priority:
	//    a) Explicit CLI --transport
	//    b) Explicit FDBASE_WIRE_TRANSPORT
	//    c) Explicit CLI --socket (non-empty) -> unix_socket
	//    d) Explicit CLI --endpoint (non-empty) -> inferred from scheme/path
	//    e) Non-empty FDBASE_WIRE_SOCKET -> unix_socket
	//    f) Endpoint URL scheme or bare socket path -> inferred transport
	//    g) Fallback defaultTransport (defaults to unix_socket)
	var transport string
	switch {
	case in.FlagTransportSet && strings.TrimSpace(in.FlagTransport) != "":
		transport = strings.TrimSpace(in.FlagTransport)
	case envTransport != "":
		transport = envTransport
	case in.FlagSocketSet && socketPath != "":
		transport = string(extsdk.TransportUnixSocket)
	case in.FlagEndpointSet && rawEndpoint != "":
		if inferred := inferTransportFromEndpoint(rawEndpoint); inferred != "" {
			transport = inferred
		} else {
			transport = fallbackSidecarTransport(in.DefaultTransport)
		}
	case socketPath != "":
		transport = string(extsdk.TransportUnixSocket)
	case rawEndpoint != "":
		if inferred := inferTransportFromEndpoint(rawEndpoint); inferred != "" {
			transport = inferred
		} else {
			transport = fallbackSidecarTransport(in.DefaultTransport)
		}
	default:
		transport = fallbackSidecarTransport(in.DefaultTransport)
	}

	switch transport {
	case string(extsdk.TransportUnixSocket),
		string(extsdk.TransportReverseWS),
		string(extsdk.TransportStreamableHTTP):
	default:
		return RuntimeConfig{}, fmt.Errorf("unsupported wire v2 transport %q (expected unix_socket, reverse_ws, or streamable_http)", transport)
	}

	endpoint := rawEndpoint
	if transport == string(extsdk.TransportUnixSocket) {
		if socketPath == "" && isSocketPathEndpoint(endpoint) {
			socketPath = strings.TrimPrefix(endpoint, "unix://")
		}
		// Keep endpoint empty for unix_socket unless explicitly formatted as a valid unix:// URI,
		// so ManifestV2.Validate() never rejects a bare filesystem path in runtime.endpoint.
		if !strings.HasPrefix(strings.ToLower(endpoint), "unix://") {
			endpoint = ""
		}
	} else if endpoint == "" && transport == string(extsdk.TransportReverseWS) {
		endpoint = DefaultWireEndpoint
	}

	// 4. Storage mode, Database DSN & explicit --memory guard.
	rawStorageMode := strings.TrimSpace(getenv(EnvAppStorageMode))
	if in.FlagStorageModeSet {
		rawStorageMode = strings.TrimSpace(in.FlagStorageMode)
	}
	storageMode, err := ParseStorageMode(rawStorageMode)
	if err != nil {
		return RuntimeConfig{}, err
	}
	if in.FlagMemory {
		if in.FlagDatabaseURLSet && strings.TrimSpace(in.FlagDatabaseURL) != "" {
			return RuntimeConfig{}, errors.New("cannot combine --memory with explicit --database-url")
		}
		if in.FlagStorageModeSet && storageMode != "" && storageMode != StorageModeMemory {
			return RuntimeConfig{}, fmt.Errorf("cannot combine --memory with --storage-mode=%s", storageMode)
		}
		storageMode = StorageModeMemory
	}
	if storageMode == "" {
		storageMode = StorageModeDirectPG
	}
	if storageMode == StorageModeHostDB && in.FlagDatabaseURLSet && strings.TrimSpace(in.FlagDatabaseURL) != "" {
		return RuntimeConfig{}, errors.New("cannot combine --storage-mode=host-db with explicit --database-url")
	}

	var (
		dbURL          string
		dbSource       string
		useMemoryStore bool
	)
	switch {
	case storageMode == StorageModeMemory:
		useMemoryStore = true
		dbSource = "memory"
	case storageMode == StorageModeHostDB:
		dbSource = string(StorageModeHostDB)
	case in.FlagDatabaseURLSet && strings.TrimSpace(in.FlagDatabaseURL) != "":
		dbURL = strings.TrimSpace(in.FlagDatabaseURL)
		dbSource = "flag"
	case strings.TrimSpace(getenv(EnvAppSchemaDSN)) != "":
		dbURL = strings.TrimSpace(getenv(EnvAppSchemaDSN))
		dbSource = EnvAppSchemaDSN
	case strings.TrimSpace(getenv(EnvPluginDatabaseURL)) != "":
		dbURL = strings.TrimSpace(getenv(EnvPluginDatabaseURL))
		dbSource = EnvPluginDatabaseURL
	case strings.TrimSpace(getenv(EnvDatabaseURL)) != "":
		dbURL = strings.TrimSpace(getenv(EnvDatabaseURL))
		dbSource = EnvDatabaseURL
	case in.AllowEmptyDSN:
		// Preview mode before flag.Parse().
	default:
		return RuntimeConfig{}, errors.New("database DSN is required: set FDBASE_APP_SCHEMA_DSN (L2-02), FDBASE_PLUGIN_DATABASE_URL (Tier-2), DATABASE_URL (container), or --database-url; pass --storage-mode=host-db for Wire v2 AppPlanePool or --memory explicitly for ephemeral in-memory mode")
	}

	hb := in.Heartbeat
	if hb <= 0 {
		hb = envDurationWithLookup(getenv, EnvWireHeartbeat, DefaultHeartbeatInterval)
	}
	tok := strings.TrimSpace(in.Token)
	if tok == "" {
		tok = strings.TrimSpace(getenv(EnvPluginToken))
	}
	healthAddr := strings.TrimSpace(in.HealthAddr)
	if healthAddr == "" {
		healthAddr = strings.TrimSpace(getenv(EnvHealthAddr))
	}

	return RuntimeConfig{
		Transport:         transport,
		Endpoint:          endpoint,
		SocketPath:        socketPath,
		Token:             tok,
		HeartbeatInterval: hb,
		StorageMode:       storageMode,
		DatabaseURL:       dbURL,
		DatabaseSource:    dbSource,
		UseMemoryStore:    useMemoryStore,
		HealthAddr:        healthAddr,
	}, nil
}

// NormalizePluginTransport normalizes transport, endpoint, and socketPath on a plugin Config
// so both unix_socket and reverse_ws work consistently across NewPlugin callers.
func NormalizePluginTransport(transport, endpoint, socketPath *string, manifestDefault extsdk.TransportType) {
	t := strings.TrimSpace(*transport)
	ep := strings.TrimSpace(*endpoint)
	sock := strings.TrimSpace(*socketPath)

	if t == "" {
		switch {
		case sock != "":
			t = string(extsdk.TransportUnixSocket)
		case ep != "":
			if inferred := inferTransportFromEndpoint(ep); inferred != "" {
				t = inferred
			}
		}
		if t == "" && manifestDefault != "" {
			t = string(manifestDefault)
		}
		if t == "" {
			t = string(extsdk.TransportUnixSocket)
		}
	}

	if t == string(extsdk.TransportUnixSocket) {
		if sock == "" && isSocketPathEndpoint(ep) {
			sock = strings.TrimPrefix(ep, "unix://")
		}
		if !strings.HasPrefix(strings.ToLower(ep), "unix://") {
			ep = ""
		}
	}

	*transport = t
	*endpoint = ep
	*socketPath = sock
}

func inferTransportFromEndpoint(endpoint string) string {
	ep := strings.TrimSpace(endpoint)
	lower := strings.ToLower(ep)
	switch {
	case strings.HasPrefix(lower, "ws://"), strings.HasPrefix(lower, "wss://"):
		return string(extsdk.TransportReverseWS)
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return string(extsdk.TransportStreamableHTTP)
	case strings.HasPrefix(lower, "unix://"), strings.HasPrefix(ep, "/"):
		return string(extsdk.TransportUnixSocket)
	default:
		return ""
	}
}

func isSocketPathEndpoint(endpoint string) bool {
	ep := strings.TrimSpace(endpoint)
	return strings.HasPrefix(strings.ToLower(ep), "unix://") || strings.HasPrefix(ep, "/")
}

func fallbackSidecarTransport(defaultTransport string) string {
	if t := strings.TrimSpace(defaultTransport); t != "" {
		return t
	}
	return string(extsdk.TransportUnixSocket)
}

func envDurationWithLookup(getenv func(string) string, key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return fallback
}
