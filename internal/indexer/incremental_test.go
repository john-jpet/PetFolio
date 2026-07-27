package indexer

import (
	"testing"

	"github.com/john-jpet/petfolio/internal/gitmirror"
)

// The parse set decides what gets reparsed on every push, so misclassification
// either wastes work or silently leaves the graph stale (spec §10.2, §10.3).
func TestClassifyChanges(t *testing.T) {
	changes := []gitmirror.Change{
		{Kind: gitmirror.ChangeModified, Path: "recovery.go"},
		{Kind: gitmirror.ChangeAdded, Path: "internal/wal/writer.go"},
		{Kind: gitmirror.ChangeDeleted, Path: "old.go"},
		{Kind: gitmirror.ChangeRenamed, Path: "internal/wal/replay.go", OldPath: "internal/wal/reader.go", Similarity: 95},
		{Kind: gitmirror.ChangeModified, Path: "README.md"},
		// Non-indexable: build output, dependency tree, secrets, unknown types.
		{Kind: gitmirror.ChangeModified, Path: "vendor/github.com/x/y.go"},
		{Kind: gitmirror.ChangeModified, Path: "node_modules/pkg/index.js"},
		{Kind: gitmirror.ChangeAdded, Path: ".env.production"},
		{Kind: gitmirror.ChangeModified, Path: "go.sum"},
		{Kind: gitmirror.ChangeAdded, Path: "deploy/server.pem"},
	}

	cs := ClassifyChanges(changes)

	parsePaths := map[string]bool{}
	for _, c := range cs.ParseSet {
		parsePaths[c.Path] = true
	}

	for _, want := range []string{"recovery.go", "internal/wal/writer.go", "internal/wal/replay.go", "README.md"} {
		if !parsePaths[want] {
			t.Errorf("parse set is missing %q; got %v", want, keysOf(parsePaths))
		}
	}
	for _, unwanted := range []string{
		"vendor/github.com/x/y.go", "node_modules/pkg/index.js",
		".env.production", "go.sum", "deploy/server.pem",
	} {
		if parsePaths[unwanted] {
			t.Errorf("parse set wrongly includes %q", unwanted)
		}
	}

	if len(cs.DeletedPaths) != 1 || cs.DeletedPaths[0] != "old.go" {
		t.Errorf("DeletedPaths = %v, want [old.go]", cs.DeletedPaths)
	}

	// The old path is what lets a renamed file keep its identity (§10.6).
	if got := cs.RenamedFrom["internal/wal/replay.go"]; got != "internal/wal/reader.go" {
		t.Errorf("RenamedFrom = %q, want internal/wal/reader.go", got)
	}
}

// A deleted file must never end up in the parse set — it does not exist at the
// target commit and reading it would fail.
func TestDeletedFilesAreNotParsed(t *testing.T) {
	cs := ClassifyChanges([]gitmirror.Change{
		{Kind: gitmirror.ChangeDeleted, Path: "gone.go"},
	})
	if len(cs.ParseSet) != 0 {
		t.Errorf("ParseSet = %v, want empty for a deletion", cs.ParseSet)
	}
	if len(cs.DeletedPaths) != 1 {
		t.Errorf("DeletedPaths = %v, want one entry", cs.DeletedPaths)
	}
}

// A push touching only non-indexable files must produce no work at all — this
// is what spec §32.1's "unchanged files avoided ≥95%" depends on.
func TestNonIndexablePushProducesNoWork(t *testing.T) {
	cs := ClassifyChanges([]gitmirror.Change{
		{Kind: gitmirror.ChangeModified, Path: ".github/workflows/ci.yml"},
		{Kind: gitmirror.ChangeModified, Path: "go.mod"},
		{Kind: gitmirror.ChangeModified, Path: "LICENSE"},
	})
	if len(cs.ParseSet) != 0 || len(cs.DeletedPaths) != 0 {
		t.Errorf("expected no work; got parse=%v deleted=%v", cs.ParseSet, cs.DeletedPaths)
	}
	if len(cs.Skipped) != 3 {
		t.Errorf("Skipped = %v, want all three recorded", cs.Skipped)
	}
}

func TestCopiedFileRecordsSource(t *testing.T) {
	cs := ClassifyChanges([]gitmirror.Change{
		{Kind: gitmirror.ChangeCopied, Path: "b.go", OldPath: "a.go", Similarity: 100},
	})
	if got := cs.RenamedFrom["b.go"]; got != "a.go" {
		t.Errorf("copy source = %q, want a.go", got)
	}
	// A copy still needs parsing: it is a new file in the graph.
	if len(cs.ParseSet) != 1 {
		t.Errorf("ParseSet = %v, want the copied file", cs.ParseSet)
	}
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
