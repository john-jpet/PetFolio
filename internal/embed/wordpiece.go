package embed

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"unicode"
)

// BERT special tokens, per the model's tokenizer_config.json.
const (
	tokenCLS = "[CLS]"
	tokenSEP = "[SEP]"
	tokenPAD = "[PAD]"
	tokenUNK = "[UNK]"
)

// WordPieceTokenizer implements BERT's uncased WordPiece tokenization.
//
// Hand-rolled rather than pulled from a dependency because the algorithm is
// small and fully specified, and because the alternatives bind to native
// tokenizer libraries — another shared object to ship for no benefit at this
// vocabulary size.
type WordPieceTokenizer struct {
	vocab      map[string]int64
	maxWordLen int
}

// LoadWordPieceVocab reads a BERT vocab.txt, one token per line, where a
// token's ID is its zero-based line number.
func LoadWordPieceVocab(path string) (*WordPieceTokenizer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening vocab %q: %w", path, err)
	}
	defer f.Close()

	vocab := make(map[string]int64, 32000)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var id int64
	for scanner.Scan() {
		// Only the trailing newline is stripped: some vocab entries are
		// meaningful whitespace-adjacent tokens, and TrimSpace would corrupt them.
		token := strings.TrimRight(scanner.Text(), "\r\n")
		vocab[token] = id
		id++
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading vocab %q: %w", path, err)
	}

	for _, required := range []string{tokenCLS, tokenSEP, tokenPAD, tokenUNK} {
		if _, ok := vocab[required]; !ok {
			return nil, fmt.Errorf("vocab %q is missing the required token %s", path, required)
		}
	}

	return &WordPieceTokenizer{vocab: vocab, maxWordLen: 100}, nil
}

// Size reports the vocabulary size.
func (t *WordPieceTokenizer) Size() int { return len(t.vocab) }

// Encode converts text into token IDs with [CLS]/[SEP] framing, truncating to
// maxLen. It returns the IDs and a parallel attention mask.
func (t *WordPieceTokenizer) Encode(text string, maxLen int) (ids []int64, mask []int64) {
	if maxLen < 2 {
		maxLen = 2 // must fit at least [CLS] and [SEP]
	}

	ids = append(ids, t.vocab[tokenCLS])
	// Reserve room for the closing [SEP].
	budget := maxLen - 2

	for _, word := range basicTokenize(text) {
		if budget <= 0 {
			break
		}
		for _, piece := range t.wordPieces(word) {
			if budget <= 0 {
				break
			}
			ids = append(ids, piece)
			budget--
		}
	}
	ids = append(ids, t.vocab[tokenSEP])

	mask = make([]int64, len(ids))
	for i := range mask {
		mask[i] = 1
	}
	return ids, mask
}

// wordPieces greedily splits a word into the longest matching subword units,
// prefixing continuation pieces with "##" as BERT expects.
func (t *WordPieceTokenizer) wordPieces(word string) []int64 {
	if len(word) > t.maxWordLen {
		return []int64{t.vocab[tokenUNK]}
	}

	runes := []rune(word)
	var out []int64
	start := 0

	for start < len(runes) {
		end := len(runes)
		var matched int64 = -1

		for end > start {
			sub := string(runes[start:end])
			if start > 0 {
				sub = "##" + sub
			}
			if id, ok := t.vocab[sub]; ok {
				matched = id
				break
			}
			end--
		}

		if matched < 0 {
			// No subword covers this position: the whole word is unknown.
			// Partial pieces would misrepresent it, so discard them.
			return []int64{t.vocab[tokenUNK]}
		}
		out = append(out, matched)
		start = end
	}
	return out
}

// basicTokenize lowercases, strips accents, and splits on whitespace and
// punctuation — BERT's pre-tokenization step for an uncased model.
func basicTokenize(text string) []string {
	var out []string
	var current strings.Builder

	flush := func() {
		if current.Len() > 0 {
			out = append(out, current.String())
			current.Reset()
		}
	}

	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsSpace(r):
			flush()
		case isPunctuation(r):
			// Punctuation becomes its own token rather than being dropped;
			// BERT's vocabulary contains these and they carry signal.
			flush()
			out = append(out, string(r))
		case unicode.Is(unicode.Mn, r):
			// Combining marks are removed for an uncased/accent-stripping model.
		default:
			current.WriteRune(r)
		}
	}
	flush()
	return out
}

// isPunctuation matches BERT's definition: Unicode punctuation plus the ASCII
// symbol ranges, which Go's unicode.IsPunct does not cover.
func isPunctuation(r rune) bool {
	if unicode.IsPunct(r) {
		return true
	}
	return (r >= '!' && r <= '/') || (r >= ':' && r <= '@') ||
		(r >= '[' && r <= '`') || (r >= '{' && r <= '~')
}
