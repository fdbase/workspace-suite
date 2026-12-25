package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/fdbase/workspace-suite/pkg/suitekit"
	projects "github.com/fdbase/workspace-suite/workspace-projects"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "0.9.0"

func main() {
	var (
		healthProbeURL = flag.String("healthcheck-url", "", "optional one-shot HTTP GET probe URL for scratch container healthchecks")
		transport      = flag.String("transport", suitekit.EnvOrDefault("FDBASE_WIRE_TRANSPORT", "reverse_ws"), "wire v2 transport: reverse_ws | unix_socket | streamable_http")
		endpoint       = flag.String("endpoint", suitekit.EnvWireEndpoint("ws://127.0.0.1:8080/api/v1/ext/wire/ws"), "host wire v2 endpoint (or derive from FDBASE_GATEWAY_URL)")
		sockPath       = flag.String("socket", suitekit.EnvOrDefault("FDBASE_WIRE_SOCKET", ""), "host Unix Domain Socket path")
		token          = flag.String("token", os.Getenv("FDBASE_PLUGIN_TOKEN"), "X-FDBase-Plugin-Token bearer secret")
		heartbeat      = flag.Duration("heartbeat", suitekit.EnvDurationOrDefault("FDBASE_WIRE_HEARTBEAT", suitekit.DefaultHeartbeatInterval), "plugin.health heartbeat interval")
		dbDSN          = flag.String("database-url", suitekit.EnvDatabaseDSN(), "PostgreSQL DSN for app_workspace_projects (FDBASE_APP_SCHEMA_DSN | FDBASE_PLUGIN_DATABASE_URL | DATABASE_URL)")
		healthAddr     = flag.String("health-addr", suitekit.EnvOrDefault("WORKSPACE_HEALTH_ADDR", ""), "optional local HTTP address serving /healthz")
	)
	flag.Parse()

	if strings.TrimSpace(*healthProbeURL) != "" {
		os.Exit(suitekit.RunHealthcheckProbe(strings.TrimSpace(*healthProbeURL)))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var store projects.Store
	if strings.TrimSpace(*dbDSN) != "" {
		pgStore, err := projects.NewPGStore(ctx, *dbDSN)
		if err != nil {
			slog.Error("init workspace-projects PGStore failed", "error", suitekit.ScrubSecrets(err.Error(), *token, *dbDSN))
			os.Exit(1)
		}
		store = pgStore
	} else {
		store = projects.NewMemoryStore()
	}

	plug, err := projects.NewPlugin(projects.Config{
		Slug:              projects.DefaultSlug,
		Version:           Version,
		Transport:         *transport,
		Endpoint:          *endpoint,
		SocketPath:        *sockPath,
		Token:             *token,
		HeartbeatInterval: *heartbeat,
		Store:             store,
	})
	if err != nil {
		slog.Error("init workspace-projects failed", "error", suitekit.ScrubSecrets(err.Error(), *token, *dbDSN))
		os.Exit(1)
	}
	defer plug.Close()

	if strings.TrimSpace(*healthAddr) != "" {
		suitekit.StartHealthServer(ctx, strings.TrimSpace(*healthAddr), plug.Health)
	}

	if err := plug.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("workspace-projects exited with error", "error", suitekit.ScrubSecrets(err.Error(), *token, *dbDSN))
		os.Exit(1)
	}
}
