package indexer

import (
	"context"
	"fmt"
	"strings"

	"github.com/john-jpet/petfolio/internal/gitmirror"
	"github.com/john-jpet/petfolio/internal/parser"
	"github.com/john-jpet/petfolio/internal/search"
)

// symbolSearchDoc projects a symbol into a search document (spec §19.3).
//
// The indexed text deliberately combines the qualified name, signature and doc
// comment rather than the symbol's body: a question like "how does recovery
// work" matches intent expressed in names and prose, while indexing whole
// bodies buries that signal in boilerplate. Bodies are still reachable — the
// citation carries the line range, so the excerpt is fetched from source.
func symbolSearchDoc(repoGraphID, commit string, s parser.Symbol, symbolID, filePath string) search.Document {
	var sb strings.Builder
	sb.WriteString(s.QualifiedName)
	if s.Signature != "" {
		sb.WriteString("\n")
		sb.WriteString(s.Signature)
	}
	if s.Documentation != "" {
		sb.WriteString("\n")
		sb.WriteString(s.Documentation)
	}
	// Include the containing path so package/file context is searchable.
	sb.WriteString("\n")
	sb.WriteString(filePath)

	return search.Document{
		EntityID:     symbolID,
		EntityType:   search.EntitySymbol,
		Text:         sb.String(),
		ContentHash:  s.ContentHash,
		SourceCommit: commit,
		SourceFile:   filePath,
		StartLine:    s.StartLine,
		EndLine:      s.EndLine,
		Metadata: map[string]any{
			"kind":           string(s.Kind),
			"name":           s.Name,
			"qualified_name": s.QualifiedName,
			"visibility":     s.Visibility,
			"namespace":      s.Namespace,
		},
	}
}

// chunkSearchDoc projects a documentation chunk into a search document.
func chunkSearchDoc(commit, filePath, chunkID, headingPath string, ch parser.Chunk) search.Document {
	// Prefix the heading path so a chunk carries its own context: retrieved in
	// isolation, "replays the log on startup" is much less useful without
	// "PetDB > Architecture > Recovery" attached.
	text := ch.Text
	if headingPath != "" {
		text = headingPath + "\n\n" + ch.Text
	}

	return search.Document{
		EntityID:     chunkID,
		EntityType:   search.EntityDocChunk,
		Text:         text,
		ContentHash:  ch.ContentHash,
		SourceCommit: commit,
		SourceFile:   filePath,
		StartLine:    ch.StartLine,
		EndLine:      ch.EndLine,
		Metadata: map[string]any{
			"heading_path": headingPath,
			"ordinal":      ch.Ordinal,
		},
	}
}

// commitSearchDoc projects a commit message into a search document (spec §19.3).
func commitSearchDoc(commitID string, meta *gitmirror.CommitMeta) search.Document {
	return search.Document{
		EntityID:     commitID,
		EntityType:   search.EntityCommit,
		Text:         meta.Message,
		ContentHash:  meta.SHA,
		SourceCommit: meta.SHA,
		Metadata: map[string]any{
			"author": meta.AuthorName,
			"date":   meta.AuthorDate.Format("2006-01-02"),
		},
	}
}

// takeDocSearchDocs returns and clears documentation search docs collected
// during the documentation pass.
func (ix *Indexer) takeDocSearchDocs() []search.Document {
	out := ix.docSearchDocs
	ix.docSearchDocs = nil
	return out
}

// flushSearchDocs writes accumulated search documents and reconciles the index.
func (ix *Indexer) flushSearchDocs(ctx context.Context, repoUUID string, docs []search.Document, stats *Stats) error {
	if ix.search == nil || len(docs) == 0 {
		return nil
	}

	inserted, skipped, err := ix.search.Upsert(ctx, repoUUID, docs)
	if err != nil {
		return fmt.Errorf("indexing search documents: %w", err)
	}
	stats.SearchIndexed = inserted
	stats.SearchUnchanged = skipped

	live := make([]string, 0, len(docs))
	for _, d := range docs {
		live = append(live, d.EntityID)
	}
	if _, err := ix.search.DeactivateStale(ctx, repoUUID, live); err != nil {
		return err
	}
	if _, err := ix.search.DeactivateSupersededHashes(ctx, repoUUID); err != nil {
		return err
	}
	return nil
}
