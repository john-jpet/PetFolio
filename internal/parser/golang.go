package parser

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tsgo "github.com/tree-sitter/tree-sitter-go/bindings/go"
)

// GoParserVersion is this adapter's semantic version (spec §11.7). Bumping it
// marks affected repositories for rebuild (§9.8).
const GoParserVersion = "1.0.0"

// GoParser extracts the normalized IR from Go source.
//
// Not safe for concurrent use: tree-sitter parsers are stateful. Give each
// worker goroutine its own instance.
type GoParser struct {
	parser *sitter.Parser
}

// NewGoParser builds a parser bound to the Go grammar.
func NewGoParser() (*GoParser, error) {
	p := sitter.NewParser()
	if err := p.SetLanguage(sitter.NewLanguage(tsgo.Language())); err != nil {
		p.Close()
		return nil, fmt.Errorf("loading go grammar: %w", err)
	}
	return &GoParser{parser: p}, nil
}

// Close releases the underlying parser.
func (g *GoParser) Close() {
	if g.parser != nil {
		g.parser.Close()
		g.parser = nil
	}
}

// Version reports the adapter version.
func (g *GoParser) Version() string { return GoParserVersion }

// Parse extracts symbols, imports and call edges from one Go file.
//
// A file with syntax errors is not an error: tree-sitter recovers, and we keep
// whatever declarations survived, flagging the file so the sync is reported as
// partially successful rather than failed (spec §28.3).
func (g *GoParser) Parse(filePath string, src []byte) (*ParsedFile, error) {
	tree := g.parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("tree-sitter returned no tree for %s", filePath)
	}
	defer tree.Close()

	root := tree.RootNode()
	out := &ParsedFile{
		Path:           filePath,
		Language:       LanguageGo,
		ContentHash:    hashBytes(src),
		HasSyntaxError: root.HasError(),
		ParserVersion:  GoParserVersion,
	}

	out.Package = goPackageName(root, src)

	// Two passes. The first collects declarations so the second can resolve
	// calls against symbols declared later in the file — Go has no forward
	// declaration requirement, so a single pass would miss backward references.
	for i := uint(0); i < root.NamedChildCount(); i++ {
		node := root.NamedChild(i)
		switch node.Kind() {
		case "import_declaration":
			out.Imports = append(out.Imports, goImports(node, src)...)
		case "function_declaration":
			out.Symbols = append(out.Symbols, g.goFunction(node, src, out.Package))
		case "method_declaration":
			out.Symbols = append(out.Symbols, g.goMethod(node, src, out.Package))
		case "type_declaration":
			out.Symbols = append(out.Symbols, g.goTypes(node, src, out.Package)...)
		case "const_declaration":
			out.Symbols = append(out.Symbols, g.goValues(node, src, out.Package, "const_spec", KindConstant)...)
		case "var_declaration":
			out.Symbols = append(out.Symbols, g.goValues(node, src, out.Package, "var_spec", KindVariable)...)
		}
	}

	local := make(map[string]string, len(out.Symbols)) // name -> qualified name
	for _, s := range out.Symbols {
		if s.Kind == KindFunction {
			local[s.Name] = s.QualifiedName
		}
	}

	for i := uint(0); i < root.NamedChildCount(); i++ {
		node := root.NamedChild(i)
		if k := node.Kind(); k != "function_declaration" && k != "method_declaration" {
			continue
		}
		enclosing := g.enclosingQualifiedName(node, src, out.Package)
		body := node.ChildByFieldName("body")
		if body == nil {
			continue
		}
		out.Calls = append(out.Calls, goCalls(body, src, enclosing, local)...)
	}

	return out, nil
}

func (g *GoParser) enclosingQualifiedName(node *sitter.Node, src []byte, pkg string) string {
	name := fieldText(node, "name", src)
	if node.Kind() == "method_declaration" {
		recv := goReceiverType(node, src)
		if recv != "" {
			return pkg + "." + recv + "." + name
		}
	}
	return pkg + "." + name
}

// goPackageName reads the package clause.
func goPackageName(root *sitter.Node, src []byte) string {
	for i := uint(0); i < root.NamedChildCount(); i++ {
		n := root.NamedChild(i)
		if n.Kind() != "package_clause" {
			continue
		}
		for j := uint(0); j < n.NamedChildCount(); j++ {
			if c := n.NamedChild(j); c.Kind() == "package_identifier" {
				return c.Utf8Text(src)
			}
		}
	}
	return ""
}

// goImports extracts import specs, handling both single and grouped forms.
func goImports(node *sitter.Node, src []byte) []Import {
	var out []Import
	var visit func(n *sitter.Node)
	visit = func(n *sitter.Node) {
		if n.Kind() == "import_spec" {
			pathNode := n.ChildByFieldName("path")
			if pathNode == nil {
				return
			}
			raw := pathNode.Utf8Text(src)
			unquoted, err := strconv.Unquote(raw)
			if err != nil {
				unquoted = strings.Trim(raw, `"`+"`")
			}
			out = append(out, Import{
				Path:  unquoted,
				Alias: fieldText(n, "name", src),
				Line:  int(n.StartPosition().Row) + 1,
			})
			return
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			visit(n.NamedChild(i))
		}
	}
	visit(node)
	return out
}

func (g *GoParser) goFunction(node *sitter.Node, src []byte, pkg string) Symbol {
	name := fieldText(node, "name", src)
	qn := pkg + "." + name
	return Symbol{
		IDCandidate:    qn,
		Kind:           KindFunction,
		Name:           name,
		QualifiedName:  qn,
		Signature:      goSignature(node, src, ""),
		Visibility:     goVisibility(name),
		Namespace:      pkg,
		Language:       LanguageGo,
		Documentation:  goDocComment(node, src),
		StartLine:      int(node.StartPosition().Row) + 1,
		EndLine:        int(node.EndPosition().Row) + 1,
		StartByte:      int(node.StartByte()),
		EndByte:        int(node.EndByte()),
		ContentHash:    hashBytes(nodeBytes(node, src)),
		StructuralHash: structuralHash(nodeBytes(node, src)),
	}
}

func (g *GoParser) goMethod(node *sitter.Node, src []byte, pkg string) Symbol {
	name := fieldText(node, "name", src)
	recv := goReceiverType(node, src)

	qn := pkg + "." + name
	parent := ""
	if recv != "" {
		qn = pkg + "." + recv + "." + name
		parent = pkg + "." + recv
	}

	return Symbol{
		IDCandidate:    qn,
		Kind:           KindMethod,
		Name:           name,
		QualifiedName:  qn,
		Signature:      goSignature(node, src, recv),
		Visibility:     goVisibility(name),
		ParentSymbol:   parent,
		Namespace:      pkg,
		Language:       LanguageGo,
		Documentation:  goDocComment(node, src),
		StartLine:      int(node.StartPosition().Row) + 1,
		EndLine:        int(node.EndPosition().Row) + 1,
		StartByte:      int(node.StartByte()),
		EndByte:        int(node.EndByte()),
		ContentHash:    hashBytes(nodeBytes(node, src)),
		StructuralHash: structuralHash(nodeBytes(node, src)),
	}
}

// goTypes handles `type_declaration`, which may hold several specs in a group
// and may be either a definition (`type_spec`) or an alias (`type_alias`).
func (g *GoParser) goTypes(node *sitter.Node, src []byte, pkg string) []Symbol {
	var out []Symbol
	doc := goDocComment(node, src)

	for i := uint(0); i < node.NamedChildCount(); i++ {
		spec := node.NamedChild(i)
		kindOfSpec := spec.Kind()
		if kindOfSpec != "type_spec" && kindOfSpec != "type_alias" {
			continue
		}

		name := fieldText(spec, "name", src)
		if name == "" {
			continue
		}

		kind := KindTypeAlias
		if kindOfSpec == "type_spec" {
			// The underlying type decides struct vs interface vs named type.
			switch typeNode := spec.ChildByFieldName("type"); {
			case typeNode == nil:
				kind = KindTypeAlias
			case typeNode.Kind() == "struct_type":
				kind = KindStruct
			case typeNode.Kind() == "interface_type":
				kind = KindInterface
			default:
				kind = KindTypeAlias
			}
		}

		qn := pkg + "." + name
		out = append(out, Symbol{
			IDCandidate:    qn,
			Kind:           kind,
			Name:           name,
			QualifiedName:  qn,
			Signature:      collapseWhitespace(spec.Utf8Text(src)),
			Visibility:     goVisibility(name),
			Namespace:      pkg,
			Language:       LanguageGo,
			Documentation:  doc,
			StartLine:      int(spec.StartPosition().Row) + 1,
			EndLine:        int(spec.EndPosition().Row) + 1,
			StartByte:      int(spec.StartByte()),
			EndByte:        int(spec.EndByte()),
			ContentHash:    hashBytes(nodeBytes(spec, src)),
			StructuralHash: structuralHash(nodeBytes(spec, src)),
		})
	}
	return out
}

// goValues handles const and var declarations, including grouped forms where
// one declaration node holds many specs, each of which may declare many names.
//
// The grammar is asymmetric here: a grouped `const (...)` attaches its
// const_spec nodes directly to the declaration, but a grouped `var (...)`
// wraps them in an intervening var_spec_list. Descending rather than scanning
// direct children handles both without special-casing either.
func (g *GoParser) goValues(node *sitter.Node, src []byte, pkg, specKind string, kind SymbolKind) []Symbol {
	var out []Symbol
	doc := goDocComment(node, src)

	for _, spec := range descendantsOfKind(node, specKind) {
		// `const a, b = 1, 2` yields several `name` fields on one spec.
		for _, nameNode := range spec.ChildrenByFieldName("name", spec.Walk()) {
			name := nameNode.Utf8Text(src)
			if name == "" || name == "_" {
				continue
			}
			qn := pkg + "." + name
			out = append(out, Symbol{
				IDCandidate:    qn,
				Kind:           kind,
				Name:           name,
				QualifiedName:  qn,
				Signature:      collapseWhitespace(spec.Utf8Text(src)),
				Visibility:     goVisibility(name),
				Namespace:      pkg,
				Language:       LanguageGo,
				Documentation:  doc,
				StartLine:      int(spec.StartPosition().Row) + 1,
				EndLine:        int(spec.EndPosition().Row) + 1,
				StartByte:      int(spec.StartByte()),
				EndByte:        int(spec.EndByte()),
				ContentHash:    hashBytes(nodeBytes(spec, src)),
				StructuralHash: structuralHash(nodeBytes(spec, src)),
			})
		}
	}
	return out
}

// goCalls walks a function body collecting call expressions.
//
// Resolution follows spec §11.6: a bare identifier matching a function declared
// in this file is exact; a method call through a receiver is probable, since
// proving it needs type information tree-sitter does not have; anything else is
// unresolved. Nothing is silently upgraded.
func goCalls(body *sitter.Node, src []byte, from string, local map[string]string) []Call {
	var out []Call
	seen := make(map[string]bool)

	var visit func(n *sitter.Node)
	visit = func(n *sitter.Node) {
		if n.Kind() == "call_expression" {
			if fn := n.ChildByFieldName("function"); fn != nil {
				if c, ok := goClassifyCall(fn, src, from, local); ok {
					// Collapse repeat calls to the same target within one body:
					// the graph edge is "calls", not "calls N times".
					key := c.Receiver + "\x00" + c.ToName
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

func goClassifyCall(fn *sitter.Node, src []byte, from string, local map[string]string) (Call, bool) {
	line := int(fn.StartPosition().Row) + 1

	switch fn.Kind() {
	case "identifier":
		name := fn.Utf8Text(src)
		if goBuiltins[name] {
			return Call{}, false
		}
		if qn, ok := local[name]; ok {
			return Call{
				FromQualifiedName: from,
				ToName:            name,
				ToQualifiedName:   qn,
				Resolution:        ResolutionExact,
				Confidence:        ResolutionExact.Confidence(),
				ResolutionMethod:  "local_package_function",
				Line:              line,
			}, true
		}
		// Declared elsewhere in the same package, or dot-imported.
		return Call{
			FromQualifiedName: from,
			ToName:            name,
			Resolution:        ResolutionUnresolved,
			Confidence:        ResolutionUnresolved.Confidence(),
			ResolutionMethod:  "unqualified_identifier",
			Line:              line,
		}, true

	case "selector_expression":
		field := fn.ChildByFieldName("field")
		operand := fn.ChildByFieldName("operand")
		if field == nil {
			return Call{}, false
		}
		recv := ""
		if operand != nil {
			recv = collapseWhitespace(operand.Utf8Text(src))
		}
		return Call{
			FromQualifiedName: from,
			ToName:            field.Utf8Text(src),
			Receiver:          recv,
			Resolution:        ResolutionProbable,
			Confidence:        ResolutionProbable.Confidence(),
			ResolutionMethod:  "selector_by_name",
			Line:              line,
		}, true
	}

	// Function literals, type conversions on complex types, etc.
	return Call{}, false
}

// goBuiltins are predeclared functions. They are calls, but edges to them carry
// no portfolio meaning and would swamp the graph (spec §36.1).
var goBuiltins = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true,
	"copy": true, "delete": true, "imag": true, "len": true, "make": true,
	"max": true, "min": true, "new": true, "panic": true, "print": true,
	"println": true, "real": true, "recover": true,
	// Conversions that parse as calls.
	"bool": true, "byte": true, "error": true, "float32": true, "float64": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"rune": true, "string": true, "uint": true, "uint8": true, "uint16": true,
	"uint32": true, "uint64": true, "uintptr": true, "any": true,
}

// goReceiverType extracts the receiver's base type name, discarding pointer and
// generic decoration so `*Writer` and `Writer` resolve to the same owner.
func goReceiverType(node *sitter.Node, src []byte) string {
	recv := node.ChildByFieldName("receiver")
	if recv == nil {
		return ""
	}
	var find func(n *sitter.Node) string
	find = func(n *sitter.Node) string {
		switch n.Kind() {
		case "type_identifier":
			return n.Utf8Text(src)
		case "pointer_type", "generic_type", "parameter_declaration", "parameter_list":
			for i := uint(0); i < n.NamedChildCount(); i++ {
				if got := find(n.NamedChild(i)); got != "" {
					return got
				}
			}
		}
		return ""
	}
	return find(recv)
}

// goSignature builds a normalized signature (spec §11.3, §12.4).
//
// Normalized rather than verbatim: it is an identity input, so parameter
// renames and reformatting must not change it, while types and arity must.
func goSignature(node *sitter.Node, src []byte, receiver string) string {
	var sb strings.Builder
	sb.WriteString("func")
	if receiver != "" {
		sb.WriteString("(" + receiver + ")")
	}
	sb.WriteString(" " + fieldText(node, "name", src))

	if params := node.ChildByFieldName("parameters"); params != nil {
		sb.WriteString(goParamTypes(params, src))
	} else {
		sb.WriteString("()")
	}
	if result := node.ChildByFieldName("result"); result != nil {
		sb.WriteString(" " + collapseWhitespace(result.Utf8Text(src)))
	}
	return sb.String()
}

// goParamTypes renders a parameter list as types only, dropping names.
func goParamTypes(params *sitter.Node, src []byte) string {
	var types []string
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if p.Kind() != "parameter_declaration" && p.Kind() != "variadic_parameter_declaration" {
			continue
		}
		typeNode := p.ChildByFieldName("type")
		if typeNode == nil {
			continue
		}
		t := collapseWhitespace(typeNode.Utf8Text(src))
		if p.Kind() == "variadic_parameter_declaration" {
			t = "..." + t
		}
		// One declaration can bind several names to one type: `a, b int`.
		names := p.ChildrenByFieldName("name", p.Walk())
		repeat := len(names)
		if repeat == 0 {
			repeat = 1
		}
		for j := 0; j < repeat; j++ {
			types = append(types, t)
		}
	}
	return "(" + strings.Join(types, ", ") + ")"
}

// goDocComment collects contiguous comment lines immediately above a
// declaration. In the Go grammar these are siblings of the declaration, not
// children, and a blank line between them ends the doc block.
func goDocComment(node *sitter.Node, src []byte) string {
	var lines []string
	cur := node
	for {
		prev := cur.PrevNamedSibling()
		if prev == nil || prev.Kind() != "comment" {
			break
		}
		// A gap of more than one line means the comment belongs to something
		// else (or to nothing), not to this declaration.
		if cur.StartPosition().Row-prev.EndPosition().Row > 1 {
			break
		}
		lines = append([]string{cleanCommentLine(prev.Utf8Text(src))}, lines...)
		cur = prev
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func cleanCommentLine(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "//") {
		return strings.TrimSpace(strings.TrimPrefix(s, "//"))
	}
	if strings.HasPrefix(s, "/*") {
		s = strings.TrimPrefix(s, "/*")
		s = strings.TrimSuffix(s, "*/")
		return strings.TrimSpace(s)
	}
	return s
}

// goVisibility applies Go's exported-if-capitalized rule.
func goVisibility(name string) string {
	if name == "" {
		return VisibilityUnexported
	}
	if unicode.IsUpper([]rune(name)[0]) {
		return VisibilityExported
	}
	return VisibilityUnexported
}

// descendantsOfKind collects every descendant of the given kind, without
// descending into a match (specs do not nest).
func descendantsOfKind(node *sitter.Node, kind string) []*sitter.Node {
	var out []*sitter.Node
	var visit func(n *sitter.Node)
	visit = func(n *sitter.Node) {
		if n.Kind() == kind {
			out = append(out, n)
			return
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			visit(n.NamedChild(i))
		}
	}
	visit(node)
	return out
}

func fieldText(node *sitter.Node, field string, src []byte) string {
	if n := node.ChildByFieldName(field); n != nil {
		return n.Utf8Text(src)
	}
	return ""
}

func nodeBytes(node *sitter.Node, src []byte) []byte {
	start, end := node.StartByte(), node.EndByte()
	if int(end) > len(src) {
		end = uint(len(src))
	}
	if start > end {
		return nil
	}
	return src[start:end]
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var (
	identifierRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	whitespaceRe = regexp.MustCompile(`\s+`)
)

// structuralHash hashes a symbol's shape with identifiers and literals
// normalized away, so a pure rename still matches (spec §12.5 step 5).
func structuralHash(b []byte) string {
	normalized := identifierRe.ReplaceAll(b, []byte("_"))
	normalized = whitespaceRe.ReplaceAll(normalized, []byte(" "))
	return hashBytes([]byte(strings.TrimSpace(string(normalized))))
}

func collapseWhitespace(s string) string {
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(s, " "))
}
