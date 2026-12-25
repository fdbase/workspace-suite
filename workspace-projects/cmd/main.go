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
	projects "github.com/fdbase/workspace-suite/workspace-projects"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "0.9.0"

func main() {
	rtFlags := suitekit.RegisterRuntimeFlags(flag.CommandLine, string(extsdk.TransportUnixSocket), projects.SchemaName)
	flag.Parse()

	rtCfg, err := rtFlags.Resolve()
	if err != nil {
		slog.Error("invalid workspace-projects runtime configuration", "error", err)
		os.Exit(2)
	}

	if rtCfg.HealthProbeURL != "" {
		os.Exit(suitekit.RunHealthcheckProbe(rtCfg.HealthProbeURL))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var store projects.Store
	if rtCfg.UseMemoryStore {
		slog.Warn("running workspace-projects with ephemeral in-memory store (--memory)", "schema", projects.SchemaName)
		store = projects.NewMemoryStore()
	} else {
		pgStore, err := projects.NewPGStore(ctx, rtCfg.DatabaseURL)
		if err != nil {
			slog.Error("init workspace-projects PGStore failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL))
			os.Exit(1)
		}
		slog.Info("workspace-projects connected to PostgreSQL", "schema", projects.SchemaName, "dsn_source", rtCfg.DatabaseSource)
		store = pgStore
	}

	plug, err := projects.NewPlugin(projects.Config{
		Slug:              projects.DefaultSlug,
		Version:           Version,
		Transport:         rtCfg.Transport,
		Endpoint:          rtCfg.Endpoint,
		SocketPath:        rtCfg.SocketPath,
		Token:             rtCfg.Token,
		HostAPIURL:        suitekit.EnvHostAPIURL("FDBASE_PROJECTS_HOST_API_URL", ""),
		HeartbeatInterval: rtCfg.HeartbeatInterval,
		Store:             store,
	})
	if err != nil {
		slog.Error("init workspace-projects failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL))
		os.Exit(1)
	}
	defer plug.Close()

	if strings.TrimSpace(rtCfg.HealthAddr) != "" {
		suitekit.StartHealthServer(ctx, strings.TrimSpace(rtCfg.HealthAddr), plug.Health)
	}

	if err := plug.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("workspace-projects exited with error", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL))
		os.Exit(1)
	}
}
