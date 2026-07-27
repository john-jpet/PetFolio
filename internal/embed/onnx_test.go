package embed

import (
	"context"
	"math"
	"path/filepath"
	"testing"
)

// newONNX loads the real model, skipping when artifacts are absent so a clean
// checkout still passes.
func newONNX(t *testing.T) *ONNXEmbedder {
	t.Helper()
	cfg := DefaultONNXConfig(filepath.Join("..", "..", "models"))
	if !cfg.Available() {
		t.Skip("ONNX model artifacts not downloaded; skipping")
	}
	e, err := NewONNXEmbedder(cfg)
	if err != nil {
		t.Fatalf("NewONNXEmbedder: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func TestWordPieceTokenizer(t *testing.T) {
	cfg := DefaultONNXConfig(filepath.Join("..", "..", "models"))
	if !cfg.Available() {
		t.Skip("vocab not downloaded")
	}
	tok, err := LoadWordPieceVocab(cfg.VocabPath)
	if err != nil {
		t.Fatalf("LoadWordPieceVocab: %v", err)
	}

	if got := tok.Size(); got != 30522 {
		t.Errorf("vocab size = %d, want 30522 for bert-base-uncased", got)
	}

	ids, mask := tok.Encode("write ahead log", 256)
	if len(ids) != len(mask) {
		t.Fatalf("ids and mask lengths differ: %d vs %d", len(ids), len(mask))
	}
	// Framing must be [CLS] ... [SEP] or the model sees malformed input.
	if ids[0] != tok.vocab[tokenCLS] {
		t.Error("first token must be [CLS]")
	}
	if ids[len(ids)-1] != tok.vocab[tokenSEP] {
		t.Error("last token must be [SEP]")
	}
	if len(ids) < 5 {
		t.Errorf("expected at least CLS + 3 words + SEP, got %d tokens", len(ids))
	}
	for _, m := range mask {
		if m != 1 {
			t.Error("unpadded input should have an all-ones attention mask")
		}
	}
}

func TestWordPieceTruncates(t *testing.T) {
	cfg := DefaultONNXConfig(filepath.Join("..", "..", "models"))
	if !cfg.Available() {
		t.Skip("vocab not downloaded")
	}
	tok, err := LoadWordPieceVocab(cfg.VocabPath)
	if err != nil {
		t.Fatal(err)
	}

	long := ""
	for i := 0; i < 500; i++ {
		long += "recovery "
	}
	ids, _ := tok.Encode(long, 64)
	if len(ids) > 64 {
		t.Errorf("Encode produced %d tokens, exceeding the 64 limit", len(ids))
	}
	if ids[len(ids)-1] != tok.vocab[tokenSEP] {
		t.Error("truncated input must still terminate with [SEP]")
	}
}

func TestWordPieceSubwordSplitting(t *testing.T) {
	cfg := DefaultONNXConfig(filepath.Join("..", "..", "models"))
	if !cfg.Available() {
		t.Skip("vocab not downloaded")
	}
	tok, err := LoadWordPieceVocab(cfg.VocabPath)
	if err != nil {
		t.Fatal(err)
	}
	// A rare compound should split into subwords rather than collapse to [UNK],
	// which is the whole point of WordPiece for identifier-heavy corpora.
	ids, _ := tok.Encode("memtable", 256)
	inner := ids[1 : len(ids)-1]
	if len(inner) < 2 {
		t.Errorf("expected 'memtable' to split into subwords, got %d pieces", len(inner))
	}
	for _, id := range inner {
		if id == tok.vocab[tokenUNK] {
			t.Error("'memtable' should decompose into known subwords, not [UNK]")
		}
	}
}

func TestONNXEmbedShape(t *testing.T) {
	e := newONNX(t)
	vecs, err := e.Embed(context.Background(), []string{"crash recovery", "bloom filter"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vecs) != 2 {
		t.Fatalf("got %d vectors, want 2", len(vecs))
	}
	for i, v := range vecs {
		if len(v) != miniLMDims {
			t.Errorf("vector %d has width %d, want %d", i, len(v), miniLMDims)
		}
		var norm float64
		for _, x := range v {
			norm += float64(x) * float64(x)
		}
		if math.Abs(math.Sqrt(norm)-1.0) > 1e-4 {
			t.Errorf("vector %d L2 norm = %v, want 1.0", i, math.Sqrt(norm))
		}
	}
}

func TestONNXDeterministic(t *testing.T) {
	e := newONNX(t)
	ctx := context.Background()

	a, err := e.Embed(ctx, []string{"replay the write-ahead log"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Embed(ctx, []string{"replay the write-ahead log"})
	if err != nil {
		t.Fatal(err)
	}
	if sim := CosineSimilarity(a[0], b[0]); sim < 0.9999 {
		t.Errorf("identical input produced different vectors (similarity %v)", sim)
	}
}

// Batching must not change results: padding is masked out, so a text embedded
// alone and in a batch of mixed lengths must agree.
func TestONNXBatchingIsPaddingInvariant(t *testing.T) {
	e := newONNX(t)
	ctx := context.Background()

	solo, err := e.Embed(ctx, []string{"crash recovery"})
	if err != nil {
		t.Fatal(err)
	}
	batched, err := e.Embed(ctx, []string{
		"crash recovery",
		"a substantially longer sentence that forces the batch to pad the shorter one considerably further than it would otherwise need",
	})
	if err != nil {
		t.Fatal(err)
	}

	if sim := CosineSimilarity(solo[0], batched[0]); sim < 0.999 {
		t.Errorf("padding changed the embedding (similarity %v) — attention mask is not being applied correctly", sim)
	}
}

// The capability that justifies downloading a 90 MB model: relating terms that
// share meaning without sharing characters. The lexical embedder cannot do this.
func TestONNXCapturesSemanticSimilarity(t *testing.T) {
	e := newONNX(t)
	ctx := context.Background()

	texts := []string{
		"how does the database recover after a crash",                       // 0: query
		"on startup the engine replays durable log frames to restore state", // 1: semantically related, few shared words
		"the bloom filter uses ten bits per key with seven hashes",          // 2: unrelated
	}
	vecs, err := e.Embed(ctx, texts)
	if err != nil {
		t.Fatal(err)
	}

	related := CosineSimilarity(vecs[0], vecs[1])
	unrelated := CosineSimilarity(vecs[0], vecs[2])

	t.Logf("semantic similarity: related=%.4f unrelated=%.4f", related, unrelated)
	if related <= unrelated {
		t.Errorf("semantically related text scored %.4f, below unrelated %.4f", related, unrelated)
	}

	// Compare against the lexical embedder on the same pair. The point is not
	// that lexical fails outright, but that it separates the two much less.
	lex := NewHashingEmbedder(384)
	lexVecs, err := lex.Embed(ctx, texts)
	if err != nil {
		t.Fatal(err)
	}
	lexMargin := CosineSimilarity(lexVecs[0], lexVecs[1]) - CosineSimilarity(lexVecs[0], lexVecs[2])
	onnxMargin := related - unrelated
	t.Logf("discrimination margin: onnx=%.4f lexical=%.4f", onnxMargin, lexMargin)

	if onnxMargin <= lexMargin {
		t.Errorf("ONNX margin %.4f did not exceed lexical margin %.4f — the model is not adding value",
			onnxMargin, lexMargin)
	}
}

func TestONNXEmptyAndUnicode(t *testing.T) {
	e := newONNX(t)
	vecs, err := e.Embed(context.Background(), []string{"", "café ☕ résumé", "日本語"})
	if err != nil {
		t.Fatalf("Embed must tolerate empty and non-ASCII input: %v", err)
	}
	for i, v := range vecs {
		if len(v) != miniLMDims {
			t.Errorf("vector %d has width %d", i, len(v))
		}
	}
}
