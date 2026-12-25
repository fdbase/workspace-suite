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

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
	hubchat "github.com/fdbase/workspace-suite/workspace-hub-chat"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "0.9.0"

func main() {
	rtFlags := suitekit.RegisterRuntimeFlags(flag.CommandLine, string(extsdk.TransportUnixSocket), hubchat.SchemaName)
	var (
		hostAPIURL   = flag.String("host-api-url", suitekit.EnvHostAPIURL("FDBASE_HOST_API_URL", hubchat.DefaultHostAPIURL), "fdbased HTTP base URL for Headless Agent Run API")
		hostAPIToken = flag.String("host-api-token", os.Getenv("FDBASE_HOST_API_TOKEN"), "optional dedicated token for Headless Agent Run API (falls back to plugin token)")
	)
	flag.Parse()

	rtCfg, err := rtFlags.Resolve()
	if err != nil {
		slog.Error("invalid workspace-hub-chat runtime configuration", "error", err)
		os.Exit(2)
	}

	if rtCfg.HealthProbeURL != "" {
		os.Exit(suitekit.RunHealthcheckProbe(rtCfg.HealthProbeURL))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var store hubchat.Store
	if rtCfg.UseMemoryStore {
		slog.Warn("running workspace-hub-chat with ephemeral in-memory store (--memory)", "schema", hubchat.SchemaName)
		store = hubchat.NewMemoryStore()
	} else {
		pgStore, err := hubchat.NewPGStore(ctx, rtCfg.DatabaseURL)
		if err != nil {
			slog.Error("init workspace-hub-chat PGStore failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, *hostAPIToken, rtCfg.DatabaseURL))
			os.Exit(1)
		}
		slog.Info("workspace-hub-chat connected to PostgreSQL", "schema", hubchat.SchemaName, "dsn_source", rtCfg.DatabaseSource)
		store = pgStore
	}

	plug, err := hubchat.NewPlugin(hubchat.Config{
		Slug:              hubchat.DefaultSlug,
		Version:           Version,
		Transport:         rtCfg.Transport,
		Endpoint:          rtCfg.Endpoint,
		SocketPath:        rtCfg.SocketPath,
		Token:             rtCfg.Token,
		HeartbeatInterval: rtCfg.HeartbeatInterval,
		HostAPIURL:        *hostAPIURL,
		HostAPIToken:      *hostAPIToken,
		Store:             store,
	})
	if err != nil {
		slog.Error("init workspace-hub-chat failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, *hostAPIToken, rtCfg.DatabaseURL))
		os.Exit(1)
	}
	defer plug.Close()

	if strings.TrimSpace(rtCfg.HealthAddr) != "" {
		suitekit.StartHealthServer(ctx, strings.TrimSpace(rtCfg.HealthAddr), plug.Health)
	}

	if err := plug.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("workspace-hub-chat exited with error", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, *hostAPIToken, rtCfg.DatabaseURL))
		os.Exit(1)
	}
}
