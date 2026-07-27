package embed

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

// MiniLM geometry. Fixed by the model, not configurable.
const (
	miniLMDims   = 384
	miniLMMaxSeq = 256 // model supports 512; 256 covers our chunks and halves compute
)

// ONNXEmbedder runs a sentence-transformer model locally via onnxruntime.
//
// This is the real semantic encoder: unlike the lexical fallback, it relates
// terms that share meaning without sharing characters. Everything runs on this
// machine — no text leaves the process, which is what makes §35.8's local-only
// mode achievable and keeps documentation and source out of any hosted service.
type ONNXEmbedder struct {
	tokenizer *WordPieceTokenizer
	modelPath string

	// onnxruntime sessions are not safe for concurrent use.
	mu      sync.Mutex
	session *ort.DynamicAdvancedSession
}

// ONNXConfig locates the model artifacts.
type ONNXConfig struct {
	// LibraryPath is the onnxruntime shared library.
	LibraryPath string
	// ModelPath is the .onnx file.
	ModelPath string
	// VocabPath is the BERT vocab.txt.
	VocabPath string
}

// DefaultONNXConfig derives artifact paths from a models directory, using the
// platform's shared-library name.
func DefaultONNXConfig(modelsDir string) ONNXConfig {
	lib := "libonnxruntime.so"
	switch runtime.GOOS {
	case "windows":
		lib = "onnxruntime.dll"
	case "darwin":
		lib = "libonnxruntime.dylib"
	}
	return ONNXConfig{
		LibraryPath: filepath.Join(modelsDir, "onnxruntime", lib),
		ModelPath:   filepath.Join(modelsDir, "all-MiniLM-L6-v2", "model.onnx"),
		VocabPath:   filepath.Join(modelsDir, "all-MiniLM-L6-v2", "vocab.txt"),
	}
}

// Available reports whether all artifacts are present, so the caller can fall
// back to the lexical embedder instead of failing to start.
func (c ONNXConfig) Available() bool {
	for _, p := range []string{c.LibraryPath, c.ModelPath, c.VocabPath} {
		if _, err := os.Stat(p); err != nil {
			return false
		}
	}
	return true
}

// initOnce guards process-wide onnxruntime initialization, which must happen
// exactly once regardless of how many embedders are constructed.
var (
	initOnce sync.Once
	initErr  error
)

// NewONNXEmbedder loads the model and prepares an inference session.
func NewONNXEmbedder(cfg ONNXConfig) (*ONNXEmbedder, error) {
	if !cfg.Available() {
		return nil, fmt.Errorf("onnx artifacts missing (looked for %s, %s, %s)",
			cfg.LibraryPath, cfg.ModelPath, cfg.VocabPath)
	}

	initOnce.Do(func() {
		ort.SetSharedLibraryPath(cfg.LibraryPath)
		initErr = ort.InitializeEnvironment()
	})
	if initErr != nil {
		return nil, fmt.Errorf("initializing onnxruntime: %w", initErr)
	}

	tok, err := LoadWordPieceVocab(cfg.VocabPath)
	if err != nil {
		return nil, err
	}

	// Input names are fixed by the exported sentence-transformers graph.
	session, err := ort.NewDynamicAdvancedSession(
		cfg.ModelPath,
		[]string{"input_ids", "attention_mask", "token_type_ids"},
		[]string{"last_hidden_state"},
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("creating onnx session from %q: %w", cfg.ModelPath, err)
	}

	return &ONNXEmbedder{tokenizer: tok, modelPath: cfg.ModelPath, session: session}, nil
}

// Model identifies the encoder, recorded per row (spec §19.4).
func (e *ONNXEmbedder) Model() string { return "all-MiniLM-L6-v2" }

// Dimensions is the embedding width.
func (e *ONNXEmbedder) Dimensions() int { return miniLMDims }

// Close releases the inference session.
func (e *ONNXEmbedder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.session != nil {
		err := e.session.Destroy()
		e.session = nil
		return err
	}
	return nil
}

// Embed encodes each text into a normalized sentence vector.
func (e *ONNXEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))

	// Batched to bound peak memory: the tensor is batch × seq × 384 floats,
	// and a whole repository's symbols at once would be gigabytes.
	const batchSize = 16
	for start := 0; start < len(texts); start += batchSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(start+batchSize, len(texts))
		vecs, err := e.embedBatch(texts[start:end])
		if err != nil {
			return nil, err
		}
		copy(out[start:end], vecs)
	}
	return out, nil
}

func (e *ONNXEmbedder) embedBatch(texts []string) ([][]float32, error) {
	batch := len(texts)
	if batch == 0 {
		return nil, nil
	}

	encoded := make([][]int64, batch)
	masks := make([][]int64, batch)
	seqLen := 0
	for i, t := range texts {
		ids, mask := e.tokenizer.Encode(t, miniLMMaxSeq)
		encoded[i], masks[i] = ids, mask
		if len(ids) > seqLen {
			seqLen = len(ids)
		}
	}
	if seqLen == 0 {
		seqLen = 2
	}

	// Pad to the longest sequence in this batch rather than to the model
	// maximum: padding to 256 when the batch's longest is 40 would waste ~6x
	// the compute for identical output.
	flatIDs := make([]int64, batch*seqLen)
	flatMask := make([]int64, batch*seqLen)
	flatTypes := make([]int64, batch*seqLen) // all zeros: single-segment input

	padID := e.tokenizer.vocab[tokenPAD]
	for i := 0; i < batch; i++ {
		for j := 0; j < seqLen; j++ {
			idx := i*seqLen + j
			if j < len(encoded[i]) {
				flatIDs[idx] = encoded[i][j]
				flatMask[idx] = masks[i][j]
			} else {
				flatIDs[idx] = padID
				flatMask[idx] = 0
			}
		}
	}

	shape := ort.NewShape(int64(batch), int64(seqLen))

	idsTensor, err := ort.NewTensor(shape, flatIDs)
	if err != nil {
		return nil, fmt.Errorf("creating input_ids tensor: %w", err)
	}
	defer idsTensor.Destroy()

	maskTensor, err := ort.NewTensor(shape, flatMask)
	if err != nil {
		return nil, fmt.Errorf("creating attention_mask tensor: %w", err)
	}
	defer maskTensor.Destroy()

	typesTensor, err := ort.NewTensor(shape, flatTypes)
	if err != nil {
		return nil, fmt.Errorf("creating token_type_ids tensor: %w", err)
	}
	defer typesTensor.Destroy()

	outputShape := ort.NewShape(int64(batch), int64(seqLen), miniLMDims)
	outTensor, err := ort.NewEmptyTensor[float32](outputShape)
	if err != nil {
		return nil, fmt.Errorf("creating output tensor: %w", err)
	}
	defer outTensor.Destroy()

	e.mu.Lock()
	err = e.session.Run(
		[]ort.Value{idsTensor, maskTensor, typesTensor},
		[]ort.Value{outTensor},
	)
	e.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("running inference: %w", err)
	}

	hidden := outTensor.GetData()
	return meanPoolAndNormalize(hidden, flatMask, batch, seqLen, miniLMDims), nil
}

// meanPoolAndNormalize converts token-level hidden states into one vector per
// input.
//
// Mean pooling over non-padding tokens is what sentence-transformers does for
// this model — taking the [CLS] token instead produces markedly worse
// similarity, since MiniLM was trained with mean pooling in the objective.
func meanPoolAndNormalize(hidden []float32, mask []int64, batch, seqLen, dims int) [][]float32 {
	out := make([][]float32, batch)

	for b := 0; b < batch; b++ {
		vec := make([]float32, dims)
		var counted float32

		for s := 0; s < seqLen; s++ {
			if mask[b*seqLen+s] == 0 {
				continue // padding contributes nothing
			}
			counted++
			base := (b*seqLen + s) * dims
			for d := 0; d < dims; d++ {
				vec[d] += hidden[base+d]
			}
		}

		if counted > 0 {
			for d := range vec {
				vec[d] /= counted
			}
		}

		// L2 normalize so cosine similarity is a plain dot product, matching
		// what the pgvector index expects.
		var norm float64
		for _, v := range vec {
			norm += float64(v) * float64(v)
		}
		if norm > 0 {
			inv := float32(1 / math.Sqrt(norm))
			for d := range vec {
				vec[d] *= inv
			}
		}
		out[b] = vec
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
