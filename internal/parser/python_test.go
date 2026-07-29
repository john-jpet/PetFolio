package parser

import (
	"strings"
	"testing"
)

func parsePy(t *testing.T, filePath, src string) *ParsedFile {
	t.Helper()
	p, err := NewPythonParser()
	if err != nil {
		t.Fatalf("NewPythonParser: %v", err)
	}
	t.Cleanup(p.Close)

	pf, err := p.Parse(filePath, []byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return pf
}

func TestParsePythonDeclarations(t *testing.T) {
	pf := parsePy(t, "app/engine.py", `
import os
from typing import Optional

MAX_SIZE = 4096

def build(a: str, b: int = 3) -> str:
    """Build a thing."""
    return helper(a)

class Engine(Base):
    """An engine."""

    def __init__(self, f):
        self.field = f

    def recover(self) -> None:
        self.flush()
`)

	if pf.HasSyntaxError {
		t.Error("clean Python should not report a syntax error")
	}
	// The namespace is the dotted module path, matching how Python refers to it.
	if pf.Package != "app.engine" {
		t.Errorf("Package = %q, want app.engine", pf.Package)
	}

	cases := []struct {
		name string
		kind SymbolKind
		qn   string
	}{
		{"MAX_SIZE", KindConstant, "app.engine.MAX_SIZE"},
		{"build", KindFunction, "app.engine.build"},
		{"Engine", KindClass, "app.engine.Engine"},
		{"recover", KindMethod, "app.engine.Engine.recover"},
		{"__init__", KindMethod, "app.engine.Engine.__init__"},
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

// Python documentation is the first statement of the body, not a preceding
// comment — the opposite of Go and TypeScript.
func TestPythonDocstrings(t *testing.T) {
	pf := parsePy(t, "m.py", `
def documented():
    """Does a thing.

    With more detail on a second paragraph.
    """
    pass

# This comment is NOT a docstring.
def undocumented():
    pass
`)

	doc := symbolByName(t, pf, "documented").Documentation
	if !strings.Contains(doc, "Does a thing.") {
		t.Errorf("doc = %q, want the summary line", doc)
	}
	if !strings.Contains(doc, "second paragraph") {
		t.Errorf("doc = %q, want the full docstring body", doc)
	}
	// Indentation inherited from the enclosing block must be stripped.
	if strings.Contains(doc, "    With more") {
		t.Errorf("docstring was not dedented: %q", doc)
	}
	if d := symbolByName(t, pf, "undocumented").Documentation; d != "" {
		t.Errorf("a preceding comment is not a docstring, got %q", d)
	}
}

func TestPythonClassDocstring(t *testing.T) {
	pf := parsePy(t, "m.py", `
class Engine:
    """An engine that does things."""
    pass
`)
	if doc := symbolByName(t, pf, "Engine").Documentation; !strings.Contains(doc, "An engine") {
		t.Errorf("class docstring = %q", doc)
	}
}

// Decorated definitions wrap the real declaration; without unwrapping, every
// @property and @dataclass would be invisible.
func TestPythonDecoratedDefinitions(t *testing.T) {
	pf := parsePy(t, "m.py", `
@app.route("/x")
def handler():
    pass

@dataclass
class Config:
    pass

class Thing:
    @property
    def name(self) -> str:
        return self._name
`)
	symbolByName(t, pf, "handler")
	symbolByName(t, pf, "Config")

	if s := symbolByName(t, pf, "name"); s.Kind != KindMethod {
		t.Errorf("decorated property: kind = %q, want method", s.Kind)
	}
}

func TestPythonVisibilityConvention(t *testing.T) {
	pf := parsePy(t, "m.py", `
def public_fn(): pass
def _private_fn(): pass
`)
	if s := symbolByName(t, pf, "public_fn"); !s.IsExported() {
		t.Error("public_fn should be exported")
	}
	if s := symbolByName(t, pf, "_private_fn"); s.IsExported() {
		t.Error("_private_fn should not be exported")
	}
}

func TestPythonImports(t *testing.T) {
	pf := parsePy(t, "m.py", `
import os
import numpy as np
from typing import Optional, List
from .relative import thing
`)
	got := map[string]string{}
	for _, im := range pf.Imports {
		got[im.Path] = im.Alias
	}

	if _, ok := got["os"]; !ok {
		t.Errorf("missing import os; got %v", got)
	}
	if alias, ok := got["numpy"]; !ok || alias != "np" {
		t.Errorf("numpy alias = %q (present=%v), want np", alias, ok)
	}
	// `from x import a, b` must yield one entry per imported name.
	for _, want := range []string{"typing.Optional", "typing.List"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %q; got %v", want, got)
		}
	}
}

func TestPythonCallResolution(t *testing.T) {
	pf := parsePy(t, "m.py", `
def helper(x):
    return x

def build(a):
    print(a)
    obj.method()
    return helper(a)
`)
	byName := map[string]Call{}
	for _, c := range pf.Calls {
		byName[c.ToName] = c
	}

	h, ok := byName["helper"]
	if !ok {
		t.Fatalf("missing call to helper; got %v", byName)
	}
	if h.Resolution != ResolutionExact {
		t.Errorf("helper: resolution = %q, want exact", h.Resolution)
	}
	if h.FromQualifiedName != "m.build" {
		t.Errorf("helper: from = %q, want m.build", h.FromQualifiedName)
	}

	if m, ok := byName["method"]; !ok {
		t.Error("missing attribute call obj.method")
	} else if m.Resolution != ResolutionProbable {
		t.Errorf("obj.method: resolution = %q, want probable", m.Resolution)
	}

	if _, ok := byName["print"]; ok {
		t.Error("builtin print should not produce a call edge")
	}
}

func TestPythonMethodCallsAttributed(t *testing.T) {
	pf := parsePy(t, "m.py", `
def helper(): pass

class Engine:
    def recover(self):
        return helper()
`)
	found := false
	for _, c := range pf.Calls {
		if c.ToName == "helper" && c.FromQualifiedName == "m.Engine.recover" {
			found = true
		}
	}
	if !found {
		t.Errorf("call from a method should be attributed to the method; got %+v", pf.Calls)
	}
}

func TestPythonSyntaxErrorIsRecoverable(t *testing.T) {
	pf := parsePy(t, "m.py", `
def good():
    pass

def broken(:
`)
	if !pf.HasSyntaxError {
		t.Error("malformed source should report a syntax error")
	}
	symbolByName(t, pf, "good")
}

func TestPythonPackageInitModuleName(t *testing.T) {
	// `pkg/__init__.py` is the module `pkg`, not `pkg.__init__`.
	pf := parsePy(t, "pkg/__init__.py", `def thing(): pass`)
	if pf.Package != "pkg" {
		t.Errorf("Package = %q, want pkg", pf.Package)
	}
}
