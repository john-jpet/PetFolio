package parser

import "fmt"

// SourceParser is the contract every language adapter satisfies.
//
// Spec §8.5 requires new languages to be addable without touching the graph
// mutation layer. This interface is what enforces that: adapters differ
// entirely in their tree-walking, but all of them emit the same ParsedFile, so
// nothing downstream knows which language it is looking at.
type SourceParser interface {
	Parse(filePath string, src []byte) (*ParsedFile, error)
	Version() string
	Close()
}

// Set holds one adapter per supported language.
//
// Adapters are stateful and not safe for concurrent use, so each worker
// goroutine should own its own Set.
type Set struct {
	parsers map[Language]SourceParser
}

// NewSet constructs every available adapter.
func NewSet() (*Set, error) {
	s := &Set{parsers: map[Language]SourceParser{}}

	goParser, err := NewGoParser()
	if err != nil {
		return nil, err
	}
	s.parsers[LanguageGo] = goParser

	tsParser, err := NewTypeScriptParser()
	if err != nil {
		s.Close()
		return nil, err
	}
	// One adapter serves both: the grammars are supersets of each other and it
	// dispatches internally on file extension.
	s.parsers[LanguageTypeScript] = tsParser
	s.parsers[LanguageJavaScript] = tsParser

	pyParser, err := NewPythonParser()
	if err != nil {
		s.Close()
		return nil, err
	}
	s.parsers[LanguagePython] = pyParser

	cParser, err := NewCParser()
	if err != nil {
		s.Close()
		return nil, err
	}
	s.parsers[LanguageC] = cParser

	// These two hold no native resources, so their constructors cannot fail —
	// they still go through the same path so the set stays uniform.
	gdParser, err := NewGDScriptParser()
	if err != nil {
		s.Close()
		return nil, err
	}
	s.parsers[LanguageGDScript] = gdParser

	asmParser, err := NewAssemblyParser()
	if err != nil {
		s.Close()
		return nil, err
	}
	s.parsers[LanguageAssembly] = asmParser

	return s, nil
}

// For returns the adapter for a language, if one exists.
func (s *Set) For(lang Language) (SourceParser, bool) {
	p, ok := s.parsers[lang]
	return p, ok
}

// Parse dispatches to the adapter matching the language.
func (s *Set) Parse(lang Language, filePath string, src []byte) (*ParsedFile, error) {
	p, ok := s.parsers[lang]
	if !ok {
		return nil, fmt.Errorf("no parser for language %q", lang)
	}
	return p.Parse(filePath, src)
}

// Versions reports each language's adapter version, for the registry's
// per-language parser version record (spec §11.7).
func (s *Set) Versions() map[string]string {
	out := make(map[string]string, len(s.parsers))
	for lang, p := range s.parsers {
		out[string(lang)] = p.Version()
	}
	return out
}

// Close releases every adapter. Safe to call with a partially built Set.
func (s *Set) Close() {
	closed := map[SourceParser]bool{}
	for _, p := range s.parsers {
		// TypeScript and JavaScript share one adapter; closing twice would
		// double-free the underlying tree-sitter parsers.
		if p == nil || closed[p] {
			continue
		}
		closed[p] = true
		p.Close()
	}
	s.parsers = map[Language]SourceParser{}
}
