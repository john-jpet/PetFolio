package parser

import (
	"regexp"
	"strings"
)

// MarkdownParserVersion is the documentation adapter's version (spec §11.7).
const MarkdownParserVersion = "1.0.0"

// Document is a parsed Markdown file (spec §15.1).
type Document struct {
	Path        string    `json:"path"`
	Title       string    `json:"title"`
	ContentHash string    `json:"content_hash"`
	Sections    []Section `json:"sections"`
	Version     string    `json:"parser_version"`
}

// Section is a heading-delimited region of a document.
type Section struct {
	// HeadingPath is the ancestry of headings down to this one, so a chunk can
	// be cited as "README > Architecture > Recovery" (spec §15.1).
	HeadingPath []string `json:"heading_path"`
	Level       int      `json:"level"`
	Title       string   `json:"title"`
	StartLine   int      `json:"start_line"`
	EndLine     int      `json:"end_line"`
	Chunks      []Chunk  `json:"chunks"`
}

// HeadingPathString renders the heading path for display and identity.
func (s Section) HeadingPathString() string { return strings.Join(s.HeadingPath, " > ") }

// Chunk is an embeddable unit of documentation.
//
// Chunked rather than embedded whole: embedding an entire document as one
// record destroys retrieval precision (spec §19.3).
type Chunk struct {
	Ordinal     int      `json:"ordinal"`
	Text        string   `json:"text"`
	StartLine   int      `json:"start_line"`
	EndLine     int      `json:"end_line"`
	ContentHash string   `json:"content_hash"`
	CodeBlocks  []string `json:"code_blocks"`
	Links       []string `json:"links"`
	// FileRefs are repository paths mentioned in the text, used to link
	// documentation to the code it describes (spec §15.1).
	FileRefs []string `json:"file_refs"`
	// SymbolRefs are identifier-like tokens that may name symbols. Candidates
	// only — the indexer resolves them against the real symbol table.
	SymbolRefs []string `json:"symbol_refs"`
	// DirRefs are directory or package paths mentioned in inline code, e.g.
	// `internal/wal`. In practice READMEs describe architecture at package
	// granularity far more often than by file, so these carry most of a
	// document's linkage to the code graph.
	DirRefs []string `json:"dir_refs"`
}

var (
	atxHeadingRe  = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)
	fenceRe       = regexp.MustCompile("^\\s*(```|~~~)")
	mdLinkRe      = regexp.MustCompile(`\[[^\]]*\]\(([^)]+)\)`)
	inlineCodeRe  = regexp.MustCompile("`([^`\n]+)`")
	filePathRe    = regexp.MustCompile(`\b[\w./-]+\.(?:go|ts|tsx|js|jsx|py|c|h|cc|cpp|hpp|kt|md|mod|sum|yaml|yml|json|toml)\b`)
	symbolTokenRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*$`)
	// A path-shaped token whose final segment carries no extension:
	// `internal/wal` and `github.com/x/y` match; `data/000001.sst` and
	// `wal/active.wal` do not — those are files, not packages.
	dirRefRe = regexp.MustCompile(`^[\w.-]+(?:/[\w-]+)+/?$`)
)

// maxChunkBytes bounds a chunk so retrieval returns a focused excerpt rather
// than a whole section.
const maxChunkBytes = 1200

// ParseMarkdown splits a Markdown document into sections and chunks.
//
// Deterministic and rule-based (spec §15.2): headings, fences, links and paths
// are all syntactic. No LLM is involved in producing this structure — the LLM
// only ever consumes it.
func ParseMarkdown(filePath string, src []byte) *Document {
	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")

	doc := &Document{
		Path:        filePath,
		ContentHash: hashBytes(src),
		Version:     MarkdownParserVersion,
	}

	// A preamble section captures content before the first heading, which is
	// often the most important prose in a README.
	current := Section{HeadingPath: []string{}, Level: 0, Title: "", StartLine: 1}
	var body []string
	bodyStart := 1

	// headingStack tracks ancestry so each section knows its full path.
	var headingStack []string
	inFence := false

	flush := func(endLine int) {
		current.EndLine = endLine
		current.Chunks = chunkLines(body, bodyStart)
		if len(current.Chunks) > 0 || current.Title != "" {
			doc.Sections = append(doc.Sections, current)
		}
		body = nil
	}

	for i, line := range lines {
		lineNo := i + 1

		if fenceRe.MatchString(line) {
			inFence = !inFence
			body = append(body, line)
			continue
		}
		// Headings inside a fence are code, not structure.
		if inFence {
			body = append(body, line)
			continue
		}

		m := atxHeadingRe.FindStringSubmatch(line)
		if m == nil {
			body = append(body, line)
			continue
		}

		flush(lineNo - 1)

		level := len(m[1])
		title := strings.TrimSpace(m[2])

		// Pop deeper-or-equal headings, then push this one.
		if level-1 < len(headingStack) {
			headingStack = headingStack[:level-1]
		}
		for len(headingStack) < level-1 {
			headingStack = append(headingStack, "") // skipped level
		}
		headingStack = append(headingStack, title)

		if doc.Title == "" && level == 1 {
			doc.Title = title
		}

		pathCopy := make([]string, len(headingStack))
		copy(pathCopy, headingStack)

		current = Section{
			HeadingPath: pathCopy,
			Level:       level,
			Title:       title,
			StartLine:   lineNo,
		}
		bodyStart = lineNo + 1
	}
	flush(len(lines))

	if doc.Title == "" {
		doc.Title = filePath
	}
	return doc
}

// chunkLines groups body lines into bounded chunks, splitting on blank lines so
// a chunk never begins mid-paragraph, and never splitting a fenced code block.
func chunkLines(lines []string, startLine int) []Chunk {
	var chunks []Chunk
	var buf []string
	bufStart := startLine
	inFence := false

	// emit derives the chunk's line range from the buffer's non-blank content
	// rather than its full extent. Blank padding — including the phantom final
	// element produced by a file's trailing newline — would otherwise push
	// EndLine past the last real line, and citations slice source by these
	// numbers (spec §21.4 requires line ranges valid for the indexed commit).
	emit := func() {
		first, last := -1, -1
		for i, l := range buf {
			if strings.TrimSpace(l) != "" {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		if first < 0 {
			buf = nil
			return
		}
		text := strings.TrimSpace(strings.Join(buf[first:last+1], "\n"))
		chunks = append(chunks, buildChunk(len(chunks), text, bufStart+first, bufStart+last))
		buf = nil
	}

	size := 0
	for i, line := range lines {
		lineNo := startLine + i

		if fenceRe.MatchString(line) {
			inFence = !inFence
		}

		if len(buf) == 0 {
			bufStart = lineNo
		}
		buf = append(buf, line)
		size += len(line) + 1

		atBoundary := !inFence && strings.TrimSpace(line) == ""
		if atBoundary && size >= maxChunkBytes {
			emit()
			size = 0
		}
	}
	if len(buf) > 0 {
		emit()
	}
	return chunks
}

func buildChunk(ordinal int, text string, startLine, endLine int) Chunk {
	c := Chunk{
		Ordinal:     ordinal,
		Text:        text,
		StartLine:   startLine,
		EndLine:     endLine,
		ContentHash: hashBytes([]byte(text)),
	}

	// Fenced code blocks, kept whole so retrieval can show real examples.
	var current []string
	inFence := false
	for _, line := range strings.Split(text, "\n") {
		if fenceRe.MatchString(line) {
			if inFence {
				if block := strings.TrimSpace(strings.Join(current, "\n")); block != "" {
					c.CodeBlocks = append(c.CodeBlocks, block)
				}
				current = nil
			}
			inFence = !inFence
			continue
		}
		if inFence {
			current = append(current, line)
		}
	}

	for _, m := range mdLinkRe.FindAllStringSubmatch(text, -1) {
		c.Links = append(c.Links, m[1])
	}

	c.FileRefs = dedupe(filePathRe.FindAllString(text, -1))

	// Inline-code spans are the reliable signal for code mentions in prose;
	// scanning all capitalized words would flood the graph with false links.
	var symbols, dirs []string
	for _, m := range inlineCodeRe.FindAllStringSubmatch(text, -1) {
		tok := strings.TrimSpace(m[1])
		tok = strings.TrimSuffix(tok, "()")

		switch {
		case dirRefRe.MatchString(tok):
			// A slash-bearing token with no file extension is a package or
			// directory path, not a symbol.
			dirs = append(dirs, strings.Trim(tok, "/"))
		case symbolTokenRe.MatchString(tok) && !strings.Contains(tok, "/"):
			symbols = append(symbols, tok)
		}
	}
	c.SymbolRefs = dedupe(symbols)
	c.DirRefs = dedupe(dirs)

	return c
}

func dedupe(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// ChunkCount reports the total chunks across all sections.
func (d *Document) ChunkCount() int {
	n := 0
	for _, s := range d.Sections {
		n += len(s.Chunks)
	}
	return n
}
