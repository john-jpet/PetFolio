package config

import (
	"log/slog"
	"strings"
	"testing"
)

// setEnv clears the whole config surface then applies overrides, so a stray
// value in the developer's real environment can't make a test pass or fail.
func setEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	keys := []string{
		"GITHUB_TOKEN", "ANTHROPIC_API_KEY", "LLM_MODE", "LLM_MODEL",
		"LLM_TOKEN_BUDGET", "POSTGRES_DSN", "NEO4J_URI", "NEO4J_USER",
		"NEO4J_PASSWORD", "HTTP_ADDR", "LOG_LEVEL", "DATA_DIR",
		"GITHUB_WEBHOOK_SECRET", "SMEE_URL", "EMBEDDING_MODEL", "EMBEDDING_DIM",
	}
	for _, k := range keys {
		t.Setenv(k, "")
	}
	for k, v := range overrides {
		t.Setenv(k, v)
	}
	// Load() reads .env from the working directory; tests run in the package
	// dir, which has none, so only the environment above is in play.
}

func TestLoadDefaultsToMockMode(t *testing.T) {
	setEnv(t, map[string]string{"GITHUB_TOKEN": "gh-token"})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLMMode != LLMModeMock {
		t.Errorf("LLMMode = %q, want %q — mock must be the default so a stray run cannot bill the user", cfg.LLMMode, LLMModeMock)
	}
	if cfg.EmbeddingDim != 384 {
		t.Errorf("EmbeddingDim = %d, want 384", cfg.EmbeddingDim)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want info", cfg.LogLevel)
	}
}

func TestMockModeDoesNotRequireAnthropicKey(t *testing.T) {
	setEnv(t, map[string]string{"GITHUB_TOKEN": "gh-token", "LLM_MODE": "mock"})

	if _, err := Load(); err != nil {
		t.Fatalf("mock mode should not require an Anthropic key, got: %v", err)
	}
}

func TestLiveModeRequiresAnthropicKey(t *testing.T) {
	setEnv(t, map[string]string{"GITHUB_TOKEN": "gh-token", "LLM_MODE": "live"})

	_, err := Load()
	if err == nil {
		t.Fatal("expected live mode without a key to fail validation")
	}
	if !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Errorf("error should name the missing key, got: %v", err)
	}
}

func TestMissingGitHubTokenIsRejected(t *testing.T) {
	setEnv(t, nil)

	_, err := Load()
	if err == nil {
		t.Fatal("expected missing GITHUB_TOKEN to fail validation")
	}
	if !strings.Contains(err.Error(), "GITHUB_TOKEN") {
		t.Errorf("error should name the missing token, got: %v", err)
	}
}

func TestUnknownLLMModeIsRejected(t *testing.T) {
	setEnv(t, map[string]string{"GITHUB_TOKEN": "gh-token", "LLM_MODE": "yolo"})

	if _, err := Load(); err == nil {
		t.Fatal("expected unknown LLM_MODE to fail validation")
	}
}

// The whole point of LogValue: a Config can be handed to slog without any
// chance of a credential reaching the log sink (spec §29.3).
func TestLogValueNeverLeaksSecrets(t *testing.T) {
	const (
		ghSecret        = "ghp-super-secret-value"
		anthropicSecret = "sk-ant-super-secret-value"
		webhookSecret   = "webhook-super-secret-value"
	)
	setEnv(t, map[string]string{
		"GITHUB_TOKEN":          ghSecret,
		"ANTHROPIC_API_KEY":     anthropicSecret,
		"GITHUB_WEBHOOK_SECRET": webhookSecret,
		"NEO4J_PASSWORD":        "neo4j-super-secret-value",
	})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
	logger.Info("config", "config", cfg)
	out := sb.String()

	for _, secret := range []string{ghSecret, anthropicSecret, webhookSecret, "neo4j-super-secret-value"} {
		if strings.Contains(out, secret) {
			t.Errorf("secret %q leaked into log output: %s", secret, out)
		}
	}
	// Presence flags should still be reported, so operators can debug config.
	if !strings.Contains(out, "github_token_set=true") {
		t.Errorf("expected github_token_set=true in output, got: %s", out)
	}
	if !strings.Contains(out, "anthropic_key_set=true") {
		t.Errorf("expected anthropic_key_set=true in output, got: %s", out)
	}
}

func TestRepoMirrorPath(t *testing.T) {
	setEnv(t, map[string]string{"GITHUB_TOKEN": "gh-token", "DATA_DIR": "./data"})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := cfg.RepoMirrorPath("repo-123")
	if !strings.HasSuffix(got, "repo-123.git") {
		t.Errorf("RepoMirrorPath = %q, want a .git suffix", got)
	}
	// DATA_DIR must be absolute so worker CWD can never change where mirrors land.
	if strings.HasPrefix(got, ".") {
		t.Errorf("RepoMirrorPath = %q, want an absolute path", got)
	}
}
