package parser

import (
	"fmt"
	"path"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tsjs "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	tsts "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

// TypeScriptParserVersion is this adapter's semantic version (spec §11.7).
const TypeScriptParserVersion = "1.0.0"

// TypeScriptParser extracts the normalized IR from TypeScript, TSX and
// JavaScript.
//
// One adapter covers all three because the grammars are supersets of each
// other: TSX adds JSX to TypeScript, and JavaScript is TypeScript without
// annotations. The extracted entities are identical, so splitting them would
// duplicate ~400 lines to no benefit.
//
// Not safe for concurrent use.
type TypeScriptParser struct {
	ts  *sitter.Parser
	tsx *sitter.Parser
	js  *sitter.Parser
}

// NewTypeScriptParser builds a parser bound to the TS, TSX and JS grammars.
func NewTypeScriptParser() (*TypeScriptParser, error) {
	tsParser := sitter.NewParser()
	if err := tsParser.SetLanguage(sitter.NewLanguage(tsts.LanguageTypescript())); err != nil {
		tsParser.Close()
		return nil, fmt.Errorf("loading typescript grammar: %w", err)
	}
	tsxParser := sitter.NewParser()
	if err := tsxParser.SetLanguage(sitter.NewLanguage(tsts.LanguageTSX())); err != nil {
		tsParser.Close()
		tsxParser.Close()
		return nil, fmt.Errorf("loading tsx grammar: %w", err)
	}
	jsParser := sitter.NewParser()
	if err := jsParser.SetLanguage(sitter.NewLanguage(tsjs.Language())); err != nil {
		tsParser.Close()
		tsxParser.Close()
		jsParser.Close()
		return nil, fmt.Errorf("loading javascript grammar: %w", err)
	}
	return &TypeScriptParser{ts: tsParser, tsx: tsxParser, js: jsParser}, nil
}

// Close releases the underlying parsers.
func (t *TypeScriptParser) Close() {
	for _, p := range []*sitter.Parser{t.ts, t.tsx, t.js} {
		if p != nil {
			p.Close()
		}
	}
	t.ts, t.tsx, t.js = nil, nil, nil
}

// Version reports the adapter version.
func (t *TypeScriptParser) Version() string { return TypeScriptParserVersion }

// parserFor picks the grammar matching the file extension. TSX must use the
// TSX grammar: the TypeScript grammar parses `<T>` as a type assertion and
// mis-parses JSX entirely.
func (t *TypeScriptParser) parserFor(filePath string) (*sitter.Parser, Language) {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".tsx":
		return t.tsx, LanguageTypeScript
	case ".ts":
		return t.ts, LanguageTypeScript
	case ".jsx":
		// JSX in a .jsx file: the TSX grammar handles it and is a superset.
		return t.tsx, LanguageJavaScript
	default:
		return t.js, LanguageJavaScript
	}
}

// Parse extracts symbols, imports and call edges from one TS/TSX/JS file.
func (t *TypeScriptParser) Parse(filePath string, src []byte) (*ParsedFile, error) {
	parser, lang := t.parserFor(filePath)

	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("tree-sitter returned no tree for %s", filePath)
	}
	defer tree.Close()

	root := tree.RootNode()
	// The module path is the namespace: TypeScript has no package clause, so
	// the file's own location is the only stable qualifier available.
	namespace := tsModuleName(filePath)

	out := &ParsedFile{
		Path:           filePath,
		Language:       lang,
		Package:        namespace,
		ContentHash:    hashBytes(src),
		HasSyntaxError: root.HasError(),
		ParserVersion:  TypeScriptParserVersion,
	}

	for i := uint(0); i < root.NamedChildCount(); i++ {
		node := root.NamedChild(i)

		// `export function f() {}` wraps the declaration; unwrap so the same
		// handling applies whether or not something is exported.
		exported := false
		if node.Kind() == "export_statement" {
			if inner := node.ChildByFieldName("declaration"); inner != nil {
				node = inner
				exported = true
			} else {
				continue // re-export or `export { a, b }`; no declaration here
			}
		}

		switch node.Kind() {
		case "import_statement":
			out.Imports = append(out.Imports, tsImports(node, src)...)
		case "function_declaration", "generator_function_declaration":
			out.Symbols = append(out.Symbols, t.tsFunction(node, src, namespace, exported))
		case "class_declaration", "abstract_class_declaration":
			out.Symbols = append(out.Symbols, t.tsClass(node, src, namespace, exported)...)
		case "interface_declaration":
			out.Symbols = append(out.Symbols, t.tsSimpleType(node, src, namespace, exported, KindInterface))
		case "type_alias_declaration":
			out.Symbols = append(out.Symbols, t.tsSimpleType(node, src, namespace, exported, KindTypeAlias))
		case "enum_declaration":
			out.Symbols = append(out.Symbols, t.tsSimpleType(node, src, namespace, exported, KindEnum))
		case "lexical_declaration", "variable_declaration":
			out.Symbols = append(out.Symbols, t.tsVariables(node, src, namespace, exported)...)
		}
	}

	// Local resolution index: top-level functions and arrow-function consts.
	local := map[string]string{}
	for _, s := range out.Symbols {
		if s.Kind == KindFunction {
			local[s.Name] = s.QualifiedName
		}
	}

	for _, s := range out.Symbols {
		if s.Kind != KindFunction && s.Kind != KindMethod {
			continue
		}
		body := tsBodyAt(root, uint(s.StartByte), uint(s.EndByte))
		if body == nil {
			continue
		}
		out.Calls = append(out.Calls, tsCalls(body, src, s.QualifiedName, local)...)
	}

	return out, nil
}

// tsModuleName turns a file path into a module namespace, dropping the
// extension and any trailing /index which is implicit in an import.
func tsModuleName(filePath string) string {
	p := strings.TrimSuffix(filePath, path.Ext(filePath))
	p = strings.TrimSuffix(p, "/index")
	return p
}

func tsImports(node *sitter.Node, src []byte) []Import {
	source := ""
	if s := node.ChildByFieldName("source"); s != nil {
		source = strings.Trim(s.Utf8Text(src), "\"'`")
	}
	if source == "" {
		return nil
	}

	alias := ""
	if clause := findChildOfKind(node, "import_clause"); clause != nil {
		// A bare identifier in the clause is a default import.
		for i := uint(0); i < clause.NamedChildCount(); i++ {
			if c := clause.NamedChild(i); c.Kind() == "identifier" {
				alias = c.Utf8Text(src)
				break
			}
		}
	}

	return []Import{{
		Path:  source,
		Alias: alias,
		Line:  int(node.StartPosition().Row) + 1,
	}}
}

func (t *TypeScriptParser) tsFunction(node *sitter.Node, src []byte, ns string, exported bool) Symbol {
	name := fieldText(node, "name", src)
	qn := ns + "." + name
	return Symbol{
		IDCandidate:    qn,
		Kind:           KindFunction,
		Name:           name,
		QualifiedName:  qn,
		Signature:      tsSignature(node, src, name, ""),
		Visibility:     tsVisibility(exported, name),
		Namespace:      ns,
		Language:       LanguageTypeScript,
		Documentation:  tsDocComment(node, src),
		StartLine:      int(node.StartPosition().Row) + 1,
		EndLine:        int(node.EndPosition().Row) + 1,
		StartByte:      int(node.StartByte()),
		EndByte:        int(node.EndByte()),
		ContentHash:    hashBytes(nodeBytes(node, src)),
		StructuralHash: structuralHash(nodeBytes(node, src)),
	}
}

// tsClass emits the class plus each of its methods, so a method is addressable
// and ownable exactly as in Go (spec §11.5 `Symbol CONTAINS Symbol`).
func (t *TypeScriptParser) tsClass(node *sitter.Node, src []byte, ns string, exported bool) []Symbol {
	name := fieldText(node, "name", src)
	if name == "" {
		return nil
	}
	classQN := ns + "." + name

	out := []Symbol{{
		IDCandidate:    classQN,
		Kind:           KindClass,
		Name:           name,
		QualifiedName:  classQN,
		Signature:      collapseWhitespace(tsHeaderText(node, src)),
		Visibility:     tsVisibility(exported, name),
		Namespace:      ns,
		Language:       LanguageTypeScript,
		Documentation:  tsDocComment(node, src),
		StartLine:      int(node.StartPosition().Row) + 1,
		EndLine:        int(node.EndPosition().Row) + 1,
		StartByte:      int(node.StartByte()),
		EndByte:        int(node.EndByte()),
		ContentHash:    hashBytes(nodeBytes(node, src)),
		StructuralHash: structuralHash(nodeBytes(node, src)),
	}}

	body := node.ChildByFieldName("body")
	if body == nil {
		return out
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		m := body.NamedChild(i)
		if m.Kind() != "method_definition" {
			continue
		}
		mName := fieldText(m, "name", src)
		if mName == "" {
			continue
		}
		mQN := classQN + "." + mName
		out = append(out, Symbol{
			IDCandidate:    mQN,
			Kind:           KindMethod,
			Name:           mName,
			QualifiedName:  mQN,
			Signature:      tsSignature(m, src, mName, name),
			Visibility:     tsMemberVisibility(m, src, mName),
			ParentSymbol:   classQN,
			Namespace:      ns,
			Language:       LanguageTypeScript,
			Documentation:  tsDocComment(m, src),
			StartLine:      int(m.StartPosition().Row) + 1,
			EndLine:        int(m.EndPosition().Row) + 1,
			StartByte:      int(m.StartByte()),
			EndByte:        int(m.EndByte()),
			ContentHash:    hashBytes(nodeBytes(m, src)),
			StructuralHash: structuralHash(nodeBytes(m, src)),
		})
	}
	return out
}

func (t *TypeScriptParser) tsSimpleType(node *sitter.Node, src []byte, ns string, exported bool, kind SymbolKind) Symbol {
	name := fieldText(node, "name", src)
	qn := ns + "." + name
	return Symbol{
		IDCandidate:    qn,
		Kind:           kind,
		Name:           name,
		QualifiedName:  qn,
		Signature:      collapseWhitespace(tsHeaderText(node, src)),
		Visibility:     tsVisibility(exported, name),
		Namespace:      ns,
		Language:       LanguageTypeScript,
		Documentation:  tsDocComment(node, src),
		StartLine:      int(node.StartPosition().Row) + 1,
		EndLine:        int(node.EndPosition().Row) + 1,
		StartByte:      int(node.StartByte()),
		EndByte:        int(node.EndByte()),
		ContentHash:    hashBytes(nodeBytes(node, src)),
		StructuralHash: structuralHash(nodeBytes(node, src)),
	}
}

// tsVariables handles `const`/`let`/`var`. An initializer that is an arrow or
// function expression is recorded as a *function*, not a variable — in modern
// TypeScript that is the dominant way functions are declared, and classifying
// it as a variable would hide most of a codebase's behaviour.
func (t *TypeScriptParser) tsVariables(node *sitter.Node, src []byte, ns string, exported bool) []Symbol {
	var out []Symbol
	doc := tsDocComment(node, src)

	for _, d := range descendantsOfKind(node, "variable_declarator") {
		name := fieldText(d, "name", src)
		if name == "" {
			continue
		}
		kind := KindConstant
		if !strings.HasPrefix(strings.TrimSpace(node.Utf8Text(src)), "const") {
			kind = KindVariable
		}

		signature := collapseWhitespace(d.Utf8Text(src))
		if v := d.ChildByFieldName("value"); v != nil {
			switch v.Kind() {
			case "arrow_function", "function_expression", "function":
				kind = KindFunction
				signature = tsSignature(v, src, name, "")
			}
		}

		qn := ns + "." + name
		out = append(out, Symbol{
			IDCandidate:    qn,
			Kind:           kind,
			Name:           name,
			QualifiedName:  qn,
			Signature:      signature,
			Visibility:     tsVisibility(exported, name),
			Namespace:      ns,
			Language:       LanguageTypeScript,
			Documentation:  doc,
			StartLine:      int(d.StartPosition().Row) + 1,
			EndLine:        int(d.EndPosition().Row) + 1,
			StartByte:      int(d.StartByte()),
			EndByte:        int(d.EndByte()),
			ContentHash:    hashBytes(nodeBytes(d, src)),
			StructuralHash: structuralHash(nodeBytes(d, src)),
		})
	}
	return out
}

// tsSignature builds a normalized signature from parameter and return types.
func tsSignature(node *sitter.Node, src []byte, name, receiver string) string {
	var sb strings.Builder
	sb.WriteString("function")
	if receiver != "" {
		sb.WriteString("(" + receiver + ")")
	}
	sb.WriteString(" " + name)

	if params := node.ChildByFieldName("parameters"); params != nil {
		var types []string
		for i := uint(0); i < params.NamedChildCount(); i++ {
			p := params.NamedChild(i)
			if ann := p.ChildByFieldName("type"); ann != nil {
				types = append(types, collapseWhitespace(ann.Utf8Text(src)))
			} else {
				// Untyped parameter — arity still matters for identity.
				types = append(types, "any")
			}
		}
		sb.WriteString("(" + strings.Join(types, ", ") + ")")
	} else {
		sb.WriteString("()")
	}
	if ret := node.ChildByFieldName("return_type"); ret != nil {
		sb.WriteString(" " + collapseWhitespace(ret.Utf8Text(src)))
	}
	return sb.String()
}

// tsHeaderText returns a declaration's text up to its body, so a signature does
// not embed an entire class or interface.
func tsHeaderText(node *sitter.Node, src []byte) string {
	if body := node.ChildByFieldName("body"); body != nil {
		start, end := node.StartByte(), body.StartByte()
		if int(end) <= len(src) && start < end {
			return string(src[start:end])
		}
	}
	return node.Utf8Text(src)
}

// tsDocComment collects a contiguous run of comments above a declaration,
// preferring JSDoc. The declaration may be wrapped in `export`, so the search
// starts from the outermost wrapper.
func tsDocComment(node *sitter.Node, src []byte) string {
	cur := node
	if p := node.Parent(); p != nil && p.Kind() == "export_statement" {
		cur = p
	}

	var lines []string
	for {
		prev := cur.PrevNamedSibling()
		if prev == nil || prev.Kind() != "comment" {
			break
		}
		if cur.StartPosition().Row-prev.EndPosition().Row > 1 {
			break
		}
		lines = append([]string{cleanJSDoc(prev.Utf8Text(src))}, lines...)
		cur = prev
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func cleanJSDoc(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "/**")
	s = strings.TrimPrefix(s, "/*")
	s = strings.TrimSuffix(s, "*/")
	s = strings.TrimPrefix(s, "//")

	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "*")
		out = append(out, strings.TrimSpace(line))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// tsVisibility maps export status to visibility. Unlike Go there is no naming
// convention, so export is the only real signal; a leading underscore is
// treated as the conventional "private" marker.
func tsVisibility(exported bool, name string) string {
	if exported && !strings.HasPrefix(name, "_") {
		return VisibilityExported
	}
	return VisibilityUnexported
}

// tsMemberVisibility reads an explicit accessibility modifier when present.
func tsMemberVisibility(node *sitter.Node, src []byte, name string) string {
	if mod := findChildOfKind(node, "accessibility_modifier"); mod != nil {
		if strings.TrimSpace(mod.Utf8Text(src)) == "public" {
			return VisibilityExported
		}
		return VisibilityUnexported
	}
	if strings.HasPrefix(name, "_") || strings.HasPrefix(name, "#") {
		return VisibilityUnexported
	}
	return VisibilityExported // class members are public by default
}

// tsBodyAt finds the statement block belonging to a symbol's byte range.
func tsBodyAt(root *sitter.Node, start, end uint) *sitter.Node {
	node := root.NamedDescendantForByteRange(start, end)
	if node == nil {
		return nil
	}
	if body := node.ChildByFieldName("body"); body != nil {
		return body
	}
	return node
}

// tsCalls walks a body collecting call expressions (spec §11.6).
func tsCalls(body *sitter.Node, src []byte, from string, local map[string]string) []Call {
	var out []Call
	seen := map[string]bool{}

	var visit func(n *sitter.Node)
	visit = func(n *sitter.Node) {
		if n.Kind() == "call_expression" || n.Kind() == "new_expression" {
			if fn := n.ChildByFieldName("function"); fn != nil {
				if c, ok := tsClassifyCall(fn, src, from, local); ok {
					key := c.Receiver + "\x00" + c.ToName
					if !seen[key] {
						seen[key] = true
						out = append(out, c)
					}
				}
			} else if ctor := n.ChildByFieldName("constructor"); ctor != nil {
				if c, ok := tsClassifyCall(ctor, src, from, local); ok {
					key := "new\x00" + c.ToName
					if !seen[key] {
						seen[key] = true
						out = append(out, c)
					}
				}
			}
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			visit(n.NamedChild(i))
		}
	}
	visit(body)
	return out
}

func tsClassifyCall(fn *sitter.Node, src []byte, from string, local map[string]string) (Call, bool) {
	line := int(fn.StartPosition().Row) + 1

	switch fn.Kind() {
	case "identifier":
		name := fn.Utf8Text(src)
		if tsBuiltins[name] {
			return Call{}, false
		}
		if qn, ok := local[name]; ok {
			return Call{
				FromQualifiedName: from, ToName: name, ToQualifiedName: qn,
				Resolution: ResolutionExact, Confidence: ResolutionExact.Confidence(),
				ResolutionMethod: "local_module_function", Line: line,
			}, true
		}
		return Call{
			FromQualifiedName: from, ToName: name,
			Resolution: ResolutionUnresolved, Confidence: ResolutionUnresolved.Confidence(),
			ResolutionMethod: "unqualified_identifier", Line: line,
		}, true

	case "member_expression":
		prop := fn.ChildByFieldName("property")
		obj := fn.ChildByFieldName("object")
		if prop == nil {
			return Call{}, false
		}
		recv := ""
		if obj != nil {
			recv = collapseWhitespace(obj.Utf8Text(src))
		}
		return Call{
			FromQualifiedName: from, ToName: prop.Utf8Text(src), Receiver: recv,
			Resolution: ResolutionProbable, Confidence: ResolutionProbable.Confidence(),
			ResolutionMethod: "member_by_name", Line: line,
		}, true
	}
	return Call{}, false
}

// tsBuiltins are globals whose call edges carry no portfolio meaning.
var tsBuiltins = map[string]bool{
	"require": true, "import": true, "typeof": true, "String": true,
	"Number": true, "Boolean": true, "Array": true, "Object": true,
	"Symbol": true, "BigInt": true, "parseInt": true, "parseFloat": true,
	"isNaN": true, "setTimeout": true, "setInterval": true,
	"clearTimeout": true, "clearInterval": true, "encodeURIComponent": true,
	"decodeURIComponent": true,
}

// findChildOfKind returns the first named child of a given kind.
func findChildOfKind(node *sitter.Node, kind string) *sitter.Node {
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if c := node.NamedChild(i); c.Kind() == kind {
			return c
		}
	}
	return nil
}
