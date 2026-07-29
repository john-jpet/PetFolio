package parser

import (
	"strings"
	"testing"
)

func parseTS(t *testing.T, filePath, src string) *ParsedFile {
	t.Helper()
	p, err := NewTypeScriptParser()
	if err != nil {
		t.Fatalf("NewTypeScriptParser: %v", err)
	}
	t.Cleanup(p.Close)

	pf, err := p.Parse(filePath, []byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return pf
}

func TestParseTypeScriptDeclarations(t *testing.T) {
	pf := parseTS(t, "src/api.ts", `
import { helper } from "./helper";
import React from "react";

/** A repository record. */
export interface Repo { id: string; name: string; }

export type Maybe<T> = T | null;

export enum Kind { A, B }

export const MAX = 42;

/** Builds a repo. */
export function build(a: string, b: number): Repo { return helper(a); }

export const arrow = (x: number): number => x * 2;

export class Engine {
  constructor(private f: string) {}
  /** Recovers state. */
  async recover(n: number): Promise<void> { await this.flush(); }
}

function notExported() {}
`)

	if pf.HasSyntaxError {
		t.Error("clean TypeScript should not report a syntax error")
	}
	// The module path is the namespace, since TypeScript has no package clause.
	if pf.Package != "src/api" {
		t.Errorf("Package = %q, want src/api", pf.Package)
	}

	cases := []struct {
		name string
		kind SymbolKind
		qn   string
	}{
		{"Repo", KindInterface, "src/api.Repo"},
		{"Maybe", KindTypeAlias, "src/api.Maybe"},
		{"Kind", KindEnum, "src/api.Kind"},
		{"MAX", KindConstant, "src/api.MAX"},
		{"build", KindFunction, "src/api.build"},
		{"Engine", KindClass, "src/api.Engine"},
		{"recover", KindMethod, "src/api.Engine.recover"},
		{"notExported", KindFunction, "src/api.notExported"},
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

// An arrow function assigned to a const is a function, not a variable. In
// modern TypeScript that is the dominant declaration form, so classifying it
// as a variable would hide most of a codebase's behaviour.
func TestArrowFunctionIsAFunction(t *testing.T) {
	pf := parseTS(t, "src/api.ts", `export const arrow = (x: number): number => x * 2;
export const notAFunction = 42;`)

	if s := symbolByName(t, pf, "arrow"); s.Kind != KindFunction {
		t.Errorf("arrow: kind = %q, want function", s.Kind)
	}
	if s := symbolByName(t, pf, "notAFunction"); s.Kind != KindConstant {
		t.Errorf("notAFunction: kind = %q, want constant", s.Kind)
	}
}

func TestTypeScriptExportVisibility(t *testing.T) {
	pf := parseTS(t, "src/api.ts", `
export function shown() {}
function hidden() {}
`)
	if s := symbolByName(t, pf, "shown"); !s.IsExported() {
		t.Error("an exported function should be exported")
	}
	if s := symbolByName(t, pf, "hidden"); s.IsExported() {
		t.Error("a non-exported function should not be exported")
	}
}

func TestTypeScriptMethodOwnership(t *testing.T) {
	pf := parseTS(t, "src/e.ts", `export class Engine { run(): void {} stop(): void {} }`)
	for _, name := range []string{"run", "stop"} {
		if s := symbolByName(t, pf, name); s.ParentSymbol != "src/e.Engine" {
			t.Errorf("%s: ParentSymbol = %q, want src/e.Engine", name, s.ParentSymbol)
		}
	}
}

func TestTypeScriptJSDoc(t *testing.T) {
	pf := parseTS(t, "src/a.ts", `
/**
 * Builds a thing.
 * Second line.
 */
export function build() {}
`)
	doc := symbolByName(t, pf, "build").Documentation
	if !strings.Contains(doc, "Builds a thing.") || !strings.Contains(doc, "Second line.") {
		t.Errorf("doc = %q, want both JSDoc lines", doc)
	}
	if strings.Contains(doc, "*") || strings.Contains(doc, "/") {
		t.Errorf("doc should have JSDoc markers stripped, got %q", doc)
	}
}

func TestTypeScriptImports(t *testing.T) {
	pf := parseTS(t, "src/a.ts", `
import { helper } from "./helper";
import React from "react";
import * as path from "node:path";
`)
	got := map[string]bool{}
	for _, im := range pf.Imports {
		got[im.Path] = true
	}
	for _, want := range []string{"./helper", "react", "node:path"} {
		if !got[want] {
			t.Errorf("missing import %q; got %v", want, got)
		}
	}
}

func TestTypeScriptCallResolution(t *testing.T) {
	pf := parseTS(t, "src/a.ts", `
function helper(x: string) { return x; }
export function build(a: string) {
  console.log(a);
  return helper(a);
}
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
	if h.FromQualifiedName != "src/a.build" {
		t.Errorf("helper: from = %q, want src/a.build", h.FromQualifiedName)
	}

	if l, ok := byName["log"]; !ok {
		t.Error("missing member call console.log")
	} else if l.Resolution != ResolutionProbable {
		t.Errorf("console.log: resolution = %q, want probable", l.Resolution)
	}
}

// TSX must use the TSX grammar: the TypeScript grammar mis-parses JSX.
func TestParseTSXWithJSX(t *testing.T) {
	pf := parseTS(t, "src/App.tsx", `
export function App({ title }: { title: string }) {
  return <div className="app"><h1>{title}</h1></div>;
}
`)
	if pf.HasSyntaxError {
		t.Error("valid TSX should parse without a syntax error")
	}
	symbolByName(t, pf, "App")
}

func TestParseJavaScript(t *testing.T) {
	pf := parseTS(t, "src/util.js", `
export function add(a, b) { return a + b; }
export class Counter { increment() { this.n += 1; } }
`)
	if pf.HasSyntaxError {
		t.Error("valid JavaScript should parse without a syntax error")
	}
	if pf.Language != LanguageJavaScript {
		t.Errorf("Language = %q, want javascript", pf.Language)
	}
	symbolByName(t, pf, "add")
	symbolByName(t, pf, "increment")
}

func TestTypeScriptSyntaxErrorIsRecoverable(t *testing.T) {
	pf := parseTS(t, "src/bad.ts", `
export function good() {}
export function broken( {
`)
	if !pf.HasSyntaxError {
		t.Error("malformed source should report a syntax error")
	}
	symbolByName(t, pf, "good")
}

// The index suffix is implicit in an import, so it must not appear in the
// namespace or `./foo` and `./foo/index` would produce different qualified names.
func TestModuleNameDropsIndex(t *testing.T) {
	pf := parseTS(t, "src/components/index.ts", `export function widget() {}`)
	if pf.Package != "src/components" {
		t.Errorf("Package = %q, want src/components", pf.Package)
	}
}
