package gitmirror

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// newSourceRepo builds a throwaway git repository on disk and returns its path.
// Hermetic: no network, and identity/config are supplied per-invocation so the
// test does not depend on (or disturb) the developer's global git config.
func newSourceRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	run("init", "--quiet", "--initial-branch=main")

	// Commit 1: baseline tree.
	write("wal.go", "package wal\n\nfunc Append() error { return nil }\n")
	write("internal/recovery.go", "package internal\n\nfunc Replay() error { return nil }\n")
	write("doomed.go", "package main\n")
	run("add", "-A")
	run("commit", "--quiet", "-m", "Initial commit")

	// Commit 2: one modify, one delete, one add, one rename with identical content
	// (so git scores the rename at 100 and we can assert on similarity).
	write("wal.go", "package wal\n\nfunc Append() error { return nil }\n\nfunc Sync() error { return nil }\n")
	if err := os.Remove(filepath.Join(dir, "doomed.go")); err != nil {
		t.Fatal(err)
	}
	write("bloom.go", "package bloom\n")
	run("mv", "internal/recovery.go", "internal/replay.go")
	run("add", "-A")
	run("commit", "--quiet", "-m", "Second commit\n\nWith a body line.")

	return dir
}

func TestEnsureClonedAndRead(t *testing.T) {
	src := newSourceRepo(t)
	ctx := context.Background()

	m := Open(filepath.Join(t.TempDir(), "mirror.git"), "")
	if m.Exists() {
		t.Fatal("mirror should not exist before cloning")
	}
	if err := m.EnsureCloned(ctx, src); err != nil {
		t.Fatalf("EnsureCloned: %v", err)
	}
	if !m.Exists() {
		t.Fatal("mirror should exist after cloning")
	}

	// Calling again must be a no-op fetch, not an error.
	if err := m.EnsureCloned(ctx, src); err != nil {
		t.Fatalf("EnsureCloned (second call should fetch): %v", err)
	}

	head, err := m.ResolveRef(ctx, "main")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}
	if len(head) != 40 {
		t.Errorf("ResolveRef returned %q, want a 40-char SHA", head)
	}
	if !m.HasCommit(ctx, head) {
		t.Error("HasCommit should be true for the resolved head")
	}
	if m.HasCommit(ctx, "0000000000000000000000000000000000000000") {
		t.Error("HasCommit should be false for an unknown SHA")
	}

	entries, err := m.ListTree(ctx, head)
	if err != nil {
		t.Fatalf("ListTree: %v", err)
	}
	got := map[string]int64{}
	for _, e := range entries {
		got[e.Path] = e.Size
	}
	for _, want := range []string{"wal.go", "bloom.go", "internal/replay.go"} {
		if _, ok := got[want]; !ok {
			t.Errorf("ListTree missing %q; got %v", want, keys(got))
		}
	}
	if _, ok := got["doomed.go"]; ok {
		t.Error("ListTree should not include the deleted file")
	}
	if _, ok := got["internal/recovery.go"]; ok {
		t.Error("ListTree should not include the pre-rename path")
	}
	if got["wal.go"] <= 0 {
		t.Error("ListTree should report a non-zero blob size")
	}

	content, err := m.ReadFile(ctx, head, "wal.go")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(content), "func Sync()") {
		t.Errorf("ReadFile returned unexpected content: %q", content)
	}

	if _, err := m.ReadFile(ctx, head, "does-not-exist.go"); err == nil {
		t.Error("ReadFile should fail for a missing path")
	}
}

// Diff classification is what drives the parse set on every incremental sync
// (spec §10.2), and rename detection is what preserves file identity (§10.6).
func TestDiffClassifiesChanges(t *testing.T) {
	src := newSourceRepo(t)
	ctx := context.Background()

	m := Open(filepath.Join(t.TempDir(), "mirror.git"), "")
	if err := m.EnsureCloned(ctx, src); err != nil {
		t.Fatalf("EnsureCloned: %v", err)
	}

	head, err := m.ResolveRef(ctx, "main")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}
	parent, err := m.ResolveRef(ctx, "main~1")
	if err != nil {
		t.Fatalf("ResolveRef parent: %v", err)
	}

	changes, err := m.Diff(ctx, parent, head)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}

	byPath := map[string]Change{}
	for _, c := range changes {
		byPath[c.Path] = c
	}

	if c, ok := byPath["wal.go"]; !ok || c.Kind != ChangeModified {
		t.Errorf("wal.go: got %+v, want modified", c)
	}
	if c, ok := byPath["bloom.go"]; !ok || c.Kind != ChangeAdded {
		t.Errorf("bloom.go: got %+v, want added", c)
	}
	if c, ok := byPath["doomed.go"]; !ok || c.Kind != ChangeDeleted {
		t.Errorf("doomed.go: got %+v, want deleted", c)
	}

	// The rename must carry its old path, or the file loses logical identity
	// and the graph gets a duplicate node instead of a moved one.
	rename, ok := byPath["internal/replay.go"]
	if !ok {
		t.Fatalf("internal/replay.go missing from diff; got %v", keys(byPath))
	}
	if rename.Kind != ChangeRenamed {
		t.Errorf("internal/replay.go: kind = %q, want renamed", rename.Kind)
	}
	if rename.OldPath != "internal/recovery.go" {
		t.Errorf("rename OldPath = %q, want internal/recovery.go", rename.OldPath)
	}
	if rename.Similarity != 100 {
		t.Errorf("rename Similarity = %d, want 100 for identical content", rename.Similarity)
	}
}

func TestDiffRequiresBase(t *testing.T) {
	m := Open(t.TempDir(), "")
	if _, err := m.Diff(context.Background(), "", "abc"); err == nil {
		t.Error("Diff with an empty base should error, directing the caller to ListTree")
	}
}

func TestCommitMetadata(t *testing.T) {
	src := newSourceRepo(t)
	ctx := context.Background()

	m := Open(filepath.Join(t.TempDir(), "mirror.git"), "")
	if err := m.EnsureCloned(ctx, src); err != nil {
		t.Fatalf("EnsureCloned: %v", err)
	}
	head, err := m.ResolveRef(ctx, "main")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}

	meta, err := m.Commit(ctx, head)
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if meta.SHA != head {
		t.Errorf("SHA = %q, want %q", meta.SHA, head)
	}
	if meta.AuthorEmail != "test@example.com" {
		t.Errorf("AuthorEmail = %q", meta.AuthorEmail)
	}
	if !strings.HasPrefix(meta.Message, "Second commit") {
		t.Errorf("Message = %q, want it to start with the subject line", meta.Message)
	}
	// A multi-line message must survive intact — commit bodies are indexed and
	// embedded, so truncating at the subject would silently lose evidence.
	if !strings.Contains(meta.Message, "With a body line.") {
		t.Errorf("Message lost its body: %q", meta.Message)
	}
	if len(meta.ParentSHAs) != 1 {
		t.Errorf("ParentSHAs = %v, want exactly one parent", meta.ParentSHAs)
	}
	if meta.AuthorDate.IsZero() {
		t.Error("AuthorDate should be parsed")
	}

	// The root commit has no parents; that is how an initial index is detected.
	root, err := m.ResolveRef(ctx, "main~1")
	if err != nil {
		t.Fatalf("ResolveRef root: %v", err)
	}
	rootMeta, err := m.Commit(ctx, root)
	if err != nil {
		t.Fatalf("Commit root: %v", err)
	}
	if len(rootMeta.ParentSHAs) != 0 {
		t.Errorf("root ParentSHAs = %v, want none", rootMeta.ParentSHAs)
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
