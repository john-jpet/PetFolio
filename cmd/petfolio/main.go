// Command petfolio runs the PetFolio API server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/john-jpet/petfolio/internal/api"
	"github.com/john-jpet/petfolio/internal/config"
	"github.com/john-jpet/petfolio/internal/embed"
	"github.com/john-jpet/petfolio/internal/github"
	graphpkg "github.com/john-jpet/petfolio/internal/graph"
	"github.com/john-jpet/petfolio/internal/indexer"
	"github.com/john-jpet/petfolio/internal/llm"
	"github.com/john-jpet/petfolio/internal/registry"
	"github.com/john-jpet/petfolio/internal/retrieval"
	"github.com/john-jpet/petfolio/internal/search"
	"github.com/john-jpet/petfolio/internal/store"
	syncpkg "github.com/john-jpet/petfolio/internal/sync"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		// Logger isn't configured yet; the error text stands on its own.
		return err
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)
	slog.Info("starting petfolio", "config", cfg)

	if cfg.LLMMode == config.LLMModeMock {
		slog.Info("LLM gateway is in mock mode — no API calls will be made, no credit spent")
	} else {
		slog.Warn("LLM gateway is LIVE — real API calls will be billed",
			"model", cfg.LLMModel, "token_budget", cfg.TokenBudget)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pg, err := store.OpenPostgres(ctx, cfg.PostgresDSN)
	if err != nil {
		return err
	}
	defer pg.Close()
	slog.Info("connected to postgres")

	if err := pg.Migrate(ctx); err != nil {
		return err
	}

	graph, err := store.OpenNeo4j(ctx, cfg.Neo4jURI, cfg.Neo4jUser, cfg.Neo4jPassword)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := graph.Close(context.WithoutCancel(ctx)); cerr != nil {
			slog.Warn("closing neo4j driver", "err", cerr)
		}
	}()
	slog.Info("connected to neo4j", "uri", cfg.Neo4jURI)

	if err := graph.EnsureGraphSchema(ctx); err != nil {
		return err
	}

	ghClient := github.New(cfg.GitHubToken)

	// Verify the token before serving. A bad or expired token otherwise shows up
	// as a confusing 404 on the first registration attempt.
	verifyCtx, cancelVerify := context.WithTimeout(ctx, 15*time.Second)
	login, err := ghClient.AuthenticatedLogin(verifyCtx)
	cancelVerify()
	if err != nil {
		return err
	}
	slog.Info("github token verified", "login", login)

	reg := registry.New(pg.Pool)
	graphWriter := graphpkg.NewWriter(graph)
	graphReader := graphpkg.NewReader(graph)

	// Prefer the real sentence encoder; fall back to the lexical embedder so a
	// checkout without model artifacts still runs with degraded semantic recall
	// rather than failing to start.
	embedder := newEmbedder(cfg)
	defer func() {
		if closer, ok := embedder.(interface{ Close() error }); ok {
			if cerr := closer.Close(); cerr != nil {
				slog.Warn("closing embedder", "err", cerr)
			}
		}
	}()

	searchIndexer := search.NewIndexer(pg.Pool, embedder)
	searcher := search.NewSearcher(searchIndexer)

	ix := indexer.New(cfg, reg, graphWriter, graphReader, searchIndexer)
	retriever := retrieval.NewEngine(cfg, reg, retrieval.NewTraverser(graph), searcher)

	var provider llm.Provider = llm.NewMockProvider()
	if cfg.LLMMode == config.LLMModeLive {
		provider = llm.NewAnthropicProvider(cfg.AnthropicAPIKey, cfg.LLMModel)
	}
	gateway := llm.NewGateway(provider, string(cfg.LLMMode), cfg.TokenBudget)

	webhooks := syncpkg.NewWebhookReceiver(pg.Pool, cfg.WebhookSecret)
	locker := syncpkg.NewLocker(pg.Pool, 10*time.Minute)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.New(cfg, reg, ghClient, pg, graph, ix, graphReader, searcher, retriever, gateway, webhooks, locker).Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Bridge GitHub deliveries to localhost when a smee channel is configured.
	if cfg.SmeeURL != "" {
		target := "http://localhost" + cfg.HTTPAddr + "/webhooks/github"
		go syncpkg.NewSmeeClient(cfg.SmeeURL, target).Run(ctx)
	} else {
		slog.Info("SMEE_URL not set; webhooks require this host to be publicly reachable")
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("http server listening", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutdown signal received, draining")
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	slog.Info("shutdown complete")
	return nil
}

// newEmbedder selects the best available embedding model.
//
// The local sentence encoder is preferred; the lexical embedder is a fallback
// so a checkout without downloaded model artifacts still starts, with reduced
// semantic recall rather than a hard failure.
func newEmbedder(cfg *config.Config) embed.Embedder {
	onnxCfg := embed.DefaultONNXConfig(cfg.ModelsDir)
	if onnxCfg.Available() {
		e, err := embed.NewONNXEmbedder(onnxCfg)
		if err == nil {
			slog.Info("embedder ready",
				"model", e.Model(), "dims", e.Dimensions(), "backend", "onnx-local")
			return e
		}
		slog.Warn("ONNX artifacts present but failed to load; falling back to lexical embedder", "err", err)
	} else {
		slog.Warn("ONNX artifacts not found; using lexical embedder (reduced semantic recall)",
			"models_dir", cfg.ModelsDir)
	}
	e := embed.NewHashingEmbedder(cfg.EmbeddingDim)
	slog.Info("embedder ready", "model", e.Model(), "dims", e.Dimensions(), "backend", "lexical")
	return e
}
