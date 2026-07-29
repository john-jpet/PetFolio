package parser

import (
	"path"
	"regexp"
	"strings"
)

// GDScriptParserVersion is this adapter's semantic version (spec §11.7).
const GDScriptParserVersion = "1.0.0"

// GDScriptParser extracts the normalized IR from Godot's GDScript.
//
// Unlike the Go, TypeScript, Python and C adapters this one is hand-written
// rather than tree-sitter backed, because no Go binding exists for a GDScript
// grammar. Vendoring 1.5 MB of generated C into the repository to parse a
// handful of files was the worse trade.
//
// That is affordable because GDScript's declarations are strictly
// line-oriented: every one of them begins at the start of a line with a
// keyword, and nesting is expressed by indentation, exactly as in Python. The
// adapter therefore recognises declarations, not expressions — it will not
// produce call edges, and says so rather than guessing.
//
// Deliberately NOT aliased to the Python grammar: GDScript's `extends Node2D`,
// `var x := 1`, `signal hit`, `@export`, `$NodePath` and `func f() -> void:`
// are all syntax errors in Python, so that route would yield ERROR nodes and
// invented symbols — worse than none, because the graph would then assert
// things that are not true.
type GDScriptParser struct{}

// NewGDScriptParser builds the adapter. It holds no state; the constructor
// exists so the type satisfies the same contract as the others.
func NewGDScriptParser() (*GDScriptParser, error) { return &GDScriptParser{}, nil }

// Close is a no-op: there is no native parser to release.
func (p *GDScriptParser) Close() {}

// Version reports the adapter version.
func (p *GDScriptParser) Version() string { return GDScriptParserVersion }

var (
	// `func _ready() -> void:` / `static func make() -> Node:`
	gdFuncRe = regexp.MustCompile(`^(\s*)(?:static\s+)?func\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(([^)]*)\)\s*(?:->\s*([A-Za-z_][A-Za-z0-9_.\[\]]*))?\s*:`)
	// `var speed := 300.0` / `@export var hp: int = 5`
	gdVarRe = regexp.MustCompile(`^(\s*)(?:@export[A-Za-z_]*(?:\([^)]*\))?\s+)?(?:static\s+)?var\s+([A-Za-z_][A-Za-z0-9_]*)`)
	// `const MAX := 10`
	gdConstRe = regexp.MustCompile(`^(\s*)const\s+([A-Za-z_][A-Za-z0-9_]*)`)
	// `signal word_found(word)`
	gdSignalRe = regexp.MustCompile(`^(\s*)signal\s+([A-Za-z_][A-Za-z0-9_]*)`)
	// `class_name AudioManager`
	gdClassNameRe = regexp.MustCompile(`^class_name\s+([A-Za-z_][A-Za-z0-9_]*)`)
	// `class Inner:` — a nested class inside a script.
	gdInnerClassRe = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:extends\s+[A-Za-z_][A-Za-z0-9_.]*\s*)?:`)
	// `extends Node2D` / `extends "res://scripts/base.gd"`
	gdExtendsRe = regexp.MustCompile(`^extends\s+(.+?)\s*$`)
	// `preload("res://...")` / `load("res://...")`
	gdPreloadRe = regexp.MustCompile(`(?:pre)?load\s*\(\s*"([^"]+)"\s*\)`)
	// `@export var` — recorded so the visibility rule below can be explicit.
	gdExportRe = regexp.MustCompile(`^\s*@export`)
)

// Parse extracts symbols and resource references from one GDScript file.
func (p *GDScriptParser) Parse(filePath string, src []byte) (*ParsedFile, error) {
	namespace := gdNamespace(filePath)

	out := &ParsedFile{
		Path:          filePath,
		Language:      LanguageGDScript,
		Package:       namespace,
		ContentHash:   hashBytes(src),
		ParserVersion: GDScriptParserVersion,
	}

	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")

	// A script's own type is either its declared class_name or, failing that,
	// the file stem — which is how Godot itself refers to it.
	scriptType := gdScriptName(filePath)
	for _, line := range lines {
		if m := gdClassNameRe.FindStringSubmatch(line); m != nil {
			scriptType = m[1]
			break
		}
	}

	// Every script is a class, so the file itself becomes one symbol that the
	// funcs and vars below hang off. Without it a GDScript repository is a flat
	// bag of methods with nothing tying them to the node they belong to.
	classLine, classEnd := 1, len(lines)
	var baseType string
	for i, line := range lines {
		if m := gdExtendsRe.FindStringSubmatch(line); m != nil {
			baseType = strings.Trim(strings.TrimSpace(m[1]), `"`)
			classLine = i + 1
			break
		}
	}

	sig := "class " + scriptType
	if baseType != "" {
		sig += " extends " + baseType
		// `extends "res://other.gd"` is a dependency on another script.
		if strings.HasPrefix(baseType, "res://") {
			out.Imports = append(out.Imports, Import{Path: baseType, Line: classLine})
		}
	}
	out.Symbols = append(out.Symbols, Symbol{
		Kind:          KindClass,
		Name:          scriptType,
		QualifiedName: gdQualify(namespace, scriptType),
		Signature:     sig,
		Visibility:    VisibilityExported,
		Namespace:     namespace,
		StartLine:     1,
		EndLine:       classEnd,
		Documentation: gdLeadingComment(lines, 0),
	})

	inner := "" // qualified name of the enclosing inner class, if any
	innerIndent := -1

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		// Resource references are this language's imports.
		for _, m := range gdPreloadRe.FindAllStringSubmatch(line, -1) {
			out.Imports = append(out.Imports, Import{Path: m[1], Line: i + 1})
		}

		indent := gdIndentWidth(line)
		// Leaving an inner class's body returns declarations to the script.
		if inner != "" && indent <= innerIndent {
			inner, innerIndent = "", -1
		}

		switch {
		case gdInnerClassRe.MatchString(line):
			m := gdInnerClassRe.FindStringSubmatch(line)
			name := m[2]
			qn := gdQualify(namespace, scriptType) + "." + name
			out.Symbols = append(out.Symbols, Symbol{
				Kind:          KindClass,
				Name:          name,
				QualifiedName: qn,
				Signature:     trimmed,
				Visibility:    gdVisibility(name, false),
				Namespace:     namespace,
				ParentSymbol:  gdQualify(namespace, scriptType),
				StartLine:     i + 1,
				EndLine:       gdBlockEnd(lines, i, indent),
				Documentation: gdLeadingComment(lines, i),
			})
			inner, innerIndent = qn, indent

		case gdFuncRe.MatchString(line):
			m := gdFuncRe.FindStringSubmatch(line)
			name := m[2]
			parent := gdQualify(namespace, scriptType)
			if inner != "" {
				parent = inner
			}
			// Everything in GDScript hangs off a class, so a func is a method.
			out.Symbols = append(out.Symbols, Symbol{
				Kind:          KindMethod,
				Name:          name,
				QualifiedName: parent + "." + name,
				Signature:     trimmed,
				Visibility:    gdVisibility(name, false),
				Namespace:     namespace,
				ParentSymbol:  parent,
				StartLine:     i + 1,
				EndLine:       gdBlockEnd(lines, i, indent),
				Documentation: gdLeadingComment(lines, i),
			})

		case gdSignalRe.MatchString(line):
			m := gdSignalRe.FindStringSubmatch(line)
			out.Symbols = append(out.Symbols, gdMember(
				m[2], KindField, trimmed, namespace, scriptType, inner, i, false))

		case gdConstRe.MatchString(line):
			m := gdConstRe.FindStringSubmatch(line)
			out.Symbols = append(out.Symbols, gdMember(
				m[2], KindConstant, trimmed, namespace, scriptType, inner, i, false))

		case gdVarRe.MatchString(line):
			// Only declarations at class scope are members; a `var` inside a
			// function body is a local, which the spec excludes (§11.4).
			if indent > 0 && inner == "" {
				continue
			}
			if inner != "" && indent > innerIndent+gdIndentUnit {
				continue
			}
			m := gdVarRe.FindStringSubmatch(line)
			out.Symbols = append(out.Symbols, gdMember(
				m[2], KindVariable, trimmed, namespace, scriptType, inner,
				i, gdExportRe.MatchString(line)))
		}
	}

	return out, nil
}

// gdIndentUnit is one nesting level's worth of indentation. GDScript files use
// tabs by convention, so a single character is the right unit.
const gdIndentUnit = 1

func gdMember(name string, kind SymbolKind, sig, namespace, scriptType, inner string, line int, exported bool) Symbol {
	parent := gdQualify(namespace, scriptType)
	if inner != "" {
		parent = inner
	}
	return Symbol{
		Kind:          kind,
		Name:          name,
		QualifiedName: parent + "." + name,
		Signature:     sig,
		Visibility:    gdVisibility(name, exported),
		Namespace:     namespace,
		ParentSymbol:  parent,
		StartLine:     line + 1,
		EndLine:       line + 1,
	}
}

// gdVisibility follows Godot's convention: a leading underscore marks something
// private by agreement, and `@export` makes a member part of the node's public
// surface in the editor regardless of its name.
func gdVisibility(name string, exported bool) string {
	if exported {
		return VisibilityExported
	}
	if strings.HasPrefix(name, "_") {
		return VisibilityUnexported
	}
	return VisibilityExported
}

// gdBlockEnd finds where an indented block ends: the last line before the
// indentation returns to the declaration's own level or shallower.
func gdBlockEnd(lines []string, start, indent int) int {
	end := start + 1
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if gdIndentWidth(lines[i]) <= indent {
			break
		}
		end = i + 1
	}
	return end
}

func gdIndentWidth(line string) int {
	n := 0
	for _, r := range line {
		if r == '\t' || r == ' ' {
			n++
			continue
		}
		break
	}
	return n
}

// gdLeadingComment collects the `#` comment block directly above a line.
func gdLeadingComment(lines []string, idx int) string {
	var out []string
	for i := idx - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "#") {
			out = append([]string{strings.TrimSpace(strings.TrimPrefix(t, "#"))}, out...)
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// gdNamespace is the containing directory, mirroring the C adapter: GDScript
// scripts are addressed by res:// path, not by a module name.
func gdNamespace(filePath string) string {
	dir := path.Dir(path.Clean(strings.ReplaceAll(filePath, "\\", "/")))
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

// gdScriptName is the file stem, which is how Godot names an unnamed script.
func gdScriptName(filePath string) string {
	base := path.Base(strings.ReplaceAll(filePath, "\\", "/"))
	return strings.TrimSuffix(base, path.Ext(base))
}

func gdQualify(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "." + name
}
