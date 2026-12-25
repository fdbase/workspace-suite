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
		vfsBaseURL  = flag.String("vfs-base-url", suitekit.EnvHostAPIURL("MEETINGS_VFS_BASE_URL", meetings.DefaultVFSBaseURL), "internal FDBase host API base URL for DECISIONS #26 scoped-ticket/vfs-stream & table push")
		ticketTTL   = flag.Duration("ticket-ttl", suitekit.EnvDurationOrDefault("MEETINGS_TICKET_TTL", meetings.DefaultTicketTTL), "requested host scoped-ticket TTL (30s..15m)")
		asrBaseURL  = flag.String("asr-base-url", strings.TrimSpace(os.Getenv("MEETINGS_ASR_BASE_URL")), "OpenAI Whisper-compatible ASR base URL")
		asrAPIKey   = flag.String("asr-api-key", strings.TrimSpace(os.Getenv("MEETINGS_ASR_API_KEY")), "optional Bearer API key for ASR endpoint")
		asrModel    = flag.String("asr-model", suitekit.EnvOrDefault("MEETINGS_ASR_MODEL", meetings.DefaultASRModel), "ASR model identifier")
		asrLanguage = flag.String("asr-language", strings.TrimSpace(os.Getenv("MEETINGS_ASR_LANGUAGE")), "optional ISO-639-1 ASR language hint")
		llmBaseURL  = flag.String("llm-base-url", strings.TrimSpace(os.Getenv("MEETINGS_LLM_BASE_URL")), "optional OpenAI-compatible LLM base URL for note enhancement")
		llmAPIKey   = flag.String("llm-api-key", strings.TrimSpace(os.Getenv("MEETINGS_LLM_API_KEY")), "optional Bearer API key for LLM enhancement endpoint")
		llmModel    = flag.String("llm-model", strings.TrimSpace(os.Getenv("MEETINGS_LLM_MODEL")), "optional LLM model name for note enhancement")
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
			slog.Error("init workspace-meetings PGStore failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL, *asrAPIKey, *llmAPIKey))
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
		TicketTTL:         *ticketTTL,
		ASRBaseURL:        *asrBaseURL,
		ASRAPIKey:         *asrAPIKey,
		ASRModel:          *asrModel,
		ASRLanguage:       *asrLanguage,
		LLMBaseURL:        *llmBaseURL,
		LLMAPIKey:         *llmAPIKey,
		LLMModel:          *llmModel,
		Store:             store,
	})
	if err != nil {
		slog.Error("init workspace-meetings failed", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL, *asrAPIKey, *llmAPIKey))
		os.Exit(1)
	}
	defer plug.Close()

	if strings.TrimSpace(rtCfg.HealthAddr) != "" {
		suitekit.StartHealthServer(ctx, strings.TrimSpace(rtCfg.HealthAddr), plug.Health)
	}

	if err := plug.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("workspace-meetings exited with error", "error", suitekit.ScrubSecrets(err.Error(), rtCfg.Token, rtCfg.DatabaseURL, *asrAPIKey, *llmAPIKey))
		os.Exit(1)
	}
}
