package embed

import (
	"context"
	"math"
	"testing"
)

func embedOne(t *testing.T, e Embedder, text string) []float32 {
	t.Helper()
	vecs, err := e.Embed(context.Background(), []string{text})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	return vecs[0]
}

func TestEmbedIsDeterministic(t *testing.T) {
	e := NewHashingEmbedder(384)
	a := embedOne(t, e, "replay the write-ahead log on startup")
	b := embedOne(t, e, "replay the write-ahead log on startup")

	if CosineSimilarity(a, b) < 0.9999 {
		t.Error("identical text must produce identical vectors")
	}
}

func TestEmbedIsNormalized(t *testing.T) {
	e := NewHashingEmbedder(384)
	v := embedOne(t, e, "crash recovery replays durable WAL frames")

	var norm float64
	for _, x := range v {
		norm += float64(x) * float64(x)
	}
	// Normalization is what lets the store use cosine distance directly.
	if math.Abs(math.Sqrt(norm)-1.0) > 1e-5 {
		t.Errorf("vector L2 norm = %v, want 1.0", math.Sqrt(norm))
	}
}

func TestEmbedDimensions(t *testing.T) {
	e := NewHashingEmbedder(384)
	if got := len(embedOne(t, e, "hello")); got != 384 {
		t.Errorf("vector length = %d, want 384", got)
	}
	if e.Dimensions() != 384 {
		t.Errorf("Dimensions() = %d, want 384", e.Dimensions())
	}
}

// The property that makes this useful for retrieval at all: related text must
// score above unrelated text.
func TestRelatedTextScoresHigherThanUnrelated(t *testing.T) {
	e := NewHashingEmbedder(384)

	query := embedOne(t, e, "how does the database recover after a crash")
	related := embedOne(t, e, "on startup the engine replays the write-ahead log to recover from a crash")
	unrelated := embedOne(t, e, "the bloom filter uses ten bits per key with seven hash functions")

	relScore := CosineSimilarity(query, related)
	unrelScore := CosineSimilarity(query, unrelated)

	if relScore <= unrelScore {
		t.Errorf("related text scored %.4f, unrelated scored %.4f — ranking is inverted", relScore, unrelScore)
	}
}

// Morphological variants should partially match, which is the point of the
// character n-gram features.
func TestMorphologicalVariantsMatch(t *testing.T) {
	e := NewHashingEmbedder(384)

	base := embedOne(t, e, "recovery")
	variant := embedOne(t, e, "recovers")
	unrelated := embedOne(t, e, "bloom")

	if CosineSimilarity(base, variant) <= CosineSimilarity(base, unrelated) {
		t.Error("morphological variants should score above unrelated terms")
	}
}

// Identifier conventions must bridge to prose, or symbol names never match the
// questions people actually ask.
func TestIdentifierSplittingBridgesToProse(t *testing.T) {
	e := NewHashingEmbedder(384)

	prose := embedOne(t, e, "write ahead log")
	snake := embedOne(t, e, "write_ahead_log")
	camel := embedOne(t, e, "writeAheadLog")
	unrelated := embedOne(t, e, "compaction picker tiers")

	if CosineSimilarity(prose, snake) <= CosineSimilarity(prose, unrelated) {
		t.Error("snake_case identifier should match the equivalent prose")
	}
	if CosineSimilarity(prose, camel) <= CosineSimilarity(prose, unrelated) {
		t.Error("camelCase identifier should match the equivalent prose")
	}
}

func TestEmbedEmptyText(t *testing.T) {
	e := NewHashingEmbedder(384)
	v := embedOne(t, e, "")
	if len(v) != 384 {
		t.Errorf("empty text should still yield a full-width vector, got %d", len(v))
	}
	// An all-zero vector is correct here; it simply matches nothing.
	for _, x := range v {
		if x != 0 {
			return
		}
	}
}

func TestEmbedBatch(t *testing.T) {
	e := NewHashingEmbedder(384)
	vecs, err := e.Embed(context.Background(), []string{"one", "two", "three"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vecs) != 3 {
		t.Fatalf("got %d vectors, want 3", len(vecs))
	}
}

func TestModelIsRecorded(t *testing.T) {
	// Recorded per row so a model change triggers re-embedding (spec §19.4).
	if NewHashingEmbedder(384).Model() == "" {
		t.Error("Model() must return a non-empty identifier")
	}
}
