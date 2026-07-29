package parser

import (
	"fmt"
	"path"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tsc "github.com/tree-sitter/tree-sitter-c/bindings/go"
)

// CParserVersion is this adapter's semantic version (spec §11.7).
const CParserVersion = "1.0.0"

// CParser extracts the normalized IR from C source and headers.
//
// Not safe for concurrent use.
type CParser struct {
	parser *sitter.Parser
}

// NewCParser builds a parser bound to the C grammar.
func NewCParser() (*CParser, error) {
	p := sitter.NewParser()
	if err := p.SetLanguage(sitter.NewLanguage(tsc.Language())); err != nil {
		p.Close()
		return nil, fmt.Errorf("loading c grammar: %w", err)
	}
	return &CParser{parser: p}, nil
}

// Close releases the underlying parser.
func (p *CParser) Close() {
	if p.parser != nil {
		p.parser.Close()
		p.parser = nil
	}
}

// Version reports the adapter version.
func (p *CParser) Version() string { return CParserVersion }

// Parse extracts symbols, includes and call edges from one C translation unit
// or header.
//
// C has no namespaces: a function is visible across the whole program by its
// bare name. The namespace is therefore the directory, which keeps qualified
// names readable without implying a scope the language does not have.
func (p *CParser) Parse(filePath string, src []byte) (*ParsedFile, error) {
	tree := p.parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("tree-sitter returned no tree for %s", filePath)
	}
	defer tree.Close()

	root := tree.RootNode()
	namespace := cNamespace(filePath)

	out := &ParsedFile{
		Path:           filePath,
		Language:       LanguageC,
		Package:        namespace,
		ContentHash:    hashBytes(src),
		HasSyntaxError: root.HasError(),
		ParserVersion:  CParserVersion,
	}

	isHeader := strings.EqualFold(path.Ext(filePath), ".h")
	p.collect(root, src, namespace, isHeader, out, 0)

	return out, nil
}

// collect processes declarations at one level, descending through preprocessor
// conditionals.
//
// Nearly every header wraps its entire contents in an include guard, which
// tree-sitter represents as a `preproc_ifdef` node. Walking only the root's
// direct children therefore finds nothing at all in a typical header — so
// conditional blocks are transparent here, and their contents treated as though
// they sat at the top level.
func (p *CParser) collect(parent *sitter.Node, src []byte, namespace string, isHeader bool, out *ParsedFile, depth int) {
	// Guards nest (an `#ifdef` inside an include guard is routine), but a bound
	// keeps a pathological file from recursing without end.
	if depth > 16 {
		return
	}

	for i := uint(0); i < parent.NamedChildCount(); i++ {
		node := parent.NamedChild(i)
		switch node.Kind() {
		case "preproc_ifdef", "preproc_if", "preproc_else", "preproc_elif":
			// Both arms are collected. Which one the compiler picks depends on
			// flags this indexer does not model, and a symbol that exists under
			// some build is still part of the codebase.
			p.collect(node, src, namespace, isHeader, out, depth+1)

		case "preproc_include":
			if imp, ok := cInclude(node, src); ok {
				out.Imports = append(out.Imports, imp)
			}

		case "preproc_def", "preproc_function_def":
			// Macros are the closest thing C has to a declared constant, and in
			// this codebase's style they carry real meaning (screen sizes, bank
			// numbers), so they are worth surfacing.
			if s, ok := cMacro(node, src, namespace); ok {
				out.Symbols = append(out.Symbols, s)
			}

		case "function_definition":
			if s, ok := cFunction(node, src, namespace, false); ok {
				out.Symbols = append(out.Symbols, s)
				out.Calls = append(out.Calls, cCalls(node, src, namespace, s.QualifiedName)...)
			}

		case "declaration":
			// A declaration is either a prototype, a global variable, or a
			// typedef'd struct in disguise. Prototypes are only recorded from
			// headers — see cFunction's comment on the .h/.c pairing.
			out.Symbols = append(out.Symbols, cDeclaration(node, src, namespace, isHeader)...)

		case "type_definition":
			out.Symbols = append(out.Symbols, cTypedef(node, src, namespace)...)

		case "struct_specifier", "union_specifier", "enum_specifier":
			if s, ok := cTypeSpecifier(node, src, namespace); ok {
				out.Symbols = append(out.Symbols, s)
			}
		}
	}
}

// cNamespace uses the containing directory: C has no module system, so this is
// a display convenience rather than a real scope.
func cNamespace(filePath string) string {
	dir := path.Dir(path.Clean(strings.ReplaceAll(filePath, "\\", "/")))
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

func cQualify(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "." + name
}

// cInclude turns `#include <x.h>` or `#include "x.h"` into an import.
func cInclude(node *sitter.Node, src []byte) (Import, bool) {
	pathNode := node.ChildByFieldName("path")
	if pathNode == nil {
		return Import{}, false
	}
	raw := pathNode.Utf8Text(src)
	// Both delimiter styles reach here; strip whichever is present.
	trimmed := strings.Trim(raw, `"<>`)
	if trimmed == "" {
		return Import{}, false
	}
	return Import{Path: trimmed, Line: int(node.StartPosition().Row) + 1}, true
}

func cMacro(node *sitter.Node, src []byte, namespace string) (Symbol, bool) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return Symbol{}, false
	}
	name := nameNode.Utf8Text(src)
	if name == "" {
		return Symbol{}, false
	}
	// Include guards are noise: they name the file, not a concept.
	if strings.HasSuffix(name, "_H") || strings.HasSuffix(name, "_H_") ||
		strings.HasPrefix(name, "__") {
		return Symbol{}, false
	}
	return Symbol{
		Kind:          KindConstant,
		Name:          name,
		QualifiedName: cQualify(namespace, name),
		Signature:     firstLine(node.Utf8Text(src)),
		Visibility:    VisibilityExported,
		Namespace:     namespace,
		StartLine:     int(node.StartPosition().Row) + 1,
		EndLine:       int(node.EndPosition().Row) + 1,
		StartByte:     int(node.StartByte()),
		EndByte:       int(node.EndByte()),
		Documentation: cLeadingComment(node, src),
	}, true
}

// cDeclarator unwraps the pointer/array/parenthesised wrappers C puts between a
// declaration and the identifier it declares, returning the innermost
// declarator and the identifier's text.
func cDeclarator(node *sitter.Node, src []byte) (*sitter.Node, string) {
	cur := node
	for i := 0; cur != nil && i < 16; i++ {
		switch cur.Kind() {
		case "identifier", "type_identifier", "field_identifier":
			return cur, cur.Utf8Text(src)
		case "pointer_declarator", "array_declarator", "parenthesized_declarator",
			"function_declarator", "init_declarator":
			next := cur.ChildByFieldName("declarator")
			if next == nil {
				return nil, ""
			}
			cur = next
		default:
			return nil, ""
		}
	}
	return nil, ""
}

// cIsFunctionDeclarator reports whether a declarator declares a function rather
// than a variable — `int f(void)` versus `int x`.
func cIsFunctionDeclarator(node *sitter.Node) bool {
	cur := node
	for i := 0; cur != nil && i < 16; i++ {
		if cur.Kind() == "function_declarator" {
			return true
		}
		next := cur.ChildByFieldName("declarator")
		if next == nil {
			return false
		}
		cur = next
	}
	return false
}

func cFunction(node *sitter.Node, src []byte, namespace string, prototype bool) (Symbol, bool) {
	decl := node.ChildByFieldName("declarator")
	if decl == nil {
		return Symbol{}, false
	}
	_, name := cDeclarator(decl, src)
	if name == "" {
		return Symbol{}, false
	}

	// `static` means internal linkage — the closest C analogue to unexported.
	visibility := VisibilityExported
	if strings.HasPrefix(strings.TrimSpace(node.Utf8Text(src)), "static") {
		visibility = VisibilityUnexported
	}

	sig := node.Utf8Text(src)
	if body := node.ChildByFieldName("body"); body != nil {
		// Signature is the text up to the body, so it stays one readable line
		// instead of the whole function.
		sig = strings.TrimSpace(string(src[node.StartByte():body.StartByte()]))
	}

	return Symbol{
		Kind:          KindFunction,
		Name:          name,
		QualifiedName: cQualify(namespace, name),
		Signature:     firstLine(sig),
		Visibility:    visibility,
		Namespace:     namespace,
		StartLine:     int(node.StartPosition().Row) + 1,
		EndLine:       int(node.EndPosition().Row) + 1,
		StartByte:     int(node.StartByte()),
		EndByte:       int(node.EndByte()),
		Documentation: cLeadingComment(node, src),
	}, true
}

// cDeclaration handles prototypes, globals and inline struct/enum declarations.
//
// Prototypes are recorded only from headers. A header prototype and its .c
// definition are the same symbol, and emitting both would double every function
// in the graph; taking the header's version keeps the declaration that callers
// actually compile against, and the resolver merges it with the definition by
// qualified name.
func cDeclaration(node *sitter.Node, src []byte, namespace string, isHeader bool) []Symbol {
	var out []Symbol

	// A declaration can introduce a type and a variable at once:
	//   struct Point { int x; } origin;
	if t := node.ChildByFieldName("type"); t != nil {
		switch t.Kind() {
		case "struct_specifier", "union_specifier", "enum_specifier":
			if s, ok := cTypeSpecifier(t, src, namespace); ok {
				out = append(out, s)
			}
		}
	}

	text := strings.TrimSpace(node.Utf8Text(src))
	isStatic := strings.HasPrefix(text, "static")
	isExtern := strings.HasPrefix(text, "extern")

	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		switch child.Kind() {
		case "function_declarator", "pointer_declarator", "identifier",
			"init_declarator", "array_declarator":
			_, name := cDeclarator(child, src)
			if name == "" {
				continue
			}
			kind := KindVariable
			if cIsFunctionDeclarator(child) {
				if !isHeader {
					// A prototype inside a .c file duplicates the definition
					// that follows it in the same file.
					continue
				}
				kind = KindFunction
			}
			visibility := VisibilityExported
			if isStatic {
				visibility = VisibilityUnexported
			}
			if kind == KindVariable && isExtern {
				// `extern int x;` in a header declares a variable defined
				// elsewhere; recording it here would duplicate that definition.
				if isHeader {
					continue
				}
			}
			out = append(out, Symbol{
				Kind:          kind,
				Name:          name,
				QualifiedName: cQualify(namespace, name),
				Signature:     firstLine(text),
				Visibility:    visibility,
				Namespace:     namespace,
				StartLine:     int(node.StartPosition().Row) + 1,
				EndLine:       int(node.EndPosition().Row) + 1,
				StartByte:     int(node.StartByte()),
				EndByte:       int(node.EndByte()),
				Documentation: cLeadingComment(node, src),
			})
		}
	}
	return out
}

// cTypedef records `typedef struct {...} Name;` under the typedef'd name, which
// is what the rest of the code actually refers to.
func cTypedef(node *sitter.Node, src []byte, namespace string) []Symbol {
	var out []Symbol

	kind := KindTypeAlias
	if t := node.ChildByFieldName("type"); t != nil {
		switch t.Kind() {
		case "struct_specifier", "union_specifier":
			kind = KindStruct
		case "enum_specifier":
			kind = KindEnum
		}
		// An enum's constants are values the code refers to by name, so they
		// are worth having even though the enum itself is the named type.
		out = append(out, cEnumerators(t, src, namespace)...)
	}

	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		if child.Kind() != "type_identifier" && child.Kind() != "pointer_declarator" {
			continue
		}
		_, name := cDeclarator(child, src)
		if name == "" && child.Kind() == "type_identifier" {
			name = child.Utf8Text(src)
		}
		if name == "" {
			continue
		}
		out = append(out, Symbol{
			Kind:          kind,
			Name:          name,
			QualifiedName: cQualify(namespace, name),
			Signature:     firstLine(node.Utf8Text(src)),
			Visibility:    VisibilityExported,
			Namespace:     namespace,
			StartLine:     int(node.StartPosition().Row) + 1,
			EndLine:       int(node.EndPosition().Row) + 1,
			StartByte:     int(node.StartByte()),
			EndByte:       int(node.EndByte()),
			Documentation: cLeadingComment(node, src),
		})
	}
	return out
}

// cTypeSpecifier records a named struct/union/enum declared on its own.
func cTypeSpecifier(node *sitter.Node, src []byte, namespace string) (Symbol, bool) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		// An anonymous struct inside a typedef is named by cTypedef instead.
		return Symbol{}, false
	}
	name := nameNode.Utf8Text(src)
	if name == "" {
		return Symbol{}, false
	}
	kind := KindStruct
	if node.Kind() == "enum_specifier" {
		kind = KindEnum
	}
	return Symbol{
		Kind:          kind,
		Name:          name,
		QualifiedName: cQualify(namespace, name),
		Signature:     firstLine(node.Utf8Text(src)),
		Visibility:    VisibilityExported,
		Namespace:     namespace,
		StartLine:     int(node.StartPosition().Row) + 1,
		EndLine:       int(node.EndPosition().Row) + 1,
		StartByte:     int(node.StartByte()),
		EndByte:       int(node.EndByte()),
		Documentation: cLeadingComment(node, src),
	}, true
}

// cEnumerators lifts each enum constant into its own symbol.
func cEnumerators(node *sitter.Node, src []byte, namespace string) []Symbol {
	if node.Kind() != "enum_specifier" {
		return nil
	}
	body := node.ChildByFieldName("body")
	if body == nil {
		return nil
	}
	var out []Symbol
	for i := uint(0); i < body.NamedChildCount(); i++ {
		e := body.NamedChild(i)
		if e.Kind() != "enumerator" {
			continue
		}
		nameNode := e.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		name := nameNode.Utf8Text(src)
		if name == "" {
			continue
		}
		out = append(out, Symbol{
			Kind:          KindConstant,
			Name:          name,
			QualifiedName: cQualify(namespace, name),
			Signature:     firstLine(e.Utf8Text(src)),
			Visibility:    VisibilityExported,
			Namespace:     namespace,
			StartLine:     int(e.StartPosition().Row) + 1,
			EndLine:       int(e.EndPosition().Row) + 1,
			StartByte:     int(e.StartByte()),
			EndByte:       int(e.EndByte()),
		})
	}
	return out
}

// cCalls collects call expressions inside a function body.
//
// C resolution is deliberately conservative: a bare name could be a function in
// any translation unit the linker sees, so nothing is claimed as exact. The
// graph layer resolves these by name across the repository.
func cCalls(node *sitter.Node, src []byte, namespace, from string) []Call {
	body := node.ChildByFieldName("body")
	if body == nil {
		return nil
	}
	var out []Call
	for _, call := range descendantsOfKind(body, "call_expression") {
		fn := call.ChildByFieldName("function")
		if fn == nil {
			continue
		}
		var name string
		switch fn.Kind() {
		case "identifier":
			name = fn.Utf8Text(src)
		case "field_expression":
			// A call through a function pointer field: record the field name,
			// which is the only thing statically known.
			if f := fn.ChildByFieldName("field"); f != nil {
				name = f.Utf8Text(src)
			}
		default:
			continue
		}
		if name == "" {
			continue
		}
		// Propose the same-directory candidate. C really has one global
		// namespace, but qualifying by directory is what keeps two `static`
		// helpers of the same name in different directories apart — so a call
		// binds when the callee sits beside the caller, and stays an unresolved
		// name otherwise rather than being bound to the wrong symbol.
		out = append(out, Call{
			FromQualifiedName: from,
			ToName:            name,
			ToQualifiedName:   cQualify(namespace, name),
			Resolution:        ResolutionProbable,
			Confidence:        ResolutionProbable.Confidence(),
			ResolutionMethod:  "c-name",
			Line:              int(call.StartPosition().Row) + 1,
		})
	}
	return out
}

// cLeadingComment returns the comment block immediately above a declaration.
func cLeadingComment(node *sitter.Node, src []byte) string {
	var lines []string
	prev := node.PrevSibling()
	for prev != nil && prev.Kind() == "comment" {
		// Only comments directly above, with no blank line between.
		if int(node.StartPosition().Row)-int(prev.EndPosition().Row) > 1 {
			break
		}
		text := prev.Utf8Text(src)
		text = strings.TrimPrefix(text, "/*")
		text = strings.TrimSuffix(text, "*/")
		text = strings.TrimPrefix(text, "//")
		lines = append([]string{strings.TrimSpace(text)}, lines...)
		node = prev
		prev = prev.PrevSibling()
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}
