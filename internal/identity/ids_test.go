package identity

import (
	"testing"

	"github.com/john-jpet/petfolio/internal/parser"
)

func TestRepositoryIDUsesNumericGitHubID(t *testing.T) {
	// Keyed on the numeric ID precisely so owner/name changes don't fork identity.
	if got, want := RepositoryID(1291699624), "repo:1291699624"; got != want {
		t.Errorf("RepositoryID = %q, want %q", got, want)
	}
}

func TestSymbolIDIsDeterministic(t *testing.T) {
	in := SymbolIDInput{
		RepositoryID:  "repo:1",
		Language:      parser.LanguageGo,
		Kind:          parser.KindMethod,
		QualifiedName: "wal.Writer.Append",
		Signature:     "func(Writer) Append([]byte) error",
		Namespace:     "wal",
		FileID:        "file:repo:1:abc",
	}
	if SymbolID(in) != SymbolID(in) {
		t.Error("SymbolID must be deterministic for identical input")
	}
}

// Each documented identity component (spec §12.4) must actually affect the ID;
// a component that doesn't is a silent collision waiting to happen.
func TestSymbolIDVariesWithEachComponent(t *testing.T) {
	base := SymbolIDInput{
		RepositoryID:  "repo:1",
		Language:      parser.LanguageGo,
		Kind:          parser.KindMethod,
		QualifiedName: "wal.Writer.Append",
		Signature:     "func(Writer) Append([]byte) error",
		Namespace:     "wal",
		FileID:        "file:repo:1:abc",
	}
	baseID := SymbolID(base)

	mutations := map[string]func(*SymbolIDInput){
		"repository": func(i *SymbolIDInput) { i.RepositoryID = "repo:2" },
		"language":   func(i *SymbolIDInput) { i.Language = parser.LanguagePython },
		"kind":       func(i *SymbolIDInput) { i.Kind = parser.KindFunction },
		"qualified":  func(i *SymbolIDInput) { i.QualifiedName = "wal.Writer.Write" },
		"signature":  func(i *SymbolIDInput) { i.Signature = "func(Writer) Append(string) error" },
		"namespace":  func(i *SymbolIDInput) { i.Namespace = "sstable" },
		"file":       func(i *SymbolIDInput) { i.FileID = "file:repo:1:def" },
	}
	for name, mutate := range mutations {
		v := base
		mutate(&v)
		if SymbolID(v) == baseID {
			t.Errorf("changing %s did not change the symbol ID", name)
		}
	}
}

// Concepts are shared across repositories (spec §18.4), so label variants must
// converge on one node or cross-project concept search fragments.
func TestConceptIDNormalizesVariants(t *testing.T) {
	variants := []string{
		"Write-Ahead Logging",
		"write ahead logging",
		"  Write_Ahead   Logging  ",
		"WRITE-AHEAD-LOGGING",
	}
	want := ConceptID(variants[0])
	for _, v := range variants[1:] {
		if got := ConceptID(v); got != want {
			t.Errorf("ConceptID(%q) = %q, want %q", v, got, want)
		}
	}
	if ConceptID("Bloom Filters") == want {
		t.Error("distinct concepts must not collide")
	}
}

// A file's identity is seeded from where it was first seen, so a later move
// keeps the same logical ID (spec §12.3).
func TestLogicalFileIDStableAcrossPaths(t *testing.T) {
	original := LogicalFileID("repo:1", "engine/wal.go", "abc123")
	// Same seed inputs must always reproduce the ID, even when called later
	// from a context where the file now lives elsewhere.
	if LogicalFileID("repo:1", "engine/wal.go", "abc123") != original {
		t.Error("LogicalFileID must be deterministic")
	}
	if LogicalFileID("repo:1", "internal/wal/wal.go", "abc123") == original {
		t.Error("a different first-seen path must yield a different logical ID")
	}
}

func TestEvidenceIDTracksSourceSpan(t *testing.T) {
	a := EvidenceID("repo:1", "file:1", 41, 127, "excerpt-hash", "concept-miner")
	if a != EvidenceID("repo:1", "file:1", 41, 127, "excerpt-hash", "concept-miner") {
		t.Error("EvidenceID must be deterministic")
	}
	// A shifted range is different evidence and must be revalidatable (§14.5).
	if a == EvidenceID("repo:1", "file:1", 42, 128, "excerpt-hash", "concept-miner") {
		t.Error("a different line range must yield different evidence identity")
	}
}
