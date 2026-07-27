// Package embed produces vector representations of text for semantic recall
// (spec §19.3).
//
// The Embedder interface exists because the embedding model is expected to
// change: spec §19.4 requires model, version and dimension to be recorded per
// row precisely so swapping models triggers targeted re-embedding rather than
// a graph rebuild.
package embed

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
	"unicode"
)

// Embedder turns text into vectors.
type Embedder interface {
	// Embed returns one vector per input text, each L2-normalized so cosine
	// similarity reduces to a dot product.
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	// Model identifies the model, recorded on every row (spec §19.4).
	Model() string
	// Dimensions is the vector width.
	Dimensions() int
}

// HashingEmbedder is a dependency-free lexical embedder.
//
// It projects word unigrams, word bigrams and character 4-grams into a fixed
// number of dimensions using the hashing trick, with sublinear term-frequency
// scaling and L2 normalization. That makes it a compressed TF-IDF-like
// representation.
//
// It is deliberately NOT presented as a semantic model: it captures lexical
// and morphological overlap, so "crash recovery" scores highly against "recover
// after a crash", but it will not relate "durability" to "fsync" the way a
// trained sentence encoder does. It exists so the whole retrieval pipeline —
// storage, indexing, hybrid merge, ranking — is exercised end-to-end with no
// model download, and so the vector half degrades gracefully rather than being
// absent. Swap in a trained model via this same interface when one is
// available; spec §19.4 versioning makes that a re-embed, not a rebuild.
type HashingEmbedder struct {
	dims int
}

// NewHashingEmbedder builds a lexical embedder of the given width.
func NewHashingEmbedder(dims int) *HashingEmbedder {
	if dims <= 0 {
		dims = 384
	}
	return &HashingEmbedder{dims: dims}
}

// Model reports the model identifier recorded alongside each vector.
func (h *HashingEmbedder) Model() string { return "hashing-lexical-v1" }

// Dimensions reports the vector width.
func (h *HashingEmbedder) Dimensions() int { return h.dims }

// Embed vectorizes each input.
func (h *HashingEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = h.embedOne(t)
	}
	return out, nil
}

func (h *HashingEmbedder) embedOne(text string) []float32 {
	counts := make(map[uint32]float64)

	add := func(feature string, weight float64) {
		sum := fnv.New32a()
		_, _ = sum.Write([]byte(feature))
		hv := sum.Sum32()
		bucket := hv % uint32(h.dims)
		// A sign bit derived from a different part of the hash keeps unrelated
		// features from systematically accumulating in the same direction.
		if hv&0x80000000 != 0 {
			counts[bucket] -= weight
		} else {
			counts[bucket] += weight
		}
	}

	words := tokenizeWords(text)
	for _, w := range words {
		add("w:"+w, 1.0)
	}
	for i := 0; i+1 < len(words); i++ {
		add("b:"+words[i]+"_"+words[i+1], 0.7)
	}
	// Character n-grams give partial credit for morphological variants
	// ("recover" / "recovery" / "recovers") that word features would miss.
	for _, w := range words {
		if len(w) < 5 {
			continue
		}
		for i := 0; i+4 <= len(w); i++ {
			add("c:"+w[i:i+4], 0.3)
		}
	}

	vec := make([]float32, h.dims)
	var norm float64
	for bucket, raw := range counts {
		// Sublinear scaling: a term repeated ten times is not ten times as
		// informative, and this keeps long documents from dominating.
		scaled := math.Copysign(1+math.Log(1+math.Abs(raw)), raw)
		vec[bucket] = float32(scaled)
		norm += scaled * scaled
	}

	if norm > 0 {
		inv := float32(1 / math.Sqrt(norm))
		for i := range vec {
			vec[i] *= inv
		}
	}
	return vec
}

// tokenizeWords lowercases and splits on non-alphanumerics, preserving the
// underscore so identifiers like `write_ahead_log` survive as one token where
// meaningful and as parts where not.
func tokenizeWords(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})

	out := make([]string, 0, len(fields)*2)
	for _, f := range fields {
		if len(f) == 0 || len(f) > 40 {
			continue
		}
		out = append(out, f)
		// Also emit underscore-separated parts, so `write_ahead_log` matches
		// prose that says "write ahead log".
		if strings.Contains(f, "_") {
			for _, part := range strings.Split(f, "_") {
				if len(part) > 1 {
					out = append(out, part)
				}
			}
		}
		// Split camelCase identifiers for the same reason.
		if camel := splitCamel(f); len(camel) > 1 {
			out = append(out, camel...)
		}
	}
	return out
}

func splitCamel(s string) []string {
	var parts []string
	start := 0
	runes := []rune(s)
	for i := 1; i < len(runes); i++ {
		if unicode.IsUpper(runes[i]) && !unicode.IsUpper(runes[i-1]) {
			if i-start > 1 {
				parts = append(parts, strings.ToLower(string(runes[start:i])))
			}
			start = i
		}
	}
	if start > 0 && len(runes)-start > 1 {
		parts = append(parts, strings.ToLower(string(runes[start:])))
	}
	return parts
}

// CosineSimilarity returns the similarity of two normalized vectors.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}
