// Package registry tracks indexed repositories and their synchronization state
// (spec §8.1). It is the operational counterpart to the Neo4j graph: the graph
// says what a repository contains, the registry says how current that is.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Status is the repository lifecycle state (spec §8.1).
type Status string

const (
	StatusRegistered      Status = "registered"
	StatusCloning         Status = "cloning"
	StatusInitialIndex    Status = "initial_index"
	StatusReady           Status = "ready"
	StatusSyncQueued      Status = "sync_queued"
	StatusSyncing         Status = "syncing"
	StatusEnriching       Status = "enriching"
	StatusFailed          Status = "failed"
	StatusRebuildRequired Status = "rebuild_required"
	StatusDisabled        Status = "disabled"
	StatusDeleted         Status = "deleted"
)

// ErrNotFound is returned when no repository matches the lookup.
var ErrNotFound = errors.New("repository not registered")

// Repository is a registry entry (spec §8.1).
type Repository struct {
	ID                       string            `json:"id"`
	GitHubRepositoryID       int64             `json:"github_repository_id"`
	Owner                    string            `json:"owner"`
	Name                     string            `json:"name"`
	Visibility               string            `json:"visibility"`
	DefaultBranch            string            `json:"default_branch"`
	IndexedBranch            string            `json:"indexed_branch"`
	IndexedCommit            *string           `json:"indexed_commit"`
	TargetCommit             *string           `json:"target_commit"`
	Status                   Status            `json:"status"`
	ParserConfig             map[string]any    `json:"parser_config"`
	ParserVersions           map[string]string `json:"parser_versions"`
	GraphSchemaVersion       string            `json:"graph_schema_version"`
	SemanticExtractorVersion string            `json:"semantic_extractor_version"`
	LastWebhookAt            *time.Time        `json:"last_webhook_at"`
	LastSyncAt               *time.Time        `json:"last_sync_at"`
	LastReconciledAt         *time.Time        `json:"last_reconciled_at"`
	LastError                *string           `json:"last_error"`
	RetryCount               int               `json:"retry_count"`
	RebuildRequired          bool              `json:"rebuild_required"`
	CreatedAt                time.Time         `json:"created_at"`
	UpdatedAt                time.Time         `json:"updated_at"`
}

// FullName is the owner/name form used in logs and API responses.
func (r *Repository) FullName() string { return r.Owner + "/" + r.Name }

// IsBehind reports whether the graph is behind the latest known commit —
// the condition daily reconciliation looks for (spec §9.7).
func (r *Repository) IsBehind() bool {
	if r.TargetCommit == nil {
		return false
	}
	if r.IndexedCommit == nil {
		return true // never indexed
	}
	return *r.IndexedCommit != *r.TargetCommit
}

// Registry is the repository store.
type Registry struct {
	pool *pgxpool.Pool
}

// New constructs a Registry over the given pool.
func New(pool *pgxpool.Pool) *Registry { return &Registry{pool: pool} }

const selectColumns = `
	id::text, github_repository_id, owner, name, visibility,
	default_branch, indexed_branch, indexed_commit, target_commit, status,
	parser_config, parser_versions, graph_schema_version, semantic_extractor_version,
	last_webhook_at, last_sync_at, last_reconciled_at, last_error,
	retry_count, rebuild_required, created_at, updated_at`

// RegisterParams describes a repository to register.
type RegisterParams struct {
	GitHubRepositoryID int64
	Owner              string
	Name               string
	Visibility         string
	DefaultBranch      string
	// IndexedBranch defaults to DefaultBranch when empty.
	IndexedBranch            string
	GraphSchemaVersion       string
	SemanticExtractorVersion string
}

// Register inserts a repository, or returns the existing entry if the GitHub
// repository ID is already known. Registration is keyed on the numeric GitHub
// ID rather than owner/name, so a renamed or transferred repository resolves to
// the same registry row instead of being registered twice (spec §12.2).
func (r *Registry) Register(ctx context.Context, p RegisterParams) (*Repository, error) {
	if p.IndexedBranch == "" {
		p.IndexedBranch = p.DefaultBranch
	}
	if p.GraphSchemaVersion == "" {
		p.GraphSchemaVersion = "1.0.0"
	}
	if p.SemanticExtractorVersion == "" {
		p.SemanticExtractorVersion = "1.0.0"
	}

	row := r.pool.QueryRow(ctx, `
		INSERT INTO repositories (
			github_repository_id, owner, name, visibility,
			default_branch, indexed_branch, status,
			graph_schema_version, semantic_extractor_version
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (github_repository_id) DO UPDATE SET
			-- Refresh mutable GitHub-side metadata; never clobber sync state.
			owner          = EXCLUDED.owner,
			name           = EXCLUDED.name,
			visibility     = EXCLUDED.visibility,
			default_branch = EXCLUDED.default_branch,
			updated_at     = NOW()
		RETURNING `+selectColumns,
		p.GitHubRepositoryID, p.Owner, p.Name, p.Visibility,
		p.DefaultBranch, p.IndexedBranch, StatusRegistered,
		p.GraphSchemaVersion, p.SemanticExtractorVersion,
	)
	return scanRepository(row)
}

// Get looks up a repository by its PetFolio UUID.
func (r *Registry) Get(ctx context.Context, id string) (*Repository, error) {
	row := r.pool.QueryRow(ctx, `SELECT `+selectColumns+` FROM repositories WHERE id = $1::uuid`, id)
	return scanRepository(row)
}

// GetByGitHubID looks up a repository by its GitHub numeric ID. This is the
// lookup webhooks use, since payloads carry the numeric ID (spec §12.2).
func (r *Registry) GetByGitHubID(ctx context.Context, githubID int64) (*Repository, error) {
	row := r.pool.QueryRow(ctx, `SELECT `+selectColumns+` FROM repositories WHERE github_repository_id = $1`, githubID)
	return scanRepository(row)
}

// List returns all registered repositories, newest first.
func (r *Registry) List(ctx context.Context) ([]*Repository, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+selectColumns+` FROM repositories ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("listing repositories: %w", err)
	}
	defer rows.Close()

	var out []*Repository
	for rows.Next() {
		repo, err := scanRepository(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, repo)
	}
	return out, rows.Err()
}

// SetStatus updates lifecycle status. A non-empty errMsg is recorded and
// increments the retry counter; an empty one clears the previous error.
func (r *Registry) SetStatus(ctx context.Context, id string, status Status, errMsg string) error {
	var lastErr *string
	if errMsg != "" {
		lastErr = &errMsg
	}
	_, err := r.pool.Exec(ctx, `
		UPDATE repositories SET
			status      = $2,
			last_error  = $3,
			retry_count = CASE WHEN $3::text IS NULL THEN 0 ELSE retry_count + 1 END,
			updated_at  = NOW()
		WHERE id = $1::uuid`, id, status, lastErr)
	if err != nil {
		return fmt.Errorf("setting status for %s: %w", id, err)
	}
	return nil
}

// SetTargetCommit records the newest known commit and marks the repository
// dirty. Webhook debouncing works by calling this repeatedly while at most one
// job runs: the worker always syncs to whatever the latest target is, so pushes
// B, C and D collapse into a single A→D sync (spec §9.3).
func (r *Registry) SetTargetCommit(ctx context.Context, id, sha string, fromWebhook bool) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE repositories SET
			target_commit   = $2,
			last_webhook_at = CASE WHEN $3 THEN NOW() ELSE last_webhook_at END,
			updated_at      = NOW()
		WHERE id = $1::uuid`, id, sha, fromWebhook)
	if err != nil {
		return fmt.Errorf("setting target commit for %s: %w", id, err)
	}
	return nil
}

// AdvanceCheckpoint moves indexed_commit forward and marks the sync successful.
//
// This must be called only after every structural graph mutation has been
// committed (spec §9.4). Calling it earlier is exactly the corruption mode
// §36.5 warns about: a failed job that leaves the checkpoint claiming work that
// was never applied.
func (r *Registry) AdvanceCheckpoint(ctx context.Context, id, sha string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE repositories SET
			indexed_commit = $2,
			status         = $3,
			last_sync_at   = NOW(),
			last_error     = NULL,
			retry_count    = 0,
			updated_at     = NOW()
		WHERE id = $1::uuid`, id, sha, StatusReady)
	if err != nil {
		return fmt.Errorf("advancing checkpoint for %s: %w", id, err)
	}
	return nil
}

// MarkReconciled records a completed reconciliation pass (spec §9.7).
func (r *Registry) MarkReconciled(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx,
		`UPDATE repositories SET last_reconciled_at = NOW(), updated_at = NOW() WHERE id = $1::uuid`, id)
	if err != nil {
		return fmt.Errorf("marking reconciled for %s: %w", id, err)
	}
	return nil
}

// SetParserVersion records the parser version used for a language (spec §11.7).
// A change here is a rebuild trigger (§9.8).
func (r *Registry) SetParserVersion(ctx context.Context, id, language, version string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE repositories SET
			parser_versions = parser_versions || jsonb_build_object($2::text, $3::text),
			updated_at      = NOW()
		WHERE id = $1::uuid`, id, language, version)
	if err != nil {
		return fmt.Errorf("setting parser version for %s: %w", id, err)
	}
	return nil
}

// RequireRebuild flags a repository for a full rebuild (spec §9.8).
func (r *Registry) RequireRebuild(ctx context.Context, id, reason string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE repositories SET
			rebuild_required = TRUE,
			status           = $2,
			last_error       = $3,
			updated_at       = NOW()
		WHERE id = $1::uuid`, id, StatusRebuildRequired, reason)
	if err != nil {
		return fmt.Errorf("flagging rebuild for %s: %w", id, err)
	}
	return nil
}

// rowScanner is satisfied by both pgx.Row and pgx.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanRepository(row rowScanner) (*Repository, error) {
	var r Repository
	var parserConfig, parserVersions []byte

	err := row.Scan(
		&r.ID, &r.GitHubRepositoryID, &r.Owner, &r.Name, &r.Visibility,
		&r.DefaultBranch, &r.IndexedBranch, &r.IndexedCommit, &r.TargetCommit, &r.Status,
		&parserConfig, &parserVersions, &r.GraphSchemaVersion, &r.SemanticExtractorVersion,
		&r.LastWebhookAt, &r.LastSyncAt, &r.LastReconciledAt, &r.LastError,
		&r.RetryCount, &r.RebuildRequired, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scanning repository: %w", err)
	}

	if len(parserConfig) > 0 {
		if err := json.Unmarshal(parserConfig, &r.ParserConfig); err != nil {
			return nil, fmt.Errorf("decoding parser_config for %s: %w", r.ID, err)
		}
	}
	if len(parserVersions) > 0 {
		if err := json.Unmarshal(parserVersions, &r.ParserVersions); err != nil {
			return nil, fmt.Errorf("decoding parser_versions for %s: %w", r.ID, err)
		}
	}
	return &r, nil
}

// Delete removes a repository from the registry.
//
// Every repository-scoped table declares ON DELETE CASCADE, so sync jobs,
// locks and search documents go with it in the same statement. Webhook
// deliveries deliberately survive with a NULL repository — they are a record of
// what arrived, and losing that would hide a delivery that was accepted before
// the repository was removed.
//
// The Neo4j subgraph and the on-disk mirror are not this package's to delete;
// the caller is responsible for those.
func (r *Registry) Delete(ctx context.Context, id string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM repositories WHERE id = $1::uuid`, id)
	if err != nil {
		return fmt.Errorf("deleting repository %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
