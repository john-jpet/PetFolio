package parser

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// findMirror locates a local bare mirror to parse against. Skips when none has
// been cloned, so the suite stays runnable on a clean checkout.
func findMirror(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	// internal/parser -> repo root
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Skip("cannot resolve repo root")
	}
	entries, err := os.ReadDir(filepath.Join(root, "data", "repositories"))
	if err != nil {
		t.Skip("no cloned mirrors; run a repository registration first")
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(e.Name(), ".git") {
			return filepath.Join(root, "data", "repositories", e.Name())
		}
	}
	t.Skip("no .git mirror found")
	return ""
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return string(out)
}

// Parses every Go file in a real repository. Catches adapter assumptions that
// hold on hand-written fixtures but break on production code — the failure mode
// unit tests structurally cannot find.
func TestParseRealCorpus(t *testing.T) {
	mirror := findMirror(t)

	head := strings.TrimSpace(gitOut(t, mirror, "rev-parse", "HEAD"))
	listing := gitOut(t, mirror, "ls-tree", "-r", "--name-only", head)

	p, err := NewGoParser()
	if err != nil {
		t.Fatalf("NewGoParser: %v", err)
	}
	defer p.Close()

	var files, symbols, calls, exact, probable, withDocs, syntaxErrors int
	kinds := map[SymbolKind]int{}

	for _, path := range strings.Split(listing, "\n") {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if lang, ok := DetectLanguage(path); !ok || lang != LanguageGo {
			continue
		}
		if IsExcludedPath(path) {
			continue
		}

		src := []byte(gitOut(t, mirror, "cat-file", "blob", head+":"+path))
		if IsGeneratedSource(src) {
			continue
		}

		pf, err := p.Parse(path, src)
		if err != nil {
			t.Errorf("parsing %s: %v", path, err)
			continue
		}
		files++
		if pf.HasSyntaxError {
			syntaxErrors++
			t.Errorf("unexpected syntax error in real source: %s", path)
		}
		if pf.Package == "" {
			t.Errorf("%s: no package name extracted", path)
		}

		for _, s := range pf.Symbols {
			symbols++
			kinds[s.Kind]++
			if s.Documentation != "" {
				withDocs++
			}
			// Every symbol must carry the provenance a citation needs (§14.2).
			if s.QualifiedName == "" {
				t.Errorf("%s: symbol %q has no qualified name", path, s.Name)
			}
			if s.StartLine <= 0 || s.EndLine < s.StartLine {
				t.Errorf("%s: symbol %q has bad line range %d-%d", path, s.Name, s.StartLine, s.EndLine)
			}
			if s.EndByte > len(src) {
				t.Errorf("%s: symbol %q byte range exceeds file length", path, s.Name)
			}
			if s.ContentHash == "" {
				t.Errorf("%s: symbol %q has no content hash", path, s.Name)
			}
		}
		for _, c := range pf.Calls {
			calls++
			switch c.Resolution {
			case ResolutionExact:
				exact++
			case ResolutionProbable:
				probable++
			}
			if c.FromQualifiedName == "" {
				t.Errorf("%s: call to %q has no source symbol", path, c.ToName)
			}
		}
	}

	if files == 0 {
		t.Skip("no Go files in the mirror")
	}

	t.Logf("parsed %d files: %d symbols (%d documented), %d calls (%d exact, %d probable), %d syntax errors",
		files, symbols, withDocs, calls, exact, probable, syntaxErrors)
	t.Logf("symbol kinds: %v", kinds)

	// Sanity floors. A real Go repository that yields no types or no methods
	// means the adapter silently stopped extracting, which unit tests on small
	// fixtures would not reveal.
	if symbols < files {
		t.Errorf("only %d symbols across %d files — extraction is likely broken", symbols, files)
	}
	if kinds[KindStruct] == 0 {
		t.Error("no structs found in a real Go corpus")
	}
	if kinds[KindMethod] == 0 {
		t.Error("no methods found in a real Go corpus")
	}
	if kinds[KindInterface] == 0 {
		t.Error("no interfaces found in a real Go corpus")
	}
	if calls == 0 {
		t.Error("no call edges extracted from a real Go corpus")
	}
}
