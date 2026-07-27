// Package config loads and validates PetFolio's runtime configuration.
//
// Secrets are read from the environment (populated from .env in development)
// and are never logged or persisted to Neo4j — see spec §29.3.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// LLMMode controls whether the gateway is allowed to spend real API credit.
type LLMMode string

const (
	// LLMModeMock serves fixtures and never makes a network call. Default.
	LLMModeMock LLMMode = "mock"
	// LLMModeLive makes real Anthropic calls, subject to TokenBudget.
	LLMModeLive LLMMode = "live"
)

// Config is the fully resolved application configuration.
type Config struct {
	GitHubToken     string
	AnthropicAPIKey string

	LLMMode     LLMMode
	LLMModel    string
	TokenBudget int

	PostgresDSN   string
	Neo4jURI      string
	Neo4jUser     string
	Neo4jPassword string

	HTTPAddr string
	LogLevel slog.Level

	DataDir string

	WebhookSecret string
	SmeeURL       string

	// ChatRequestsPerDay and ChatCooldown bound what one client can spend on
	// the question path — the only surface that calls a paid model and the
	// only one an unauthenticated caller can drive in a loop. Either may be
	// set to zero to disable that half of the limit.
	ChatRequestsPerDay int
	ChatCooldown       time.Duration

	EmbeddingModel string
	EmbeddingDim   int
	// ModelsDir holds locally downloaded inference artifacts (onnxruntime and
	// sentence-transformer weights). Kept out of the repository.
	ModelsDir string
}

// Load reads .env (if present) and then the process environment, applies
// defaults, and validates. Environment variables already set take precedence
// over .env, so CI and containers can override without editing files.
func Load() (*Config, error) {
	// Missing .env is fine — real deployments inject env vars directly.
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		var pathErr *os.PathError
		if !errors.As(err, &pathErr) {
			return nil, fmt.Errorf("loading .env: %w", err)
		}
	}

	c := &Config{
		GitHubToken:     os.Getenv("GITHUB_TOKEN"),
		AnthropicAPIKey: os.Getenv("ANTHROPIC_API_KEY"),

		LLMMode:     LLMMode(envOr("LLM_MODE", string(LLMModeMock))),
		LLMModel:    envOr("LLM_MODEL", "claude-opus-4-8"),
		TokenBudget: envIntOr("LLM_TOKEN_BUDGET", 200_000),

		PostgresDSN:   envOr("POSTGRES_DSN", "postgres://petfolio:petfolio@localhost:5432/petfolio?sslmode=disable"),
		Neo4jURI:      envOr("NEO4J_URI", "bolt://localhost:7687"),
		Neo4jUser:     envOr("NEO4J_USER", "neo4j"),
		Neo4jPassword: envOr("NEO4J_PASSWORD", "petfolio-local-dev"),

		HTTPAddr: envOr("HTTP_ADDR", ":8080"),
		LogLevel: parseLevel(envOr("LOG_LEVEL", "info")),

		DataDir: envOr("DATA_DIR", "./data"),

		WebhookSecret: os.Getenv("GITHUB_WEBHOOK_SECRET"),
		SmeeURL:       os.Getenv("SMEE_URL"),

		ChatRequestsPerDay: envIntOr("CHAT_REQUESTS_PER_DAY", 10),
		ChatCooldown:       time.Duration(envIntOr("CHAT_COOLDOWN_SECONDS", 10)) * time.Second,

		EmbeddingModel: envOr("EMBEDDING_MODEL", "all-MiniLM-L6-v2"),
		EmbeddingDim:   envIntOr("EMBEDDING_DIM", 384),
		ModelsDir:      envOr("MODELS_DIR", "./models"),
	}

	abs, err := filepath.Abs(c.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolving DATA_DIR %q: %w", c.DataDir, err)
	}
	c.DataDir = abs

	modelsAbs, err := filepath.Abs(c.ModelsDir)
	if err != nil {
		return nil, fmt.Errorf("resolving MODELS_DIR %q: %w", c.ModelsDir, err)
	}
	c.ModelsDir = modelsAbs

	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate() error {
	var problems []string

	if c.GitHubToken == "" {
		problems = append(problems, "GITHUB_TOKEN is required to clone and poll repositories")
	}
	switch c.LLMMode {
	case LLMModeMock:
		// No key needed — nothing leaves the machine.
	case LLMModeLive:
		if c.AnthropicAPIKey == "" {
			problems = append(problems, "LLM_MODE=live requires ANTHROPIC_API_KEY")
		}
		if c.TokenBudget <= 0 {
			problems = append(problems, "LLM_MODE=live requires a positive LLM_TOKEN_BUDGET")
		}
	default:
		problems = append(problems, fmt.Sprintf("LLM_MODE must be %q or %q, got %q", LLMModeMock, LLMModeLive, c.LLMMode))
	}
	if c.EmbeddingDim <= 0 {
		problems = append(problems, "EMBEDDING_DIM must be positive")
	}

	if len(problems) > 0 {
		return fmt.Errorf("invalid configuration:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// RepoMirrorPath returns the bare-mirror location for a repository (spec §25.3).
func (c *Config) RepoMirrorPath(repositoryID string) string {
	return filepath.Join(c.DataDir, "repositories", repositoryID+".git")
}

// LogValue implements slog.LogValuer so a Config can be logged without ever
// leaking secrets: credentials are reported as presence booleans only.
func (c *Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("llm_mode", string(c.LLMMode)),
		slog.String("llm_model", c.LLMModel),
		slog.Int("llm_token_budget", c.TokenBudget),
		slog.String("http_addr", c.HTTPAddr),
		slog.String("neo4j_uri", c.Neo4jURI),
		slog.String("data_dir", c.DataDir),
		slog.String("embedding_model", c.EmbeddingModel),
		slog.String("models_dir", c.ModelsDir),
		slog.Int("embedding_dim", c.EmbeddingDim),
		slog.Int("chat_requests_per_day", c.ChatRequestsPerDay),
		slog.Duration("chat_cooldown", c.ChatCooldown),
		slog.Bool("github_token_set", c.GitHubToken != ""),
		slog.Bool("anthropic_key_set", c.AnthropicAPIKey != ""),
		slog.Bool("webhook_secret_set", c.WebhookSecret != ""),
	)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
