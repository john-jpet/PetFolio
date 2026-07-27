package identity

import (
	"testing"

	"github.com/john-jpet/petfolio/internal/parser"
)

const (
	testRepoID = "repo:1291699624"
	testFileID = "file:repo:1291699624:abc123"
)

func sym(name, qn, sig, contentHash, structHash string) parser.Symbol {
	return parser.Symbol{
		Kind:           parser.KindFunction,
		Name:           name,
		QualifiedName:  qn,
		Signature:      sig,
		Namespace:      "wal",
		Language:       parser.LanguageGo,
		ContentHash:    contentHash,
		StructuralHash: structHash,
	}
}

// toExisting converts a parsed symbol into the graph-side record it would
// become, mirroring what the mutation layer stores.
func toExisting(s parser.Symbol) ExistingSymbol {
	return ExistingSymbol{
		ID:             SymbolIDFor(testRepoID, testFileID, s),
		Name:           s.Name,
		QualifiedName:  s.QualifiedName,
		Signature:      s.Signature,
		Kind:           s.Kind,
		Namespace:      s.Namespace,
		FileID:         testFileID,
		ContentHash:    s.ContentHash,
		StructuralHash: s.StructuralHash,
		Documentation:  s.Documentation,
	}
}

// The headline guarantee: editing a function body must not change its identity
// (spec §31.4 "modify function body / preserve symbol identity", §32.2 ≥99%).
func TestBodyOnlyEditPreservesIdentity(t *testing.T) {
	before := sym("Append", "wal.Writer.Append", "func(Writer) Append([]byte) error", "hash-v1", "struct-v1")
	after := sym("Append", "wal.Writer.Append", "func(Writer) Append([]byte) error", "hash-v2", "struct-v2")

	existing := []ExistingSymbol{toExisting(before)}
	res := ResolveSymbols(testRepoID, testFileID, []parser.Symbol{after}, existing, DefaultOptions())

	if len(res.Matches) != 1 {
		t.Fatalf("got %d matches, want 1", len(res.Matches))
	}
	m := res.Matches[0]
	if m.IsNew {
		t.Error("a body-only edit must not create a new entity")
	}
	if m.ID != existing[0].ID {
		t.Errorf("identity changed: got %q, want %q", m.ID, existing[0].ID)
	}
	if m.Method != MatchStableID {
		t.Errorf("method = %q, want stable_id", m.Method)
	}
	if len(res.Removed) != 0 {
		t.Errorf("nothing should be removed, got %d", len(res.Removed))
	}
}

// A pure rename with identical structure should carry identity forward
// (spec §31.4 "rename function / preserve identity when confidence is high").
func TestRenamePreservesIdentityViaStructuralHash(t *testing.T) {
	before := sym("Append", "wal.Writer.Append", "func(Writer) Append([]byte) error", "h1", "same-structure")
	after := sym("Write", "wal.Writer.Write", "func(Writer) Write([]byte) error", "h2", "same-structure")

	existing := []ExistingSymbol{toExisting(before)}
	res := ResolveSymbols(testRepoID, testFileID, []parser.Symbol{after}, existing, DefaultOptions())

	m := res.Matches[0]
	if m.IsNew {
		t.Fatalf("rename should preserve identity, got a new entity (method %q)", m.Method)
	}
	if !m.IsRename {
		t.Error("IsRename should be set")
	}
	if m.ID != existing[0].ID {
		t.Errorf("identity changed on rename: got %q, want %q", m.ID, existing[0].ID)
	}
}

// When several prior symbols are equally plausible, the resolver must refuse to
// pick one. Silently merging here is the identity-drift failure of §36.3.
func TestAmbiguousRenameDoesNotMerge(t *testing.T) {
	a := sym("GetA", "wal.GetA", "func GetA() int", "ha", "identical-shape")
	b := sym("GetB", "wal.GetB", "func GetB() int", "hb", "identical-shape")
	renamed := sym("GetC", "wal.GetC", "func GetC() int", "hc", "identical-shape")

	existing := []ExistingSymbol{toExisting(a), toExisting(b)}
	res := ResolveSymbols(testRepoID, testFileID, []parser.Symbol{renamed}, existing, DefaultOptions())

	m := res.Matches[0]
	if !m.Ambiguous {
		t.Fatalf("expected an ambiguous result, got method %q", m.Method)
	}
	if !m.IsNew {
		t.Error("an ambiguous match must create a new entity rather than merge")
	}
	if len(m.AmbiguousWith) != 2 {
		t.Errorf("AmbiguousWith = %v, want both candidates", m.AmbiguousWith)
	}
	if m.ID == existing[0].ID || m.ID == existing[1].ID {
		t.Error("ambiguous match must not adopt a candidate's identity")
	}
}

// Deleted symbols must be reported so the caller can mark them inactive while
// preserving history (spec §10.5).
func TestRemovedSymbolsAreReported(t *testing.T) {
	keep := sym("Keep", "wal.Keep", "func Keep()", "h1", "s1")
	gone := sym("Gone", "wal.Gone", "func Gone()", "h2", "s2")

	existing := []ExistingSymbol{toExisting(keep), toExisting(gone)}
	res := ResolveSymbols(testRepoID, testFileID, []parser.Symbol{keep}, existing, DefaultOptions())

	if len(res.Removed) != 1 {
		t.Fatalf("got %d removed, want 1", len(res.Removed))
	}
	if res.Removed[0].QualifiedName != "wal.Gone" {
		t.Errorf("removed = %q, want wal.Gone", res.Removed[0].QualifiedName)
	}
}

func TestNewSymbolIsNew(t *testing.T) {
	added := sym("Fresh", "wal.Fresh", "func Fresh()", "h", "s")
	res := ResolveSymbols(testRepoID, testFileID, []parser.Symbol{added}, nil, DefaultOptions())

	m := res.Matches[0]
	if !m.IsNew {
		t.Error("a symbol with no prior graph state must be new")
	}
	if m.Method != MatchNew {
		t.Errorf("method = %q, want %q", m.Method, MatchNew)
	}
	if m.ID == "" {
		t.Error("a new symbol still needs an identity")
	}
}

// One prior symbol must never be claimed by two new ones.
func TestExistingSymbolClaimedOnlyOnce(t *testing.T) {
	before := sym("Orig", "wal.Orig", "func Orig() int", "h", "shared-shape")
	first := sym("A", "wal.A", "func A() int", "h1", "shared-shape")
	second := sym("B", "wal.B", "func B() int", "h2", "shared-shape")

	existing := []ExistingSymbol{toExisting(before)}
	res := ResolveSymbols(testRepoID, testFileID, []parser.Symbol{first, second}, existing, DefaultOptions())

	adopted := 0
	for _, m := range res.Matches {
		if m.ID == existing[0].ID {
			adopted++
		}
	}
	if adopted > 1 {
		t.Errorf("%d symbols adopted the same prior identity", adopted)
	}
}

// The confidence threshold is the safety valve of §12.6: raising it must push
// weaker rungs into creating new entities instead of merging.
func TestHighThresholdRejectsWeakMatches(t *testing.T) {
	before := sym("Append", "wal.Writer.Append", "func(Writer) Append([]byte) error", "h1", "same-shape")
	after := sym("Write", "wal.Writer.Write", "func(Writer) Write([]byte) error", "h2", "same-shape")
	existing := []ExistingSymbol{toExisting(before)}

	// Structural-hash matching scores 0.80; demand more than that.
	strict := Options{MinConfidence: 0.95}
	res := ResolveSymbols(testRepoID, testFileID, []parser.Symbol{after}, existing, strict)

	if !res.Matches[0].IsNew {
		t.Errorf("threshold 0.95 should reject a 0.80 structural match, got method %q", res.Matches[0].Method)
	}
}

func TestContainerOf(t *testing.T) {
	cases := map[string]string{
		"wal.Writer.Append": "wal.Writer",
		"wal.New":           "wal",
		"Solo":              "",
	}
	for in, want := range cases {
		if got := containerOf(in); got != want {
			t.Errorf("containerOf(%q) = %q, want %q", in, got, want)
		}
	}
}
