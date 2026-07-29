package parser

import (
	"os"
	"regexp"
	"testing"
)

func parseASM(t *testing.T, name, src string) *ParsedFile {
	t.Helper()
	p, err := NewAssemblyParser()
	if err != nil {
		t.Fatalf("NewAssemblyParser: %v", err)
	}
	t.Cleanup(p.Close)
	pf, err := p.Parse(name, []byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return pf
}

func asmSymbol(pf *ParsedFile, name string) (Symbol, bool) {
	for _, s := range pf.Symbols {
		if s.Name == name {
			return s, true
		}
	}
	return Symbol{}, false
}

// Shaped after lib/neslib.s and lib/crt0.s: a header of constants, export and
// import directives, segment switches, global routines and @local labels.
const asmFixture = `; NES support library
; based on Shiru's neslib

FT_BASE_ADR	= $0100		;page in RAM
FT_SFX_STREAMS	= 1

	.export _pal_all, _pal_bg
	.import popa, _exit

	.segment "CODE"

; Copy a full palette to the PPU.
_pal_all:
	jsr popa
	sta <PAL_UPDATE
@loop:
	lda (pal_ptr),y
	bne @loop
	rts

_pal_bg:
	jsr _pal_all
	rts

.proc update_scroll
	lda scroll_x
	jsr set_scroll
	rts
.endproc
`

func TestAssemblyExtractsLabelsAndProcs(t *testing.T) {
	pf := parseASM(t, "lib/neslib.s", asmFixture)

	if pf.Language != LanguageAssembly {
		t.Errorf("language = %q, want assembly", pf.Language)
	}
	if pf.Package != "lib" {
		t.Errorf("namespace = %q, want lib", pf.Package)
	}

	for _, name := range []string{"_pal_all", "_pal_bg", "update_scroll"} {
		s, ok := asmSymbol(pf, name)
		if !ok {
			t.Errorf("missing routine %q", name)
			continue
		}
		if s.Kind != KindFunction {
			t.Errorf("%s kind = %q, want function", name, s.Kind)
		}
	}
}

func TestAssemblyLocalLabelsAreNotSymbols(t *testing.T) {
	pf := parseASM(t, "lib/neslib.s", asmFixture)

	// `@loop` is intra-routine control flow. Promoting it would fill the graph
	// with thousands of meaningless nodes named loop, next and done.
	if _, ok := asmSymbol(pf, "loop"); ok {
		t.Error("@local label leaked into symbols")
	}
}

func TestAssemblyConstants(t *testing.T) {
	pf := parseASM(t, "lib/neslib.s", asmFixture)

	s, ok := asmSymbol(pf, "FT_BASE_ADR")
	if !ok {
		t.Fatalf("missing constant; symbols=%v", pf.Symbols)
	}
	if s.Kind != KindConstant {
		t.Errorf("kind = %q, want constant", s.Kind)
	}
}

func TestAssemblyExportDrivesVisibility(t *testing.T) {
	pf := parseASM(t, "lib/neslib.s", asmFixture)

	if s, _ := asmSymbol(pf, "_pal_all"); s.Visibility != VisibilityExported {
		t.Errorf("_pal_all visibility = %q, want exported (.export)", s.Visibility)
	}
	if s, _ := asmSymbol(pf, "update_scroll"); s.Visibility != VisibilityUnexported {
		t.Errorf("update_scroll visibility = %q, want unexported", s.Visibility)
	}
}

func TestAssemblyImportsAreCrossUnitReferences(t *testing.T) {
	pf := parseASM(t, "lib/neslib.s", asmFixture)

	got := map[string]bool{}
	for _, i := range pf.Imports {
		got[i.Path] = true
	}
	for _, want := range []string{"popa", "_exit"} {
		if !got[want] {
			t.Errorf("missing .import %q; got %v", want, got)
		}
	}
}

func TestAssemblyCallEdges(t *testing.T) {
	pf := parseASM(t, "lib/neslib.s", asmFixture)

	var found bool
	for _, c := range pf.Calls {
		if c.FromQualifiedName == "lib._pal_bg" && c.ToName == "_pal_all" {
			found = true
			if c.ToQualifiedName != "lib._pal_all" {
				t.Errorf("ToQualifiedName = %q, want lib._pal_all (needed for the edge to bind)", c.ToQualifiedName)
			}
		}
		// Jumps to @local labels are control flow inside one routine.
		if c.ToName == "@loop" || c.ToName == "loop" {
			t.Errorf("local jump recorded as a call: %+v", c)
		}
	}
	if !found {
		t.Errorf("missing jsr edge _pal_bg -> _pal_all; calls=%v", pf.Calls)
	}
}

func TestAssemblyCommentsDoNotHideLabels(t *testing.T) {
	// A trailing comment must not stop the label from matching, and a label
	// mentioned inside a comment must not be mistaken for a declaration.
	pf := parseASM(t, "lib/x.s", "reset:\t; entry point, see also fake_label:\n\trts\n")

	if _, ok := asmSymbol(pf, "reset"); !ok {
		t.Error("label with trailing comment was missed")
	}
	if _, ok := asmSymbol(pf, "fake_label"); ok {
		t.Error("label inside a comment was treated as a declaration")
	}
}

func TestAssemblyLeadingCommentBecomesDocumentation(t *testing.T) {
	pf := parseASM(t, "lib/neslib.s", asmFixture)

	s, _ := asmSymbol(pf, "_pal_all")
	if s.Documentation != "Copy a full palette to the PPU." {
		t.Errorf("documentation = %q", s.Documentation)
	}
}

// The reason this adapter is hand-written: recall must be exact, since a
// silently partial symbol table is worse than none. This checks the adapter
// against the same ground-truth rule on real repository files when available.
func TestAssemblyRecallMatchesGroundTruth(t *testing.T) {
	dir := os.Getenv("ASM_PROBE_DIR")
	if dir == "" {
		t.Skip("set ASM_PROBE_DIR to a directory of .s files")
	}
	truth := regexp.MustCompile(`(?m)^([A-Za-z_][A-Za-z0-9_]*)\s*:`)

	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if f.IsDir() || len(f.Name()) < 3 || f.Name()[len(f.Name())-2:] != ".s" {
			continue
		}
		src, err := os.ReadFile(dir + "/" + f.Name())
		if err != nil {
			continue
		}
		want := len(truth.FindAllSubmatch(src, -1))
		pf := parseASM(t, f.Name(), string(src))
		got := 0
		for _, s := range pf.Symbols {
			if s.Kind == KindFunction {
				got++
			}
		}
		t.Logf("%-16s labels: grep=%d parser=%d", f.Name(), want, got)
		if got < want {
			t.Errorf("%s: recall %d/%d — labels were missed", f.Name(), got, want)
		}
	}
}
