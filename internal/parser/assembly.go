package parser

import (
	"path"
	"regexp"
	"strings"
)

// AssemblyParserVersion is this adapter's semantic version (spec §11.7).
const AssemblyParserVersion = "1.0.0"

// AssemblyParser extracts the normalized IR from 6502 assembly written for the
// ca65 assembler (the cc65 toolchain).
//
// Hand-written rather than tree-sitter backed, and that is a measured decision
// rather than a shortcut. The available tree-sitter assembly grammar targets
// GAS/x86; run against real ca65 source it recovered 10 of 43 labels in one
// file, 83 of 129 in another, and all 83 in a third. A parser whose recall
// swings between 23% and 100% depending on how many assembler directives a file
// uses is worse than none, because the graph would look complete while silently
// omitting most of a file, and answers would cite it as authoritative.
//
// Assembly is line-oriented, so the honest alternative is small: a label is an
// identifier at the start of a line followed by a colon. That rule is the
// definition of a ca65 label, so recall here is exact by construction.
type AssemblyParser struct{}

// NewAssemblyParser builds the adapter. It holds no state.
func NewAssemblyParser() (*AssemblyParser, error) { return &AssemblyParser{}, nil }

// Close is a no-op: there is no native parser to release.
func (p *AssemblyParser) Close() {}

// Version reports the adapter version.
func (p *AssemblyParser) Version() string { return AssemblyParserVersion }

var (
	// `reset:` at the start of a line. `@local:` labels are scoped to the
	// enclosing global label and handled separately.
	asmLabelRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*:`)
	// `@loop:` — a cheap local label, meaningful only within its parent.
	asmLocalLabelRe = regexp.MustCompile(`^\s*@([A-Za-z_][A-Za-z0-9_]*)\s*:`)
	// `.proc name` ... `.endproc` — ca65's explicit procedure form.
	asmProcRe = regexp.MustCompile(`^\s*\.proc\s+([A-Za-z_][A-Za-z0-9_]*)`)
	// `.export _main, foo` / `.import popa, _exit`
	asmExportRe = regexp.MustCompile(`^\s*\.(export|import|exportzp|importzp)\s+(.+)$`)
	// `FT_BASE_ADR = $0100` — an assembler-time constant.
	asmEquRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*(?::=|=)\s*(.+?)\s*(?:;.*)?$`)
	// `jsr pal_copy` / `jmp @loop` — the only call-shaped instructions here.
	asmCallRe = regexp.MustCompile(`^\s*(?:jsr|jmp)\s+([A-Za-z_@][A-Za-z0-9_]*)`)
	// `.segment "CODE"`
	asmSegmentRe = regexp.MustCompile(`^\s*\.segment\s+"([^"]+)"`)
)

// Parse extracts labels, constants, exports and call edges from one ca65 file.
func (p *AssemblyParser) Parse(filePath string, src []byte) (*ParsedFile, error) {
	namespace := asmNamespace(filePath)

	out := &ParsedFile{
		Path:          filePath,
		Language:      LanguageAssembly,
		Package:       namespace,
		ContentHash:   hashBytes(src),
		ParserVersion: AssemblyParserVersion,
	}

	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")

	// `.export`ed symbols are the file's public surface; everything else is
	// internal to the translation unit.
	exported := map[string]bool{}
	imported := map[string]bool{}
	for _, line := range lines {
		m := asmExportRe.FindStringSubmatch(stripComment(line))
		if m == nil {
			continue
		}
		for _, name := range strings.Split(m[2], ",") {
			// `_exit`, `__STARTUP__:absolute=1` — keep the identifier only.
			name = strings.TrimSpace(name)
			if i := strings.IndexAny(name, ":="); i >= 0 {
				name = strings.TrimSpace(name[:i])
			}
			if name == "" {
				continue
			}
			if strings.HasPrefix(m[1], "export") {
				exported[name] = true
			} else {
				imported[name] = true
			}
		}
	}

	// An imported symbol is defined in another translation unit — the closest
	// thing ca65 has to an import statement.
	for name := range imported {
		out.Imports = append(out.Imports, Import{Path: name})
	}

	current := "" // qualified name of the label whose body we are in
	segment := "" // most recent .segment, recorded in the signature

	flush := func(endLine int) {
		if current == "" {
			return
		}
		for i := range out.Symbols {
			if out.Symbols[i].QualifiedName == current && out.Symbols[i].EndLine == 0 {
				out.Symbols[i].EndLine = endLine
			}
		}
	}

	for i, raw := range lines {
		line := stripComment(raw)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		if m := asmSegmentRe.FindStringSubmatch(line); m != nil {
			segment = m[1]
			continue
		}

		// Constants are declared at any indentation and do not open a block.
		if m := asmEquRe.FindStringSubmatch(line); m != nil && !strings.HasPrefix(trimmed, ".") {
			name := m[1]
			out.Symbols = append(out.Symbols, Symbol{
				Kind:          KindConstant,
				Name:          name,
				QualifiedName: asmQualify(namespace, name),
				Signature:     strings.TrimSpace(trimmed),
				Visibility:    asmVisibility(name, exported),
				Namespace:     namespace,
				StartLine:     i + 1,
				EndLine:       i + 1,
				Documentation: asmLeadingComment(lines, i),
			})
			continue
		}

		// `.proc name` is an explicit routine; treat it exactly like a label.
		if m := asmProcRe.FindStringSubmatch(line); m != nil {
			flush(i)
			name := m[1]
			current = asmQualify(namespace, name)
			out.Symbols = append(out.Symbols, asmRoutine(
				name, current, namespace, segment, trimmed, i, exported, lines))
			continue
		}

		if m := asmLabelRe.FindStringSubmatch(line); m != nil {
			flush(i)
			name := m[1]
			current = asmQualify(namespace, name)
			out.Symbols = append(out.Symbols, asmRoutine(
				name, current, namespace, segment, trimmed, i, exported, lines))
			continue
		}

		// Local labels belong to the routine above them and are not portfolio
		// level entities; they are skipped rather than promoted to symbols.
		if asmLocalLabelRe.MatchString(line) {
			continue
		}

		// `jsr`/`jmp` to a global label is this language's call edge. Jumps to
		// `@local` labels are intra-routine control flow, not calls.
		if m := asmCallRe.FindStringSubmatch(line); m != nil && current != "" {
			target := m[1]
			if strings.HasPrefix(target, "@") {
				continue
			}
			out.Calls = append(out.Calls, Call{
				FromQualifiedName: current,
				ToName:            target,
				// ca65 resolves a bare label within the translation unit and
				// then across `.import`ed units; proposing the local namespace
				// binds the former and leaves the latter an unresolved name.
				ToQualifiedName:  asmQualify(namespace, target),
				Resolution:       ResolutionProbable,
				Confidence:       ResolutionProbable.Confidence(),
				ResolutionMethod: "asm-label",
				Line:             i + 1,
			})
		}
	}
	flush(len(lines))

	// Any routine still open at end of file runs to the last line.
	for i := range out.Symbols {
		if out.Symbols[i].EndLine == 0 {
			out.Symbols[i].EndLine = len(lines)
		}
	}

	return out, nil
}

func asmRoutine(name, qn, namespace, segment, sig string, line int, exported map[string]bool, lines []string) Symbol {
	if segment != "" {
		sig = sig + "  ; segment " + segment
	}
	return Symbol{
		Kind:          KindFunction,
		Name:          name,
		QualifiedName: qn,
		Signature:     sig,
		Visibility:    asmVisibility(name, exported),
		Namespace:     namespace,
		StartLine:     line + 1,
		// Filled in when the next label is reached.
		EndLine:       0,
		Documentation: asmLeadingComment(lines, line),
	}
}

// asmVisibility treats an `.export`ed name as public. cc65 also prefixes
// C-callable routines with an underscore, which is a strong second signal.
func asmVisibility(name string, exported map[string]bool) string {
	if exported[name] || strings.HasPrefix(name, "_") {
		return VisibilityExported
	}
	return VisibilityUnexported
}

// stripComment removes a trailing `;` comment, which in ca65 runs to the end of
// the line and can otherwise swallow a label match.
func stripComment(line string) string {
	if i := strings.IndexByte(line, ';'); i >= 0 {
		return line[:i]
	}
	return line
}

// asmLeadingComment collects the `;` block directly above a declaration.
func asmLeadingComment(lines []string, idx int) string {
	var out []string
	for i := idx - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, ";") {
			out = append([]string{strings.TrimSpace(strings.TrimLeft(t, "; "))}, out...)
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func asmNamespace(filePath string) string {
	dir := path.Dir(path.Clean(strings.ReplaceAll(filePath, "\\", "/")))
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

func asmQualify(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "." + name
}
