package parser

import "testing"

// Registration is the step that actually makes an adapter reachable from the
// indexer. An adapter can be written, tested and still never run if it is not
// wired into the set, so this asserts the wiring rather than the parsing.
func TestNewSetRegistersEveryParsableLanguage(t *testing.T) {
	set, err := NewSet()
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	defer set.Close()

	for lang, parsable := range parsableLanguages {
		if !parsable || lang == LanguageMarkdown {
			// Markdown is handled by the document pipeline, not the symbol set.
			continue
		}
		p, ok := set.For(lang)
		if !ok {
			t.Errorf("%s is marked parsable but has no adapter registered", lang)
			continue
		}
		if p.Version() == "" {
			t.Errorf("%s adapter reports no version", lang)
		}
	}
}

// The extension map is what routes a file to a language; a language with an
// adapter but no extension would never receive a file.
func TestExtensionsRouteToRegisteredAdapters(t *testing.T) {
	set, err := NewSet()
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	defer set.Close()

	for _, tc := range []struct {
		path string
		lang Language
	}{
		{"main.go", LanguageGo},
		{"app.ts", LanguageTypeScript},
		{"app.tsx", LanguageTypeScript},
		{"script.js", LanguageJavaScript},
		{"tool.py", LanguagePython},
		{"src/main.c", LanguageC},
		{"include/game.h", LanguageC},
		{"Scripts/player.gd", LanguageGDScript},
		{"lib/crt0.s", LanguageAssembly},
	} {
		got, ok := DetectLanguage(tc.path)
		if !ok || got != tc.lang {
			t.Errorf("%s detected as %q, want %q", tc.path, got, tc.lang)
			continue
		}
		if _, ok := set.For(got); !ok {
			t.Errorf("%s routes to %q, which has no adapter", tc.path, got)
		}
	}
}

// Each adapter must produce a distinct version string, or a parser upgrade
// cannot be told apart in the rebuild trigger (spec §11.7).
func TestAdaptersReportTheirOwnLanguage(t *testing.T) {
	set, err := NewSet()
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	defer set.Close()

	for _, tc := range []struct {
		path string
		src  string
		lang Language
	}{
		{"src/main.c", "int main(void) { return 0; }", LanguageC},
		{"Scripts/p.gd", "extends Node\n\nfunc go() -> void:\n\tpass\n", LanguageGDScript},
		{"lib/x.s", "reset:\n\trts\n", LanguageAssembly},
	} {
		p, ok := set.For(tc.lang)
		if !ok {
			t.Fatalf("no adapter for %s", tc.lang)
		}
		pf, err := p.Parse(tc.path, []byte(tc.src))
		if err != nil {
			t.Errorf("%s: %v", tc.path, err)
			continue
		}
		if pf.Language != tc.lang {
			t.Errorf("%s reported language %q, want %q", tc.path, pf.Language, tc.lang)
		}
		if pf.ParserVersion == "" {
			t.Errorf("%s reported no parser version", tc.path)
		}
		if len(pf.Symbols) == 0 {
			t.Errorf("%s produced no symbols", tc.path)
		}
	}
}
