package indexer

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/john-jpet/petfolio/internal/gitmirror"
	"github.com/john-jpet/petfolio/internal/graph"
	"github.com/john-jpet/petfolio/internal/identity"
	"github.com/john-jpet/petfolio/internal/parser"
	"github.com/john-jpet/petfolio/internal/registry"
	"github.com/john-jpet/petfolio/internal/search"
)

// ChangeSet is the classified result of a diff (spec §10.2, §10.3).
type ChangeSet struct {
	// ParseSet is files whose syntax must be reparsed.
	ParseSet []gitmirror.Change
	// DeletedPaths are files removed at the target commit.
	DeletedPaths []string
	// RenamedFrom maps a new path to its previous path, feeding rung 4 of the
	// identity ladder (spec §12.5).
	RenamedFrom map[string]string
	// Skipped are changed paths that are not indexable at all.
	Skipped []string
}

// ClassifyChanges turns a raw diff into the sets the pipeline acts on.
//
// Spec §10.3 distinguishes parse, resolution and enrichment sets. The parse set
// is computed here; the resolution set is handled implicitly because call and
// implements edges are recomputed repository-wide after any change, which is
// affordable at personal-portfolio scale and strictly more correct than trying
// to compute the transitive closure of affected files.
func ClassifyChanges(changes []gitmirror.Change) ChangeSet {
	cs := ChangeSet{RenamedFrom: map[string]string{}}

	for _, c := range changes {
		switch c.Kind {
		case gitmirror.ChangeDeleted:
			cs.DeletedPaths = append(cs.DeletedPaths, c.Path)
			continue
		case gitmirror.ChangeRenamed, gitmirror.ChangeCopied:
			if c.OldPath != "" {
				cs.RenamedFrom[c.Path] = c.OldPath
			}
		}

		if parser.IsExcludedPath(c.Path) {
			cs.Skipped = append(cs.Skipped, c.Path)
			continue
		}
		lang, ok := parser.DetectLanguage(c.Path)
		if !ok || !parser.IsParsable(lang) {
			cs.Skipped = append(cs.Skipped, c.Path)
			continue
		}
		cs.ParseSet = append(cs.ParseSet, c)
	}
	return cs
}

// IncrementalSync advances a repository from its indexed commit to a target.
//
// Only changed files are reparsed (spec §10.1). The checkpoint is advanced by
// the caller, and only after this returns without error — a failed sync must
// leave indexed_commit untouched so the work is retried rather than assumed
// done (spec §9.4, §28.4).
func (ix *Indexer) IncrementalSync(ctx context.Context, repo *registry.Repository, from, to string) (*Stats, error) {
	started := time.Now()
	stats := &Stats{FileErrors: map[string]string{}}
	log := slog.With("repository", repo.FullName(),
		"from", short(from), "to", short(to))

	repoGraphID := identity.RepositoryID(repo.GitHubRepositoryID)
	mirror := gitmirror.Open(ix.cfg.RepoMirrorPath(repo.ID), ix.cfg.GitHubToken)

	if !mirror.Exists() {
		return nil, fmt.Errorf("mirror missing for %s", repo.FullName())
	}
	// If the previously indexed commit is gone, history was rewritten and an
	// incremental diff is meaningless — the caller must rebuild (spec §9.8).
	if !mirror.HasCommit(ctx, from) {
		return nil, fmt.Errorf("indexed commit %s is unreachable; a full rebuild is required", short(from))
	}
	if !mirror.HasCommit(ctx, to) {
		return nil, fmt.Errorf("target commit %s not present in mirror", short(to))
	}

	changes, err := mirror.Diff(ctx, from, to)
	if err != nil {
		return nil, err
	}
	cs := ClassifyChanges(changes)
	stats.FilesSeen = len(changes)
	stats.FilesSkipped = len(cs.Skipped)

	log.Info("incremental diff classified",
		"changed", len(changes), "to_parse", len(cs.ParseSet),
		"deleted", len(cs.DeletedPaths), "renamed", len(cs.RenamedFrom))

	// Nothing indexable changed: advance the checkpoint without touching the
	// graph. This is the case §32.1's "unchanged files avoided ≥95%" targets.
	if len(cs.ParseSet) == 0 && len(cs.DeletedPaths) == 0 {
		stats.Duration = time.Since(started)
		log.Info("no indexable changes; graph is already current")
		return stats, nil
	}

	parsers, err := parser.NewSet()
	if err != nil {
		return nil, err
	}
	defer parsers.Close()

	var searchDocs []search.Document
	var changedFileIDs []string

	// --- Deletions first, so a delete-then-add of the same path is ordered ---
	for _, path := range cs.DeletedPaths {
		fileID, _, _, found, err := ix.reader.FileByPath(ctx, repoGraphID, path)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		if err := ix.writer.MarkFileDeleted(ctx, fileID, to); err != nil {
			return nil, fmt.Errorf("marking %s deleted: %w", path, err)
		}
		stats.FilesRemoved++
	}

	// --- Reparse the parse set ---
	for _, change := range cs.ParseSet {
		entry, err := statEntry(ctx, mirror, to, change.Path)
		if err != nil {
			stats.FilesFailed++
			stats.FileErrors[change.Path] = err.Error()
			continue
		}

		content, lang, ok, err := ix.loadIndexable(ctx, mirror, to, entry)
		if err != nil {
			stats.FilesFailed++
			stats.FileErrors[change.Path] = err.Error()
			continue
		}
		if !ok {
			stats.FilesSkipped++
			continue
		}
		if lang == parser.LanguageMarkdown {
			continue // documentation handled below
		}

		pf, err := parsers.Parse(lang, change.Path, content)
		if err != nil {
			stats.FilesFailed++
			stats.FileErrors[change.Path] = err.Error()
			continue
		}
		if pf.HasSyntaxError {
			stats.SyntaxErrors++
		}

		// A renamed file must inherit the identity of its previous path, or
		// the graph gains a duplicate and loses the file's history (§10.6).
		if oldPath, renamed := cs.RenamedFrom[change.Path]; renamed {
			if err := ix.carryForwardFileIdentity(ctx, repoGraphID, oldPath, change.Path); err != nil {
				log.Warn("carrying identity across rename failed", "from", oldPath, "to", change.Path, "err", err)
			} else {
				stats.Renames++
			}
		}

		fileID, docs, err := ix.applyFile(ctx, repo, repoGraphID, to, entry, pf, stats)
		if err != nil {
			stats.FilesFailed++
			stats.FileErrors[change.Path] = err.Error()
			continue
		}
		stats.FilesIndexed++
		changedFileIDs = append(changedFileIDs, fileID)
		searchDocs = append(searchDocs, docs...)
	}

	// --- Reconnect cross-file relationships repository-wide (spec §10.1) ---
	// Recomputed globally rather than incrementally: a changed file can affect
	// callers anywhere, and at this scale correctness beats cleverness.
	if err := ix.rebuildCrossFileEdges(ctx, mirror, repoGraphID, to, parsers, stats); err != nil {
		return nil, err
	}

	// --- Documentation ---
	entries, err := mirror.ListTree(ctx, to)
	if err != nil {
		return nil, err
	}
	if err := ix.indexDocuments(ctx, mirror, entries, repoGraphID, to, stats); err != nil {
		return nil, fmt.Errorf("indexing documentation: %w", err)
	}
	searchDocs = append(searchDocs, ix.takeDocSearchDocs()...)

	// --- History ---
	if meta, err := mirror.Commit(ctx, to); err == nil {
		if err := ix.writer.ApplyCommit(ctx, graph.CommitNode{
			ID:           identity.CommitID(repoGraphID, meta.SHA),
			SHA:          meta.SHA,
			RepositoryID: repoGraphID,
			Message:      meta.Message,
			AuthorName:   meta.AuthorName,
			AuthorEmail:  meta.AuthorEmail,
			AuthoredAt:   meta.AuthorDate.Format(time.RFC3339),
			CommittedAt:  meta.CommitDate.Format(time.RFC3339),
			ParentSHAs:   meta.ParentSHAs,
		}, changedFileIDs); err != nil {
			return nil, fmt.Errorf("applying commit: %w", err)
		}
		searchDocs = append(searchDocs, commitSearchDoc(identity.CommitID(repoGraphID, meta.SHA), meta))
	}

	if err := ix.flushSearchDocs(ctx, repo.ID, searchDocs, stats); err != nil {
		log.Warn("search indexing failed; graph is still correct", "err", err)
	}

	stats.Duration = time.Since(started)
	log.Info("incremental sync complete",
		"files_indexed", stats.FilesIndexed, "files_removed", stats.FilesRemoved,
		"symbols_new", stats.SymbolsNew, "symbols_matched", stats.SymbolsMatched,
		"symbols_removed", stats.SymbolsRemoved, "renames", stats.Renames,
		"duration", stats.Duration)
	return stats, nil
}

// carryForwardFileIdentity repoints an existing file node at its new path so a
// rename preserves logical identity (spec §12.3, §10.6).
func (ix *Indexer) carryForwardFileIdentity(ctx context.Context, repoGraphID, oldPath, newPath string) error {
	fileID, _, _, found, err := ix.reader.FileByPath(ctx, repoGraphID, oldPath)
	if err != nil || !found {
		return err
	}
	return ix.writer.RepointFilePath(ctx, fileID, newPath, oldPath)
}

// rebuildCrossFileEdges recomputes call and implements edges for the whole
// repository at the target commit.
func (ix *Indexer) rebuildCrossFileEdges(ctx context.Context, mirror *gitmirror.Mirror, repoGraphID, commit string, parsers *parser.Set, stats *Stats) error {
	entries, err := mirror.ListTree(ctx, commit)
	if err != nil {
		return err
	}

	var allCalls []parser.Call
	var interfaces []interfaceDecl
	methodsByReceiver := map[string][]string{}

	for _, entry := range entries {
		content, lang, ok, err := ix.loadIndexable(ctx, mirror, commit, entry)
		if err != nil || !ok || lang == parser.LanguageMarkdown {
			continue
		}
		pf, err := parsers.Parse(lang, entry.Path, content)
		if err != nil {
			continue
		}
		allCalls = append(allCalls, pf.Calls...)
		for _, s := range pf.Symbols {
			switch s.Kind {
			case parser.KindInterface:
				interfaces = append(interfaces, interfaceDecl{
					QualifiedName: s.QualifiedName,
					Namespace:     s.Namespace,
					MethodNames:   interfaceMethodNames(s.Signature),
				})
			case parser.KindMethod:
				if s.ParentSymbol != "" {
					methodsByReceiver[s.ParentSymbol] = append(methodsByReceiver[s.ParentSymbol], s.Name)
				}
			}
		}
	}

	symbolIndex, err := ix.reader.SymbolIDsByQualifiedName(ctx, repoGraphID)
	if err != nil {
		return err
	}

	callEdges := resolveCalls(allCalls, symbolIndex, repoGraphID, commit)
	stats.CallsTotal = len(allCalls)
	for _, e := range callEdges {
		if e.ToSymbolID != "" {
			stats.CallsResolved++
		}
	}
	if err := ix.writer.ApplyCalls(ctx, repoGraphID, callEdges); err != nil {
		return fmt.Errorf("applying call edges: %w", err)
	}

	implEdges := inferImplements(interfaces, methodsByReceiver, symbolIndex, repoGraphID, commit)
	stats.Implements = len(implEdges)
	return ix.writer.ApplyImplements(ctx, implEdges)
}

// statEntry builds a TreeEntry for one path at a commit.
func statEntry(ctx context.Context, m *gitmirror.Mirror, commit, path string) (gitmirror.TreeEntry, error) {
	entries, err := m.ListTree(ctx, commit)
	if err != nil {
		return gitmirror.TreeEntry{}, err
	}
	for _, e := range entries {
		if e.Path == path {
			return e, nil
		}
	}
	return gitmirror.TreeEntry{}, fmt.Errorf("path %q not present at %s", path, short(commit))
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
