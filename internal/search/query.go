package search

import (
	"context"
	"fmt"

	"github.com/pgvector/pgvector-go"
)

// Hit is one search result with its provenance intact, so anything retrieved
// can be cited (spec §21.4).
type Hit struct {
	EntityID     string `json:"entity_id"`
	EntityType   string `json:"entity_type"`
	Text         string `json:"text"`
	SourceFile   string `json:"source_file"`
	SourceCommit string `json:"source_commit"`
	StartLine    int    `json:"start_line"`
	EndLine      int    `json:"end_line"`
	// VectorScore and TextScore are the raw per-channel scores; Score is the
	// fused value actually used for ranking.
	VectorScore float64 `json:"vector_score"`
	TextScore   float64 `json:"text_score"`
	Score       float64 `json:"score"`
	Channel     string  `json:"channel"`
}

// Searcher runs hybrid retrieval over the search index.
type Searcher struct {
	ix *Indexer
}

// NewSearcher constructs a Searcher.
func NewSearcher(ix *Indexer) *Searcher { return &Searcher{ix: ix} }

// HybridOptions tunes a hybrid query.
type HybridOptions struct {
	RepositoryUUID string
	Limit          int
	// EntityTypes restricts the search; empty means all.
	EntityTypes []string
	// VectorWeight and TextWeight fuse the two channels. Text is weighted
	// slightly higher by default because exact identifier matches are the
	// strongest signal in a code corpus (spec §20.6 "Text: exact matches").
	VectorWeight float64
	TextWeight   float64
}

func (o *HybridOptions) applyDefaults() {
	if o.Limit <= 0 {
		o.Limit = 20
	}
	if o.VectorWeight == 0 && o.TextWeight == 0 {
		o.VectorWeight = 0.45
		o.TextWeight = 0.55
	}
}

// Hybrid runs vector and full-text retrieval and fuses the results.
//
// Both channels run independently and are merged by weighted score rather than
// by rank position: a document found by both channels should outrank one found
// strongly by only one, which is the whole point of hybrid retrieval (§20.6).
func (s *Searcher) Hybrid(ctx context.Context, query string, opts HybridOptions) ([]Hit, error) {
	opts.applyDefaults()

	vecHits, err := s.vectorSearch(ctx, query, opts)
	if err != nil {
		return nil, err
	}
	textHits, err := s.textSearch(ctx, query, opts)
	if err != nil {
		return nil, err
	}

	merged := map[string]*Hit{}
	for _, h := range vecHits {
		copied := h
		copied.Score = opts.VectorWeight * h.VectorScore
		copied.Channel = "vector"
		merged[h.EntityID] = &copied
	}
	for _, h := range textHits {
		if existing, ok := merged[h.EntityID]; ok {
			existing.TextScore = h.TextScore
			existing.Score += opts.TextWeight * h.TextScore
			existing.Channel = "hybrid"
			continue
		}
		copied := h
		copied.Score = opts.TextWeight * h.TextScore
		copied.Channel = "text"
		merged[h.EntityID] = &copied
	}

	out := make([]Hit, 0, len(merged))
	for _, h := range merged {
		out = append(out, *h)
	}
	sortHitsByScore(out)

	if len(out) > opts.Limit {
		out = out[:opts.Limit]
	}
	return out, nil
}

func (s *Searcher) vectorSearch(ctx context.Context, query string, opts HybridOptions) ([]Hit, error) {
	vecs, err := s.ix.embedder.Embed(ctx, []string{query})
	if err != nil {
		return nil, fmt.Errorf("embedding query: %w", err)
	}

	// `<=>` is pgvector cosine distance in [0,2]; convert to a [0,1] similarity.
	rows, err := s.ix.pool.Query(ctx, `
		SELECT entity_id, entity_type, text,
		       coalesce(source_file, ''), coalesce(source_commit, ''),
		       coalesce(start_line, 0), coalesce(end_line, 0),
		       1 - (embedding <=> $2) AS similarity
		FROM search_documents
		WHERE repository_id = $1::uuid
		  AND active
		  AND embedding IS NOT NULL
		  AND ($3::text[] IS NULL OR entity_type = ANY($3))
		ORDER BY embedding <=> $2
		LIMIT $4`,
		opts.RepositoryUUID, pgvector.NewVector(vecs[0]),
		nullIfEmptySlice(opts.EntityTypes), opts.Limit*3)
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	defer rows.Close()

	var out []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.EntityID, &h.EntityType, &h.Text,
			&h.SourceFile, &h.SourceCommit, &h.StartLine, &h.EndLine, &h.VectorScore); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Searcher) textSearch(ctx context.Context, query string, opts HybridOptions) ([]Hit, error) {
	// The query is reduced to its lexemes and joined with OR, then ranked.
	//
	// This matters more than it looks: websearch_to_tsquery and plainto_tsquery
	// both join terms with AND, so a natural-language question like "how does
	// PetDB recover after crashes" requires every term to appear in a single
	// document and therefore matches almost nothing. OR-plus-ranking is the
	// correct shape for question-style input — ts_rank_cd still rewards
	// documents containing more of the terms.
	//
	// Passing the raw query through to_tsvector rather than interpolating it
	// into a tsquery string keeps this injection-safe.
	rows, err := s.ix.pool.Query(ctx, `
		WITH q AS (
			SELECT to_tsquery('english',
				array_to_string(tsvector_to_array(to_tsvector('english', $2)), ' | ')
			) AS tsq
		)
		SELECT entity_id, entity_type, text,
		       coalesce(source_file, ''), coalesce(source_commit, ''),
		       coalesce(start_line, 0), coalesce(end_line, 0),
		       ts_rank_cd(tsv, q.tsq) AS rank
		FROM search_documents, q
		WHERE repository_id = $1::uuid
		  AND active
		  AND ($3::text[] IS NULL OR entity_type = ANY($3))
		  AND tsv @@ q.tsq
		ORDER BY rank DESC
		LIMIT $4`,
		opts.RepositoryUUID, query, nullIfEmptySlice(opts.EntityTypes), opts.Limit*3)
	if err != nil {
		return nil, fmt.Errorf("text search: %w", err)
	}
	defer rows.Close()

	var out []Hit
	var maxRank float64
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.EntityID, &h.EntityType, &h.Text,
			&h.SourceFile, &h.SourceCommit, &h.StartLine, &h.EndLine, &h.TextScore); err != nil {
			return nil, err
		}
		if h.TextScore > maxRank {
			maxRank = h.TextScore
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// ts_rank_cd is unbounded, so it must be mapped into [0,1] to fuse with
	// cosine similarity — but NOT by dividing by the batch maximum.
	//
	// Max-relative normalization always awards 1.0 to the best hit in the
	// result set, however weak that hit actually is. That destroys absolute
	// relevance: a question with nothing to do with the repository still
	// produced a top score of 1.0, which made the insufficient-evidence check
	// (spec §21.5) unable to tell an on-topic question from an off-topic one.
	//
	// A saturating transform preserves absolute meaning instead: rank 0.05
	// maps to ~0.5, rank 0.2 to ~0.8, and a near-zero rank stays near zero.
	const halfSaturation = 0.05
	for i := range out {
		r := out[i].TextScore
		out[i].TextScore = r / (r + halfSaturation)
	}
	_ = maxRank // retained for diagnostics; no longer used for scaling
	return out, nil
}

func sortHitsByScore(hits []Hit) {
	// Insertion sort: result sets here are small (tens), and this keeps the
	// ordering stable for equal scores so output is deterministic.
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && hits[j].Score > hits[j-1].Score; j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
}

func nullIfEmptySlice(s []string) any {
	if len(s) == 0 {
		return nil
	}
	return s
}
