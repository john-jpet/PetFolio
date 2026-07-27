package parser

import (
	"strings"
	"testing"
)

func TestParseMarkdownSections(t *testing.T) {
	doc := ParseMarkdown("README.md", []byte(`# PetDB

An embedded LSM storage engine.

## Architecture

Layers are compacted in the background.

### Recovery

On startup the engine replays the write-ahead log.

## Benchmarks

Numbers below.
`))

	if doc.Title != "PetDB" {
		t.Errorf("Title = %q, want PetDB", doc.Title)
	}

	byTitle := map[string]Section{}
	for _, s := range doc.Sections {
		byTitle[s.Title] = s
	}

	recovery, ok := byTitle["Recovery"]
	if !ok {
		t.Fatalf("Recovery section missing; got %v", sectionTitles(doc))
	}
	if recovery.Level != 3 {
		t.Errorf("Recovery level = %d, want 3", recovery.Level)
	}
	// The heading path is what makes a citation legible ("PetDB > Architecture
	// > Recovery") rather than a bare line number.
	want := []string{"PetDB", "Architecture", "Recovery"}
	if strings.Join(recovery.HeadingPath, ">") != strings.Join(want, ">") {
		t.Errorf("Recovery heading path = %v, want %v", recovery.HeadingPath, want)
	}

	// A sibling heading must pop back up, not nest under Recovery.
	bench, ok := byTitle["Benchmarks"]
	if !ok {
		t.Fatal("Benchmarks section missing")
	}
	if len(bench.HeadingPath) != 2 || bench.HeadingPath[1] != "Benchmarks" {
		t.Errorf("Benchmarks heading path = %v, want [PetDB Benchmarks]", bench.HeadingPath)
	}
}

func TestParseMarkdownCapturesPreamble(t *testing.T) {
	// Content before the first heading is often the most useful prose in a
	// README and must not be dropped.
	doc := ParseMarkdown("README.md", []byte(`This project is a storage engine.

# Title

Body.
`))
	found := false
	for _, s := range doc.Sections {
		for _, c := range s.Chunks {
			if strings.Contains(c.Text, "This project is a storage engine") {
				found = true
			}
		}
	}
	if !found {
		t.Error("preamble text before the first heading was dropped")
	}
}

// Headings inside fenced code are code, not document structure.
func TestParseMarkdownIgnoresHeadingsInsideFences(t *testing.T) {
	doc := ParseMarkdown("README.md", []byte("# Real\n\n```sh\n# not a heading\necho hi\n```\n\n## Also Real\n"))

	for _, s := range doc.Sections {
		if s.Title == "not a heading" {
			t.Error("a comment inside a fenced block was treated as a heading")
		}
	}
	titles := sectionTitles(doc)
	if !contains(titles, "Real") || !contains(titles, "Also Real") {
		t.Errorf("expected both real headings, got %v", titles)
	}
}

func TestChunkExtractsReferences(t *testing.T) {
	doc := ParseMarkdown("README.md", []byte("# Recovery\n\nSee `internal/wal/reader.go` and call `Replay()` after `Engine.Open`.\nDetails in [the design doc](docs/design.md).\n\n```go\nfunc Replay() error { return nil }\n```\n"))

	var all Chunk
	for _, s := range doc.Sections {
		for _, c := range s.Chunks {
			all.FileRefs = append(all.FileRefs, c.FileRefs...)
			all.SymbolRefs = append(all.SymbolRefs, c.SymbolRefs...)
			all.Links = append(all.Links, c.Links...)
			all.CodeBlocks = append(all.CodeBlocks, c.CodeBlocks...)
		}
	}

	if !contains(all.FileRefs, "internal/wal/reader.go") {
		t.Errorf("FileRefs = %v, want internal/wal/reader.go", all.FileRefs)
	}
	if !contains(all.SymbolRefs, "Replay") {
		t.Errorf("SymbolRefs = %v, want Replay (trailing () stripped)", all.SymbolRefs)
	}
	if !contains(all.SymbolRefs, "Engine.Open") {
		t.Errorf("SymbolRefs = %v, want qualified Engine.Open", all.SymbolRefs)
	}
	if !contains(all.Links, "docs/design.md") {
		t.Errorf("Links = %v, want docs/design.md", all.Links)
	}
	if len(all.CodeBlocks) == 0 {
		t.Error("expected the fenced go block to be captured")
	}
	// A path inside inline code is a file reference, not a symbol.
	if contains(all.SymbolRefs, "internal/wal/reader.go") {
		t.Error("a file path must not be recorded as a symbol reference")
	}
}

func TestChunkLineRangesAreAccurate(t *testing.T) {
	doc := ParseMarkdown("README.md", []byte("# Title\n\nLine three.\n"))

	for _, s := range doc.Sections {
		for _, c := range s.Chunks {
			if c.StartLine <= 0 || c.EndLine < c.StartLine {
				t.Errorf("bad chunk range %d-%d", c.StartLine, c.EndLine)
			}
			// Citations slice source by these numbers, so they must be real.
			if c.EndLine > 3 {
				t.Errorf("chunk EndLine = %d, beyond the 3-line document", c.EndLine)
			}
		}
	}
}

func TestChunkContentHashStable(t *testing.T) {
	src := []byte("# A\n\nSome prose.\n")
	if ParseMarkdown("r.md", src).ContentHash != ParseMarkdown("r.md", src).ContentHash {
		t.Error("document content hash must be deterministic")
	}
	if ParseMarkdown("r.md", src).ContentHash == ParseMarkdown("r.md", []byte("# A\n\nOther prose.\n")).ContentHash {
		t.Error("content hash must change with content")
	}
}

func TestParseMarkdownEmpty(t *testing.T) {
	doc := ParseMarkdown("empty.md", []byte(""))
	if doc.ChunkCount() != 0 {
		t.Errorf("empty document should have no chunks, got %d", doc.ChunkCount())
	}
	if doc.Title != "empty.md" {
		t.Errorf("untitled document should fall back to its path, got %q", doc.Title)
	}
}

func sectionTitles(d *Document) []string {
	var out []string
	for _, s := range d.Sections {
		if s.Title != "" {
			out = append(out, s.Title)
		}
	}
	return out
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}
