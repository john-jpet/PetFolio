// Package gitmirror manages the local bare mirrors PetFolio indexes from.
//
// One bare mirror per repository under {DATA_DIR}/repositories/{id}.git
// (spec §25.3). Mirrors rather than worktrees: PetFolio reads blobs and trees
// at specific commits, and never needs a checked-out working copy.
//
// Credential handling: the token is injected per-invocation through
// GIT_CONFIG_* environment variables rather than baked into the remote URL.
// That keeps it out of `.git/config` on disk *and* out of the process argument
// list, both of which would otherwise leak it (spec §29.3).
package gitmirror

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Mirror is a bare clone of one repository.
type Mirror struct {
	Path  string // absolute path to the .git directory
	token string
}

// ChangeKind classifies a path change between two commits (spec §10.2).
type ChangeKind string

const (
	ChangeAdded       ChangeKind = "added"
	ChangeModified    ChangeKind = "modified"
	ChangeDeleted     ChangeKind = "deleted"
	ChangeRenamed     ChangeKind = "renamed"
	ChangeCopied      ChangeKind = "copied"
	ChangeTypeChanged ChangeKind = "type_changed"
)

// Change is one classified path change.
type Change struct {
	Kind ChangeKind
	Path string
	// OldPath is set for renames and copies; it is what lets a file keep its
	// logical identity across a move (spec §10.6).
	OldPath string
	// Similarity is git's rename/copy score, 0-100. Feeds the confidence
	// threshold that gates identity preservation (spec §12.6).
	Similarity int
}

// TreeEntry is one blob in a commit's tree.
type TreeEntry struct {
	Path string
	Size int64
	Mode string
	OID  string
}

// Open returns a handle for a mirror path. It does not touch the filesystem.
func Open(path, token string) *Mirror {
	return &Mirror{Path: path, token: token}
}

// Exists reports whether the mirror has been cloned.
func (m *Mirror) Exists() bool {
	// A bare repo always has a HEAD file; presence of the dir alone is not enough
	// (an interrupted clone can leave an empty directory behind).
	if _, err := os.Stat(filepath.Join(m.Path, "HEAD")); err != nil {
		return false
	}
	return true
}

// EnsureCloned clones the mirror if absent, otherwise fetches updates.
// Safe to call before every sync.
func (m *Mirror) EnsureCloned(ctx context.Context, cloneURL string) error {
	if m.Exists() {
		return m.Fetch(ctx)
	}

	if err := os.MkdirAll(filepath.Dir(m.Path), 0o755); err != nil {
		return fmt.Errorf("creating mirror parent directory: %w", err)
	}

	// Clone into a temp path and rename on success, so an interrupted clone
	// never leaves a half-populated mirror that Exists() would accept.
	tmp := m.Path + ".tmp"
	_ = os.RemoveAll(tmp)

	if _, err := m.git(ctx, "", "clone", "--mirror", "--quiet", cloneURL, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("cloning mirror: %w", err)
	}
	if err := os.Rename(tmp, m.Path); err != nil {
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("finalizing mirror: %w", err)
	}
	return nil
}

// Fetch updates all refs, pruning deleted branches.
func (m *Mirror) Fetch(ctx context.Context) error {
	if _, err := m.git(ctx, m.Path, "fetch", "--prune", "--quiet", "origin", "+refs/*:refs/*"); err != nil {
		return fmt.Errorf("fetching mirror: %w", err)
	}
	return nil
}

// ResolveRef turns a ref (branch name, tag, SHA) into a full commit SHA.
func (m *Mirror) ResolveRef(ctx context.Context, ref string) (string, error) {
	out, err := m.git(ctx, m.Path, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolving ref %q: %w", ref, err)
	}
	return strings.TrimSpace(out), nil
}

// HasCommit reports whether a commit is present in the mirror. A false result
// for a previously indexed commit means history was rewritten, which is a
// full-rebuild trigger (spec §9.8).
func (m *Mirror) HasCommit(ctx context.Context, sha string) bool {
	_, err := m.git(ctx, m.Path, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// ListTree returns every blob in a commit's tree.
func (m *Mirror) ListTree(ctx context.Context, commit string) ([]TreeEntry, error) {
	// -z gives NUL-terminated records, so paths with spaces or quotes survive.
	out, err := m.git(ctx, m.Path, "ls-tree", "-r", "-l", "-z", commit)
	if err != nil {
		return nil, fmt.Errorf("listing tree at %s: %w", commit, err)
	}

	var entries []TreeEntry
	for _, rec := range strings.Split(out, "\x00") {
		if rec == "" {
			continue
		}
		// Format: "<mode> <type> <oid> <size>\t<path>"
		meta, path, found := strings.Cut(rec, "\t")
		if !found {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 4 || fields[1] != "blob" {
			continue // skip submodules (commit) and nested trees
		}
		size, _ := strconv.ParseInt(fields[3], 10, 64) // "-" for non-blobs, already filtered
		entries = append(entries, TreeEntry{
			Path: path,
			Mode: fields[0],
			OID:  fields[2],
			Size: size,
		})
	}
	return entries, nil
}

// ReadFile returns a file's contents at a specific commit.
func (m *Mirror) ReadFile(ctx context.Context, commit, path string) ([]byte, error) {
	out, err := m.gitRaw(ctx, m.Path, "cat-file", "blob", commit+":"+path)
	if err != nil {
		return nil, fmt.Errorf("reading %s at %s: %w", path, commit, err)
	}
	return out, nil
}

// Diff classifies every path that changed between two commits, with rename and
// copy detection enabled (spec §10.2, §10.6).
func (m *Mirror) Diff(ctx context.Context, from, to string) ([]Change, error) {
	if from == "" {
		return nil, errors.New("diff requires a base commit; use ListTree for an initial index")
	}
	out, err := m.git(ctx, m.Path,
		"diff", "--name-status", "--find-renames", "--find-copies", "-z", from, to)
	if err != nil {
		return nil, fmt.Errorf("diffing %s..%s: %w", from, to, err)
	}

	// With -z the record layout differs by status: most are "STATUS\0path\0",
	// but renames and copies are "Rnnn\0old\0new\0" — three fields, not two.
	fields := strings.Split(out, "\x00")
	var changes []Change
	for i := 0; i < len(fields); i++ {
		status := fields[i]
		if status == "" {
			continue
		}
		letter := status[0]

		if letter == 'R' || letter == 'C' {
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("malformed rename record in diff output near %q", status)
			}
			sim, _ := strconv.Atoi(strings.TrimLeft(status[1:], "0"))
			kind := ChangeRenamed
			if letter == 'C' {
				kind = ChangeCopied
			}
			changes = append(changes, Change{
				Kind:       kind,
				OldPath:    fields[i+1],
				Path:       fields[i+2],
				Similarity: sim,
			})
			i += 2
			continue
		}

		if i+1 >= len(fields) {
			return nil, fmt.Errorf("malformed diff record near %q", status)
		}
		var kind ChangeKind
		switch letter {
		case 'A':
			kind = ChangeAdded
		case 'M':
			kind = ChangeModified
		case 'D':
			kind = ChangeDeleted
		case 'T':
			kind = ChangeTypeChanged
		default:
			// Unmerged, unknown, etc. Treat as modified so the file is reparsed
			// rather than silently skipped.
			kind = ChangeModified
		}
		changes = append(changes, Change{Kind: kind, Path: fields[i+1]})
		i++
	}
	return changes, nil
}

// CommitMeta is the commit metadata ingested into the history layer (§17.1).
type CommitMeta struct {
	SHA            string
	ParentSHAs     []string
	AuthorName     string
	AuthorEmail    string
	AuthorDate     time.Time
	CommitterName  string
	CommitterEmail string
	CommitDate     time.Time
	Message        string
}

// Commit reads metadata for a single commit.
func (m *Mirror) Commit(ctx context.Context, sha string) (*CommitMeta, error) {
	// Unit separator between fields; the message goes last so it may contain anything.
	const format = "%H%x1f%P%x1f%an%x1f%ae%x1f%aI%x1f%cn%x1f%ce%x1f%cI%x1f%B"
	out, err := m.git(ctx, m.Path, "show", "--no-patch", "--format="+format, sha)
	if err != nil {
		return nil, fmt.Errorf("reading commit %s: %w", sha, err)
	}

	parts := strings.SplitN(out, "\x1f", 9)
	if len(parts) < 9 {
		return nil, fmt.Errorf("unexpected commit format for %s: got %d fields", sha, len(parts))
	}
	authored, _ := time.Parse(time.RFC3339, parts[4])
	committed, _ := time.Parse(time.RFC3339, parts[7])

	var parents []string
	if p := strings.TrimSpace(parts[1]); p != "" {
		parents = strings.Fields(p)
	}

	return &CommitMeta{
		SHA:            parts[0],
		ParentSHAs:     parents,
		AuthorName:     parts[2],
		AuthorEmail:    parts[3],
		AuthorDate:     authored,
		CommitterName:  parts[5],
		CommitterEmail: parts[6],
		CommitDate:     committed,
		Message:        strings.TrimRight(parts[8], "\n"),
	}, nil
}

// git runs a git command and returns trimmed stdout as a string.
func (m *Mirror) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := m.gitRaw(ctx, dir, args...)
	return string(out), err
}

// gitRaw runs a git command and returns raw stdout bytes.
func (m *Mirror) gitRaw(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = m.env()

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		// stderr can echo back a URL; it never contains the token because the
		// token travels as a config-supplied header, not in the URL.
		return nil, fmt.Errorf("git %s: %s", args[0], msg)
	}
	return stdout.Bytes(), nil
}

// env builds the child environment, injecting credentials via GIT_CONFIG_*
// so the token appears in neither argv nor any file on disk.
func (m *Mirror) env() []string {
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", // fail instead of hanging on a credential prompt
		"GIT_ADVICE=0",
	)
	if m.token == "" {
		return env
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + m.token))
	return append(env,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	)
}
