// Package parser turns source files into a language-neutral intermediate
// representation (spec §11.3).
//
// The IR is the contract between language adapters and everything downstream.
// Adding a language must not require changes to identity resolution or the
// graph mutation layer (spec §8.5), so nothing Go-specific may leak into these
// types.
package parser

// Language identifies a supported source language.
type Language string

const (
	LanguageGo         Language = "go"
	LanguageMarkdown   Language = "markdown"
	LanguageTypeScript Language = "typescript"
	LanguageJavaScript Language = "javascript"
	LanguagePython     Language = "python"
	LanguageC          Language = "c"
	LanguageGDScript   Language = "gdscript"
	LanguageAssembly   Language = "assembly"
	LanguageCPP        Language = "cpp"
	LanguageKotlin     Language = "kotlin"
)

// SymbolKind enumerates the entity kinds extracted in version 1 (spec §11.4).
//
// Local variables are deliberately absent: they add enormous graph volume for
// little portfolio value (spec §11.4, §36.1).
type SymbolKind string

const (
	KindFunction  SymbolKind = "function"
	KindMethod    SymbolKind = "method"
	KindStruct    SymbolKind = "struct"
	KindInterface SymbolKind = "interface"
	KindClass     SymbolKind = "class"
	KindEnum      SymbolKind = "enum"
	KindTypeAlias SymbolKind = "type_alias"
	KindConstant  SymbolKind = "constant"
	KindVariable  SymbolKind = "variable"
	KindField     SymbolKind = "field"
)

// Visibility of a symbol within its package or module.
const (
	VisibilityExported   = "exported"
	VisibilityUnexported = "unexported"
)

// Symbol is the normalized intermediate representation of a declaration.
// Field set follows spec §11.3.
type Symbol struct {
	// IDCandidate is the adapter's proposal for a stable identity. The entity
	// resolver decides the final ID (spec §12) — adapters never assign it.
	IDCandidate string `json:"id_candidate"`

	Kind          SymbolKind `json:"kind"`
	Name          string     `json:"name"`
	QualifiedName string     `json:"qualified_name"`
	Signature     string     `json:"signature"`
	Visibility    string     `json:"visibility"`

	StartLine int `json:"start_line"`
	EndLine   int `json:"end_line"`
	StartByte int `json:"start_byte"`
	EndByte   int `json:"end_byte"`

	Documentation string `json:"documentation"`

	// ParentSymbol is the qualified name of the enclosing symbol, if any —
	// a method's receiver type, or a nested type's owner.
	ParentSymbol string `json:"parent_symbol"`

	// Namespace is the package or module path.
	Namespace string `json:"namespace"`

	Language Language `json:"language"`

	// ContentHash covers the symbol's own source text. It is what makes a
	// body-only edit detectable without re-deriving identity (spec §31.4).
	ContentHash string `json:"content_hash"`

	// StructuralHash covers the symbol's shape with identifiers normalized away.
	// Used as a rename signal when name and signature both change (spec §12.5).
	StructuralHash string `json:"structural_hash"`
}

// IsExported reports whether the symbol is visible outside its package.
func (s Symbol) IsExported() bool { return s.Visibility == VisibilityExported }

// Import is a module-level dependency edge (spec §11.5 `Module IMPORTS Module`).
type Import struct {
	Path  string `json:"path"`
	Alias string `json:"alias"`
	Line  int    `json:"line"`
}

// Resolution records how confidently a reference was resolved (spec §11.6).
type Resolution string

const (
	// ResolutionExact is an unambiguous binding, e.g. a call to a function
	// declared in the same package.
	ResolutionExact Resolution = "exact"
	// ResolutionProbable is resolved by name and receiver type, but not proven.
	ResolutionProbable Resolution = "probable"
	// ResolutionUnresolved is dynamic dispatch or an external dependency.
	ResolutionUnresolved Resolution = "unresolved"
)

// Confidence returns the numeric confidence for a resolution class.
// Kept in one place so ranking and display stay consistent (spec §11.6, §36.2).
func (r Resolution) Confidence() float64 {
	switch r {
	case ResolutionExact:
		return 1.0
	case ResolutionProbable:
		return 0.6
	default:
		return 0.2
	}
}

// Call is a call or reference edge between symbols (spec §11.5, §11.6).
//
// Uncertain edges are recorded with their uncertainty rather than dropped or
// promoted to fact — the graph must not present a probable edge as exact
// (spec §36.2).
type Call struct {
	// FromQualifiedName is the enclosing symbol making the call.
	FromQualifiedName string `json:"from_qualified_name"`
	// ToName is the callee as written in source.
	ToName string `json:"to_name"`
	// ToQualifiedName is set only when resolution succeeded within the file's package.
	ToQualifiedName string `json:"to_qualified_name"`
	// Receiver is the selector operand for method calls, e.g. `w` in `w.sync()`.
	Receiver string `json:"receiver"`

	Resolution       Resolution `json:"resolution"`
	Confidence       float64    `json:"confidence"`
	ResolutionMethod string     `json:"resolution_method"`
	Line             int        `json:"line"`
}

// ParsedFile is everything one adapter extracted from one file.
type ParsedFile struct {
	Path        string   `json:"path"`
	Language    Language `json:"language"`
	Package     string   `json:"package"`
	ContentHash string   `json:"content_hash"`

	Symbols []Symbol `json:"symbols"`
	Imports []Import `json:"imports"`
	Calls   []Call   `json:"calls"`

	// HasSyntaxError marks a file that parsed with errors. Such files still
	// yield whatever symbols were recoverable: a single malformed file must not
	// fail the repository sync (spec §28.3).
	HasSyntaxError bool `json:"has_syntax_error"`

	// ParserVersion is the adapter version that produced this result. A change
	// is a rebuild trigger (spec §9.8, §11.7).
	ParserVersion string `json:"parser_version"`
}

// SymbolByQualifiedName returns a symbol by its qualified name.
func (p *ParsedFile) SymbolByQualifiedName(qn string) (Symbol, bool) {
	for _, s := range p.Symbols {
		if s.QualifiedName == qn {
			return s, true
		}
	}
	return Symbol{}, false
}
