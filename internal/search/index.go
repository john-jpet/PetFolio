// Package search maintains the text and vector index that supplies semantic
// recall alongside graph traversal (spec §19, §20.6).
//
// Neo4j remains the structural source of truth; this store holds only
// search-oriented projections of graph entities (spec §19.1).
package search

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/john-jpet/petfolio/internal/embed"
)

// EntityType classifies what a search document describes.
const (
	EntityDocChunk = "documentation_chunk"
	EntitySymbol   = "symbol"
	EntityCommit   = "commit"
	EntityFile     = "file"
)

// Document is one row of the search index (spec §19.2).
type Document struct {
	EntityID     string
	EntityType   string
	RepositoryID string
	ProjectID    string
	Text         string
	ContentHash  string
	SourceCommit string
	SourceFile   string
	StartLine    int
	EndLine      int
	Metadata     map[string]any
}

// Indexer writes search documents and their embeddings.
type Indexer struct {
	pool     *pgxpool.Pool
	embedder embed.Embedder
}

// NewIndexer constructs a search indexer.
func NewIndexer(pool *pgxpool.Pool, e embed.Embedder) *Indexer {
	return &Indexer{pool: pool, embedder: e}
}

// Upsert writes documents and embeds any whose content changed.
//
// Keyed on (entity_id, content_hash): re-indexing unchanged content is a no-op
// rather than a re-embed, which is the content-hash caching §36.6 calls for to
// keep enrichment cost proportional to actual change.
func (ix *Indexer) Upsert(ctx context.Context, repositoryUUID string, docs []Document) (inserted, skipped int, err error) {
	if len(docs) == 0 {
		return 0, 0, nil
	}

	// Find which (entity, hash) pairs already have an embedding.
	entityIDs := make([]string, 0, len(docs))
	hashes := make([]string, 0, len(docs))
	for _, d := range docs {
		entityIDs = append(entityIDs, d.EntityID)
		hashes = append(hashes, d.ContentHash)
	}

	// Rows embedded by a *different* model are deliberately not treated as
	// present: changing the embedding model must trigger re-embedding of the
	// affected rows, which is precisely what the per-row model versioning in
	// spec §19.4 exists to enable — and it stays a re-embed, never a graph
	// rebuild.
	existing := map[string]bool{}
	rows, err := ix.pool.Query(ctx, `
		SELECT entity_id, content_hash
		FROM search_documents
		WHERE entity_id = ANY($1)
		  AND embedding IS NOT NULL
		  AND embedding_model = $2
		  AND embedding_dim = $3`,
		entityIDs, ix.embedder.Model(), ix.embedder.Dimensions())
	if err != nil {
		return 0, 0, fmt.Errorf("checking existing search documents: %w", err)
	}
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			rows.Close()
			return 0, 0, err
		}
		existing[id+"\x1f"+hash] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	var pending []Document
	for _, d := range docs {
		if existing[d.EntityID+"\x1f"+d.ContentHash] {
			skipped++
			continue
		}
		pending = append(pending, d)
	}
	if len(pending) == 0 {
		return 0, skipped, nil
	}

	texts := make([]string, len(pending))
	for i, d := range pending {
		texts[i] = d.Text
	}
	vectors, err := ix.embedder.Embed(ctx, texts)
	if err != nil {
		return 0, skipped, fmt.Errorf("embedding %d documents: %w", len(texts), err)
	}
	if len(vectors) != len(pending) {
		return 0, skipped, fmt.Errorf("embedder returned %d vectors for %d texts", len(vectors), len(pending))
	}

	batch := &pgx.Batch{}
	for i, d := range pending {
		batch.Queue(`
			INSERT INTO search_documents (
				entity_id, entity_type, repository_id, project_id, text,
				content_hash, source_commit, source_file, start_line, end_line,
				embedding, embedding_model, embedding_dim, embedded_at,
				metadata, active, updated_at
			) VALUES (
				$1, $2, $3::uuid, $4, $5,
				$6, $7, $8, $9, $10,
				$11, $12, $13, NOW(),
				$14, TRUE, NOW()
			)
			ON CONFLICT (entity_id, content_hash) DO UPDATE SET
				text            = EXCLUDED.text,
				embedding       = EXCLUDED.embedding,
				embedding_model = EXCLUDED.embedding_model,
				embedding_dim   = EXCLUDED.embedding_dim,
				embedded_at     = NOW(),
				metadata        = EXCLUDED.metadata,
				active          = TRUE,
				updated_at      = NOW()`,
			d.EntityID, d.EntityType, repositoryUUID, nullIfEmpty(d.ProjectID), d.Text,
			d.ContentHash, nullIfEmpty(d.SourceCommit), nullIfEmpty(d.SourceFile), d.StartLine, d.EndLine,
			pgvector.NewVector(vectors[i]), ix.embedder.Model(), ix.embedder.Dimensions(),
			d.Metadata,
		)
	}

	results := ix.pool.SendBatch(ctx, batch)
	defer results.Close()
	for i := 0; i < len(pending); i++ {
		if _, err := results.Exec(); err != nil {
			return inserted, skipped, fmt.Errorf("writing search document %q: %w", pending[i].EntityID, err)
		}
		inserted++
	}
	return inserted, skipped, nil
}

// DeactivateStale marks documents for entities that no longer exist.
// Superseded rows are deactivated, not deleted, so a rollback can revive them.
func (ix *Indexer) DeactivateStale(ctx context.Context, repositoryUUID string, liveEntityIDs []string) (int64, error) {
	tag, err := ix.pool.Exec(ctx, `
		UPDATE search_documents
		SET active = FALSE, updated_at = NOW()
		WHERE repository_id = $1::uuid
		  AND active
		  AND NOT (entity_id = ANY($2))`,
		repositoryUUID, liveEntityIDs)
	if err != nil {
		return 0, fmt.Errorf("deactivating stale search documents: %w", err)
	}
	return tag.RowsAffected(), nil
}

// DeactivateSupersededHashes deactivates older rows for entities whose content
// changed, leaving exactly one active row per entity.
func (ix *Indexer) DeactivateSupersededHashes(ctx context.Context, repositoryUUID string) (int64, error) {
	tag, err := ix.pool.Exec(ctx, `
		UPDATE search_documents sd
		SET active = FALSE, updated_at = NOW()
		WHERE sd.repository_id = $1::uuid
		  AND sd.active
		  AND sd.updated_at < (
			SELECT max(inner_sd.updated_at)
			FROM search_documents inner_sd
			WHERE inner_sd.entity_id = sd.entity_id
		  )`, repositoryUUID)
	if err != nil {
		return 0, fmt.Errorf("deactivating superseded search documents: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Stats reports index coverage.
func (ix *Indexer) Stats(ctx context.Context, repositoryUUID string) (total, embedded int64, byType map[string]int64, err error) {
	byType = map[string]int64{}
	rows, err := ix.pool.Query(ctx, `
		SELECT entity_type, count(*), count(embedding)
		FROM search_documents
		WHERE repository_id = $1::uuid AND active
		GROUP BY entity_type`, repositoryUUID)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("reading search stats: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var t string
		var n, e int64
		if err := rows.Scan(&t, &n, &e); err != nil {
			return 0, 0, nil, err
		}
		byType[t] = n
		total += n
		embedded += e
	}
	return total, embedded, byType, rows.Err()
}

func nullIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}
