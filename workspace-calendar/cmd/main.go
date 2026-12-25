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
	calendar "github.com/fdbase/workspace-suite/workspace-calendar"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "0.9.0"

func main() {
	rtFlags := suitekit.RegisterRuntimeFlags(flag.CommandLine, string(extsdk.TransportUnixSocket), calendar.SchemaName)
	flag.Parse()

	rtCfg, err := rtFlags.Resolve()
	if err != nil {
		slog.Error("invalid workspace-calendar runtime configuration", "error", err)
		os.Exit(2)
	}

	if rtCfg.HealthProbeURL != "" {
		os.Exit(suitekit.RunHealthcheckProbe(rtCfg.HealthProbeURL))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var store calendar.Store
	if rtCfg.UseMemoryStore {
		slog.Warn("running workspace-calendar with ephemeral in-memory store (--memory)", "schema", calendar.SchemaName)
		store = calendar.NewMemoryStore()
	} else {
		pgStore, err := calendar.NewPGStore(ctx, rtCfg.DatabaseURL)
		if err != nil {
			slog.Error("init workspace-calendar PGStore failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL))
			os.Exit(1)
		}
		slog.Info("workspace-calendar connected to PostgreSQL", "schema", calendar.SchemaName, "dsn_source", rtCfg.DatabaseSource)
		store = pgStore
	}

	plug, err := calendar.NewPlugin(calendar.Config{
		Slug:              calendar.DefaultSlug,
		Version:           Version,
		Transport:         rtCfg.Transport,
		Endpoint:          rtCfg.Endpoint,
		SocketPath:        rtCfg.SocketPath,
		Token:             rtCfg.Token,
		HeartbeatInterval: rtCfg.HeartbeatInterval,
		Store:             store,
	})
	if err != nil {
		slog.Error("init workspace-calendar failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL))
		os.Exit(1)
	}
	defer plug.Close()

	if strings.TrimSpace(rtCfg.HealthAddr) != "" {
		suitekit.StartHealthServer(ctx, strings.TrimSpace(rtCfg.HealthAddr), plug.Health)
	}

	if err := plug.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("workspace-calendar exited with error", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL))
		os.Exit(1)
	}
}
