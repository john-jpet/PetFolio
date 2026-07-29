package parser

import (
	"fmt"
	"path"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tspy "github.com/tree-sitter/tree-sitter-python/bindings/go"
)

// PythonParserVersion is this adapter's semantic version (spec §11.7).
const PythonParserVersion = "1.0.0"

// PythonParser extracts the normalized IR from Python source.
//
// Not safe for concurrent use.
type PythonParser struct {
	parser *sitter.Parser
}

// NewPythonParser builds a parser bound to the Python grammar.
func NewPythonParser() (*PythonParser, error) {
	p := sitter.NewParser()
	if err := p.SetLanguage(sitter.NewLanguage(tspy.Language())); err != nil {
		p.Close()
		return nil, fmt.Errorf("loading python grammar: %w", err)
	}
	return &PythonParser{parser: p}, nil
}

// Close releases the underlying parser.
func (p *PythonParser) Close() {
	if p.parser != nil {
		p.parser.Close()
		p.parser = nil
	}
}

// Version reports the adapter version.
func (p *PythonParser) Version() string { return PythonParserVersion }

// Parse extracts symbols, imports and call edges from one Python file.
func (p *PythonParser) Parse(filePath string, src []byte) (*ParsedFile, error) {
	tree := p.parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("tree-sitter returned no tree for %s", filePath)
	}
	defer tree.Close()

	root := tree.RootNode()
	namespace := pyModuleName(filePath)

	out := &ParsedFile{
		Path:           filePath,
		Language:       LanguagePython,
		Package:        namespace,
		ContentHash:    hashBytes(src),
		HasSyntaxError: root.HasError(),
		ParserVersion:  PythonParserVersion,
	}

	for i := uint(0); i < root.NamedChildCount(); i++ {
		node := root.NamedChild(i)

		// A decorated definition wraps the real declaration; unwrap so
		// @property methods and @dataclass classes are not invisible.
		if node.Kind() == "decorated_definition" {
			if inner := node.ChildByFieldName("definition"); inner != nil {
				node = inner
			}
		}

		switch node.Kind() {
		case "import_statement", "import_from_statement":
			out.Imports = append(out.Imports, pyImports(node, src)...)
		case "function_definition":
			out.Symbols = append(out.Symbols, p.pyFunction(node, src, namespace, "", KindFunction))
		case "class_definition":
			out.Symbols = append(out.Symbols, p.pyClass(node, src, namespace)...)
		case "expression_statement":
			// Module-level assignments are the closest thing Python has to a
			// declared constant.
			out.Symbols = append(out.Symbols, p.pyAssignments(node, src, namespace)...)
		}
	}

	local := map[string]string{}
	for _, s := range out.Symbols {
		if s.Kind == KindFunction || s.Kind == KindClass {
			local[s.Name] = s.QualifiedName
		}
	}

	for i := uint(0); i < root.NamedChildCount(); i++ {
		node := root.NamedChild(i)
		if node.Kind() == "decorated_definition" {
			if inner := node.ChildByFieldName("definition"); inner != nil {
				node = inner
			}
		}
		switch node.Kind() {
		case "function_definition":
			if body := node.ChildByFieldName("body"); body != nil {
				out.Calls = append(out.Calls,
					pyCalls(body, src, namespace+"."+fieldText(node, "name", src), local)...)
			}
		case "class_definition":
			className := fieldText(node, "name", src)
			for _, m := range pyMethodNodes(node) {
				if body := m.ChildByFieldName("body"); body != nil {
					from := namespace + "." + className + "." + fieldText(m, "name", src)
					out.Calls = append(out.Calls, pyCalls(body, src, from, local)...)
				}
			}
		}
	}

	return out, nil
}

// pyModuleName converts a file path into a dotted module name, matching how
// Python itself refers to the module.
func pyModuleName(filePath string) string {
	p := strings.TrimSuffix(filePath, path.Ext(filePath))
	p = strings.TrimSuffix(p, "/__init__")
	return strings.ReplaceAll(p, "/", ".")
}

func pyImports(node *sitter.Node, src []byte) []Import {
	line := int(node.StartPosition().Row) + 1
	var out []Import

	if node.Kind() == "import_from_statement" {
		module := ""
		if m := node.ChildByFieldName("module_name"); m != nil {
			module = m.Utf8Text(src)
		}
		// `from x import a, b` yields several `name` fields on one statement.
		for _, n := range node.ChildrenByFieldName("name", node.Walk()) {
			imported := n.Utf8Text(src)
			full := imported
			if module != "" {
				full = module + "." + imported
			}
			out = append(out, Import{Path: full, Line: line})
		}
		if len(out) == 0 && module != "" {
			out = append(out, Import{Path: module, Line: line})
		}
		return out
	}

	for _, n := range node.ChildrenByFieldName("name", node.Walk()) {
		// `import x as y` wraps the name in aliased_import.
		if n.Kind() == "aliased_import" {
			name := ""
			if nm := n.ChildByFieldName("name"); nm != nil {
				name = nm.Utf8Text(src)
			}
			alias := ""
			if al := n.ChildByFieldName("alias"); al != nil {
				alias = al.Utf8Text(src)
			}
			out = append(out, Import{Path: name, Alias: alias, Line: line})
			continue
		}
		out = append(out, Import{Path: n.Utf8Text(src), Line: line})
	}
	return out
}

func (p *PythonParser) pyFunction(node *sitter.Node, src []byte, ns, owner string, kind SymbolKind) Symbol {
	name := fieldText(node, "name", src)
	qn := ns + "." + name
	parent := ""
	if owner != "" {
		qn = ns + "." + owner + "." + name
		parent = ns + "." + owner
	}

	return Symbol{
		IDCandidate:    qn,
		Kind:           kind,
		Name:           name,
		QualifiedName:  qn,
		Signature:      pySignature(node, src, name, owner),
		Visibility:     pyVisibility(name),
		ParentSymbol:   parent,
		Namespace:      ns,
		Language:       LanguagePython,
		Documentation:  pyDocstring(node, src),
		StartLine:      int(node.StartPosition().Row) + 1,
		EndLine:        int(node.EndPosition().Row) + 1,
		StartByte:      int(node.StartByte()),
		EndByte:        int(node.EndByte()),
		ContentHash:    hashBytes(nodeBytes(node, src)),
		StructuralHash: structuralHash(nodeBytes(node, src)),
	}
}

// pyClass emits the class and its methods.
func (p *PythonParser) pyClass(node *sitter.Node, src []byte, ns string) []Symbol {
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
		Signature:      pyClassSignature(node, src, name),
		Visibility:     pyVisibility(name),
		Namespace:      ns,
		Language:       LanguagePython,
		Documentation:  pyDocstring(node, src),
		StartLine:      int(node.StartPosition().Row) + 1,
		EndLine:        int(node.EndPosition().Row) + 1,
		StartByte:      int(node.StartByte()),
		EndByte:        int(node.EndByte()),
		ContentHash:    hashBytes(nodeBytes(node, src)),
		StructuralHash: structuralHash(nodeBytes(node, src)),
	}}

	for _, m := range pyMethodNodes(node) {
		out = append(out, p.pyFunction(m, src, ns, name, KindMethod))
	}
	return out
}

// pyMethodNodes returns the function definitions directly inside a class body,
// unwrapping decorators.
func pyMethodNodes(class *sitter.Node) []*sitter.Node {
	body := class.ChildByFieldName("body")
	if body == nil {
		return nil
	}
	var out []*sitter.Node
	for i := uint(0); i < body.NamedChildCount(); i++ {
		n := body.NamedChild(i)
		if n.Kind() == "decorated_definition" {
			if inner := n.ChildByFieldName("definition"); inner != nil {
				n = inner
			}
		}
		if n.Kind() == "function_definition" {
			out = append(out, n)
		}
	}
	return out
}

// pyAssignments extracts module-level assignments as constants.
//
// Only simple `NAME = value` forms are taken; unpacking and attribute targets
// are skipped because they do not declare a nameable module-level entity.
func (p *PythonParser) pyAssignments(node *sitter.Node, src []byte, ns string) []Symbol {
	var out []Symbol
	for _, a := range descendantsOfKind(node, "assignment") {
		left := a.ChildByFieldName("left")
		if left == nil || left.Kind() != "identifier" {
			continue
		}
		name := left.Utf8Text(src)
		if name == "" || name == "_" {
			continue
		}
		qn := ns + "." + name
		out = append(out, Symbol{
			IDCandidate:    qn,
			Kind:           KindConstant,
			Name:           name,
			QualifiedName:  qn,
			Signature:      collapseWhitespace(a.Utf8Text(src)),
			Visibility:     pyVisibility(name),
			Namespace:      ns,
			Language:       LanguagePython,
			StartLine:      int(a.StartPosition().Row) + 1,
			EndLine:        int(a.EndPosition().Row) + 1,
			StartByte:      int(a.StartByte()),
			EndByte:        int(a.EndByte()),
			ContentHash:    hashBytes(nodeBytes(a, src)),
			StructuralHash: structuralHash(nodeBytes(a, src)),
		})
	}
	return out
}

// pyDocstring extracts a Python docstring.
//
// Unlike Go and TypeScript, Python documentation is not a comment: it is the
// first statement of the body, a bare string expression. Looking for preceding
// comments here would find nothing.
func pyDocstring(node *sitter.Node, src []byte) string {
	body := node.ChildByFieldName("body")
	if body == nil || body.NamedChildCount() == 0 {
		return ""
	}
	first := body.NamedChild(0)
	if first.Kind() != "expression_statement" || first.NamedChildCount() == 0 {
		return ""
	}
	str := first.NamedChild(0)
	if str.Kind() != "string" {
		return ""
	}

	// Take the string_content child to skip the quote delimiters, which vary
	// in length (''' vs " vs """) and prefix (r, f, b).
	for i := uint(0); i < str.NamedChildCount(); i++ {
		if c := str.NamedChild(i); c.Kind() == "string_content" {
			return dedentDocstring(c.Utf8Text(src))
		}
	}
	return ""
}

// dedentDocstring strips the common leading indentation that Python docstrings
// inherit from their enclosing block.
func dedentDocstring(s string) string {
	lines := strings.Split(strings.TrimRight(s, " \t\n"), "\n")
	if len(lines) == 0 {
		return ""
	}

	minIndent := -1
	for _, line := range lines[1:] { // first line carries no indentation
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(trimmed)
		if minIndent < 0 || indent < minIndent {
			minIndent = indent
		}
	}

	out := []string{strings.TrimSpace(lines[0])}
	for _, line := range lines[1:] {
		if minIndent > 0 && len(line) >= minIndent {
			line = line[minIndent:]
		}
		out = append(out, strings.TrimRight(line, " \t"))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// pySignature builds a normalized signature from parameter and return types.
func pySignature(node *sitter.Node, src []byte, name, owner string) string {
	var sb strings.Builder
	sb.WriteString("def")
	if owner != "" {
		sb.WriteString("(" + owner + ")")
	}
	sb.WriteString(" " + name)

	if params := node.ChildByFieldName("parameters"); params != nil {
		var parts []string
		for i := uint(0); i < params.NamedChildCount(); i++ {
			p := params.NamedChild(i)
			switch p.Kind() {
			case "identifier":
				// Untyped: the name is the only information available, and
				// dropping it entirely would make every same-arity function
				// share a signature.
				parts = append(parts, p.Utf8Text(src))
			case "typed_parameter", "typed_default_parameter":
				if ty := p.ChildByFieldName("type"); ty != nil {
					parts = append(parts, collapseWhitespace(ty.Utf8Text(src)))
				} else {
					parts = append(parts, "any")
				}
			case "default_parameter":
				if nm := p.ChildByFieldName("name"); nm != nil {
					parts = append(parts, nm.Utf8Text(src))
				}
			case "list_splat_pattern", "dictionary_splat_pattern":
				parts = append(parts, collapseWhitespace(p.Utf8Text(src)))
			}
		}
		sb.WriteString("(" + strings.Join(parts, ", ") + ")")
	} else {
		sb.WriteString("()")
	}

	if ret := node.ChildByFieldName("return_type"); ret != nil {
		sb.WriteString(" -> " + collapseWhitespace(ret.Utf8Text(src)))
	}
	return sb.String()
}

func pyClassSignature(node *sitter.Node, src []byte, name string) string {
	bases := ""
	if s := node.ChildByFieldName("superclasses"); s != nil {
		bases = collapseWhitespace(s.Utf8Text(src))
	}
	return "class " + name + bases
}

// pyVisibility applies Python's underscore convention. There is no enforced
// access control, so this is the only available signal.
func pyVisibility(name string) string {
	if strings.HasPrefix(name, "_") {
		return VisibilityUnexported
	}
	return VisibilityExported
}

// pyCalls walks a body collecting call expressions.
//
// The Python grammar uses `call` and `attribute` where Go and TypeScript use
// `call_expression` and selector or member expressions.
func pyCalls(body *sitter.Node, src []byte, from string, local map[string]string) []Call {
	var out []Call
	seen := map[string]bool{}

	var visit func(n *sitter.Node)
	visit = func(n *sitter.Node) {
		if n.Kind() == "call" {
			if fn := n.ChildByFieldName("function"); fn != nil {
				if c, ok := pyClassifyCall(fn, src, from, local); ok {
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

func pyClassifyCall(fn *sitter.Node, src []byte, from string, local map[string]string) (Call, bool) {
	line := int(fn.StartPosition().Row) + 1

	switch fn.Kind() {
	case "identifier":
		name := fn.Utf8Text(src)
		if pyBuiltins[name] {
			return Call{}, false
		}
		if qn, ok := local[name]; ok {
			return Call{
				FromQualifiedName: from, ToName: name, ToQualifiedName: qn,
				Resolution: ResolutionExact, Confidence: ResolutionExact.Confidence(),
				ResolutionMethod: "local_module_definition", Line: line,
			}, true
		}
		return Call{
			FromQualifiedName: from, ToName: name,
			Resolution: ResolutionUnresolved, Confidence: ResolutionUnresolved.Confidence(),
			ResolutionMethod: "unqualified_identifier", Line: line,
		}, true

	case "attribute":
		attr := fn.ChildByFieldName("attribute")
		obj := fn.ChildByFieldName("object")
		if attr == nil {
			return Call{}, false
		}
		recv := ""
		if obj != nil {
			recv = collapseWhitespace(obj.Utf8Text(src))
		}
		return Call{
			FromQualifiedName: from, ToName: attr.Utf8Text(src), Receiver: recv,
			Resolution: ResolutionProbable, Confidence: ResolutionProbable.Confidence(),
			ResolutionMethod: "attribute_by_name", Line: line,
		}, true
	}
	return Call{}, false
}

// pyBuiltins are predeclared callables whose edges carry no portfolio meaning.
var pyBuiltins = map[string]bool{
	"print": true, "len": true, "range": true, "enumerate": true, "zip": true,
	"open": true, "int": true, "str": true, "float": true, "bool": true,
	"list": true, "dict": true, "set": true, "tuple": true, "type": true,
	"isinstance": true, "issubclass": true, "getattr": true, "setattr": true,
	"hasattr": true, "super": true, "sorted": true, "sum": true, "min": true,
	"max": true, "abs": true, "any": true, "all": true, "map": true,
	"filter": true, "repr": true, "format": true, "bytes": true, "id": true,
	"hash": true, "iter": true, "next": true, "reversed": true, "round": true,
}
