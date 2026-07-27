package parser

import (
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tsgo "github.com/tree-sitter/tree-sitter-go/bindings/go"
)

// Confirms the cgo tree-sitter binding builds and parses on this toolchain.
// Kept as a test so a broken grammar upgrade fails loudly rather than at ingest.
func TestTreeSitterGoParses(t *testing.T) {
	src := []byte(`package wal

// Writer appends frames to the write-ahead log.
type Writer struct{ f File }

func (w *Writer) Append(rec []byte) error { return nil }
`)

	p := sitter.NewParser()
	defer p.Close()

	lang := sitter.NewLanguage(tsgo.Language())
	if err := p.SetLanguage(lang); err != nil {
		t.Fatalf("SetLanguage: %v", err)
	}

	tree := p.Parse(src, nil)
	if tree == nil {
		t.Fatal("Parse returned nil tree")
	}
	defer tree.Close()

	root := tree.RootNode()
	if root.HasError() {
		t.Fatalf("unexpected syntax error in fixture: %s", root.ToSexp())
	}
	if got := root.Kind(); got != "source_file" {
		t.Fatalf("root kind = %q, want source_file", got)
	}

	// Walk top level and confirm we can see the declarations we depend on.
	var kinds []string
	for i := uint(0); i < root.NamedChildCount(); i++ {
		kinds = append(kinds, root.NamedChild(i).Kind())
	}
	t.Logf("top-level named children: %v", kinds)

	want := map[string]bool{"package_clause": false, "type_declaration": false, "method_declaration": false}
	for _, k := range kinds {
		if _, ok := want[k]; ok {
			want[k] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Errorf("missing expected top-level node %q (got %v)", k, kinds)
		}
	}
}
