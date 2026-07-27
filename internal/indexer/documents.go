package indexer

import (
	"context"
	"log/slog"
	"strings"

	"github.com/john-jpet/petfolio/internal/gitmirror"
	"github.com/john-jpet/petfolio/internal/graph"
	"github.com/john-jpet/petfolio/internal/identity"
	"github.com/john-jpet/petfolio/internal/parser"
)

// indexDocuments parses Markdown files and links them to the code graph.
//
// Runs after source indexing so symbol and file references in prose can be
// resolved against real nodes; an unresolvable mention is dropped rather than
// recorded as a dangling edge.
func (ix *Indexer) indexDocuments(
	ctx context.Context,
	m *gitmirror.Mirror,
	entries []gitmirror.TreeEntry,
	repoGraphID, commit string,
	stats *Stats,
) error {
	symbolIndex, err := ix.reader.SymbolIDsByQualifiedName(ctx, repoGraphID)
	if err != nil {
		return err
	}
	fileIndex, err := ix.reader.FileIDsByPath(ctx, repoGraphID)
	if err != nil {
		return err
	}
	dirIndex, err := ix.reader.DirectoryIDsByPath(ctx, repoGraphID)
	if err != nil {
		return err
	}

	// Symbols are referenced in prose by bare name far more often than by
	// qualified name, so build a name index too. Names that are ambiguous
	// within the repository are excluded: a wrong link is worse than none.
	byShortName := map[string]string{}
	ambiguous := map[string]bool{}
	for qn, id := range symbolIndex {
		short := qn
		if i := strings.LastIndex(qn, "."); i >= 0 {
			short = qn[i+1:]
		}
		if _, seen := byShortName[short]; seen {
			ambiguous[short] = true
			continue
		}
		byShortName[short] = id
	}
	for name := range ambiguous {
		delete(byShortName, name)
	}

	for _, entry := range entries {
		if parser.IsExcludedPath(entry.Path) {
			continue
		}
		lang, ok := parser.DetectLanguage(entry.Path)
		if !ok || lang != parser.LanguageMarkdown {
			continue
		}

		content, err := m.ReadFile(ctx, commit, entry.Path)
		if err != nil {
			stats.FilesFailed++
			stats.FileErrors[entry.Path] = err.Error()
			continue
		}

		doc := parser.ParseMarkdown(entry.Path, content)

		// A documentation file is still a File node, so it appears in the tree
		// and can be cited like any other source.
		fileID, logicalID, _, found, err := ix.reader.FileByPath(ctx, repoGraphID, entry.Path)
		if err != nil {
			return err
		}
		if !found {
			logicalID = identity.LogicalFileID(repoGraphID, entry.Path, commit)
			fileID = identity.FileID(repoGraphID, logicalID)
		}

		prov := graph.Provenance{
			RepositoryID: repoGraphID, FileID: fileID, Path: entry.Path,
			Commit: commit, Extractor: graph.ExtractorMarkdown,
			ExtractorVersion: doc.Version, ParserVersion: doc.Version,
			Confidence: 1.0, Status: graph.StatusCurrent,
		}

		if err := ix.writer.ApplyFile(ctx, graph.FileNode{
			ID: fileID, LogicalID: logicalID, Path: entry.Path,
			Language: parser.LanguageMarkdown, ContentHash: doc.ContentHash,
			SizeBytes: entry.Size, Provenance: prov,
		}); err != nil {
			stats.FilesFailed++
			stats.FileErrors[entry.Path] = err.Error()
			continue
		}
		fileIndex[entry.Path] = fileID

		docNode := graph.DocumentNode{
			ID:          identity.DocumentID(repoGraphID, fileID),
			FileID:      fileID,
			Path:        entry.Path,
			Title:       doc.Title,
			ContentHash: doc.ContentHash,
			Provenance:  prov,
		}

		for _, sec := range doc.Sections {
			headingPath := sec.HeadingPathString()
			secNode := graph.DocumentSectionNode{
				ID:          identity.SectionID(docNode.ID, headingPath),
				Title:       sec.Title,
				HeadingPath: headingPath,
				Level:       sec.Level,
				StartLine:   sec.StartLine,
				EndLine:     sec.EndLine,
			}

			for _, ch := range sec.Chunks {
				chunk := graph.DocumentChunkNode{
					ID:          identity.ChunkID(secNode.ID, ch.Ordinal, ch.ContentHash),
					Ordinal:     ch.Ordinal,
					Text:        ch.Text,
					HeadingPath: headingPath,
					StartLine:   ch.StartLine,
					EndLine:     ch.EndLine,
					ContentHash: ch.ContentHash,
					CodeBlocks:  ch.CodeBlocks,
				}

				seenSym := map[string]bool{}
				for _, ref := range ch.SymbolRefs {
					id, ok := symbolIndex[ref]
					if !ok {
						id, ok = byShortName[ref]
					}
					if ok && !seenSym[id] {
						seenSym[id] = true
						chunk.SymbolIDs = append(chunk.SymbolIDs, id)
					}
				}
				seenFile := map[string]bool{}
				for _, ref := range ch.FileRefs {
					if id, ok := fileIndex[ref]; ok && !seenFile[id] {
						seenFile[id] = true
						chunk.FileIDs = append(chunk.FileIDs, id)
					}
				}
				seenDir := map[string]bool{}
				for _, ref := range ch.DirRefs {
					if id, ok := dirIndex[ref]; ok && !seenDir[id] {
						seenDir[id] = true
						chunk.DirectoryIDs = append(chunk.DirectoryIDs, id)
					}
				}

				secNode.Chunks = append(secNode.Chunks, chunk)
				ix.docSearchDocs = append(ix.docSearchDocs,
					chunkSearchDoc(commit, entry.Path, chunk.ID, headingPath, ch))
				stats.DocChunks++
			}
			docNode.Sections = append(docNode.Sections, secNode)
			stats.DocSections++
		}

		if err := ix.writer.ApplyDocument(ctx, docNode); err != nil {
			stats.FilesFailed++
			stats.FileErrors[entry.Path] = err.Error()
			continue
		}
		stats.Documents++
		stats.FilesIndexed++

		slog.Debug("indexed document", "path", entry.Path,
			"sections", len(docNode.Sections), "chunks", doc.ChunkCount())
	}
	return nil
}
