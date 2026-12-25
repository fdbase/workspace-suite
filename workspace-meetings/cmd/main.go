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
	meetings "github.com/fdbase/workspace-suite/workspace-meetings"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "0.9.0"

func main() {
	rtFlags := suitekit.RegisterRuntimeFlags(flag.CommandLine, string(extsdk.TransportUnixSocket), meetings.SchemaName)
	var (
		vfsBaseURL   = flag.String("vfs-base-url", suitekit.EnvHostAPIURL("MEETINGS_VFS_BASE_URL", meetings.DefaultVFSBaseURL), "internal FDBase VFS base URL for scoped-ticket audio streaming")
		ticketSecret = flag.String("ticket-secret", os.Getenv("MEETINGS_TICKET_SECRET"), "HMAC-SHA256 signing secret for scoped audio stream tickets")
		ticketTTL    = flag.Duration("ticket-ttl", suitekit.EnvDurationOrDefault("MEETINGS_TICKET_TTL", meetings.DefaultTicketTTL), "scoped audio ticket lifetime")
	)
	flag.Parse()

	rtCfg, err := rtFlags.Resolve()
	if err != nil {
		slog.Error("invalid workspace-meetings runtime configuration", "error", err)
		os.Exit(2)
	}

	if rtCfg.HealthProbeURL != "" {
		os.Exit(suitekit.RunHealthcheckProbe(rtCfg.HealthProbeURL))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var store meetings.Store
	if rtCfg.UseMemoryStore {
		slog.Warn("running workspace-meetings with ephemeral in-memory store (--memory)", "schema", meetings.SchemaName)
		store = meetings.NewMemoryStore()
	} else {
		pgStore, err := meetings.NewPGStore(ctx, rtCfg.DatabaseURL)
		if err != nil {
			slog.Error("init workspace-meetings PGStore failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL, *ticketSecret))
			os.Exit(1)
		}
		slog.Info("workspace-meetings connected to PostgreSQL", "schema", meetings.SchemaName, "dsn_source", rtCfg.DatabaseSource)
		store = pgStore
	}

	plug, err := meetings.NewPlugin(meetings.Config{
		Slug:              meetings.DefaultSlug,
		Version:           Version,
		Transport:         rtCfg.Transport,
		Endpoint:          rtCfg.Endpoint,
		SocketPath:        rtCfg.SocketPath,
		Token:             rtCfg.Token,
		HeartbeatInterval: rtCfg.HeartbeatInterval,
		VFSBaseURL:        *vfsBaseURL,
		TicketSecret:      *ticketSecret,
		TicketTTL:         *ticketTTL,
		Store:             store,
	})
	if err != nil {
		slog.Error("init workspace-meetings failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL, *ticketSecret))
		os.Exit(1)
	}
	defer plug.Close()

	if strings.TrimSpace(rtCfg.HealthAddr) != "" {
		suitekit.StartHealthServer(ctx, strings.TrimSpace(rtCfg.HealthAddr), plug.Health)
	}

	if err := plug.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("workspace-meetings exited with error", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL, *ticketSecret))
		os.Exit(1)
	}
}
