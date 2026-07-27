package parser

import (
	"strings"
	"testing"
)

func parseGo(t *testing.T, src string) *ParsedFile {
	t.Helper()
	p, err := NewGoParser()
	if err != nil {
		t.Fatalf("NewGoParser: %v", err)
	}
	t.Cleanup(p.Close)

	pf, err := p.Parse("test.go", []byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return pf
}

func symbolByName(t *testing.T, pf *ParsedFile, name string) Symbol {
	t.Helper()
	for _, s := range pf.Symbols {
		if s.Name == name {
			return s
		}
	}
	var got []string
	for _, s := range pf.Symbols {
		got = append(got, string(s.Kind)+":"+s.Name)
	}
	t.Fatalf("symbol %q not found; got %v", name, got)
	return Symbol{}
}

// Covers the declaration kinds spec §31.2 requires fixtures for.
func TestParseGoDeclarationKinds(t *testing.T) {
	pf := parseGo(t, `package wal

import (
	"context"
	iofs "io/fs"
)

// Writer appends frames to the log.
// It is not safe for concurrent use.
type Writer struct {
	f File
}

// FS abstracts the filesystem.
type FS interface {
	Open(name string) (File, error)
}

type Bytes = []byte

const MaxFrame = 4096

var ErrCorrupt = errors.New("corrupt")

// New builds a Writer.
func New(ctx context.Context) (*Writer, error) { return nil, nil }

func (w *Writer) Append(rec []byte) error { return nil }

func (w Writer) Len() int { return 0 }

func unexported() {}
`)

	if pf.Package != "wal" {
		t.Errorf("Package = %q, want wal", pf.Package)
	}
	if pf.HasSyntaxError {
		t.Error("clean source should not report a syntax error")
	}
	if pf.ParserVersion != GoParserVersion {
		t.Errorf("ParserVersion = %q, want %q", pf.ParserVersion, GoParserVersion)
	}

	cases := []struct {
		name string
		kind SymbolKind
		qn   string
	}{
		{"Writer", KindStruct, "wal.Writer"},
		{"FS", KindInterface, "wal.FS"},
		{"Bytes", KindTypeAlias, "wal.Bytes"},
		{"MaxFrame", KindConstant, "wal.MaxFrame"},
		{"ErrCorrupt", KindVariable, "wal.ErrCorrupt"},
		{"New", KindFunction, "wal.New"},
		{"Append", KindMethod, "wal.Writer.Append"},
		{"Len", KindMethod, "wal.Writer.Len"},
		{"unexported", KindFunction, "wal.unexported"},
	}
	for _, tc := range cases {
		s := symbolByName(t, pf, tc.name)
		if s.Kind != tc.kind {
			t.Errorf("%s: kind = %q, want %q", tc.name, s.Kind, tc.kind)
		}
		if s.QualifiedName != tc.qn {
			t.Errorf("%s: qualified name = %q, want %q", tc.name, s.QualifiedName, tc.qn)
		}
	}
}

// Methods must be owned by their receiver type, not floated to package level —
// this is what makes `Struct CONTAINS Method` traversals work (spec §11.5).
func TestParseGoMethodOwnership(t *testing.T) {
	pf := parseGo(t, `package engine

type Engine struct{}

func (e *Engine) Recover() error { return nil }
func (e Engine) Close() error    { return nil }
`)

	for _, name := range []string{"Recover", "Close"} {
		s := symbolByName(t, pf, name)
		if s.ParentSymbol != "engine.Engine" {
			t.Errorf("%s: ParentSymbol = %q, want engine.Engine (pointer and value receivers must agree)", name, s.ParentSymbol)
		}
	}
}

func TestParseGoVisibility(t *testing.T) {
	pf := parseGo(t, `package p

func Exported()   {}
func unexported() {}
`)
	if s := symbolByName(t, pf, "Exported"); !s.IsExported() {
		t.Error("Exported should be exported")
	}
	if s := symbolByName(t, pf, "unexported"); s.IsExported() {
		t.Error("unexported should not be exported")
	}
}

func TestParseGoImports(t *testing.T) {
	pf := parseGo(t, `package p

import "fmt"

import (
	"context"
	iofs "io/fs"
	_ "embed"
)
`)
	got := map[string]string{}
	for _, im := range pf.Imports {
		got[im.Path] = im.Alias
	}
	for _, want := range []string{"fmt", "context", "io/fs", "embed"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing import %q; got %v", want, got)
		}
	}
	if got["io/fs"] != "iofs" {
		t.Errorf("io/fs alias = %q, want iofs", got["io/fs"])
	}
	if got["embed"] != "_" {
		t.Errorf("embed alias = %q, want _", got["embed"])
	}
}

// Doc comments feed both the graph and the embedding corpus, so contiguity
// rules matter: a comment separated by a blank line is not documentation.
func TestParseGoDocComments(t *testing.T) {
	pf := parseGo(t, `package p

// Documented does a thing.
// Second line.
func Documented() {}

// This floating comment belongs to nothing.

func Undocumented() {}
`)

	doc := symbolByName(t, pf, "Documented").Documentation
	if !strings.Contains(doc, "Documented does a thing.") || !strings.Contains(doc, "Second line.") {
		t.Errorf("Documented doc = %q, want both lines", doc)
	}
	if strings.Contains(doc, "//") {
		t.Errorf("doc comment should have markers stripped, got %q", doc)
	}
	if d := symbolByName(t, pf, "Undocumented").Documentation; d != "" {
		t.Errorf("Undocumented doc = %q, want empty (blank line breaks the block)", d)
	}
}

// Signatures are an identity input (spec §12.4), so they must be stable under
// parameter renames and formatting but sensitive to types and arity.
func TestParseGoSignatureNormalization(t *testing.T) {
	a := parseGo(t, `package p
func F(ctx context.Context, n int) error { return nil }`)
	b := parseGo(t, `package p
func F(  c   context.Context,
	count int,
) error { return nil }`)

	sigA := symbolByName(t, a, "F").Signature
	sigB := symbolByName(t, b, "F").Signature
	if sigA != sigB {
		t.Errorf("signature changed under rename/reformat:\n a = %q\n b = %q", sigA, sigB)
	}

	c := parseGo(t, `package p
func F(ctx context.Context, n int64) error { return nil }`)
	if sigC := symbolByName(t, c, "F").Signature; sigC == sigA {
		t.Errorf("signature must change when a parameter type changes, both were %q", sigA)
	}
}

func TestParseGoGroupedDeclarations(t *testing.T) {
	pf := parseGo(t, `package p

const (
	A = 1
	B = 2
)

var (
	X = "x"
	Y = "y"
)

type (
	S struct{}
	I interface{}
)
`)
	for _, name := range []string{"A", "B", "X", "Y", "S", "I"} {
		symbolByName(t, pf, name) // fails the test if absent
	}
	if s := symbolByName(t, pf, "S"); s.Kind != KindStruct {
		t.Errorf("S kind = %q, want struct", s.Kind)
	}
	if s := symbolByName(t, pf, "I"); s.Kind != KindInterface {
		t.Errorf("I kind = %q, want interface", s.Kind)
	}
}

// Call resolution must record uncertainty rather than assert it (spec §11.6).
func TestParseGoCallResolution(t *testing.T) {
	pf := parseGo(t, `package wal

func helper(b []byte) error { return nil }

func (w *Writer) Append(rec []byte) error {
	w.sync()
	_ = len(rec)
	return helper(rec)
}
`)

	byName := map[string]Call{}
	for _, c := range pf.Calls {
		byName[c.ToName] = c
	}

	helperCall, ok := byName["helper"]
	if !ok {
		t.Fatalf("missing call to helper; got %v", byName)
	}
	if helperCall.Resolution != ResolutionExact {
		t.Errorf("helper: resolution = %q, want exact (declared in this file)", helperCall.Resolution)
	}
	if helperCall.ToQualifiedName != "wal.helper" {
		t.Errorf("helper: ToQualifiedName = %q, want wal.helper", helperCall.ToQualifiedName)
	}
	if helperCall.FromQualifiedName != "wal.Writer.Append" {
		t.Errorf("helper: FromQualifiedName = %q, want wal.Writer.Append", helperCall.FromQualifiedName)
	}

	syncCall, ok := byName["sync"]
	if !ok {
		t.Fatalf("missing call to sync; got %v", byName)
	}
	if syncCall.Resolution != ResolutionProbable {
		t.Errorf("sync: resolution = %q, want probable (method by name, no type info)", syncCall.Resolution)
	}
	if syncCall.Confidence >= 1.0 {
		t.Errorf("sync: confidence = %v, must be below exact", syncCall.Confidence)
	}

	if _, ok := byName["len"]; ok {
		t.Error("builtin len should not produce a call edge")
	}
}

// A malformed file must yield what it can rather than failing the whole sync
// (spec §28.3, and §32.2's "parse failure isolation 100%").
func TestParseGoSyntaxErrorIsRecoverable(t *testing.T) {
	pf := parseGo(t, `package p

func Good() {}

func Broken( {
	this is not go
`)

	if !pf.HasSyntaxError {
		t.Error("HasSyntaxError should be true for malformed source")
	}
	symbolByName(t, pf, "Good") // the valid declaration must survive
}

func TestParseGoEmptyFile(t *testing.T) {
	pf := parseGo(t, "package empty\n")
	if pf.Package != "empty" {
		t.Errorf("Package = %q", pf.Package)
	}
	if len(pf.Symbols) != 0 {
		t.Errorf("expected no symbols, got %d", len(pf.Symbols))
	}
}

// Body-only edits must change ContentHash (so the file is reparsed) while
// leaving the qualified name and signature alone (so identity survives).
// This is the mechanism behind spec §32.2's 99% identity-stability target.
func TestParseGoContentHashTracksBodyChanges(t *testing.T) {
	before := parseGo(t, `package p
func F() int { return 1 }`)
	after := parseGo(t, `package p
func F() int { return 2 }`)

	b := symbolByName(t, before, "F")
	a := symbolByName(t, after, "F")

	if b.ContentHash == a.ContentHash {
		t.Error("ContentHash must change when the body changes")
	}
	if b.QualifiedName != a.QualifiedName {
		t.Error("QualifiedName must survive a body-only edit")
	}
	if b.Signature != a.Signature {
		t.Error("Signature must survive a body-only edit")
	}
}

// StructuralHash is the rename signal: identical shape, different name.
func TestStructuralHashIgnoresIdentifiers(t *testing.T) {
	a := parseGo(t, `package p
func Alpha(x int) int { return x * 2 }`)
	b := parseGo(t, `package p
func Beta(y int) int { return y * 2 }`)

	sa := symbolByName(t, a, "Alpha")
	sb := symbolByName(t, b, "Beta")

	if sa.StructuralHash != sb.StructuralHash {
		t.Error("StructuralHash should match for a pure rename with identical structure")
	}
	if sa.ContentHash == sb.ContentHash {
		t.Error("ContentHash should differ when the name differs")
	}

	c := parseGo(t, `package p
func Alpha(x int) int { return x * 3 }`)
	if sc := symbolByName(t, c, "Alpha"); sc.StructuralHash == sa.StructuralHash {
		t.Error("StructuralHash should change when the structure changes")
	}
}

func TestParseGoLineAndByteRanges(t *testing.T) {
	src := `package p

func First() {}

func Second() {}
`
	pf := parseGo(t, src)
	first := symbolByName(t, pf, "First")
	second := symbolByName(t, pf, "Second")

	if first.StartLine != 3 {
		t.Errorf("First.StartLine = %d, want 3 (1-based)", first.StartLine)
	}
	if second.StartLine != 5 {
		t.Errorf("Second.StartLine = %d, want 5", second.StartLine)
	}
	// Byte offsets must address the real source, since citations slice on them.
	got := src[first.StartByte:first.EndByte]
	if !strings.HasPrefix(got, "func First()") {
		t.Errorf("byte range for First yielded %q", got)
	}
}
