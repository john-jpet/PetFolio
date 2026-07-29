// Package indexer drives the ingestion pipeline: read a commit's tree, parse
// what is indexable, resolve identities against prior graph state, and apply
// the resulting mutations (spec §10.1).
package indexer

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/john-jpet/petfolio/internal/config"
	"github.com/john-jpet/petfolio/internal/gitmirror"
	"github.com/john-jpet/petfolio/internal/graph"
	"github.com/john-jpet/petfolio/internal/identity"
	"github.com/john-jpet/petfolio/internal/parser"
	"github.com/john-jpet/petfolio/internal/registry"
	"github.com/john-jpet/petfolio/internal/search"
)

// Indexer applies repository content to the graph.
type Indexer struct {
	cfg    *config.Config
	reg    *registry.Registry
	writer *graph.Writer
	reader *graph.Reader
	// search may be nil, in which case indexing still produces a complete
	// graph and only semantic recall is unavailable (spec §28.5: enrichment
	// failure must not block structural sync).
	search *search.Indexer

	// docSearchDocs accumulates documentation chunks during the doc pass, to
	// be flushed with the rest of the search index at the end of a run.
	docSearchDocs []search.Document
}

// New constructs an Indexer.
func New(cfg *config.Config, reg *registry.Registry, w *graph.Writer, r *graph.Reader, s *search.Indexer) *Indexer {
	return &Indexer{cfg: cfg, reg: reg, writer: w, reader: r, search: s}
}

// Stats summarizes one indexing run (spec §30.2).
type Stats struct {
	FilesSeen       int            `json:"files_seen"`
	FilesIndexed    int            `json:"files_indexed"`
	FilesSkipped    int            `json:"files_skipped"`
	FilesFailed     int            `json:"files_failed"`
	FilesRemoved    int            `json:"files_removed"`
	SymbolsNew      int            `json:"symbols_new"`
	SymbolsMatched  int            `json:"symbols_matched"`
	SymbolsRemoved  int            `json:"symbols_removed"`
	Renames         int            `json:"renames"`
	Ambiguous       int            `json:"ambiguous_renames"`
	CallsResolved   int            `json:"calls_resolved"`
	CallsTotal      int            `json:"calls_total"`
	Implements      int            `json:"implements_edges"`
	Documents       int            `json:"documents"`
	DocSections     int            `json:"doc_sections"`
	DocChunks       int            `json:"doc_chunks"`
	SearchIndexed   int            `json:"search_indexed"`
	SearchUnchanged int            `json:"search_unchanged"`
	SyntaxErrors    int            `json:"syntax_errors"`
	FilesByLanguage map[string]int `json:"files_by_language,omitempty"`
	Duration        time.Duration  `json:"duration_ns"`
	// FileErrors records per-file failures without failing the run (spec §28.3).
	FileErrors map[string]string `json:"file_errors,omitempty"`
}

// IndexCommit performs a full index of a repository at a commit.
//
// Structural correctness never depends on the LLM: this whole path is
// deterministic, and semantic enrichment is a separate, eventually-consistent
// stage (spec §9.4).
func (ix *Indexer) IndexCommit(ctx context.Context, repo *registry.Repository, commit string) (*Stats, error) {
	started := time.Now()
	stats := &Stats{FileErrors: map[string]string{}}
	log := slog.With("repository", repo.FullName(), "commit", commit[:min(8, len(commit))])

	repoGraphID := identity.RepositoryID(repo.GitHubRepositoryID)
	mirror := gitmirror.Open(ix.cfg.RepoMirrorPath(repo.ID), ix.cfg.GitHubToken)

	if !mirror.Exists() {
		return nil, fmt.Errorf("mirror missing for %s; register or re-clone first", repo.FullName())
	}
	// A commit that is no longer reachable means history was rewritten, which
	// is a rebuild trigger rather than something to sync through (spec §9.8).
	if !mirror.HasCommit(ctx, commit) {
		return nil, fmt.Errorf("commit %s not present in mirror (history rewritten?)", commit)
	}

	if err := ix.writer.EnsureRepository(ctx, graph.RepositoryNode{
		ID:            repoGraphID,
		GitHubID:      repo.GitHubRepositoryID,
		Owner:         repo.Owner,
		Name:          repo.Name,
		FullName:      repo.FullName(),
		Visibility:    repo.Visibility,
		DefaultBranch: repo.DefaultBranch,
		IndexedBranch: repo.IndexedBranch,
		IndexedCommit: commit,
	}); err != nil {
		return nil, fmt.Errorf("ensuring repository node: %w", err)
	}

	entries, err := mirror.ListTree(ctx, commit)
	if err != nil {
		return nil, err
	}
	stats.FilesSeen = len(entries)

	parsers, err := parser.NewSet()
	if err != nil {
		return nil, err
	}
	defer parsers.Close()

	// Accumulated across files, applied after every file exists so cross-file
	// references can resolve (spec §10.1).
	var allCalls []parser.Call
	var searchDocs []search.Document
	var interfaces []interfaceDecl
	byLanguage := map[string]int{}
	methodsByReceiver := map[string][]string{}
	var indexedFileIDs []string

	for _, entry := range entries {
		content, lang, ok, skipErr := ix.loadIndexable(ctx, mirror, commit, entry)
		if skipErr != nil {
			stats.FilesFailed++
			stats.FileErrors[entry.Path] = skipErr.Error()
			log.Warn("reading file failed", "path", entry.Path, "err", skipErr)
			continue
		}
		if !ok {
			stats.FilesSkipped++
			continue
		}
		if lang == parser.LanguageMarkdown {
			// Handled by the documentation pass below, so it is neither
			// skipped nor counted here — counting it in both passes would make
			// files_skipped + files_indexed exceed files_seen.
			continue
		}

		pf, err := parsers.Parse(lang, entry.Path, content)
		if err != nil {
			// One bad file must not fail the repository sync (spec §28.3).
			stats.FilesFailed++
			stats.FileErrors[entry.Path] = err.Error()
			log.Warn("parse failed", "path", entry.Path, "err", err)
			continue
		}
		if pf.HasSyntaxError {
			stats.SyntaxErrors++
		}

		fileID, fileSearchDocs, err := ix.applyFile(ctx, repo, repoGraphID, commit, entry, pf, stats)
		if err != nil {
			stats.FilesFailed++
			stats.FileErrors[entry.Path] = err.Error()
			log.Warn("applying file failed", "path", entry.Path, "err", err)
			continue
		}
		stats.FilesIndexed++
		byLanguage[string(lang)]++
		indexedFileIDs = append(indexedFileIDs, fileID)
		searchDocs = append(searchDocs, fileSearchDocs...)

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

	// Cross-file relationship resolution (spec §10.1 "reconnect cross-file
	// relationships"). Requires the full symbol index, so it runs last.
	symbolIndex, err := ix.reader.SymbolIDsByQualifiedName(ctx, repoGraphID)
	if err != nil {
		return nil, err
	}

	callEdges := resolveCalls(allCalls, symbolIndex, repoGraphID, commit)
	stats.CallsTotal = len(allCalls)
	for _, e := range callEdges {
		if e.ToSymbolID != "" {
			stats.CallsResolved++
		}
	}
	if err := ix.writer.ApplyCalls(ctx, repoGraphID, callEdges); err != nil {
		return nil, fmt.Errorf("applying call edges: %w", err)
	}

	implEdges := inferImplements(interfaces, methodsByReceiver, symbolIndex, repoGraphID, commit)
	stats.Implements = len(implEdges)
	if err := ix.writer.ApplyImplements(ctx, implEdges); err != nil {
		return nil, fmt.Errorf("applying implements edges: %w", err)
	}

	// Documentation runs after code so prose references resolve to real nodes.
	if err := ix.indexDocuments(ctx, mirror, entries, repoGraphID, commit, stats); err != nil {
		return nil, fmt.Errorf("indexing documentation: %w", err)
	}

	if meta, err := mirror.Commit(ctx, commit); err == nil {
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
		}, indexedFileIDs); err != nil {
			return nil, fmt.Errorf("applying commit: %w", err)
		}
	} else {
		log.Warn("reading commit metadata failed", "err", err)
	}

	// Documentation chunks were collected during the doc pass.
	searchDocs = append(searchDocs, ix.takeDocSearchDocs()...)

	if meta, err := mirror.Commit(ctx, commit); err == nil {
		searchDocs = append(searchDocs, commitSearchDoc(identity.CommitID(repoGraphID, meta.SHA), meta))
	}

	// Search indexing is enrichment: a failure here is logged and the sync
	// still succeeds, because structural correctness must not depend on it
	// (spec §28.5).
	if err := ix.flushSearchDocs(ctx, repo.ID, searchDocs, stats); err != nil {
		log.Warn("search indexing failed; graph is still correct", "err", err)
	}

	for lang, version := range parsers.Versions() {
		if err := ix.reg.SetParserVersion(ctx, repo.ID, lang, version); err != nil {
			log.Warn("recording parser version", "lang", lang, "err", err)
		}
	}

	stats.FilesByLanguage = byLanguage
	stats.Duration = time.Since(started)
	log.Info("index complete",
		"files_indexed", stats.FilesIndexed, "files_skipped", stats.FilesSkipped,
		"files_failed", stats.FilesFailed, "symbols_new", stats.SymbolsNew,
		"symbols_matched", stats.SymbolsMatched, "calls_resolved", stats.CallsResolved,
		"implements", stats.Implements, "duration", stats.Duration)
	return stats, nil
}

// loadIndexable reads a tree entry and decides whether it should be indexed.
func (ix *Indexer) loadIndexable(ctx context.Context, m *gitmirror.Mirror, commit string, e gitmirror.TreeEntry) ([]byte, parser.Language, bool, error) {
	// Cheap checks before spending a git read.
	if parser.IsExcludedPath(e.Path) {
		return nil, "", false, nil
	}
	lang, ok := parser.DetectLanguage(e.Path)
	if !ok || !parser.IsParsable(lang) {
		return nil, "", false, nil
	}
	const maxFileBytes = 2 << 20 // 2 MiB
	if e.Size > maxFileBytes {
		return nil, "", false, nil
	}

	content, err := m.ReadFile(ctx, commit, e.Path)
	if err != nil {
		return nil, "", false, err
	}
	if parser.IsGeneratedSource(content) {
		return nil, "", false, nil
	}
	return content, lang, true, nil
}

// applyFile resolves identities for one file and writes it to the graph.
func (ix *Indexer) applyFile(
	ctx context.Context,
	repo *registry.Repository,
	repoGraphID, commit string,
	entry gitmirror.TreeEntry,
	pf *parser.ParsedFile,
	stats *Stats,
) (string, []search.Document, error) {
	// Reuse the file's existing logical identity when we've seen it before, so
	// its ID survives content changes (spec §12.3).
	fileID, logicalID, _, found, err := ix.reader.FileByPath(ctx, repoGraphID, entry.Path)
	if err != nil {
		return "", nil, err
	}
	if !found {
		logicalID = identity.LogicalFileID(repoGraphID, entry.Path, commit)
		fileID = identity.FileID(repoGraphID, logicalID)
	}

	existing, err := ix.reader.LoadFileSymbols(ctx, fileID)
	if err != nil {
		return "", nil, err
	}

	resolution := identity.ResolveSymbols(repoGraphID, fileID, pf.Symbols, existing, identity.DefaultOptions())

	fileProv := graph.Provenance{
		RepositoryID: repoGraphID, FileID: fileID, Path: entry.Path,
		Commit: commit, Extractor: graph.ExtractorParser,
		ExtractorVersion: pf.ParserVersion, ParserVersion: pf.ParserVersion,
		Confidence: 1.0, Status: graph.StatusCurrent,
	}

	node := graph.FileNode{
		ID: fileID, LogicalID: logicalID, Path: entry.Path,
		Language: pf.Language, Package: pf.Package,
		ContentHash: pf.ContentHash, SizeBytes: entry.Size,
		Provenance: fileProv, Imports: pf.Imports,
	}

	docs := make([]search.Document, 0, len(resolution.Matches))

	for _, m := range resolution.Matches {
		s := m.Symbol
		if m.IsNew {
			stats.SymbolsNew++
		} else {
			stats.SymbolsMatched++
		}
		if m.IsRename {
			stats.Renames++
		}
		if m.Ambiguous {
			stats.Ambiguous++
		}

		node.Symbols = append(node.Symbols, graph.SymbolNode{
			ID: m.ID, Kind: s.Kind, Name: s.Name,
			QualifiedName: s.QualifiedName, Signature: s.Signature,
			Visibility: s.Visibility, Namespace: s.Namespace,
			Language: s.Language, Documentation: s.Documentation,
			ContentHash: s.ContentHash, StructuralHash: s.StructuralHash,
			ParentSymbol:        s.ParentSymbol,
			PossiblyRenamedFrom: m.AmbiguousWith,
			Provenance: graph.Provenance{
				RepositoryID: repoGraphID, FileID: fileID, Path: entry.Path,
				Commit: commit, StartLine: s.StartLine, EndLine: s.EndLine,
				StartByte: s.StartByte, EndByte: s.EndByte,
				Extractor: graph.ExtractorParser, ExtractorVersion: pf.ParserVersion,
				ParserVersion: pf.ParserVersion, Confidence: m.Confidence,
				Status: graph.StatusCurrent,
			},
		})

		docs = append(docs, symbolSearchDoc(repoGraphID, commit, s, m.ID, entry.Path))
	}

	if err := ix.writer.ApplyFile(ctx, node); err != nil {
		return "", nil, err
	}

	if len(resolution.Removed) > 0 {
		ids := make([]string, 0, len(resolution.Removed))
		for _, r := range resolution.Removed {
			ids = append(ids, r.ID)
		}
		stats.SymbolsRemoved += len(ids)
		if err := ix.writer.MarkSymbolsRemoved(ctx, ids, commit); err != nil {
			return "", nil, err
		}
	}
	return fileID, docs, nil
}

// resolveCalls turns parser-level call records into graph edges.
func resolveCalls(calls []parser.Call, symbolIndex map[string]string, repoGraphID, commit string) []graph.CallEdge {
	out := make([]graph.CallEdge, 0, len(calls))
	for _, c := range calls {
		fromID, ok := symbolIndex[c.FromQualifiedName]
		if !ok {
			continue // caller was skipped or failed to apply
		}

		edge := graph.CallEdge{
			FromSymbolID:     fromID,
			ToName:           c.ToName,
			Resolution:       c.Resolution,
			Confidence:       c.Confidence,
			ResolutionMethod: c.ResolutionMethod,
			Provenance: graph.Provenance{
				RepositoryID: repoGraphID, Commit: commit,
				StartLine: c.Line, Extractor: graph.ExtractorParser,
				Confidence: c.Confidence, Status: graph.StatusCurrent,
			},
		}

		if c.ToQualifiedName != "" {
			if toID, ok := symbolIndex[c.ToQualifiedName]; ok {
				edge.ToSymbolID = toID
			}
		}
		// A selector call may still land on a package-level function elsewhere
		// in the repository; try the receiver as a package qualifier. Confidence
		// stays at "probable" — this narrows the candidate, it does not prove it.
		if edge.ToSymbolID == "" && c.Receiver != "" {
			if toID, ok := symbolIndex[c.Receiver+"."+c.ToName]; ok {
				edge.ToSymbolID = toID
			}
		}
		out = append(out, edge)
	}
	return out
}

type interfaceDecl struct {
	QualifiedName string
	Namespace     string
	MethodNames   []string
}

// inferImplements detects structural interface satisfaction by method-set
// containment.
//
// Go has no `implements` keyword, and tree-sitter has no type information, so
// this is a name-based heuristic: a type whose method set covers every method
// an interface declares is *probably* an implementation. It is recorded at
// probable confidence, never as exact (spec §11.6, §36.2).
func inferImplements(interfaces []interfaceDecl, methodsByReceiver map[string][]string, symbolIndex map[string]string, repoGraphID, commit string) []graph.ImplementsEdge {
	var out []graph.ImplementsEdge

	for _, iface := range interfaces {
		if len(iface.MethodNames) == 0 {
			continue // empty interface: everything satisfies it, so the edge is noise
		}
		ifaceID, ok := symbolIndex[iface.QualifiedName]
		if !ok {
			continue
		}

		for receiver, methods := range methodsByReceiver {
			if receiver == iface.QualifiedName {
				continue
			}
			// Only consider types in the same package: cross-package matching by
			// name alone produces far too many false positives.
			if !strings.HasPrefix(receiver, iface.Namespace+".") {
				continue
			}
			have := make(map[string]bool, len(methods))
			for _, m := range methods {
				have[m] = true
			}
			covers := true
			for _, need := range iface.MethodNames {
				if !have[need] {
					covers = false
					break
				}
			}
			if !covers {
				continue
			}
			implID, ok := symbolIndex[receiver]
			if !ok {
				continue
			}
			out = append(out, graph.ImplementsEdge{
				SymbolID:    implID,
				InterfaceID: ifaceID,
				Confidence:  parser.ResolutionProbable.Confidence(),
				Method:      "method_set_containment",
				Provenance: graph.Provenance{
					RepositoryID: repoGraphID, Commit: commit,
					Extractor:  graph.ExtractorParser,
					Confidence: parser.ResolutionProbable.Confidence(),
					Status:     graph.StatusCurrent,
				},
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].InterfaceID != out[j].InterfaceID {
			return out[i].InterfaceID < out[j].InterfaceID
		}
		return out[i].SymbolID < out[j].SymbolID
	})
	return out
}

// interfaceMethodNames extracts method names from an interface's signature text.
//
// The signature is the declaration source, so method names are the identifiers
// immediately preceding a parameter list.
func interfaceMethodNames(signature string) []string {
	body := signature
	if i := strings.Index(body, "{"); i >= 0 {
		body = body[i+1:]
	}
	if i := strings.LastIndex(body, "}"); i >= 0 {
		body = body[:i]
	}

	var names []string
	for _, field := range strings.FieldsFunc(body, func(r rune) bool { return r == ';' || r == '\n' }) {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		idx := strings.Index(field, "(")
		if idx <= 0 {
			continue // embedded interface, not a method
		}
		name := strings.TrimSpace(field[:idx])
		if name == "" || strings.ContainsAny(name, " \t") {
			continue
		}
		names = append(names, name)
	}
	return names
}

// RepositoryGraphID exposes the graph-side repository ID for a registry entry.
func RepositoryGraphID(repo *registry.Repository) string {
	return identity.RepositoryID(repo.GitHubRepositoryID)
}

// PackageOf returns the directory a path belongs to, used for package grouping.
func PackageOf(filePath string) string { return path.Dir(filePath) }

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
